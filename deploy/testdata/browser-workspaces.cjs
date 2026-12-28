const { test } = require('node:test')
const assert = require('node:assert/strict')

module.exports = ({ login, url }) => {
  test('an expired space keeps the last record without offering a dead reconnect', async (t) => {
    const target = 'cs-' + 'a'.repeat(24), expires = Date.now() + 300000
    const space = { id: target, name: 'Temporary', workspace: { state: 'running', expires, mode: 'temporary' } }
    let now = Date.now(), connection
    const p = await login(t, { direct: false, prepare: async (page) => {
      await page.route('**/api/workspaces', (r) =>
        r.fulfill({ json: { enabled: true, limit: 12, now, items: [space] } }))
      await page.routeWebSocket('**/api/terminal/' + target + '?*', (ws) => {
        connection = ws
        ws.send(JSON.stringify({ state: 'open', message: '901' }))
      })
    } })
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('#cloud [data-host="' + target + '"] .host-main').click()
    const bar = p.locator('#statusbar')
    await bar.locator('[data-act=detail][data-id="901"]').waitFor()
    connection.send(JSON.stringify({ state: 'closed', message: '断开' }))
    const retry = bar.locator('[data-act=reconnect]')
    await retry.waitFor()
    now = expires + 1
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('#cloud small').filter({ hasText: '已到期' }).waitFor()
    assert.equal(await retry.count(), 0)
    assert.ok(await bar.locator('[data-act=detail][data-id="901"]').isVisible())
  })

  for (const op of ['restart', 'rebuild']) {
    test('one workspace action after losing its successful ' + op + ' response', async (t) => {
      const opened = []
      const p = await login(t, { direct: false, prepare: (page) =>
        page.routeWebSocket('**/api/terminal/cs-**', (ws) => {
          opened.push(ws.url())
          ws.send(JSON.stringify({ state: 'open', message: '902' }))
        }) })
      const base = url + '/api/workspaces'
      const name = 'Retry ' + op, headers = { Origin: url }
      const res = await p.request.post(base, { headers, data: { name, mode: 'persistent' } })
      assert.equal(res.status(), 200)
      const { id } = await res.json()
      const path = base + '/' + id + '/' + op
      const keys = []
      await p.route(path, async (r) => {
        keys.push(r.request().postDataJSON().request_id)
        if (keys.length > 1) return r.continue()
        const sent = await r.fetch()
        assert.equal(sent.status(), 200)
        await r.abort()
      })
      await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
      const open = async () => {
        await p.locator('#cloud [data-host="' + id + '"] [data-act=managespace]').click()
        await p.locator('dialog [data-op=' + op + ']').click()
        await p.locator('dialog [type=submit]').click()
      }
      await open()
      const again = p.getByRole('button', { name: '重试原请求' })
      await again.waitFor()
      assert.equal(keys.length, 1)
      const [reply] = await Promise.all([p.waitForResponse(path), again.click()])
      assert.equal((await reply.json()).replayed, true)
      await p.locator('dialog').waitFor({ state: 'hidden' })
      assert.ok(keys[0])
      assert.deepEqual(keys, [keys[0], keys[0]])
      assert.deepEqual(opened, [])
      const records = async () => {
        const logs = await p.request.get(url + '/api/events?kind=workspace&target=' + id)
        const detail = (op === 'restart' ? '重启' : '重建') + ' CloudShell'
        return (await logs.json()).filter((x) => x.state === 'success' && x.detail === detail)
      }
      assert.equal((await records()).length, 1)
      // A deliberate second operation is independent.
      await open()
      await p.locator('.tab.active .dot.open').waitFor()
      await p.locator('#cloud [data-host="' + id + '"].current').waitFor()
      assert.ok(keys[2] && keys[2] !== keys[0])
      assert.equal((await records()).length, 2)
      assert.equal(opened.length, 1)
    })
  }

  for (const op of ['create', 'start', 'rebuild']) {
    test('a stop supersedes an earlier ' + op + ' response', async (t) => {
      const opened = []
      const p = await login(t, { direct: false, prepare: (page) =>
        page.routeWebSocket('**/api/terminal/cs-**', (ws) => { opened.push(ws.url()) }) })
      const base = url + '/api/workspaces', headers = { Origin: url }
      const name = 'Delayed ' + op, data = { name, mode: 'persistent' }
      const refresh = () => p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
      let target, path = base
      const row = () => p.locator('#cloud [data-host="' + target + '"]')
      if (op === 'create') {
        await p.locator('[data-act=newspace]').click()
        await p.locator('#form [name=name]').fill(name)
      } else {
        const res = await p.request.post(base, { headers, data })
        assert.equal(res.status(), 200)
        target = (await res.json()).id
        path += '/' + target + '/' + op
        if (op === 'start') await p.request.post(base + '/' + target + '/stop', { headers, data: {} })
        await refresh()
        await row().locator('[data-act=managespace]').click()
        if (op === 'rebuild') await p.locator('dialog [data-op=rebuild]').click()
      }
      await p.route(path, async (r) => {
        if (r.request().method() !== 'POST') return r.continue()
        const first = await r.fetch()
        assert.equal(first.status(), 200)
        target = (await first.json()).id
        const stopped = await p.request.post(base + '/' + target + '/stop', { headers, data: {} })
        assert.equal((await stopped.json()).workspace.state, 'stopped')
        await refresh()
        await row().locator('small').filter({ hasText: '已停止' }).waitFor()
        await r.fulfill({ response: first })
      })
      await p.locator(op === 'start' ? 'dialog [data-op=start]' : 'dialog [type=submit]').click()
      await p.locator('dialog').waitFor({ state: 'hidden' })
      assert.match(await row().locator('small').innerText(), /已停止/)
      assert.equal(await p.locator('#tabs .tab').filter({ hasText: name }).count(), 0)
      assert.deepEqual(opened, [])
    })
  }
}
