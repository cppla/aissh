const { test } = require('node:test')
const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')

// The original button can be detached during the request. Wait for its
// click handler to settle before asserting that no old dialog appeared.
async function delayedDetail(p, button, record, move) {
  const path = '**/api/events/' + record.id
  const trigger = await button.elementHandle()
  let release, reads = 0
  const gate = new Promise((resolve) => { release = resolve })
  await p.route(path, async (r) => {
    reads++
    await gate
    await r.fulfill({ json: record })
  })
  try {
    await Promise.all([p.waitForRequest(path), button.click()])
    assert.equal(await trigger.getAttribute('aria-disabled'), 'true')
    await move()
  } finally {
    release()
  }
  await p.waitForFunction((el) => !el.hasAttribute('aria-disabled'), trigger)
  assert.equal(await p.locator('dialog[open]').count(), 0)
  assert.equal(reads, 1)
}

module.exports = ({ login, signIn, targetFixture, url, id }) => {
  test('history sync: a delayed approval cannot cover a newly filtered list', async (t) => {
    const { p } = await targetFixture(t, [])
    const pending = { id: 7500, kind: 'task', target: 'cloud', state: 'pending', detail: 'df -h', at: Date.now() }
    const done = { ...pending, id: 7501, state: 'success', detail: 'pwd' }
    await p.route(/\/api\/(events|tasks)\?/, (r) => {
      const q = new URL(r.request().url()).searchParams
      return r.fulfill({ json: [q.get('q') || q.get('state') ? done : pending] })
    })
    for (const page of ['tasks', 'events', 'history']) {
      if (page === 'history') {
        await p.locator('nav [data-id=terminal]').click()
        await p.locator('#sidebar [data-act=history][data-id=cloud]').click()
      } else await p.locator('nav [data-id=' + page + ']').click()
      await delayedDetail(p, p.locator('#rows .record[data-id="7500"]'), pending, async () => {
        if (page === 'tasks') await p.selectOption('#state', 'success')
        else await p.locator('#query').fill('pwd')
        await p.locator('#rows .record[data-id="7501"]').waitFor()
      })
    }
  })

  test('history sync: a delayed status bar detail stays with its original terminal', async (t) => {
    const { p, connections } = await targetFixture(t, [])
    let recordings = 0
    await p.route('**/api/recordings/*', (r) => {
      recordings++
      return r.fulfill({ json: [] })
    })
    // Two sessions on the same host must still be distinguished.
    await p.keyboard.press('Control+k')
    await p.locator('#jump-search').press('Enter')
    const record = { id: 2, kind: 'terminal', target: 'cloud', state: 'success', at: Date.now() }
    await delayedDetail(p, p.locator('#statusbar [data-act=detail][data-id="2"]'), record, async () => {
      await p.locator('#tabs [data-act=activate]').first().click()
      await p.locator('#statusbar [data-act=detail][data-id="1"]').waitFor()
    })
    assert.equal(recordings, 0)
    assert.deepEqual(connections, ['cloud', 'cloud'])
  })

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
    const offsets = []
    await p.route('**/api/recordings/' + session + '*', (r) => {
      const offset = Number(new URL(r.request().url()).searchParams.get('offset'))
      offsets.push(offset)
      return r.fulfill({ json: frames.slice(offset) })
    })
    await p.locator('#sidebar [data-act=history][data-id=cloud]').click()
    const row = p.locator('#rows .record[data-id="' + session + '"]')
    await row.locator('.status.running').click()
    const slider = p.locator('#player input[type=range]')
    await slider.focus()
    await slider.press('Home')
    frames.push({ ms: 2000, data: 'Yw==' })
    await source.locator('#tabs [data-act=closetab]').click()
    await p.locator('dialog .status.success').waitFor()
    await row.locator('.status.success').waitFor()
    await p.locator('#player input[max="2000"]').waitFor()
    assert.deepEqual(offsets, [0, 2])
    assert.equal(await slider.inputValue(), '0')
    assert.equal(await slider.evaluate((el) => el === document.activeElement), true)
    await slider.press('End')
    await p.locator('#player .xterm-rows').filter({ hasText: 'abc' }).waitFor()
  })

  test('history sync: failed final read keeps a recording and retries only the missing tail', async (t) => {
    const { p } = await targetFixture(t, [])
    const session = { id: 1, kind: 'terminal', target: 'cloud', at: Date.now(), state: 'running', detail: '终端回放' }
    const offsets = []
    const text = Buffer.from('09:41:00 WARN 连接中\r\n09:41:01 OK 就绪')
    const split = text.indexOf('中') + 1
    await p.route('**/api/events/1', (r) => r.fulfill({ json: session }))
    await p.route('**/api/recordings/1*', (r) => {
      const offset = Number(new URL(r.request().url()).searchParams.get('offset'))
      offsets.push(offset)
      if (offsets.length === 2) return r.fulfill({ status: 503, json: { error: '稍后再试' } })
      const data = offset ? text.subarray(split) : text.subarray(0, split)
      return r.fulfill({ json: [{ ms: offset * 1000, data: data.toString('base64') }] })
    })
    await p.locator('#statusbar [data-act=detail]').click()
    const display = p.locator('#player .xterm-rows')
    await display.filter({ hasText: '连接' }).waitFor()
    session.state = 'success'
    session.message = '终端已退出'
    await p.route('**/api/counts*', (r) => r.fulfill({ json: { pending: 0, running: 0, states: [session] } }))
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    const retry = p.locator('#retry-recording')
    await retry.waitFor()
    await p.locator('dialog .record-summary').filter({ hasText: '终端回放 · 终端已退出' }).waitFor()
    assert.equal(await p.locator('dialog .note.warning').count(), 0)
    assert.match(await display.textContent(), /连接/)
    await retry.click()
    await display.filter({ hasText: '就绪' }).waitFor()
    assert.deepEqual(offsets, [0, 1, 1])
    const lines = await display.locator(':scope > div').allTextContents()
    assert.deepEqual(lines.map((line) => line.trimEnd()).filter(Boolean), ['09:41:00 WARN 连接中', '09:41:01 OK 就绪'])
    assert.equal(await p.locator('#player input').inputValue(), '1000')
    assert.equal(await retry.count(), 0)
  })

  test('history: normal terminal exits stay quiet, cutoffs and interruptions stay visible', async (t) => {
    const { p } = await targetFixture(t, [])
    const row = { id: 1, kind: 'terminal', target: 'cloud', at: Date.now(), detail: '终端回放' }
    await p.route('**/api/events/1', (r) => r.fulfill({ json: row }))
    await p.route('**/api/recordings/1', (r) => r.fulfill({ json: [] }))
    for (const [state, message, warn] of [
      ['success', '终端已关闭', false],
      ['success', '终端已退出 · 仅保留前 8 MiB 终端输出', true],
      ['interrupted', '登录会话或临时空间已到期', true],
    ]) {
      Object.assign(row, { state, message })
      await p.locator('#statusbar [data-act=detail]').click()
      await p.locator('#player .explain').waitFor()
      assert.equal(await p.locator('dialog .note.warning').count(), Number(warn))
      assert.ok((await p.locator(warn ? 'dialog .note.warning' : 'dialog .record-summary').textContent()).includes(message))
      await p.keyboard.press('Escape')
    }
  })
}
