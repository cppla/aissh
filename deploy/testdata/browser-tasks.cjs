const { test } = require('node:test')
const assert = require('node:assert/strict')

module.exports = ({ login, url, id }) => {
  test('task review: rejected and canceling tasks do not open a new execution draft', async (t) => {
    for (const state of ['rejected', 'canceling']) {
      const task = { id, kind: 'task', state, at: 1, target: 'cloud', detail: 'demo-' + state }
      const p = await login(t, { prepare: async (page) => {
        await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
        await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
      } })
      assert.equal(await p.locator('dialog #cmdview').textContent(), task.detail)
      assert.equal(await p.locator('dialog [data-act=repeat]').count(), 0, state)
    }
  })

  test('task review: refilling preserves the exact command and checks the record again', async (t) => {
    const detail = '\nprintf "%s" "<b>测试</b>"\n\techo done\n'
    const task = { id, kind: 'task', state: 'success', at: 1, target: 'cloud', detail, timeout: 123 }
    let current = task
    const p = await login(t, { prepare: async (page) => {
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: current }))
    } })
    const repeat = p.locator('dialog [data-act=repeat]')
    assert.equal(await p.locator('dialog #cmdview').textContent(), detail)
    current = { ...task, state: 'rejected' }
    await repeat.click()
    await p.locator('dialog .error:visible').waitFor()
    assert.equal(await p.locator('[name=command]').count(), 0)
    current = task
    await repeat.click()
    assert.equal(await p.locator('dialog [name=command]').inputValue(), detail)
    assert.equal(await p.locator('dialog [name=timeout]').inputValue(), '123')
  })

  test('task review: an inconsistent receipt or detail cannot switch the execution target', async (t) => {
    const task = { id: id + 105, kind: 'task', state: 'success', at: 1, target: 'cloud', detail: 'echo safe' }
    const other = { ...task, target: 'other', state: 'pending', review: 'wrong target' }
    const p = await login(t)
    await p.keyboard.press('Escape')
    const attempts = []
    let reads = 0
    await p.route('**/api/tasks', (r) => {
      attempts.push(r.request().postDataJSON().request_id)
      return r.fulfill({ json: attempts.length === 1 ? { ...task, target: 'other' } : task })
    })
    await p.route('**/api/events/' + task.id, (r) =>
      r.fulfill({ json: ++reads === 1 ? other : { ...task, output: 'correct result' } }))
    await p.locator('#content [data-act=newtask]').click()
    await p.locator('#form [name=target]').selectOption('cloud')
    await p.locator('#form [name=command]').fill(task.detail)
    const submit = p.locator('#form [type=submit]')
    await submit.click()
    await p.locator('dialog [aria-busy=true]').waitFor({ state: 'hidden' })
    assert.equal(reads, 0)
    assert.match(await p.locator('#form .error').textContent(), /回执/)
    await submit.click()
    await p.locator('dialog #cmdview').waitFor()
    assert.equal(await p.locator('dialog #cmdview').textContent(), task.detail)
    assert.equal(await p.locator('dialog [data-act=approve]').count(), 0)
    await p.locator('dialog #output').filter({ hasText: 'correct result' }).waitFor()
    assert.ok(attempts[0])
    assert.deepEqual(attempts, [attempts[0], attempts[0]])
  })

  test('a task receipt without output retries the detail, never the submission', async (t) => {
    const p = await login(t)
    await p.keyboard.press('Escape')
    // A retry can return a completed task without its stored output.
    const task = { id: id + 100, kind: 'task', state: 'success', at: 1, target: 'cloud', detail: 'completed-demo' }
    const keys = []
    await p.route('**/api/tasks', (r) => {
      keys.push(r.request().postDataJSON().request_id)
      return keys.length === 1 ? r.abort() : r.fulfill({ json: task })
    })
    let offline = true
    await p.route('**/api/events/' + task.id, (r) => offline ? r.abort() : r.fulfill({ json: { ...task, output: 'saved output' } }))
    await p.locator('#content [data-act=newtask]').click()
    await p.locator('#form [name=target]').selectOption('cloud')
    await p.locator('#form [name=command]').fill(task.detail)
    const submit = p.locator('#form [type=submit]')
    await submit.click()
    await p.locator('#form .error:visible').waitFor()
    await submit.click()
    const output = p.locator('dialog #output')
    assert.notEqual(await output.getAttribute('data-empty'), '暂无输出')
    offline = false
    await output.filter({ hasText: 'saved output' }).waitFor()
    await p.locator('dialog [data-act=copycode][data-id=output]').waitFor()
    assert.ok(keys[0])
    assert.deepEqual(keys, [keys[0], keys[0]])
  })

  test('a reopened task cannot offer a second decision while the first is pending', async (t) => {
    let task = { id, kind: 'task', state: 'pending', at: 1, target: 'cloud', detail: 'pending-demo' }
    let release, posts = 0
    const gate = new Promise((resolve) => { release = resolve })
    const p = await login(t, { prepare: async (page) => {
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
      await page.route('**/api/tasks/' + id + '/reject', async (r) => {
        posts++
        await gate
        task = { ...task, state: 'rejected', updated: 2 }
        await r.fulfill({ json: task })
      })
    } })
    const enabled = p.locator('dialog :is([data-act=approve],[data-act=reject]):enabled')
    const sent = p.waitForRequest('**/api/tasks/' + id + '/reject')
    await p.locator('dialog [data-act=reject]').click()
    await sent
    try {
      await p.keyboard.press('Escape')
      await p.locator('#rows .record[data-id="' + id + '"]').click()
      await p.locator('dialog #cmdview').waitFor()
      assert.equal(await enabled.count(), 0)
    } finally {
      release()
    }
    await p.locator('#rows .record .status.rejected').waitFor()
    assert.equal(await enabled.count(), 0)
    await p.locator('dialog .status.rejected').waitFor()
    assert.equal(posts, 1)
  })

  test('a task link survives a temporary failure and reload without opening a terminal', async (t) => {
    const p = await login(t)
    await p.keyboard.press('Escape')
    const sockets = []
    p.on('websocket', (ws) => sockets.push(ws))
    await p.route('**/api/tasks/' + id, (r) => r.fulfill({ status: 503, json: { error: '暂时无法读取' } }), { times: 1 })
    await p.goto(url + '/#tasks/' + id)
    await p.getByText(/暂时无法读取/).waitFor()
    assert.equal(new URL(p.url()).hash, '#tasks/' + id)
    await p.route('**/api/tasks/' + id, (r) => r.abort(), { times: 1 })
    await p.reload()
    await p.locator('dialog').getByRole('button', { name: '重试' }).click()
    assert.equal(await p.locator('dialog #cmdview').textContent(), 'review-demo')
    assert.equal(new URL(p.url()).hash, '#tasks/' + id)
    assert.equal(sockets.length, 0)
  })

  test('a task link resumes after closing settings opened during the read', async (t) => {
    const p = await login(t)
    await p.keyboard.press('Escape')
    const path = '**/api/tasks/' + id
    let release
    const gate = new Promise((resolve) => { release = resolve })
    await p.route(path, async (r) => { await gate; await r.continue() }, { times: 1 })
    const started = p.waitForRequest(path)
    await p.goto(url + '/#tasks/' + id)
    await started
    await p.locator('[data-act=settings]').click()
    const read = p.waitForResponse(path)
    release()
    await read
    await p.locator('dialog .preferences').waitFor()
    await p.keyboard.press('Escape')
    assert.equal(await p.locator('dialog #cmdview').textContent(), 'review-demo')
    assert.equal(new URL(p.url()).hash, '#tasks/' + id)
  })

  test('a manual copy hint cannot hide a failed task poll or be erased by recovery', async (t) => {
    const task = { id, kind: 'task', state: 'running', at: 1, target: 'cloud', detail: 'log-demo', output: 'first line' }
    let offline = false
    const p = await login(t, { prepare: async (page) => {
      await page.addInitScript(() => {
        Object.defineProperty(navigator, 'clipboard', { value: { writeText: async () => { throw Error('denied') } } })
      })
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => offline ? r.abort() : r.fulfill({ json: task }))
    } })
    const panel = p.locator('dialog')
    await panel.getByRole('button', { name: '复制执行输出' }).click()
    await panel.getByText(/手动复制/).waitFor()
    offline = true
    const retry = panel.getByText(/自动重试/)
    await retry.waitFor()
    assert.equal(await panel.locator('#output').textContent(), 'first line')
    task.output += '\nsecond line'
    offline = false
    await panel.locator('#output').filter({ hasText: 'second line' }).waitFor()
    assert.equal(await retry.isVisible(), false)
    assert.ok(await panel.getByText(/手动复制/).isVisible())
  })
}
