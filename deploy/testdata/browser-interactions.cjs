const { test } = require('node:test')
const assert = require('node:assert/strict')

module.exports = ({ login, targetFixture, url }) => {
  test('mobile approval gives a long SSH target its own line above the history action', async (t) => {
    const { p } = await targetFixture(t, [])
    const job = { id: 4901, actor: 'demo', target: 'east', source: 'MCP', at: Date.now(), detail: 'df -h',
      kind: 'task', state: 'pending', label: '预发布集群 · deploy@staging-east-01.internal.example.org:2222' }
    await p.route('**/api/tasks?**', (r) => r.fulfill({ json: [job] }))
    await p.route('**/api/events/' + job.id, (r) => r.fulfill({ json: job }))
    await p.locator('nav [data-id=tasks]').click()
    await p.locator('#rows .record[data-id="4901"]').click()
    const target = p.locator('.detail-target')
    assert.equal(await target.locator('span').textContent(), job.label)
    for (const width of [320, 390, 430]) {
      await p.setViewportSize({ width, height: 700 })
      assert.ok(await target.evaluate((el) => {
        const address = el.querySelector('span').getBoundingClientRect()
        const history = el.querySelector('button').getBoundingClientRect()
        return address.width >= el.clientWidth - 1 && history.top >= address.bottom
      }), 'target is squeezed beside history at ' + width)
    }
  })

  test('task drafts drop an expired space and show the selected SSH endpoint without losing text', async (t) => {
    const now = Date.now()
    const space = { id: 'cs-temp', name: '测试空间', workspace: { state: 'running', expires: now + 120000 } }
    const ssh = { id: 'east', name: '预发布集群'.repeat(10), address: '2001:db8::1', port: 2200, user: 'ops' }
    const { p, connections } = await targetFixture(t, [space, ssh])
    let offset = 0
    await p.route('**/api/workspaces', r => r.fulfill({ json: { enabled: true, limit: 8, now: now + offset, items: [space] } }))
    await p.locator('#sidebar [data-act=connect][data-id=cs-temp]').click()
    await p.locator('.tab.active .dot.open').waitFor()
    await p.setViewportSize({ width: 320, height: 568 })
    await p.locator('.tools [data-act=newtask]').click()
    const target = p.locator('select[name=target]')
    const command = p.locator('textarea[name=command]')
    await command.fill('echo draft')
    assert.equal(await target.inputValue(), space.id)
    offset = 125000
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('[data-host=cs-temp] small').filter({ hasText: '已到期' }).waitFor({ state: 'attached' })
    assert.equal(await target.inputValue(), '')
    assert.ok(await target.locator('option[value=cs-temp]').evaluate((el) => el.matches(':disabled') && !el.selected))
    assert.equal(await command.inputValue(), 'echo draft')
    assert.ok(await command.evaluate(el => el === document.activeElement))
    assert.match(await p.locator('#task-expiry').textContent(), /不可用/)
    await target.selectOption('east')
    assert.equal(await p.locator('#task-endpoint').textContent(), 'ops@[2001:db8::1]:2200')
    assert.ok(await p.locator('dialog').evaluate(el => el.scrollWidth <= el.clientWidth))
    await target.selectOption('cloud')
    assert.equal(await p.locator('#task-endpoint').isVisible(), false)
    assert.deepEqual(connections, ['cloud', space.id])
  })

  test('quick connect tracks time-only workspace updates without changing the selection', async (t) => {
    const now = Date.now()
    const space = { id: 'cs-temp', name: '临时空间', workspace: { state: 'running', expires: now + 90000 } }
    const { p, connections } = await targetFixture(t, [space])
    let offset = 0
    await p.route('**/api/workspaces', r => r.fulfill({ json: { enabled: true, limit: 8, now: now + offset, items: [space] } }))
    await p.keyboard.press('Control+k')
    const search = p.locator('#jump-search')
    const current = p.locator('#jump-results [aria-selected=true]')
    await search.press('ArrowDown')
    assert.equal(await current.getAttribute('data-id'), space.id)
    for (const [elapsed, label] of [[60000, '剩余 1 分钟'], [95000, '已到期']]) {
      offset = elapsed
      await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
      await p.locator('[data-host=cs-temp] small').filter({ hasText: label }).waitFor({ state: 'attached' })
      assert.ok((await current.textContent()).includes(label))
      assert.equal(await current.getAttribute('data-id'), space.id)
    }
    assert.equal(await p.locator('#jump-action').textContent(), '管理空间')
    await search.press('Enter')
    await p.locator('.space-summary[data-state=expired]').waitFor()
    assert.deepEqual(connections, ['cloud'])
  })

  test('host editor reports a conflict before the host list finishes refreshing', async (t) => {
    const host = { id: 'east', name: 'East', user: 'demo', port: 22, address: 'east.example', auth: 'password',
      fingerprint: 'demo', revision: 'one' }
    const { p } = await targetFixture(t, [host])
    let release
    const held = new Promise((resolve) => { release = resolve })
    await p.route('**/api/hosts', async (r) => {
      if (r.request().method() === 'POST') return r.fulfill({ status: 409, json: { error: '主机已被修改' } })
      await held
      await r.fallback()
    })
    await p.locator('[data-act=hostmenu][data-id=east]').click()
    await p.locator('[data-act=edithost][data-id=east]').click()
    await p.locator('#form [name=name]').fill('New name')
    try {
      await Promise.all([
        p.waitForRequest((r) => r.url() === url + '/api/hosts' && r.method() === 'GET'),
        p.locator('#form [type=submit]').click(),
      ])
      await p.locator('#form .error').filter({ hasText: '主机已被修改' }).waitFor()
      await p.keyboard.press('Escape')
      await p.locator('dialog').waitFor({ state: 'hidden' })
    } finally {
      release()
    }
  })

  test('fingerprint failure applies only to the address that was checked', async (t) => {
    const { p } = await targetFixture(t, [])
    const sent = []
    let release
    const held = new Promise((resolve) => { release = resolve })
    await p.route('**/api/hosts/fingerprint', async (r) => {
      sent.push(r.request().postDataJSON().address)
      if (sent.length === 1) await held
      await r.fulfill({ status: 502, json: { error: '演示连接失败' } })
    })
    await p.locator('#sidebar [data-act=addhost]').click()
    const form = p.locator('#form')
    const address = form.locator('[name=address]')
    const submit = form.locator('[type=submit]')
    await form.locator('[name=name]').fill('Demo')
    await address.fill('first.example')
    await form.locator('[name=user]').fill('demo')
    await form.locator('[name=auth]').selectOption('password')
    await form.locator('[name=secret]').fill('demo-only')
    try {
      await Promise.all([p.waitForRequest('**/api/hosts/fingerprint'), submit.click()])
      await address.fill('second.example')
    } finally {
      release()
    }
    await form.locator('[type=submit]:enabled').waitFor()
    assert.equal(await form.locator('.error:visible').count(), 0)
    await submit.click()
    await form.locator('.error:visible').waitFor()
    assert.deepEqual(sent, ['first.example', 'second.example'])
    await address.fill('third.example')
    assert.equal(await form.locator('.error:visible').count(), 0)
  })

  test('history refresh reads the latest host name without changing the target', async (t) => {
    const host = { id: 'east', name: '旧名称', user: 'demo', port: 22, address: 'east.example' }
    const { p } = await targetFixture(t, [host])
    const targets = []
    await p.route('**/api/events?**', (r) => {
      targets.push(new URL(r.request().url()).searchParams.get('target'))
      return r.fulfill({ json: [] })
    })
    await p.locator('#sidebar [data-act=history][data-id=east]').click()
    await p.locator('#rows .no-records').waitFor()
    host.name = '新名称'
    await Promise.all([
      p.waitForResponse('**/api/events?**'),
      p.locator('.host-history [data-act=refresh]').click(),
    ])
    await p.locator('.history-identity h1').filter({ hasText: host.name }).waitFor()
    assert.ok((await p.title()).startsWith(host.name))
    assert.deepEqual(targets, ['east', 'east'])
  })

  test('history filters wait for a committed search and ignore full-width spaces', async (t) => {
    const { p } = await targetFixture(t, [])
    const requests = []
    await p.route('**/api/events?**', (r) => {
      requests.push(new URL(r.request().url()).searchParams.get('q'))
      return r.fulfill({ json: [] })
    })
    await p.locator('#sidebar [data-act=history][data-id=cloud]').click()
    const empty = p.locator('#rows .no-records')
    await empty.waitFor()
    const search = p.locator('#query')
    await search.focus()
    await search.evaluate((input) => {
      input.dispatchEvent(new CompositionEvent('compositionstart'))
      input.value = 'fabu'
      input.dispatchEvent(new InputEvent('input', { isComposing: true }))
    })
    await p.waitForTimeout(400)
    assert.deepEqual(requests, [''])
    await search.evaluate((input) => {
      input.value = '发布'
      input.dispatchEvent(new CompositionEvent('compositionend', { data: input.value }))
    })
    await empty.filter({ hasText: '没有匹配' }).waitFor()
    await search.fill('　')
    await empty.filter({ hasText: '暂无操作记录' }).waitFor()
    assert.deepEqual(requests, ['', '发布', ''])
  })

  test('clearing a terminal releases the old text selection', async (t) => {
    const { p } = await targetFixture(t, [])
    const selected = await p.evaluate(async () => {
      const { tabs } = await import('/term.js')
      const { term } = tabs[0]
      await new Promise((done) => term.write('\x1b[2J\x1b[HOLD-TEXT\r\nnext\r\n$ demo', done))
      term.select(0, 0, 8)
      return term.getSelection()
    })
    assert.equal(selected, 'OLD-TEXT')
    await p.locator('[data-act=clear]').click()
    assert.equal(await p.evaluate(async () => (await import('/term.js')).tabs[0].term.hasSelection()), false)
  })

  test('replay retains the visible logical line when long output wraps on rotation', async (t) => {
    const p = await login(t, { direct: false, viewport: { width: 844, height: 390 } })
    const text = Array.from({ length: 80 }, (_, i) => '@' + (i + 1) + ':' + 'a'.repeat(52) + '-end').join('\r\n')
    await p.route('**/api/recordings/*', (r) =>
      r.fulfill({ json: [{ ms: 0, data: Buffer.from(text).toString('base64') }] }))
    await p.locator('#statusbar [data-act=detail]').click()
    const rows = '#player .xterm-rows > div'
    await p.locator(rows).filter({ hasText: '@80:' }).waitFor()
    const first = p.locator(rows).first()
    const initial = await first.textContent()
    await p.locator('#player .replay').hover()
    await p.mouse.wheel(0, -180)
    await p.waitForFunction(({ rows, initial }) => document.querySelector(rows).textContent !== initial, { rows, initial })
    const anchor = (await first.textContent()).split(':')[0] + ':'
    assert.match(anchor, /^@\d+:$/)
    await p.setViewportSize({ width: 390, height: 844 })
    await p.waitForFunction(({ rows, anchor }) => Array.from(document.querySelectorAll(rows))
      .some((el) => el.textContent.startsWith(anchor) && !el.textContent.includes('-end')), { rows, anchor })
  })
}
