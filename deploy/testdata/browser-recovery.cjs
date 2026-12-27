// Driven only by TestBrowserRecovery. The fixture supplies a new local site for each run.
const { test, before, after } = require('node:test')
const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { url, password, id } = JSON.parse(readFileSync(0, 'utf8'))
assert.match(url, /^http:\/\/127\.0\.0\.1:\d+$/)
const engine = process.env.AISSH_TEST_ENGINE || 'chromium'
let browser

before(async () => {
  browser = await require('playwright')[engine].launch()
})
after(async () => browser?.close())

async function login(t, { prepare, direct = true, ...options } = {}) {
  const p = await browser.newPage(options)
  t.after(() => p.close())
  p.setDefaultTimeout(8000)
  if (prepare) await prepare(p)
  await p.goto(url + (direct ? '/#tasks/' + id : '/'))
  await p.locator('.signin [name=username]').fill('demo')
  await p.locator('.signin [name=password]').fill(password)
  await p.locator('.signin [type=submit]').click()
  await p.locator(direct ? 'dialog #cmdview' : '.connection.open').waitFor()
  return p
}

test('approval survives a lost acknowledgment and one failed status read', { timeout: 30000 }, async (t) => {
  // A direct approval link loads the list and the detail independently.
  // Hold the first list until the decision is final, then return its old data.
  let release, captured
  const gate = new Promise((resolve) => { release = resolve })
  const snapshot = new Promise((resolve) => { captured = resolve })
  const p = await login(t, {
    prepare: (page) => page.route(/\/api\/tasks\?/, async (route) => {
      const response = await route.fetch()
      captured()
      await gate
      await route.fulfill({ response })
    }, { times: 1 }),
  })
  await snapshot
  let posts = 0, missed = 0
  await p.route('**/api/tasks/' + id + '/approve', async (r) => {
    posts++
    const response = await r.fetch()
    assert.equal(response.status(), 200)
    await r.abort()
  })
  await p.route('**/api/{events,tasks}/' + id, async (r) => {
    if (r.request().method() === 'GET' && posts && !missed) {
      missed++
      return r.abort()
    }
    await r.continue()
  })
  await p.locator('dialog [data-act=approve]').click()
  await p.locator('dialog .status.success').waitFor()
  release()
  await p.locator('#rows .record[data-id="' + id + '"] .status.success').waitFor()
  assert.equal(missed, 1)
  assert.equal(posts, 1)
  assert.equal(await p.locator('dialog [data-act=approve]:visible, dialog [data-act=reject]:visible').count(), 0)
})

test('resubmitting a draft after a lost response returns exactly the original task', async (t) => {
  const p = await login(t)
  await p.keyboard.press('Escape')
  const responses = []
  await p.route('**/api/tasks', async (r) => {
    if (r.request().method() !== 'POST') return r.continue()
    const res = await r.fetch()
    assert.equal(res.status(), 200)
    responses.push((await res.json()).id)
    if (responses.length === 1) return r.abort()
    await r.fulfill({ response: res })
  })
  await p.locator('#content [data-act=newtask]').click()
  await p.locator('#form [name=target]').selectOption('cloud')
  await p.locator('#form [name=command]').fill('retry-demo')
  const submit = p.locator('#form [type=submit]')
  await submit.click()
  await p.locator('#form .error:visible').waitFor()
  await submit.click()
  await p.locator('dialog .status.success').waitFor()
  assert.equal(await p.locator('dialog #cmdview').textContent(), 'retry-demo')
  assert.ok(responses[0] > 0)
  assert.deepEqual(responses, [responses[0], responses[0]])
})

test('a failed refresh must not offer to create a confirmed workspace again', async (t) => {
  const p = await login(t)
  await p.keyboard.press('Escape')
  let created, failed = false, posts = 0
  await p.route('**/api/workspaces', async (r) => {
    if (r.request().method() === 'POST') {
      posts++
      const res = await r.fetch()
      assert.equal(res.status(), 200)
      created = (await res.json()).id
      return r.fulfill({ response: res })
    }
    if (r.request().method() === 'GET' && created && !failed) {
      failed = true
      return r.abort()
    }
    return r.continue()
  })
  await p.locator('nav [data-id=terminal]').click()
  await p.locator('[data-act=newspace]').click()
  await p.locator('#form [name=name]').fill('Refresh demo')
  // A client may render the confirmed POST immediately and refresh on its next poll.
  await Promise.all([
    p.waitForEvent('requestfailed', (req) =>
      failed && req.method() === 'GET' && req.url() === url + '/api/workspaces'),
    p.locator('#form [type=submit]').click(),
  ])
  await p.locator('dialog').waitFor({ state: 'hidden' })
  await p.locator('#cloud .managed[data-host="' + created + '"]').waitFor()
  assert.equal(posts, 1)
  assert.equal(await p.locator('#cloud .managed').count(), 1)
})

test('one theme switch follows the active view and keeps the terminal connected', async (t) => {
  let sockets = 0
  const p = await login(t, {
    direct: false, colorScheme: 'light',
    prepare: (page) => page.on('websocket', () => { sockets++ }),
  })
  const toggle = p.locator('[data-appearance]:visible')
  const root = p.locator('html')
  await p.locator('.screen textarea:focus').waitFor({ state: 'attached' })
  assert.equal(await root.getAttribute('data-mode'), 'system')
  assert.equal(await toggle.count(), 1)
  await toggle.click()
  assert.equal(await root.getAttribute('data-theme'), 'dark')
  assert.equal(await p.locator('.screen textarea:focus').count(), 1)
  await p.locator('[data-act=settings]').click()
  assert.equal(await toggle.count(), 1)
  await p.locator('dialog [data-appearance]').click()
  assert.equal(await root.getAttribute('data-theme'), 'light')
  assert.equal(await root.getAttribute('data-mode'), 'system')
  await p.keyboard.press('Escape')
  await p.locator('dialog').waitFor({ state: 'hidden' })
  assert.equal(await toggle.count(), 1)
  await p.locator('[data-act=connect][data-id=cloud]').click()
  await p.locator('.screen textarea:focus').waitFor({ state: 'attached' })
  assert.equal(await p.locator('#tabs .tab').count(), 1)
  assert.equal(sockets, 1)
})

const phone = {
  viewport: { width: 390, height: 844 },
  hasTouch: true,
  ...(engine === 'firefox' ? {} : { isMobile: true }),
}

test('a short error keeps the phone sign-in button in place', async (t) => {
  const p = await browser.newPage(phone)
  t.after(() => p.close())
  await p.route('**/api/login', (route) =>
    route.fulfill({ status: 503, json: { error: '服务暂时不可用，请稍后重试。' } }))
  await p.goto(url)
  await p.locator('.signin [name=username]').fill('demo')
  await p.locator('.signin [name=password]').fill('demo')
  const submit = p.locator('.signin [type=submit]')
  const before = await submit.boundingBox()
  await submit.tap()
  const alert = p.locator('.signin [role=alert]')
  await alert.waitFor()
  const after = await submit.boundingBox()
  const message = await alert.boundingBox()
  assert.ok(Math.abs(after.y - before.y) < 1)
  assert.ok(message.y >= after.y + after.height - 1)
  assert.ok(message.y + message.height <= phone.viewport.height + 1)
})

test('touch users can review the target and submit a multiline command', async (t) => {
  const p = await login(t, { ...phone, direct: false })
  await p.locator('.tools [data-act=newtask]').tap()
  const command = p.locator('#form [name=command]')
  await command.waitFor()
  assert.equal(await p.locator('#form [name=target]').inputValue(), 'cloud')
  assert.equal(await command.evaluate((el) => el === document.activeElement), false)
  await command.tap()
  await command.fill('first line\nsecond line')
  await p.locator('#form [type=submit]').tap()
  await p.locator('dialog .status.success').waitFor()
  assert.equal(await p.locator('dialog #cmdview').textContent(), 'first line\nsecond line')
})
