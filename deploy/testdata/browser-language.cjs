const { test } = require('node:test')
const assert = require('node:assert/strict')

module.exports = ({ newPage, openSignIn, targetFixture, url }) => {
  const close = (p) => p.locator('.modal-title [data-act=close]').click()
  async function switchTo(p, language) {
    await p.locator('[data-act=settings]').click()
    await p.selectOption('#language', language)
    assert.equal(await p.locator('html').getAttribute('lang'), language)
    await close(p)
  }

  test('language on sign-in preserves typed credentials, localizes errors and survives reload', async (t) => {
    const p = await newPage()
    t.after(() => p.close())
    p.setDefaultTimeout(8000)
    await openSignIn(p, url + '/')
    const username = p.locator('#access-username')
    const password = p.locator('#access-password')
    await username.fill('终端')
    await password.fill('test-only')
    await p.locator('.language-toggle').click()
    assert.equal(await username.inputValue(), '终端')
    assert.equal(await password.inputValue(), 'test-only')
    assert.equal(await password.getAttribute('type'), 'password')
    assert.equal(await p.title(), 'Sign in · AiSSH')
    assert.equal(await p.locator('html').getAttribute('lang'), 'en')
    assert.equal(await p.evaluate(() => Object.values(localStorage).includes('test-only')), false)
    let attempts = 0
    await p.route('**/api/login', (r) => {
      attempts++
      return r.fulfill({ status: 401, json: { error: '账号、密码或初始化码错误' } })
    })
    await p.locator('.signin [type=submit]').click()
    const error = p.locator('.signin .error:visible')
    await error.filter({ hasText: 'Incorrect username' }).waitFor()
    await p.click('.language-toggle')
    assert.equal(await error.textContent(), '账号、密码或初始化码错误')
    await p.click('.language-toggle')
    assert.match(await error.textContent(), /Incorrect username/)
    assert.equal(attempts, 1)
    await openSignIn(p, url + '/')
    assert.equal(await p.locator('.language-toggle').textContent(), '简体中文')
    await p.locator('.language-toggle').click()
    await openSignIn(p, url + '/')
    assert.equal(await p.locator('html').getAttribute('lang'), 'zh-CN')
    assert.equal(await p.locator('.language-toggle').textContent(), 'English')
  })

  test('language changes keep the active SSH terminal, metrics and unconfirmed retention choice', async (t) => {
    const host = { id: 'east', name: '终端', group: '工作空间', address: 'east.example', port: 22, user: 'demo' }
    const { p, connections, firstKey } = await targetFixture(t, [host], (_, ws, probe) => {
      ws.send(JSON.stringify({ state: 'latency', ms: 28, probe }))
      ws.send(JSON.stringify({ state: 'stats', cpu: 18, total_kib: 8388608, available_kib: 3103785, probe }))
    })
    await p.locator('#sidebar [data-id=east][data-act=connect]').click()
    await p.locator('.memory-usage').filter({ hasText: '63%' }).waitFor()
    const terminal = await p.locator('#screens .xterm:visible').elementHandle()
    const requests = []
    await p.route('**/api/settings/history', (r) => {
      requests.push(r.request().method())
      return r.request().method() === 'GET' ? r.continue() : r.abort()
    })
    await p.locator('[data-act=settings]').click()
    await p.locator('#retention:enabled').waitFor()
    assert.equal(await p.inputValue('#language'), 'zh-CN')
    await p.selectOption('#retention', '30d')
    for (const lang of ['en', 'zh-CN', 'en']) {
      await p.selectOption('#language', lang)
      assert.equal(await p.inputValue('#retention'), '30d')
      assert.equal(await p.locator('#retention-apply').textContent(), lang === 'en' ? 'Confirm shorter period' : '确认缩短')
      assert.equal(await p.locator('#language').evaluate((el) => el === document.activeElement), true)
    }
    assert.match(await p.locator('#retention-status').innerText(), /30 days/)
    await p.locator('#retention-cancel').click()
    await close(p)
    assert.deepEqual(requests, ['GET'])
    assert.deepEqual(connections, ['cloud', 'east'])
    assert.ok(await terminal.evaluate((el) => el.isConnected && el.offsetWidth > 0))
    assert.equal(await p.locator('nav [aria-current]').innerText(), 'Terminal')
    assert.equal(await p.locator('#hostlist summary span').first().textContent(), '工作空间')
    assert.match(await p.locator('#tabs .active').innerText(), /终端/)
    assert.match(await p.locator('#statusbar').innerText(), /Latency/)
    assert.match(await p.locator('.memory-usage').getAttribute('aria-label'), /Memory 63%/)
    await p.locator('#screens .xterm-screen:visible').click()
    await p.keyboard.press('x')
    assert.deepEqual(await firstKey, ['east', 'x'])
  })

  test('language updates a pending SSH connection without opening another socket', async (t) => {
    const host = { id: 'slow', name: 'Test & Ops', user: 'ops', address: 'slow.example', port: 2222 }
    const { p, connections } = await targetFixture(t, [host])
    const pending = []
    await p.routeWebSocket('**/api/terminal/slow?*', (ws) => pending.push(ws))
    await p.click('#sidebar [data-id=slow][data-act=connect]')
    const overlay = p.locator('.connecting-overlay span')
    const input = p.locator('.screen:visible textarea')
    assert.equal(await overlay.textContent(), '正在连接 Test & Ops…')
    assert.equal(await input.getAttribute('aria-label'), '终端输入 · Test & Ops · ops@slow.example:2222')
    await switchTo(p, 'en')
    assert.equal(await overlay.textContent(), 'Connecting to Test & Ops…')
    assert.equal(await input.getAttribute('aria-label'), 'Terminal input · Test & Ops · ops@slow.example:2222')
    assert.equal(pending.length, 1)
    pending[0].send(JSON.stringify({ state: 'open', message: '42' }))
    await p.locator('.connection.open').waitFor()
    assert.equal(await overlay.count(), 0)
    assert.deepEqual(connections, ['cloud'])
  })

  test('language and account controls fit side by side on short landscape screens', async (t) => {
    const { p } = await targetFixture(t, [])
    await p.setViewportSize({ width: 667, height: 375 })
    await p.click('[data-act=settings]')
    await p.locator('#retention:enabled').waitFor()
    for (const lang of ['en', 'zh-CN']) {
      await p.selectOption('#language', lang)
      const dialog = await p.locator('dialog').boundingBox()
      const language = await p.locator('#language').boundingBox()
      const size = await p.locator('#size').boundingBox()
      const logout = await p.locator('dialog [data-act=logout]').boundingBox()
      assert.ok(language.x + language.width < size.x)
      assert.ok(logout.y + logout.height <= dialog.y + dialog.height)
      await p.selectOption('#retention', '30d')
      const cancel = await p.locator('#retention-cancel').boundingBox()
      const confirm = await p.locator('#retention-apply').boundingBox()
      assert.ok(cancel.x + cancel.width <= confirm.x)
      assert.ok(confirm.x + confirm.width <= dialog.x + dialog.width)
      await p.click('#retention-cancel')
    }
  })

  test('language keeps audit filters and translates only system records, including on narrow screens', async (t) => {
    const { p } = await targetFixture(t, [])
    const base = { at: Date.now(), state: 'success', detail: '登录工作台', actor: '管理员', source: 'Web' }
    const rows = [
      { ...base, id: 91, owner: 'admin', kind: 'login' },
      { ...base, id: 90, owner: 'token', kind: 'task', source: 'MCP' },
    ]
    await p.route(/\/api\/events\?/, (r) => r.fulfill({ json: rows }))
    await p.locator('nav [data-id=events]').click()
    await p.locator('#rows [data-id="91"]').waitFor()
    await p.fill('#query', '登录工作台')
    await Promise.all([
      p.waitForResponse((r) => r.url().includes('/api/events?') && new URL(r.url()).searchParams.get('state') === 'success'),
      p.selectOption('#state', 'success'),
    ])
    await switchTo(p, 'en')
    assert.equal(await p.inputValue('#query'), '登录工作台')
    assert.equal(await p.inputValue('#state'), 'success')
    assert.deepEqual(await p.locator('#rows .cmdline').allTextContents(), ['Signed in', '登录工作台'])
    assert.deepEqual(await p.locator('#rows .record-actor').allTextContents(), ['AdministratorWeb', '管理员MCP'])
    await p.setViewportSize({ width: 320, height: 568 })
    await p.locator('nav #counts span').evaluate((el) => { el.textContent = '99+' })
    const positions = await p.locator('nav [data-act=page]').evaluateAll((links) => links.map((el) => el.getBoundingClientRect().top))
    assert.equal(new Set(positions).size, 1)
    await switchTo(p, 'zh-CN')
    assert.deepEqual(await p.locator('#rows .cmdline').allTextContents(), ['登录工作台', '登录工作台'])
  })

  test('language preserves the selected MCP client and API tab without changing addresses or flags', async (t) => {
    const { p, connections } = await targetFixture(t, [])
    await p.locator('nav [data-id=tokens]').click()
    await p.locator('.tokenlist details.grants summary').first().click()
    const tool = p.locator('.guide-tools [data-id=claude]')
    const api = p.locator('.clients [data-id=api]')
    await tool.click()
    const command = p.locator('.guide-command code').first()
    const original = await command.textContent()
    await api.click()
    await switchTo(p, 'en')
    assert.equal(await p.locator('.tokenlist details.grants[open]').count(), 1)
    assert.equal(await api.getAttribute('aria-pressed'), 'true')
    assert.equal(await p.locator('.guide-address code').textContent(), url + '/api/doctor')
    await p.locator('.clients [data-id=remote]').click()
    assert.equal(await tool.getAttribute('aria-pressed'), 'true')
    assert.equal(await command.textContent(), original)
    assert.match(original, /claude mcp add/)
    assert.equal(await p.locator('.guide-ai').innerText(), 'Copy for AI')
    assert.deepEqual(connections, ['cloud'])
  })

  test('language remains usable during setup when browser storage is blocked', async (t) => {
    const p = await newPage()
    t.after(() => p.close())
    p.setDefaultTimeout(8000)
    await p.addInitScript(() => {
      Object.defineProperty(window, 'localStorage', { get() { throw new DOMException('Blocked', 'SecurityError') } })
    })
    await p.route('**/api/session', (r) => r.fulfill({ json: { setup: true } }))
    await p.goto(url + '/')
    await p.setViewportSize({ width: 568, height: 320 })
    await p.fill('#access-setup', 'test only')
    await p.click('.compose-picker [data-id=image]')
    const command = await p.locator('#setup-compose').textContent()
    await p.click('.language-toggle')
    assert.equal(await p.inputValue('#access-setup'), 'test only')
    assert.equal(await p.locator('#setup-compose').textContent(), command)
    assert.match(command, /compose.images.yaml/)
    const toggle = await p.locator('.language-toggle').boundingBox()
    const header = await p.locator('.auth > header').boundingBox()
    assert.ok(toggle.y >= header.y && toggle.y + toggle.height <= header.y + header.height)
    assert.ok(toggle.x + toggle.width <= header.x + header.width)
    assert.equal(await p.locator('html').getAttribute('lang'), 'en')
    await p.reload()
    await p.locator('#access-setup').waitFor()
    assert.equal(await p.locator('html').getAttribute('lang'), 'zh-CN')
  })

  test('language keeps user groups distinct from localized labels and preserves expansion', async (t) => {
    const hosts = ['Ungrouped', '', '未分组'].map((group, i) => ({
      id: 'demo' + i, user: 'demo', address: 'host.example', port: 22, name: 'Host ' + i, group,
    }))
    const { p } = await targetFixture(t, hosts)
    const empty = p.locator('#hostlist details').filter({ has: p.locator('[data-host=demo1]') })
    assert.equal(await p.locator('#hostlist details').count(), 3)
    await empty.locator('summary').click()
    await switchTo(p, 'en')
    assert.equal(await p.locator('#hostlist details').count(), 3)
    assert.equal(await empty.locator('summary span').textContent(), 'Ungrouped')
    assert.equal(await empty.evaluate((el) => el.open), false)
    assert.equal(await p.locator('[data-host=demo0]').isVisible(), true)
    assert.equal(await p.locator('[data-host=demo2]').isVisible(), true)
  })

  test('language must not repeat or unlock a retention write when the response is delayed', async (t) => {
    const { p } = await targetFixture(t, [])
    const policy = {
      period: '5y', revision: 'first',
      choices: [
        { value: '30d', label: '30 天', before: '2032-01-06' },
        { value: '5y', label: '5 年', before: '2027-02-05' },
      ],
    }
    const requests = []
    let release
    const gate = new Promise((resolve) => { release = resolve })
    await p.route('**/api/settings/history', async (r) => {
      const method = r.request().method()
      requests.push(method)
      if (method === 'GET') return r.fulfill({ json: policy })
      await gate
      await r.fulfill({ json: { ...policy, period: '30d', revision: 'second' } })
    })
    await p.locator('[data-act=settings]').click()
    await p.locator('#retention:enabled').selectOption('30d')
    try {
      await Promise.all([p.waitForRequest('**/api/settings/history'), p.click('#retention-apply')])
      await p.selectOption('#language', 'en')
      assert.ok(await p.locator('#retention-apply').isDisabled())
      assert.ok(await p.locator('#retention').isDisabled())
      assert.ok(await p.locator('#retention-cancel').isDisabled())
    } finally {
      release()
    }
    await p.locator('#retention:enabled').waitFor()
    assert.equal(await p.locator('#retention option:checked').textContent(), '30 days')
    assert.equal(await p.locator('#retention-apply').isVisible(), false)
    assert.equal(await p.locator('#retention-status').innerText(), 'Retention updated.')
    await p.selectOption('#language', 'zh-CN')
    assert.equal(await p.locator('#retention-status').innerText(), '保留期限已更新。')
    assert.deepEqual(requests, ['GET', 'PUT'])
  })

  test('language is available on a startup error without retrying the session or losing a task link', async (t) => {
    const p = await newPage()
    t.after(() => p.close())
    p.setDefaultTimeout(8000)
    const link = url + '/#tasks/42'
    let reads = 0
    await p.route('**/api/session', (r) => {
      if (++reads > 1) return r.continue()
      return r.fulfill({ status: 503, body: 'Unavailable' })
    })
    await p.goto(link)
    await p.locator('[data-act=retry]').waitFor()
    await p.click('.language-toggle')
    assert.match(await p.locator('.empty p').textContent(), /service is unavailable.*HTTP 503/)
    assert.equal(reads, 1)
    await p.locator('[data-act=retry]').click()
    await p.locator('#access-username').waitFor()
    assert.equal(p.url(), link)
    assert.equal(await p.locator('html').getAttribute('lang'), 'en')
    assert.equal(reads, 2)
  })

  test('language keeps specific failure messages for unloaded lists without retrying them', async (t) => {
    const { p } = await targetFixture(t, [])
    for (const [page, path, container] of [['events', 'events?*', '#rows'], ['tokens', 'tokens', '.tokenlist']]) {
      let reads = 0
      await p.route('**/api/' + path, (r) => {
        reads++
        return r.fulfill({ status: 503, json: { error: '服务内部错误' } })
      })
      await p.locator('nav [data-id=' + page + ']').click()
      const msg = p.locator(container + ' .empty p')
      await msg.filter({ hasText: '服务内部错误' }).waitFor()
      await switchTo(p, 'en')
      assert.equal(await msg.textContent(), 'Internal server error.')
      await switchTo(p, 'zh-CN')
      assert.equal(await msg.textContent(), '服务内部错误')
      assert.equal(reads, 1)
    }
  })

  test('language keeps the retry message and the active refresh locked until its response', async (t) => {
    const { p } = await targetFixture(t, [])
    let reads = 0, release
    const gate = new Promise((resolve) => { release = resolve })
    await p.route('**/api/events?*', async (r) => {
      if (++reads === 1) return r.fulfill({ status: 503, json: { error: '服务内部错误' } })
      await gate
      await r.fulfill({ json: [] })
    })
    await p.click('nav [data-id=events]')
    await p.locator('#rows .empty').waitFor()
    const refresh = p.locator('.actions [data-act=refresh]')
    await Promise.all([p.waitForRequest('**/api/events?*'), refresh.click()])
    try {
      await switchTo(p, 'en')
      assert.equal(await refresh.getAttribute('aria-disabled'), 'true')
      assert.equal(await p.locator('#rows .empty p').textContent(), 'Internal server error.')
      await refresh.evaluate((button) => button.click())
    } finally {
      release()
    }
    await p.locator('#rows .no-records').waitFor()
    assert.equal(await refresh.getAttribute('aria-disabled'), null)
    assert.equal(reads, 2)
  })

  test('language rebuilds a blocked manual copy for the same tool without writing the clipboard', async (t) => {
    const { p } = await targetFixture(t, [])
    await p.evaluate(() => {
      window.copyCalls = 0
      Object.defineProperty(navigator, 'clipboard', {
        value: { async writeText() { window.copyCalls++; throw new Error('blocked') } },
      })
    })
    await p.click('nav [data-id=tokens]')
    await p.click('.guide-tools [data-id=claude]')
    const manual = p.locator('.guide-manual textarea')
    await p.click('.guide-ai')
    await manual.waitFor()
    const original = await manual.inputValue()
    await switchTo(p, 'en')
    assert.ok(await manual.isVisible())
    assert.match(await manual.inputValue(), /claude mcp add/)
    assert.doesNotMatch(await manual.inputValue(), /\p{Script=Han}/u)
    await switchTo(p, 'zh-CN')
    assert.equal(await manual.inputValue(), original)
    const command = p.locator('.guide-command').first()
    await command.locator('button').click()
    await switchTo(p, 'en')
    assert.equal(await manual.inputValue(), await command.locator('code').textContent())
    assert.equal(await p.evaluate(() => window.copyCalls), 2)
    await p.click('.guide-tools [data-id=codex]')
    assert.equal(await manual.isVisible(), false)
    assert.equal(await manual.inputValue(), '')
  })
}
