// Driven only by TestBrowserRecovery. The fixture supplies a new local site for each run.
const { test, before, after } = require('node:test')
const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { url, password, id } = JSON.parse(readFileSync(0, 'utf8'))
assert.match(url, /^http:\/\/127\.0\.0\.1:\d+$/)
const engine = process.env.AISSH_TEST_ENGINE || 'chromium'
let browser

before(async () => {
  // Firefox can route even loopback WebSockets through a system proxy.
  // Keep the fixture's HTTP and terminal traffic on the same local path.
  const options = engine === 'firefox'
    ? { firefoxUserPrefs: { 'network.proxy.no_proxies_on': '127.0.0.1,localhost' } }
    : {}
  browser = await require('playwright')[engine].launch(options)
})
after(async () => browser?.close())

async function signIn(p) {
  await p.locator('.signin [name=username]').fill('demo')
  await p.locator('.signin [name=password]').fill(password)
  await p.locator('.signin [type=submit]').click()
}

// The load event does not wait for init() to fetch the session and replace
// the splash screen. Keep that wait separate from the form action timeout.
async function openSignIn(p, address) {
  const endpoint = url + '/api/session'
  let session = 'not requested', failure
  const watch = {
    request(r) {
      if (r.url() === endpoint) session = 'pending'
    },
    response(r) {
      if (r.url() === endpoint) session = 'HTTP ' + r.status()
      if (!r.ok() && r.request().resourceType() === 'script')
        failure ||= new URL(r.url()).pathname + ' HTTP ' + r.status()
    },
    requestfailed(r) {
      // WebKit can report a cancellation after the HTTP error.
      if (r.url() === endpoint && session === 'pending') session = 'request failed'
      if (r.resourceType() === 'script') failure ||= new URL(r.url()).pathname + ' failed to load'
    },
    pageerror(e) { failure ||= 'uncaught ' + e.name },
  }
  for (const [event, fn] of Object.entries(watch)) p.on(event, fn)
  try {
    const doc = await p.goto(address)
    assert.ok(doc?.ok(), 'document HTTP ' + doc?.status())
    if (!failure) {
      await p.locator('.signin, #app [data-act=retry], #app .shell').first()
        .waitFor({ state: 'attached', timeout: 15000 })
      if (await p.locator('#app [data-act=retry]').count()) failure ||= 'startup error page'
    }
    assert.ok(!failure && await p.locator('.signin [name=username]').isVisible(), 'login form unavailable')
  } catch (cause) {
    // Report only the startup stage, never the session body or credentials.
    throw new Error(`Sign-in startup: /api/session ${session}${failure ? ', ' + failure : ''}`, { cause })
  } finally {
    for (const [event, fn] of Object.entries(watch)) p.off(event, fn)
  }
}

async function login(t, { prepare, direct = true, ...options } = {}) {
  const context = await browser.newContext(options)
  t.after(async () => {
    // All scenarios share one server. Closing a browser alone leaves its login
    // active and can evict a later scenario's open terminal at the session cap.
    try {
      await context.request.post(url + '/api/logout', { headers: { Origin: url }, data: {}, failOnStatusCode: true })
    } finally {
      await context.close()
    }
  })
  const p = await context.newPage()
  p.setDefaultTimeout(8000)
  if (prepare) await prepare(p)
  await openSignIn(p, url + (direct ? '/#tasks/' + id : '/'))
  await signIn(p)
  await p.locator(direct ? 'dialog #cmdview' : '.connection.open').waitFor()
  return p
}

test('a failed session read after load offers a retry without submitting a login', async (t) => {
  const p = await browser.newPage()
  t.after(() => p.close())
  let reads = 0, writes = 0
  p.on('request', (r) => {
    if (r.method() !== 'GET') writes++
  })
  await p.route('**/api/session', async (route) => {
    if (++reads > 1) return route.continue()
    await p.waitForLoadState('load')
    await route.fulfill({ status: 503, json: { error: 'Unavailable' } })
  })
  const address = url + '/#tasks/' + id
  await assert.rejects(openSignIn(p, address), /\/api\/session HTTP 503, startup error page/)
  await p.locator('#app [data-act=retry]').click()
  await p.locator('.signin [name=username]').waitFor()
  assert.equal(p.url(), address)
  assert.equal(reads, 2)
  assert.equal(writes, 0)
})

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

test('host history keeps terminal and token activity scoped to the same host', async (t) => {
  const sockets = []
  const p = await login(t, {
    direct: false,
    prepare: (page) => page.on('websocket', (ws) => sockets.push(ws)),
  })
  const session = p.locator('#statusbar [data-act=detail]')
  const terminal = await session.getAttribute('data-id')
  const row = (n) => p.locator('.host-history #rows .record[data-id="' + n + '"]')
  const pick = (who) => p.locator('#initiator [data-act=pickInitiator][data-id="' + who + '"]')
  // Match the requested filter rather than a background poll for the old one.
  const change = async (action, who = '', kind = '') => {
    const [response] = await Promise.all([
      p.waitForResponse((r) => {
        const { pathname, searchParams: q } = new URL(r.url())
        return pathname === '/api/events' && (q.get('initiator') || '') === who && (q.get('kind') || '') === kind
      }),
      action(),
    ])
    assert.equal(new URL(response.url()).searchParams.get('target'), 'cloud')
    const rows = await response.json()
    assert.ok(rows.length && rows.every((v) => v.target === 'cloud'))
    if (who) assert.equal(await pick(who).getAttribute('aria-pressed'), 'true')
  }
  await change(() => p.locator('#sidebar [data-act=history][data-id=cloud]').click())
  assert.equal(new URL(p.url()).hash, '#hosts/cloud/history')
  await row(terminal).locator('.history-actor.human').waitFor()
  await row(id).locator('.history-actor.ai').waitFor()
  await change(() => pick('human').click(), 'human')
  await row(id).waitFor({ state: 'detached' })
  await row(terminal).waitFor()
  await change(() => pick('ai').click(), 'ai')
  await row(terminal).waitFor({ state: 'detached' })
  await row(id).waitFor()
  await change(() => p.locator('#kind').selectOption('commands'), 'ai', 'commands')
  await row(id).click()
  assert.equal(await p.locator('dialog #cmdview').textContent(), 'review-demo')
  await p.keyboard.press('Escape')
  await p.locator('[data-act=historyBack]').click()
  await p.locator('.connection.open').waitFor()
  assert.equal(await session.getAttribute('data-id'), terminal)
  assert.equal(sockets.length, 1)
  assert.ok(!sockets[0].isClosed())
})

test('a task deep link survives a round trip through filtered host history', async (t) => {
  const p = await login(t)
  const task = p.locator('.host-history .record[data-id="' + id + '"]')
  const ai = p.locator('#initiator [data-id=ai]')
  await p.locator('dialog [data-act=history][data-id=cloud]').click()
  await ai.click()
  await p.locator('#kind').selectOption('commands')
  await task.waitFor()
  await p.locator('[data-act=historyBack]').click()
  assert.equal(await p.locator('dialog #cmdview').textContent(), 'review-demo')
  assert.equal(new URL(p.url()).hash, '#tasks/' + id)
  await p.goForward()
  await task.waitFor()
  assert.equal(await ai.getAttribute('aria-pressed'), 'true')
  assert.equal(await p.locator('#kind').inputValue(), 'commands')
})

test('Back keeps a command draft open until Cancel returns to the task list', async (t) => {
  const p = await login(t, { direct: false })
  const submitted = []
  p.on('request', (r) => {
    if (r.method() === 'POST' && r.url() === url + '/api/tasks') submitted.push(r.postDataJSON().command)
  })
  const command = p.locator('dialog [name=command]')
  await p.locator('.tools [data-act=newtask]').click()
  await command.fill('history-seed')
  await p.locator('#form [type=submit]').click()
  await p.locator('dialog .status.success').waitFor()
  await p.locator('dialog [data-act=history][data-id=cloud]').click()
  await p.locator('.host-history .record').filter({ hasText: 'history-seed' }).click()
  await p.locator('dialog [data-act=repeat]').click()
  await command.fill('unsent draft')
  await p.goBack()
  assert.equal(await command.inputValue(), 'unsent draft')
  await p.locator('dialog footer [data-act=close]').click()
  await p.locator('.table .record').filter({ hasText: 'history-seed' }).waitFor()
  assert.equal(await p.locator('nav [aria-current=page]').getAttribute('data-id'), 'tasks')
  assert.deepEqual(submitted, ['history-seed'])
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

for (const scenario of ['running', 'stop received', 'stop missed', 'removed']) {
  test('workspace restart confirmation: ' + scenario, async (t) => {
    const connections = []
    const p = await login(t, {
      direct: false,
      prepare: (page) => page.routeWebSocket('**/api/terminal/**', (ws) => {
        connections.push(new URL(ws.url()).pathname.split('/').pop())
        ws.send(JSON.stringify({ state: 'open', message: String(connections.length) }))
      }),
    })
    const base = url + '/api/workspaces'
    const name = 'Restart ' + scenario
    const headers = { Origin: url }
    const created = await p.request.post(base, { headers, data: { name, mode: 'persistent' } })
    assert.equal(created.status(), 200)
    const { id } = await created.json()
    const path = base + '/' + id
    const row = '#cloud [data-host="' + id + '"]'
    const manage = row + ' [data-act=managespace]'
    const refresh = () => p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await refresh()
    await p.locator(manage).click()
    await p.locator('dialog [data-op=restart]').click()
    const confirm = p.locator('dialog [type=submit]:enabled')
    await confirm.waitFor()
    if (scenario === 'removed') {
      // The restart succeeded, but its reply arrives after a newer deletion.
      await p.route(path + '/restart', async (r) => {
        const response = await r.fetch()
        const removed = await p.request.delete(path, { headers, data: { confirm: name } })
        assert.equal(removed.status(), 200)
        await refresh()
        await p.locator(row).waitFor({ state: 'detached' })
        await r.fulfill({ response })
      })
    } else if (scenario !== 'running') {
      // Drop only the old window's list refreshes, never the actual actions.
      if (scenario === 'stop missed') await p.route(base, (r) => r.abort())
      const other = await login(t, { direct: false })
      await other.locator(manage).click()
      await other.locator('dialog [data-op=stop]').click()
      await other.locator('dialog [type=submit]').click()
      await other.locator(row + ' small').filter({ hasText: '已停止' }).waitFor()
      await p.bringToFront()
    }
    if (scenario === 'stop received') {
      await refresh()
      await p.locator(row + ' small').filter({ hasText: '已停止' }).waitFor()
      assert.equal(await confirm.count(), 0)
    } else {
      const [reply] = await Promise.all([p.waitForResponse(path + '/restart'), confirm.click()])
      assert.equal(reply.status(), scenario === 'stop missed' ? 409 : 200)
      await reply.finished()
      await p.locator('dialog').waitFor({ state: 'hidden' })
      if (scenario === 'running') await p.locator('#tabs .tab').filter({ hasText: name }).locator('.dot.open').waitFor()
    }
    const { items } = await (await p.request.get(base)).json()
    const saved = items.find((x) => x.id === id)
    if (scenario === 'removed') {
      assert.equal(saved, undefined)
      assert.equal(await p.locator(row).count(), 0)
    } else assert.equal(saved.workspace.state, scenario === 'running' ? 'running' : 'stopped')
    assert.deepEqual(connections, scenario === 'running' ? ['cloud', id] : ['cloud'])
  })
}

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

test('IME candidate keys never send the draft or Enter to SSH', { skip: engine !== 'chromium' }, async (t) => {
  let socket
  const sent = []
  const p = await login(t, {
    direct: false,
    prepare: (page) => page.on('websocket', (ws) => {
      socket = ws
      ws.on('framesent', ({ payload }) => {
        if (Buffer.isBuffer(payload)) sent.push(payload)
      })
    }),
  })
  await p.locator('.screen textarea:focus').waitFor({ state: 'attached' })
  const ime = await p.context().newCDPSession(p)
  await ime.send('Input.imeSetComposition', { text: 'nihao', selectionStart: 5, selectionEnd: 5 })
  await p.keyboard.press('ArrowDown')
  await p.keyboard.press('Enter')
  const received = (text) => socket.waitForEvent('framesent', () => Buffer.concat(sent).toString().endsWith(text))
  await Promise.all([received('你好'), ime.send('Input.insertText', { text: '你好' })])
  await Promise.all([received('\r'), p.keyboard.press('Enter')])
  assert.equal(Buffer.concat(sent).toString(), '你好\r')
})

test('resizing a replay preserves the last line without a newline', async (t) => {
  const p = await login(t, { direct: false, viewport: { width: 1280, height: 800 } })
  const text = '回放开始' + '0123456789'.repeat(5) + '中文末尾'
  await p.route('**/api/recordings/*', (r) =>
    r.fulfill({ json: [{ ms: 0, data: Buffer.from(text).toString('base64') }] }))
  await p.locator('#statusbar [data-act=detail]').click()
  const check = (wrapped) => p.waitForFunction(({ text, wrapped }) => {
    const lines = Array.from(document.querySelectorAll('#player .xterm-rows > div'),
      (line) => line.textContent.trim()).filter(Boolean)
    return (lines.length > 1) === wrapped && lines.join('') === text
  }, { text, wrapped })
  await check(false)
  await p.setViewportSize({ width: 390, height: 800 })
  await check(true)
  await p.setViewportSize({ width: 1280, height: 800 })
  await check(false)
})

const phone = {
  viewport: { width: 390, height: 844 },
  hasTouch: true,
  ...(engine === 'firefox' ? {} : { isMobile: true }),
}

test('initialization copies the selected Compose file on a phone', async (t) => {
  const p = await browser.newPage(phone)
  t.after(() => p.close())
  await p.route('**/api/session', (r) => r.fulfill({ json: { setup: true, standalone: false } }))
  await p.addInitScript(() => Object.defineProperty(navigator, 'clipboard', {
    value: { writeText: async (text) => { window.copied = text } },
  }))
  await p.goto(url)
  const box = p.locator('.setup-command').filter({ has: p.locator('#setup-compose') })
  for (const [label, extra] of [['镜像', '-f compose.images.yaml '], ['源码', '']]) {
    await box.getByRole('button', { name: label, exact: true }).click()
    await box.locator('[data-act=copycode]').click()
    await box.getByText('已复制').waitFor()
    assert.equal(await p.evaluate(() => window.copied), 'docker compose ' + extra + 'exec aissh aissh setup-code')
    assert.ok(await box.evaluate((el) => el.scrollWidth <= el.clientWidth))
  }
})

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

test('a phone can dismiss the host list and open history without starting another terminal', async (t) => {
  const sockets = []
  const p = await login(t, {
    ...phone, direct: false,
    prepare: (page) => page.on('websocket', (ws) => sockets.push(ws)),
  })
  const toggle = p.locator('.side-toggle')
  const entry = p.locator('#sidebar [data-act=history][data-id=cloud]')
  await toggle.tap()
  await entry.waitFor()
  await p.locator('.backdrop').tap({ position: { x: phone.viewport.width - 15, y: 100 } })
  await entry.waitFor({ state: 'hidden' })
  await toggle.tap()
  await entry.tap()
  await p.locator('.host-history .record').first().waitFor()
  assert.equal(sockets.length, 1)
  assert.equal(new URL(p.url()).hash, '#hosts/cloud/history')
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

test('retrying a lost grant acknowledgment keeps exactly the original grant', async (t) => {
  const p = await login(t, { direct: false })
  const endpoint = url + '/api/tokens'
  const name = 'Lost acknowledgment'
  const ids = async () => {
    const list = await (await p.request.get(endpoint)).json()
    return list.filter((g) => g.name === name && !g.revoked).map((g) => g.id)
  }
  const requests = []
  await p.route(endpoint, async (r) => {
    if (r.request().method() !== 'POST') return r.continue()
    requests.push(r.request().postDataJSON().request_id)
    if (requests.length > 1) return r.continue()
    // Commit the first creation and drop the reply without inspecting its body.
    const response = await r.fetch()
    assert.equal(response.status(), 200)
    await response.dispose()
    await r.abort()
  })
  await p.locator('nav [data-id=tokens]').click()
  await p.locator('[data-act=newtoken]').click()
  await p.locator('#form [name=name]').fill(name)
  await p.locator('.checks input[value=cloud]').check()
  const submit = p.locator('#form [type=submit]:enabled')
  await Promise.all([
    p.waitForEvent('requestfailed', (r) => r.url() === endpoint && r.method() === 'POST'),
    submit.click(),
  ])
  const first = await ids()
  assert.equal(first.length, 1)
  assert.equal(requests.length, 1)
  const retryLabel = await submit.innerText()
  const [retry] = await Promise.all([
    p.waitForResponse((r) => r.url() === endpoint && r.request().method() === 'POST'),
    submit.click(),
  ])
  assert.equal(retry.status(), 200)
  const current = await ids()
  assert.equal(current.length, 1)
  assert.equal(current[0], first[0])
  assert.match(retryLabel, /重试/)
  assert.equal(requests.length, 2)
  assert.ok(requests[0] && requests[0] === requests[1])
  await p.locator('dialog').getByText(first[0], { exact: true }).waitFor()
  assert.equal(await p.locator('dialog .snippet').count(), 0)
  await p.locator('dialog [data-act=revoke]').click()
  await p.locator('dialog .explain').filter({ hasText: first[0] }).waitFor()
  assert.deepEqual(await ids(), first)
  await submit.click()
  await p.locator('dialog').waitFor({ state: 'hidden' })
  assert.deepEqual(await ids(), [])
})

test('grant search keeps hidden choices and never submits on Enter', async (t) => {
  const p = await login(t, {
    direct: false,
    prepare: (page) => page.route('**/api/hosts', async (r) => {
      const hosts = await (await r.fetch()).json()
      for (let i = 0; i < 12; i++) {
        hosts.push({ id: 'node' + i, name: '主机 ' + i, group: '演示', address: 'db' + i + '.example', user: 'demo', port: 22 })
      }
      await r.fulfill({ json: hosts })
    }),
  })
  const submissions = []
  await p.route('**/api/tokens', async (r) => {
    if (r.request().method() !== 'POST') return r.continue()
    submissions.push(r.request().postDataJSON().hosts)
    await r.fulfill({ status: 400, json: { error: '仅检查模拟选择' } })
  })
  await p.locator('nav [data-id=tokens]').click()
  await p.locator('[data-act=newtoken]').click()
  await p.locator('#form [name=name]').fill('demo')
  await p.locator('.checks input[value=cloud]').check()
  const filter = p.locator('#grant-search')
  await filter.fill('DB11.EXAMPLE')
  await p.locator('#form').evaluate((form) => {
    form.addEventListener('submit', () => { form.dataset.submitted = 'yes' })
  })
  // Holding Enter in the filter transfers focus, never submits a hidden selection.
  await p.keyboard.down('Enter')
  await p.keyboard.down('Enter')
  await p.keyboard.up('Enter')
  assert.equal(await p.locator('#form').getAttribute('data-submitted'), null)
  const selected = p.locator('.checks input:focus')
  assert.equal(await selected.getAttribute('value'), 'node11')
  await p.keyboard.press('Enter')
  assert.equal(await p.locator('#form').getAttribute('data-submitted'), null)
  await p.keyboard.press('Space')
  await p.locator('.grant-tools [aria-pressed]').click()
  assert.equal(await p.locator('.checks input:visible').count(), 2)
  await filter.fill('主机 11')
  await p.locator('#form [type=submit]').click()
  await p.locator('#form .error:visible').waitFor()
  assert.deepEqual(submissions, [['cloud', 'node11']])
})

// Exercise the actual socket target and input bytes without connecting to any host.
async function targetFixture(t, hosts, onProbe) {
  const cloud = { id: 'cloud', name: 'CloudShell', user: 'shell', address: 'cloud.example', port: 2222 }
  const connections = []
  let received
  const firstKey = new Promise((resolve) => { received = resolve })
  const p = await login(t, {
    direct: false,
    prepare: async (page) => {
      if (onProbe) await page.clock.install()
      await page.route('**/api/hosts', (r) => r.fulfill({ json: [cloud, ...hosts] }))
      await page.route('**/api/workspaces', (r) => r.fulfill({
        json: { enabled: true, limit: 8, now: Date.now(), items: hosts.filter((x) => x.workspace) },
      }))
      await page.routeWebSocket('**/api/terminal/**', (ws) => {
        const target = new URL(ws.url()).pathname.split('/').pop()
        connections.push(target)
        ws.onMessage((data) => {
          if (Buffer.isBuffer(data)) received([target, data.toString()])
          else if (onProbe) {
            const message = JSON.parse(data)
            if (message.latency) onProbe(target, ws, message.probe, message)
          }
        })
        ws.send(JSON.stringify({ state: 'open', message: String(connections.length) }))
      })
    },
  })
  return { p, connections, firstKey }
}

test('SSH heartbeat samples stay in the active terminal status bar and reset on reconnect', async (t) => {
  const hosts = ['east', 'west'].map((id) => ({ id, name: id, user: 'ops', address: id + '.example', port: 22 }))
  const reply = (ws, probe, ms) => ws.send(JSON.stringify({ state: 'latency', probe, ms }))
  const sockets = new Map()
  let paused = false
  const { p } = await targetFixture(t, hosts, (id, ws, probe) => {
    if (paused) return
    const previous = sockets.get(id)
    if (!previous) reply(ws, probe, id === 'east' ? 0 : 137)
    else if (previous.ws === ws) {
      // A delayed frame from an earlier round must not consume the current reply.
      reply(ws, previous.probe, 925)
      reply(ws, probe, id === 'east' ? 48 : null)
    }
    sockets.set(id, { ws, probe })
  })
  const connect = (id) => p.locator('#sidebar [data-act=connect][data-id=' + id + ']').click()
  const latency = p.locator('#statusbar .latency')
  assert.equal(await latency.count(), 0)
  await connect('east')
  await latency.filter({ hasText: /^<1 ms$/ }).waitFor()
  assert.match(await latency.getAttribute('title'), /SSH 心跳/)
  await connect('west')
  await latency.filter({ hasText: /^137 ms$/ }).waitFor()
  assert.equal(sockets.has('cloud'), false)
  assert.equal(await p.locator('#sidebar').getByText(/\d+ ms$/).count(), 0)

  const east = sockets.get('east')
  reply(east.ws, east.probe, 380)
  await p.clock.fastForward(5000)
  await latency.filter({ hasText: /^—$/ }).waitFor()
  assert.match(await latency.getAttribute('aria-label'), /暂时无法测量/)
  assert.equal(await p.locator('#statusbar .connection.open').count(), 1)
  await connect('east')
  await latency.filter({ hasText: /^48 ms$/ }).waitFor()
  paused = true
  await p.clock.fastForward(11000) // Resume after sleeping through a complete interval.
  assert.equal(await latency.textContent(), '—')
  await east.ws.close()
  const reconnect = p.locator('#statusbar [data-act=reconnect]')
  await reconnect.waitFor()
  assert.equal(await latency.count(), 0)
  await reconnect.click()
  await latency.filter({ hasText: /^—$/ }).waitFor()
  assert.match(await latency.getAttribute('aria-label'), /等待/)
  await connect('cloud')
  assert.equal(await latency.count(), 0)
  await p.clock.fastForward(11000)
  await connect('east')
  assert.match(await latency.getAttribute('aria-label'), /等待/)
})

test('SSH resources use the current visible tab and expire independently of latency', async (t) => {
  const hosts = ['east', 'west'].map((id) => ({ id, name: id, user: 'ops', address: id + '.example', port: 22 }))
  const probes = []
  const send = ({ ws, probe }, cpu, available = 3103785) =>
    ws.send(JSON.stringify({ state: 'stats', probe, cpu, total_kib: 8388608, available_kib: available }))
  const { p, firstKey } = await targetFixture(t, hosts, (id, ws, probe, message) => {
    const current = { id, ws, probe, stats: message.stats }
    probes.push(current)
    // A previous response arriving first must not consume this round.
    if (probes.length > 1) send(probes.at(-2), 13)
    if (probes.length === 1) send(current, 98)
    ws.send(JSON.stringify({ state: 'latency', probe, ms: probes.length + 20 }))
    if (probes.length === 2) send(current, 99, 0)
    if (id === 'west') send(current, 0, 8388608)
  })
  const connect = (id) => p.locator('#sidebar [data-act=connect][data-id=' + id + ']').click()
  const bar = p.locator('#statusbar .ssh-metrics')
  const cpu = bar.locator('.cpu-usage'), memory = bar.locator('.memory-usage')
  const latency = (n) => bar.locator('.latency').filter({ hasText: n + ' ms' }).waitFor()
  assert.equal(await bar.count(), 0)
  await connect('east')
  await latency(21)
  assert.deepEqual(await bar.locator(':scope > span').allInnerTexts().then(a => a.map(x => x.replace(/\s/g, ''))),
    ['延迟21ms', 'CPU98%', '内存63%'])
  assert.match(await memory.getAttribute('title'), /5\.04 GiB \/ 8 GiB/)
  assert.equal(await cpu.getAttribute('data-level'), '')
  await p.clock.fastForward(5000)
  await cpu.filter({ hasText: '99%' }).waitFor()
  assert.equal(await cpu.getAttribute('data-level'), 'high')
  assert.equal(await memory.textContent(), '100%')
  assert.equal(await memory.getAttribute('data-level'), '')
  await p.clock.fastForward(5000)
  await latency(23)
  await p.clock.fastForward(5000)
  await latency(24)
  assert.equal(await cpu.textContent(), '—')
  assert.equal(await memory.textContent(), '—')
  assert.match(await cpu.getAttribute('aria-label'), /暂时无法读取/)
  send(probes.at(-1), null)
  await memory.filter({ hasText: '63%' }).waitFor()
  assert.equal(await cpu.textContent(), '—')

  const hide = (hidden) => p.evaluate((hidden) => {
    if (hidden) Object.defineProperty(document, 'hidden', { configurable: true, value: true })
    else delete document.hidden
    document.dispatchEvent(new Event('visibilitychange'))
  }, hidden)
  await hide(true)
  await p.clock.fastForward(16000)
  assert.equal(await memory.textContent(), '—')
  await hide(false)
  await latency(25)
  await connect('west')
  await cpu.filter({ hasText: /^0%$/ }).waitFor()
  assert.equal(await memory.textContent(), '0%')
  // The last east request is still pending. Its reply cannot repaint west.
  send(probes.at(-2), 91)
  await p.clock.fastForward(5000)
  await latency(27)
  assert.equal(await cpu.textContent(), '0%')
  await p.keyboard.press('x')
  assert.deepEqual(await firstKey, ['west', 'x'])
  await p.locator('nav [data-id=tasks]').click()
  await p.clock.fastForward(16000)
  await p.locator('nav [data-id=terminal]').click()
  await latency(28)
  assert.deepEqual(probes.map(x => x.id), ['east', 'east', 'east', 'east', 'east', 'west', 'west', 'west'])
  assert.ok(probes.every(x => x.stats === true))
  await probes.at(-1).ws.close()
  await p.locator('#statusbar [data-act=reconnect]').waitFor()
  assert.equal(await bar.count(), 0)
})

test('SSH status keeps the destination and controls visible on narrow terminals', async (t) => {
  const host = { id: 'long', name: 'long', user: 'operator', address: 'gateway.eu-west-1.subdomain.example.com', port: 2222 }
  const { p } = await targetFixture(t, [host], (id, ws, probe) => {
    ws.send(JSON.stringify({ state: 'latency', probe, ms: 1999 }))
    ws.send(JSON.stringify({ state: 'stats', probe, cpu: 100, total_kib: 1024, available_kib: 0 }))
  })
  await p.locator('#sidebar [data-act=connect][data-id=long]').click()
  await p.locator('.memory-usage').filter({ hasText: '100%' }).waitFor()
  for (const width of [320, 390, 550, 551, 666, 820, 821, 900, 1161, 1440]) {
    await p.setViewportSize({ width, height: 460 })
    const fits = await p.locator('#statusbar').evaluate((bar) => {
      // Check the widest state even if the PTY has no scrollback yet.
      const down = bar.querySelector('#to-bottom'), record = bar.querySelector('[data-act=detail]')
      down.hidden = false
      record.lastChild.textContent = '记录 #123456789'
      const bounds = bar.getBoundingClientRect()
      const rects = [...bar.querySelectorAll('.path, .ssh-metrics > span, button')].map(el => el.getBoundingClientRect())
      return rects.length === 6 && rects[0].width > 60 && rects.every((a, i) =>
        a.width && a.height && a.left >= bounds.left && a.right <= bounds.right &&
        a.top >= bounds.top && a.bottom <= bounds.bottom && rects.slice(i + 1).every(b =>
          a.right <= b.left || b.right <= a.left || a.bottom <= b.top || b.bottom <= a.top))
    })
    assert.ok(fits, 'overlapping or clipped footer content at width ' + width)
  }
})


test('quick connect prefers the full name and never matches a hidden ID fragment', async (t) => {
  const ssh = { group: '演示', user: 'ops', port: 22 }
  const api = { ...ssh, id: 'a1Db8xV2UeJ9KeLo', name: 'api', address: 'api.example' }
  const space = 'cs-abcdef12db456789abcdef12'
  const db = { ...ssh, id: 'Y8praPcN42VkTmk1', name: 'db', address: 'db.example' }
  const shared = 'wKkQTr7esBkm2W1a'
  const { p, connections } = await targetFixture(t, [
    { ...ssh, id: shared, name: 'a-db-backup', address: 'backup.example' },
    { id: space, name: 'a-space', address: space, user: 'shell', port: 2222, workspace: { state: 'running' } },
    api, db,
    { ...ssh, id: 'west', name: 'İzmir [Web] 🚀', address: 'west.example' },
    { ...ssh, id: 'other', name: shared, address: 'other.example' },
  ])
  await p.keyboard.press('Control+k')
  const search = p.locator('#jump-search')
  const options = p.locator('#jump-results [role=option]')
  const selected = p.locator('#jump-results [aria-selected=true]')
  for (const value of ['Db8xV2', '12db45', api.id.toLowerCase()]) {
    await search.fill(value)
    assert.equal(await options.count(), 0)
    await search.press('Enter')
  }
  await search.fill('[web] 🚀')
  assert.equal(await selected.locator('mark').textContent(), '[Web] 🚀')
  await search.fill(api.id)
  assert.equal(await selected.getAttribute('data-id'), api.id)
  assert.equal(await selected.locator('mark').textContent(), api.id)
  await search.fill(shared)
  assert.equal(await options.count(), 2)
  assert.equal(await selected.count(), 0)
  const hint = p.locator('#jump-hint')
  assert.ok(await hint.filter({ hasText: '匹配多项，请选择' }).isVisible())
  await search.press('Enter')
  await search.press('ArrowDown')
  assert.equal(await selected.count(), 1)
  assert.equal(await hint.textContent(), '')
  await search.fill(' Db ')
  assert.deepEqual(await options.locator('strong').allTextContents(), ['db', 'a-db-backup'])
  assert.equal(await selected.getAttribute('data-id'), db.id)
  await search.press('Enter')
  await p.locator('#tabs .tab:nth-child(2) .dot.open').waitFor()
  assert.deepEqual(connections, ['cloud', db.id])
})

test('quick connect retires an automatic choice when a tag becomes ambiguous or an exact name arrives', async (t) => {
  const backup = { name: 'db-backup', id: 'backup', user: 'ops', port: 22, address: 'old.example', memo: { tags: ['生产'] } }
  const hosts = [backup]
  const { p, connections } = await targetFixture(t, hosts)
  const refresh = () => p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
  await p.keyboard.press('Control+k')
  const search = p.locator('#jump-search')
  const selected = p.locator('#jump-results [aria-selected=true]')
  await search.fill('#生产')
  assert.equal(await selected.getAttribute('data-id'), backup.id)
  hosts.push({ ...backup, name: 'api', id: 'api', address: 'api.example' })
  await refresh()
  await p.locator('#jump-results [data-id=api]').waitFor()
  await search.press('Enter')
  assert.ok(await search.isVisible())
  assert.equal(await selected.count(), 0)
  assert.equal(await p.textContent('#jump-hint'), '匹配多项，请选择')
  await search.fill('db')
  assert.equal(await selected.getAttribute('data-id'), backup.id)
  hosts.push({ ...backup, name: 'db', id: 'primary', address: 'primary.example' })
  await refresh()
  await p.locator('#jump-results [data-id=primary]').waitFor()
  await search.press('Enter')
  assert.ok(await search.isVisible())
  assert.equal(await selected.count(), 0)
  assert.equal(await p.textContent('#jump-hint'), '目标已变，请重选')
  await search.press('ArrowDown')
  assert.equal(await selected.getAttribute('data-id'), 'primary')
  await search.press('Enter')
  await p.locator('#tabs .tab:nth-child(2) .dot.open').waitFor()
  assert.deepEqual(connections, ['cloud', 'primary'])
})

test('quick connect reveals an offscreen choice before a separate Enter can open it', async (t) => {
  const hosts = Array.from({ length: 18 }, (_, n) => ({
    id: 'host' + n, name: n ? 'api-' + n : 'api', address: 'api-' + n + '.example', user: 'ops', port: 22,
  }))
  const { p, connections } = await targetFixture(t, hosts)
  await p.keyboard.press('Control+k')
  const search = p.locator('#jump-search')
  await search.fill('api')
  const choice = p.locator('#jump-results [aria-selected=true]')
  const visible = () => choice.evaluate((el) => {
    const r = el.getBoundingClientRect(), list = el.closest('.matches').getBoundingClientRect()
    return r.top >= list.top - 1 && r.bottom <= list.bottom + 1
  })
  await p.locator('.matches').evaluate((el) => { el.scrollTop = el.scrollHeight })
  assert.equal(await visible(), false)
  await p.keyboard.down('Enter')
  await p.keyboard.down('Enter')
  await p.keyboard.up('Enter')
  assert.ok(await p.locator('#jump-hint').isVisible())
  assert.equal(await visible(), true)
  assert.equal(await choice.getAttribute('data-id'), 'host0')
  assert.deepEqual(connections, ['cloud'])
  await search.press('Enter')
  await p.locator('#statusbar .connection.open + .path').filter({ hasText: 'api-0.example' }).waitFor()
  assert.deepEqual(connections, ['cloud', 'host0'])
})

test('quick connect keeps a moved selection visible and never replaces a removed one', async (t) => {
  const host = { address: 'demo.example', user: 'ops', port: 22 }
  const backup = { ...host, name: 'db-backup', id: 'backup' }
  const hosts = [{ ...host, name: 'db', id: 'primary' }, backup]
  const { p, connections } = await targetFixture(t, hosts)
  const refresh = () => p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
  const resize = async (width, height) => {
    await p.setViewportSize({ width, height })
    await p.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
  }
  await resize(390, 844)
  await p.keyboard.press('Control+k')
  const search = p.locator('#jump-search')
  await search.fill('db')
  await search.press('ArrowDown')
  const selected = p.locator('#jump-results [aria-selected=true]')
  assert.equal(await selected.getAttribute('data-id'), backup.id)
  for (let i = 0; i < 10; i++) hosts.unshift({ ...host, name: 'a-db-' + i, id: 'extra' + i })
  await refresh()
  await p.locator('#jump-results [data-id=extra0]').waitFor({ state: 'attached' })
  const assertSelectionVisible = async () => {
    assert.equal(await selected.getAttribute('data-id'), backup.id)
    assert.ok(await selected.evaluate((item) => {
      const rect = item.getBoundingClientRect()
      const view = item.closest('.matches').getBoundingClientRect()
      return rect.top >= view.top - 1 && rect.bottom <= view.bottom + 1
    }))
  }
  await assertSelectionVisible()
  await resize(844, 390)
  await assertSelectionVisible()
  // Earlier rows can wrap after a refresh without changing the selected index.
  const address = 'cluster-node.'.repeat(10) + 'example'
  for (const h of hosts) if (h !== backup) h.address = address
  await refresh()
  await p.locator('#jump-results [data-id=extra0]').filter({ hasText: address }).waitFor({ state: 'attached' })
  await assertSelectionVisible()
  hosts.splice(hosts.indexOf(backup), 1)
  await refresh()
  await p.locator('#jump-results [data-id=backup]').waitFor({ state: 'detached' })
  assert.equal(await selected.count(), 0)
  await resize(390, 844)
  assert.equal(await selected.count(), 0)
  assert.ok(await p.locator('#jump-hint').filter({ hasText: '目标已变，请重选' }).isVisible())
  await search.press('Enter')
  assert.ok(await search.isVisible())
  assert.deepEqual(connections, ['cloud'])
})

test('returning from history after a workspace stops requires choosing a terminal', { timeout: 20000 }, async (t) => {
  const b = { id: 'cs-dev', name: '工作空间 B', workspace: { state: 'running' } }
  const { p, connections, firstKey } = await targetFixture(t, [b])
  const host = p.locator('#sidebar [data-host=cs-dev]')
  const focused = p.locator('.screen:not([hidden]) textarea:focus')
  const stillPaused = async () => {
    await p.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
    assert.equal(await focused.count(), 0)
    assert.equal(await p.locator('.screen textarea').evaluate((el) => el.tabIndex), -1)
  }
  await host.locator('.host-main').click()
  await focused.waitFor({ state: 'attached' })
  await host.locator('[data-act=history]').click()
  const back = p.locator('[data-act=historyBack]')
  await back.waitFor()
  await p.goBack()
  await focused.waitFor({ state: 'attached' })
  await p.goForward()
  await back.waitFor()
  b.workspace.state = 'stopped'
  await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
  await p.locator('#tabs .tab').nth(1).waitFor({ state: 'detached' })
  await back.click()
  await p.locator('#statusbar .connection.open').waitFor()
  await stillPaused()
  assert.match(await p.locator('#toast.visible').textContent(), /工作空间 B/)
  await p.keyboard.press('x')
  await p.keyboard.press('Tab')
  assert.equal(await focused.count(), 0)
  await p.locator('.side-toggle').click()
  await p.locator('[data-act=clear]').click()
  await stillPaused()
  // The visible fallback is not a target the user chose for a new job.
  await p.locator('.tools [data-act=newtask]').click()
  const target = p.locator('#form [name=target]')
  assert.equal(await target.inputValue(), '')
  assert.equal(await target.evaluate((el) => el.validity.valueMissing), true)
  assert.ok(await p.locator('#task-expiry').isVisible())
  await p.keyboard.press('Escape')
  await stillPaused()
  await p.locator('#tabs [data-act=activate]').click()
  await focused.waitFor({ state: 'attached' })
  assert.equal(await focused.evaluate((el) => el.tabIndex), 0)
  assert.equal(await p.locator('#toast.visible').count(), 0)
  await p.keyboard.press('y')
  assert.deepEqual(connections, ['cloud', b.id])
  assert.deepEqual(await firstKey, ['cloud', 'y'])
  await p.locator('.tools [data-act=newtask]').click()
  assert.equal(await target.inputValue(), 'cloud')
})

test('quick connect releases the old terminal before the next frame', async (t) => {
  const p = await login(t, { direct: false })
  await p.locator('.screen textarea:focus').waitFor({ state: 'attached' })
  await p.keyboard.press('Control+k')
  await p.locator('#jump-search').fill('CloudShell')
  // A dialog restores focus to its opener synchronously. Check inside the
  // same event loop turn, before browser layout can hide a stray keystroke.
  const retainsInput = (button) => {
    const screen = document.querySelector('.screen:not([hidden])')
    button.click()
    return screen.contains(document.activeElement)
  }
  assert.equal(await p.locator('#jump-results [data-id=cloud]').evaluate(retainsInput), false)
  await p.locator('#tabs .tab:nth-child(2) .dot.open').waitFor()
  await p.locator('.screen:not([hidden]) textarea:focus').waitFor({ state: 'attached' })
  assert.equal(await p.locator('nav [data-id=tasks]').evaluate(retainsInput), false)
})

test('a late connection cannot take input on dismissal of settings', async (t) => {
  const p = await login(t, { direct: false })
  await p.locator('.screen textarea:focus').waitFor({ state: 'attached' })
  await p.keyboard.press('Control+k')
  await p.locator('#jump-results [data-id=cloud]').evaluate((button) => {
    button.click()
    document.querySelector('[data-act=settings]').click()
    // Close as the connection opens, before its scheduled focus update.
    const bar = document.querySelector('#statusbar')
    const observer = new MutationObserver(() => {
      if (!bar.querySelector('.connection.open')) return
      observer.disconnect()
      document.querySelector('dialog [data-act=close]').click()
    })
    observer.observe(bar, { childList: true })
  })
  await p.locator('dialog').waitFor({ state: 'hidden' })
  await p.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
  assert.equal(await p.locator('.screen textarea:focus').count(), 0)
})

test('a stale detail cannot offer approval after a completed list row', async (t) => {
  const p = await login(t, { direct: false })
  const at = Date.now()
  const row = { id, kind: 'task', actor: 'demo', source: 'Web', target: 'cloud', detail: 'example', at }
  const done = { ...row, state: 'success', code: 0, updated: at + 5 }
  let reads = 0
  await p.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [done] }))
  await p.route('**/api/events/' + id, (r) => {
    // The final state can be recorded with an earlier timestamp.
    const json = ++reads === 1 ? { ...row, state: 'pending', updated: at + 10 } : done
    return r.fulfill({ json })
  })
  await p.locator('nav [data-id=tasks]').click()
  await p.locator('#rows .record .status.success').click()
  await p.locator('dialog #cmdview').waitFor()
  assert.equal(await p.locator('dialog [data-act=approve]').count(), 0)
  assert.equal(await p.locator('dialog .status.success').count(), 1)
  assert.equal(reads, 2)
})

test('a large phone badge keeps task and audit navigation distinct', async (t) => {
  const p = await login(t, {
    ...phone, direct: false,
    prepare: (page) => page.route('**/api/counts*', (r) => r.fulfill({ json: { pending: 105, running: 0 } })),
  })
  await p.locator('#counts').waitFor()
  assert.equal(await p.locator('#counts span').textContent(), '99+')
  // The old badge covered the right side of the task title and the left
  // edge of the next button. Exercise all three touch targets separately.
  await p.locator('nav [data-id=events]').tap({ position: { x: 2, y: 12 } })
  await p.locator('#kind').waitFor()
  await p.locator('nav [data-id=tasks]').tap()
  await p.locator('#kind').waitFor({ state: 'detached' })
  assert.equal(await p.locator('#state').inputValue(), '')
  await p.locator('#counts').tap()
  assert.equal(await p.locator('#state').inputValue(), 'pending')
})

// All suites share the local test server. Each login opens a fresh browser context.
require('./browser-workspaces.cjs')({ login, url })
require('./browser-history.cjs')({ login, signIn, targetFixture, url, id })
require('./browser-retention.cjs')({ login })
require('./browser-language.cjs')({ newPage: () => browser.newPage(), openSignIn, targetFixture, url })
require('./browser-grants.cjs')({ login })
require('./browser-grant-targets.cjs')({ targetFixture })
require('./browser-guide.cjs')({ login, url })
require('./browser-tasks.cjs')({ login, url, id })
require('./browser-interactions.cjs')({ login, targetFixture, url })
require('./browser-organizer.cjs')({ login, targetFixture, url })
require('./browser-highlight.cjs')({ login, targetFixture, id })
require('./browser-batch.cjs')({ login })
