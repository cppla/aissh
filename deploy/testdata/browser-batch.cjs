const { test } = require('node:test')
const assert = require('node:assert/strict')

const item = (id, props) => ({ name: id, id, address: id + '.example', user: 'ops', port: 22, revision: 'r1', ...props })
const act = (p, key) => p.locator('[data-batch=' + key + ']')
const open = (p) => p.locator('.tools [data-act=batch]').click()
const rows = (p) => p.locator('#batch-hosts input')
const input = (p) => p.locator('#batch-command')
const ack = (p) => p.locator('.batch-ack input')

async function fixture(t, login, hosts = [item('east'), item('west')]) {
  const connections = [], sent = [], keys = [], errors = [], posts = []
  const p = await login(t, {
    direct: false,
    prepare: async (page) => {
      page.on('pageerror', (err) => errors.push(err.message))
      page.on('request', (request) => {
        if (request.method() === 'POST' && /\/api\/(tasks|batches)$/.test(request.url()))
          posts.push(request.postDataJSON())
      })
      await page.route('**/api/hosts', (route) => route.fulfill({ json: [item('cloud', { name: 'CloudShell' }), ...hosts] }))
      await page.routeWebSocket('**/api/terminal/**', (ws) => {
        const target = new URL(ws.url()).pathname.split('/').pop()
        const id = connections.length + 1
        const send = (state, message, data) => ws.send(JSON.stringify({ state, message, ...data }))
        const connect = () => {
          send('open', String(id), { connection: 'connection-' + id })
          send('audit', 'bash')
          send('prompt', 'prompt-' + id)
        }
        connections.push({ target, send, ws, connect })
        ws.onMessage((data) => {
          if (Buffer.isBuffer(data)) return keys.push([target, data.toString()])
          const { batch } = JSON.parse(data)
          if (!batch) return
          sent.push(batch)
          send('batch', target === 'blocked' ? '输入状态已变化' : '', { prompt: batch.prompt })
        })
        if (target !== 'later') connect()
      })
    },
  })
  t.after(() => assert.deepEqual(errors, []))
  const connect = async (id, fresh = false) => {
    const number = connections.length + 1
    if (fresh) {
      await p.locator('.tabbar > [data-act=palette]').click()
      await p.locator(`[data-act=newtab][data-id="${id}"]`).click()
    } else await p.locator(`#sidebar [data-act=connect][data-id="${id}"]`).click()
    const state = id === 'later' ? 'connecting' : 'open'
    await p.locator(`.tab:nth-child(${number}) .dot.${state}`).waitFor()
  }
  return { p, connect, connections, sent, keys, posts }
}

async function review(p, command = 'df -h') {
  await act(p, 'all').click()
  await input(p).fill(command)
  await act(p, 'review').click()
  assert.equal(await p.locator('#batch-preview').textContent(), command)
  assert.ok(await act(p, 'run').isDisabled())
  await ack(p).check()
}

module.exports = ({ login }) => {
  test('batch: explicit review, SSH-only deduplication, receipt lookup and failed-only retry', async (t) => {
    const { p, connect, posts, sent, keys } = await fixture(t, login, [item('east'), item('west'), item('later')])
    await connect('east')
    await connect('east', true)
    await connect('west')
    await connect('later')
    await open(p)
    assert.equal(await act(p, 'background').getAttribute('aria-pressed'), 'true')
    assert.equal(await rows(p).count(), 3)
    assert.ok(await rows(p).last().isDisabled())
    assert.equal(await p.locator('#batch-hosts :checked').count(), 0)
    await rows(p).first().check()
    await act(p, 'invert').click()
    assert.ok(await rows(p).nth(1).isChecked())
    assert.ok(!await rows(p).first().isChecked())
    await p.locator('.batch-timeout select').selectOption('60')
    const command = 'df -h\nprintf "<demo>"'
    await review(p, command)
    assert.equal(await p.locator('#batch-preview demo').count(), 0)
    assert.deepEqual(await p.locator('.batch-checklist bdi').allTextContents(), ['east', 'west'])
    await p.keyboard.press('Escape')
    assert.equal(await input(p).inputValue(), command)
    await act(p, 'review').click()
    assert.ok(await act(p, 'run').isDisabled())
    assert.equal(posts.length, 0)
    const list = ['east', 'west'].map((target, k) => ({ id: 81 + k, target, state: k ? 'failed' : 'success',
      at: 10000, updated: 10011, code: k ? 7 : 0 }))
    await p.route('**/api/batches', (r) => r.abort())
    let lookups = 0
    await p.route('**/api/batches/*', (r) => {
      assert.equal(r.request().method(), 'GET')
      assert.ok(r.request().url().endsWith('/' + posts[0].request_id))
      lookups++
      return r.fulfill({ json: list })
    })
    await p.route('**/api/tasks/81', (r) => r.fulfill({ json: {
      ...list[0], detail: command, output: 'HTTP/2 502\n<output>', middle_omitted: true,
    } }))
    await ack(p).check()
    await act(p, 'run').dblclick()
    await act(p, 'retry').waitFor()
    assert.equal(lookups, 1)
    assert.equal(posts.length, 1)
    assert.equal(posts[0].timeout, 60)
    assert.equal(posts[0].command, command)
    assert.deepEqual(posts[0].targets.map((r) => [r.target, r.terminal, r.connection]),
      [['east', 2, 'connection-2'], ['west', 4, 'connection-4']])
    await p.locator('.batch-summary').first().click()
    await p.locator('#batch-output-0 [data-hl]').first().waitFor()
    assert.equal(await p.locator('#batch-output-0').textContent(), 'HTTP/2 502\n<output>')
    assert.equal(await p.locator('.batch-result small:visible').filter({ hasText: '中段已省略' }).count(), 1)
    await act(p, 'retry').click()
    assert.deepEqual(await p.locator('#batch-hosts bdi').allTextContents(), ['west'])
    assert.equal(await input(p).inputValue(), command)
    await act(p, 'review').click()
    assert.ok(await act(p, 'run').isDisabled())
    assert.equal(posts.length, 1)
    assert.deepEqual([sent, keys], [[], []])
  })

  test('batch: another tab opening cannot join, and losing a selected connection invalidates confirmation', async (t) => {
    const { p, connect, connections, posts } = await fixture(t, login, [item('east'), item('later')])
    await connect('east')
    await connect('later')
    await open(p)
    await review(p)
    await p.evaluate(() => {
      Object.defineProperty(document, 'hidden', { configurable: true, value: true })
      document.dispatchEvent(new Event('visibilitychange'))
      delete document.hidden
      document.dispatchEvent(new Event('visibilitychange'))
    })
    assert.ok(await act(p, 'run').isDisabled())
    assert.ok(!await ack(p).isChecked())
    await ack(p).check()
    connections[2].connect()
    await p.locator('.tab:nth-child(3) .dot.open').waitFor()
    assert.deepEqual(await p.locator('.batch-checklist bdi').allTextContents(), ['east'])
    connections[1].ws.close()
    await p.locator('#batch-warning:visible').waitFor()
    assert.equal(await act(p, 'run').count(), 0)
    assert.equal(await p.locator('#batch-hosts :checked').count(), 0)
    assert.equal(await input(p).inputValue(), 'df -h')
    assert.equal(posts.length, 0)
  })

  test('batch: mismatched targets and duplicate task IDs allow only a read of the original receipt', async (t) => {
    const { p, connect, posts } = await fixture(t, login)
    await connect('east')
    await connect('west')
    const list = ['east', 'west'].map((target, i) => ({ id: 90 + i, target, state: 'success', at: 1000, updated: 1020 }))
    let reads = 0
    await p.route('**/api/batches', (r) => r.fulfill({ json: [list[1], list[0]] }))
    await p.route('**/api/batches/*', (r) => {
      assert.equal(r.request().method(), 'GET')
      assert.ok(r.request().url().endsWith('/' + posts[0].request_id))
      return r.fulfill({ json: ++reads === 1 ? [list[0], { ...list[1], id: list[0].id }] : list })
    })
    await open(p)
    await review(p)
    await act(p, 'run').click()
    await p.locator('#batch-work .error').filter({ hasText: '回执与本次目标不符' }).waitFor()
    assert.equal(await p.locator('.batch-summary:enabled').count(), 0)
    assert.equal(await act(p, 'retry').count(), 0)
    assert.equal(await act(p, 'edit').count(), 0)
    await act(p, 'lookup').click()
    await p.locator('#batch-progress').filter({ hasText: '成功 2' }).waitFor()
    assert.equal(reads, 2)
    assert.equal(posts.length, 1)
    assert.deepEqual(await p.locator('.batch-meta').allTextContents(), ['#90 · 20 ms', '#91 · 20 ms'])
  })

  test('batch: delayed output reconciles on completion and timed-out tasks cannot be retried', async (t) => {
    const { p, connect, posts } = await fixture(t, login)
    await connect('east')
    const task = { id: 71, target: 'east', state: 'running', at: 1000, updated: 1000 }
    const done = { ...task, state: 'timeout', updated: 61000 }
    await p.route('**/api/batches', (r) => r.fulfill({ json: [task] }))
    let allowFinal, release
    const final = new Promise((resolve) => { allowFinal = resolve })
    const delayed = new Promise((resolve) => { release = resolve })
    t.after(() => { allowFinal(); release() })
    let reads = 0
    await p.route('**/api/batches/*', async (r) => {
      await final
      await r.fulfill({ json: [done] })
    })
    await p.route('**/api/tasks/71', async (r) => {
      if (++reads === 1) {
        allowFinal()
        await delayed
        return r.fulfill({ json: { ...task, output: 'partial' } })
      }
      return r.fulfill({ json: { ...done, output: 'final output' } })
    })
    await open(p)
    await review(p)
    await act(p, 'run').click()
    await p.locator('.batch-summary').click()
    await p.locator('.batch-state .timeout').waitFor()
    assert.ok(await p.locator('.batch-result [data-act=copycode]').isDisabled())
    assert.equal(reads, 1)
    release()
    await p.locator('#batch-output-0').filter({ hasText: 'final output' }).waitFor()
    assert.equal(reads, 2)
    assert.equal(await act(p, 'retry').count(), 0)
    assert.equal(posts.length, 1)
  })

  test('batch: retention removes expired output and excludes only that host from retry', async (t) => {
    const { p, connect, posts, keys } = await fixture(t, login)
    await connect('east')
    await connect('west')
    const list = ['east', 'west'].map((target, k) => ({ id: 81 + k, target, state: 'failed', at: 1, updated: 2 }))
    let cleanup
    await p.route('**/api/counts*', (r) => r.fulfill({ json: { pending: 0, running: 0, cleanup, states: [list[1]] } }))
    await p.route('**/api/batches', (r) => r.fulfill({ json: list }))
    await p.route('**/api/tasks/81', (r) => r.fulfill({ json: { ...list[0], output: 'expired result' } }))
    await p.route('**/api/tasks/82', (r) => r.fulfill({ json: { ...list[1], output: 'kept result' } }))
    await open(p)
    await review(p)
    await act(p, 'run').click()
    await p.locator('.batch-summary').first().click()
    await p.locator('#batch-output-0').filter({ hasText: 'expired result' }).waitFor()
    await p.locator('.batch-result [data-act=copycode]').first().focus()
    cleanup = { revision: 'day', pruned: 83 }
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('#batch-output-0').waitFor({ state: 'detached' })
    assert.ok(await p.locator('#batch-work footer [data-act=close]').evaluate((el) => el === document.activeElement))
    assert.equal(await p.locator('.batch-result').count(), 1)
    await p.locator('.batch-summary').click()
    await p.locator('#batch-output-1').filter({ hasText: 'kept result' }).waitFor()
    await act(p, 'retry').click()
    assert.deepEqual(await p.locator('#batch-hosts bdi').allTextContents(), ['west'])
    assert.equal(posts.length, 1)
    assert.deepEqual(keys, [])
  })

  async function checkPartialReceipt(t, shortenedFirst) {
    const { p, connect, posts, keys } = await fixture(t, login)
    await connect('east')
    await connect('west')
    const east = { id: 81, target: 'east', state: 'failed', at: 1, updated: 2 }
    const west = { id: 82, target: 'west', state: 'running', at: 1, updated: 2 }
    let cleanup, release, reads = 0
    const delayed = new Promise((resolve) => { release = resolve })
    t.after(release)
    await p.route('**/api/counts*', (r) => r.fulfill({ json: { pending: 0, running: 1, cleanup, states: [west] } }))
    await p.route('**/api/batches', (r) => r.fulfill({ json: [east, west] }))
    await p.route('**/api/batches/*', async (r) => {
      if (++reads === 1) {
        if (shortenedFirst) return r.fulfill({ json: [west] })
        await delayed
        return r.fulfill({ json: [east, west] })
      }
      return r.fulfill({ json: [{ ...west, state: 'success', updated: 3 }] })
    })
    await open(p)
    await review(p)
    await Promise.all([p.waitForRequest('**/api/batches/*'), act(p, 'run').click()])
    if (shortenedFirst) {
      await act(p, 'lookup').waitFor()
      assert.equal(await p.locator('.batch-result').count(), 2)
    }
    cleanup = { revision: 'day', pruned: 83 }
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('#batch-output-0').waitFor({ state: 'detached' })
    release()
    await p.locator('.batch-state .success').waitFor()
    assert.equal(await p.locator('.batch-result').count(), 1)
    assert.match(await p.locator('.batch-result').innerText(), /west/)
    assert.match(await p.locator('#batch-progress').innerText(), /已完成 1 \/ 1.*已清理 1 条/)
    assert.equal(await act(p, 'lookup').count(), 0)
    assert.equal(await act(p, 'retry').count(), 0)
    assert.equal(reads, 2)
    assert.equal(posts.length, 1)
    assert.deepEqual(keys, [])
  }

  test('batch: a late receipt keeps the surviving task on the correct host', (t) => checkPartialReceipt(t, false))
  test('batch: a shortened receipt waits for confirmed cleanup before polling resumes', (t) => checkPartialReceipt(t, true))

  test('batch: an expired receipt cannot restore the output that was in flight', async (t) => {
    const { p, connect, posts } = await fixture(t, login, [item('east')])
    await connect('east')
    const row = { id: 81, target: 'east', state: 'failed', at: 1, updated: 2 }
    let cleanup, release
    const delayed = new Promise((resolve) => { release = resolve })
    t.after(release)
    await p.route('**/api/counts*', (r) => r.fulfill({ json: { pending: 0, running: 0, cleanup, states: [] } }))
    await p.route('**/api/batches', (r) => r.fulfill({ json: [row] }))
    await p.route('**/api/tasks/81', async (r) => {
      await delayed
      await r.fulfill({ json: { ...row, output: 'late output' } })
    })
    await open(p)
    await review(p)
    await act(p, 'run').click()
    await Promise.all([p.waitForRequest('**/api/tasks/81'), p.locator('.batch-summary').click()])
    cleanup = { revision: 'day', pruned: 82 }
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('#batch-progress').filter({ hasText: '已清理' }).waitFor()
    const response = p.waitForResponse('**/api/tasks/81')
    release()
    await (await response).finished()
    assert.equal(await p.locator('.batch-result, dialog [data-act=copycode]').count(), 0)
    assert.equal(await act(p, 'retry').count(), 0)
    assert.equal(posts.length, 1)
  })

  test('batch: duplicate endpoints, busy shells and changed prompts cannot send', async (t) => {
    const { p, connect, connections, posts, sent, keys } = await fixture(t, login,
      [item('east'), item('alias', { address: 'EAST.example.' }), item('busy')])
    for (const id of ['east', 'alias', 'busy']) await connect(id)
    connections[3].send('prompt', '')
    await open(p)
    await input(p).fill('pwd')
    await act(p, 'all').click()
    assert.ok(await act(p, 'review').isDisabled())
    await act(p, 'sync').click()
    assert.equal(await p.locator('#batch-hosts :checked').count(), 0)
    assert.ok(await rows(p).last().isDisabled())
    await act(p, 'all').click()
    assert.ok(await act(p, 'review').isDisabled())
    await rows(p).nth(1).uncheck()
    await act(p, 'review').click()
    await ack(p).check()
    connections[1].send('prompt', 'different-turn')
    await p.locator('#batch-warning:visible').waitFor()
    await rows(p).first().check()
    connections[1].ws.send(Buffer.from('\x1b[?1049h'))
    await p.locator('.batch-target').filter({ hasText: '全屏程序' }).waitFor()
    assert.ok(await rows(p).first().isDisabled())
    assert.deepEqual([sent, keys, posts], [[], [], []])
  })

  test('batch: direct send uses only selected sockets once, reports refusal, and does not broadcast later typing', async (t) => {
    const { p, connect, connections, sent, posts, keys } = await fixture(t, login, [item('east'), item('blocked')])
    await connect('east')
    await connect('east', true)
    await connect('blocked')
    await open(p)
    await act(p, 'sync').click()
    await rows(p).nth(1).check()
    await rows(p).last().check()
    for (const bad of ['echo hi\npwd', 'echo\t1', 'echo \u202e123', 'echo !!', 'echo ••••••', '中'.repeat(5500)]) {
      await input(p).fill(bad)
      assert.ok(await act(p, 'review').isDisabled())
    }
    await input(p).fill('pwd')
    await act(p, 'review').click()
    await ack(p).check()
    await act(p, 'run').press('Enter')
    await p.locator('.batch-state.sent').waitFor()
    await p.locator('.batch-state.blocked').waitFor()
    assert.equal(sent.length, 2)
    assert.deepEqual(sent.sort((a, b) => a.terminal - b.terminal).map((v) => [v.target, v.terminal, v.prompt, v.command]),
      [['east', 3, 'prompt-3', 'pwd'], ['blocked', 4, 'prompt-4', 'pwd']])
    assert.deepEqual([posts, keys], [[], []])
    await p.locator('.batch-summary').first().click()
    await p.locator('#tabs .tab.active:nth-child(3)').waitFor()
    const response = new Promise((resolve) => connections[2].ws.onMessage((data) => {
      if (Buffer.isBuffer(data)) resolve(data.toString())
    }))
    await p.locator('.screen:visible .xterm-helper-textarea').press('x')
    assert.equal(await response, 'x')
    await open(p)
    assert.equal(await act(p, 'background').getAttribute('aria-pressed'), 'true')
    assert.equal(await input(p).inputValue(), '')
    assert.deepEqual(keys, [])
    assert.equal(sent.length, 2)
  })

  test('batch: reflow above a focused host never hides the keyboard target', async (t) => {
    const east = item('east')
    const { p, connect, posts, sent } = await fixture(t, login, [east, item('west')])
    await connect('east')
    await connect('west')
    await p.setViewportSize({ width: 320, height: 640 })
    await open(p)
    await rows(p).nth(1).focus()
    east.name = '生产'.repeat(30)
    east.address = 'very-long-name.'.repeat(14) + 'example.net'
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('#batch-hosts').getByText(east.name, { exact: true }).waitFor()
    assert.ok(await rows(p).nth(1).evaluate((el) => {
      const rect = el.getBoundingClientRect(), bounds = el.closest('#batch-hosts').getBoundingClientRect()
      return el === document.activeElement && rect.top >= bounds.top && rect.bottom <= bounds.bottom
    }))
    await p.keyboard.press('Space')
    assert.equal(await p.locator('.batch-target:has(:checked) bdi').textContent(), 'west')
    assert.deepEqual([posts, sent], [[], []])
  })

  test('batch: command history and favorites only populate the draft, mobile review is readable', async (t) => {
    const { p, connect, posts, sent, keys } = await fixture(t, login, [item('east', {
      name: '生产'.repeat(30), address: 'very-long-name.'.repeat(13) + 'example.net',
    })])
    await connect('east')
    await p.route('**/api/events?**', (r) => r.fulfill({ json: ['df -h', 'echo ••••••', 'pending'].map((detail, k) => ({
      id: 820 - k, kind: 'task', target: 'east', actor: 'demo', label: 'east', source: 'Web',
      favorite: true, state: k === 2 ? 'pending' : 'success', at: Date.now(), detail,
    })) }))
    await open(p)
    await rows(p).first().check()
    await input(p).fill('draft')
    await act(p, 'history').click()
    await p.locator('#command-search').press('Escape')
    assert.equal(await input(p).inputValue(), 'draft')
    await act(p, 'favorites').click()
    assert.equal(await p.locator('[data-mode=favorites]').getAttribute('aria-pressed'), 'true')
    await p.setViewportSize({ width: 667, height: 182 })
    await p.locator('.command-summary').first().waitFor()
    assert.ok(await p.locator('#command-results').evaluate((el) => el.clientHeight >= 48))
    for (const index of [1, 2]) {
      await p.locator('.command-summary').nth(index).click()
      assert.equal(await p.locator('[data-use]').count(), 0)
    }
    await p.locator('.command-summary').first().click()
    await p.locator('[data-use]').click()
    await p.setViewportSize({ width: 390, height: 844 })
    assert.equal(await input(p).inputValue(), 'df -h')
    assert.ok(await rows(p).first().isChecked())
    const fit = async () => {
      for (const [width, height] of [[320, 620], [390, 844], [667, 182], [844, 390]]) {
        await p.setViewportSize({ width, height })
        assert.ok(await p.locator('dialog').evaluate((el) => [el, ...el.querySelectorAll('.batch-host, footer, .batch-head')]
          .every((node) => node.scrollWidth <= node.clientWidth + 1)))
        assert.ok(await p.locator('.batch-target').evaluateAll((labels) => labels.every((el) =>
          Math.abs(el.querySelector('input').getBoundingClientRect().top - el.querySelector('bdi').getBoundingClientRect().top) < 6)))
      }
    }
    await fit()
    await act(p, 'review').click()
    await fit()
    await p.keyboard.press('Escape')
    await p.keyboard.press('Escape')
    await p.locator('.tools [data-act=commands]').click()
    await p.locator('[data-mode=favorites]').click()
    await p.locator('.command-summary').first().click({ button: 'right' })
    await p.locator('[data-use]').click()
    assert.equal(await input(p).inputValue(), 'df -h')
    assert.ok(!await rows(p).first().isChecked())
    assert.deepEqual([sent, keys, posts], [[], [], []])
  })
}
