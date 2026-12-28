const { test } = require('node:test')
const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')

module.exports = ({ login, signIn, targetFixture, url, id }) => {
  test('history Forward returns to the current task search without typing into another terminal', { timeout: 20000 }, async (t) => {
    const host = { id: 'node-b', name: 'Node B', user: 'demo', address: 'b.example', port: 22 }
    const { p, connections, firstKey } = await targetFixture(t, [host])
    const back = p.locator('[data-act=historyBack]')
    const focused = p.locator('.screen:not([hidden]) textarea:focus')
    await p.locator('#sidebar [data-act=history][data-id=cloud]').click()
    await back.waitFor()
    await p.goBack()
    await focused.waitFor({ state: 'attached' })
    await p.locator('#sidebar [data-act=connect][data-id=node-b]').click()
    await focused.waitFor({ state: 'attached' })
    await p.locator('nav [data-id=tasks]').click()
    const query = p.locator('#query')
    await query.fill('#' + id)
    for (const viaButton of [false, true]) {
      await p.goForward()
      await back.waitFor()
      const label = await back.textContent()
      if (viaButton) await back.click()
      else await p.goBack()
      await back.waitFor({ state: 'detached' })
      await p.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
      await p.keyboard.press('x')
      assert.equal(await focused.count(), 0)
      assert.equal(label.trim(), '返回任务')
      assert.equal(await p.locator('nav [aria-current=page]').getAttribute('data-id'), 'tasks')
      assert.equal(await query.inputValue(), '#' + id + 'x')
      await query.press('Backspace')
    }
    await p.locator('nav [data-id=terminal]').click()
    await focused.waitFor({ state: 'attached' })
    await p.keyboard.press('y')
    assert.deepEqual(await firstKey, [host.id, 'y'])
    assert.deepEqual(connections, ['cloud', host.id])
  })

  test('history Forward preserves the latest audit scope for export', async (t) => {
    const p = await login(t, { direct: false })
    const row = p.locator('.table .record[data-id="' + id + '"]')
    await p.locator('nav [data-id=events]').click()
    await p.selectOption('#kind', 'task')
    await row.click()
    await p.locator('dialog [data-act=history]').click()
    await p.locator('[data-act=historyBack]').click()
    await p.selectOption('#target', 'cloud')
    await p.fill('#query', '#' + id)
    await p.goForward()
    await p.waitForSelector('[data-act=historyBack]')
    await p.goBack()
    await row.waitFor()
    assert.equal(await p.inputValue('#target'), 'cloud')
    assert.equal(await p.inputValue('#query'), '#' + id)
    assert.equal(await p.inputValue('#kind'), 'task')
    const [file] = await Promise.all([
      p.waitForEvent('download'),
      p.locator('[data-act=exportLogs]').click(),
    ])
    const lines = readFileSync(await file.path(), 'utf8').trim().split('\n')
    await file.delete()
    assert.deepEqual(lines.map((line) => JSON.parse(line).id), [id])
  })

  test('history keeps the task return label after reload and sign-in', async (t) => {
    const p = await login(t)
    const context = p.context()
    const back = p.locator('[data-act=historyBack]')
    await p.locator('dialog [data-act=history]').click()
    await back.waitFor()
    await p.reload()
    assert.equal((await back.textContent()).trim(), '返回任务')
    const other = await context.newPage()
    await other.goto(url + '/#hosts/cloud/history')
    await other.locator('[data-act=settings]').click()
    await other.locator('[data-act=logout]').click()
    await p.bringToFront()
    await signIn(p)
    assert.equal((await back.textContent()).trim(), '返回任务')
    await back.click()
    assert.equal(await p.locator('dialog #cmdview').textContent(), 'review-demo')
    assert.equal(new URL(p.url()).hash, '#tasks/' + id)
  })

  for (const view of ['history', 'events', 'tasks']) {
    test('history sync: a late ' + view + ' refresh keeps new rows and a finished task', async (t) => {
      const p = await login(t, { direct: false })
      const at = Date.now()
      const old = { id: 7001, kind: 'task', target: 'cloud', actor: 'demo', owner: 'admin', source: 'Web',
        detail: 'example', state: 'running', at, updated: at }
      const done = { ...old, state: 'success', code: 0, updated: at + 1 }
      const fresh = { ...old, id: old.id + 1 }
      const paged = view === 'tasks'
      const past = Array.from({ length: 50 }, (_, i) => ({ ...done, id: old.id - i - 1 }))
      const row = (n) => p.locator('#rows .record[data-id="' + n + '"]')
      const list = paged ? /\/api\/tasks\?/ : /\/api\/events\?/
      let hold = false, finished = false, release
      const gate = new Promise((resolve) => { release = resolve })
      await p.route(list, async (r) => {
        const q = new URL(r.request().url()).searchParams
        if (q.has('before')) return r.fulfill({ json: past.slice(49) })
        const first = finished ? [fresh, done] : hold ? [fresh, old] : [old]
        const json = paged ? [...first, ...past].slice(0, 50) : first.filter((v) => v.state === 'running')
        if (hold) {
          hold = false
          await gate
        }
        await r.fulfill({ json })
      })
      await p.route('**/api/events/' + old.id, (r) => {
        finished = true
        return r.fulfill({ json: done })
      })
      if (view === 'history') await p.locator('#sidebar [data-act=history][data-id=cloud]').click()
      else await p.locator('nav [data-id=' + view + ']').click()
      await row(old.id).waitFor()
      if (paged) {
        await p.locator('[data-act=more]').click()
        await row(past.at(-1).id).waitFor()
      } else {
        await p.locator('#state').selectOption('running')
        await row(old.id).waitFor()
      }
      hold = true
      try {
        await Promise.all([p.waitForRequest(list), p.locator('#content [data-act=refresh]').click()])
        await row(old.id).click()
        await p.locator('dialog .status.success').waitFor()
        await p.keyboard.press('Escape')
      } finally {
        release()
      }
      await row(fresh.id).waitFor()
      if (paged) await row(old.id).locator('.status.success').waitFor()
      else assert.equal(await row(old.id).count(), 0)
      assert.equal(await p.locator('#content [data-act=refresh][aria-disabled=true]').count(), 0)
    })
  }

  test('history sync: a completed command leaves the running filter before the next poll', async (t) => {
    const p = await login(t, { direct: false })
    const at = Date.now()
    const row = { id: 7123, kind: 'command', target: 'cloud', actor: 'demo', owner: 'admin', source: 'Web',
      detail: 'echo demo', state: 'running', at, updated: at }
    await p.route(/\/api\/events\?/, (r) => r.fulfill({ json: [row] }))
    await p.route('**/api/events/' + row.id, (r) => r.fulfill({ json: { ...row, state: 'success', code: 0, updated: at + 1 } }))
    await p.locator('#sidebar [data-act=history][data-id=cloud]').click()
    await p.locator('#state').selectOption('running')
    await p.locator('#rows .record').press('Enter')
    await p.locator('dialog .status.success').waitFor()
    assert.equal(await p.locator('#rows .record').count(), 0)
    await p.keyboard.press('Escape')
    await p.locator('#query:focus').waitFor()
  })

  test('history sync: a session ending elsewhere updates its detail without restarting playback', async (t) => {
    const source = await login(t, { direct: false })
    const session = await source.locator('#statusbar [data-act=detail]').getAttribute('data-id')
    const p = await login(t, { direct: false })
    const frames = [{ ms: 0, data: 'YQ==' }, { ms: 1000, data: 'Yg==' }]
    await p.route('**/api/recordings/' + session, (r) => r.fulfill({ json: frames }))
    await p.locator('#sidebar [data-act=history][data-id=cloud]').click()
    const row = p.locator('#rows .record[data-id="' + session + '"]')
    await row.locator('.status.running').click()
    const slider = p.locator('#player input[type=range]')
    await slider.focus()
    await slider.press('Home')
    await source.locator('#tabs [data-act=closetab]').click()
    await p.locator('dialog .status.success').waitFor()
    await row.locator('.status.success').waitFor()
    assert.equal(await slider.inputValue(), '0')
    assert.equal(await slider.evaluate((el) => el === document.activeElement), true)
  })
}
