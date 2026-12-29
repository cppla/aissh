const { test } = require('node:test')
const assert = require('node:assert/strict')

const host = (id) => ({ name: id, id, user: 'ops', address: id + '.example', port: 22, group: 'Oracle' })
const action = (p, name, id) => p.locator('[data-act="' + name + '"]' + (id ? '[data-id="' + id + '"]' : ''))
const command = (id, detail, target = 'cloud') => ({
  id, detail, target, label: target, actor: 'demo', source: 'Web', at: Date.now(), kind: 'command', state: 'success',
})

async function notifyStar(p, id, favorite = true) {
  await p.evaluate((data) => new Promise((resolve) => {
    const sender = new BroadcastChannel('aissh-updates')
    const receiver = new BroadcastChannel('aissh-updates')
    receiver.onmessage = () => {
      receiver.close()
      sender.close()
      resolve()
    }
    sender.postMessage(data)
  }), { type: 'favorite', id, favorite })
}

module.exports = ({ targetFixture, login, url }) => {
  test('organizer: notes, tag suggestions and pins share one host without opening SSH', async (t) => {
    const east = host('east')
    const west = { ...host('west'), memo: { tags: ['Docker'] } }
    const { p, connections } = await targetFixture(t, [east, west])
    const menu = action(p, 'hostmenu', 'east')
    const edit = async () => {
      await menu.click()
      await action(p, 'hostnote', 'east').click()
    }
    const note = p.locator('[name=note]')
    const tags = p.locator('#memo-tag')
    const share = p.locator('[name=shareNote]')
    const save = p.locator('dialog [type=submit]')
    const text = '部署说明\n<示例> & /srv/app'
    const changes = []
    await p.route('**/api/hosts/east/*', async (r) => {
      const data = r.request().postDataJSON()
      changes.push(data)
      if (r.request().url().endsWith('/note')) {
        if (east.noteRevision) return r.fulfill({ status: 409, json: { error: '备注已在其他窗口修改' } })
        Object.assign(east, { memo: { note: data.note, tags: data.tags }, shareNote: data.shareNote, noteRevision: 'first' })
      } else east.pinned = data.pinned
      await r.fulfill({ json: east })
    })
    await menu.press('Enter')
    // A scroll event already queued when the trigger came into view
    // must not drop the menu, including on a short landscape screen.
    await p.locator('#hostlist').dispatchEvent('scroll')
    await p.locator('#host-menu').waitFor()
    await p.keyboard.press('Escape')
    await p.locator('#host-menu').waitFor({ state: 'detached' })
    assert.ok(await menu.evaluate((b) => document.activeElement === b))
    await edit()
    assert.equal(await share.isChecked(), false)
    await note.fill(text)
    await p.locator('#memo-suggestions button').click()
    await tags.fill('docker,生产,')
    await tags.fill('中文')
    await tags.press('Enter')
    await p.getByRole('button', { name: '移除标签 中文' }).click()
    await save.click()
    await p.locator('dialog').waitFor({ state: 'hidden' })
    assert.deepEqual(changes[0], { note: text, tags: ['Docker', '生产'], shareNote: false, baseRevision: '' })
    assert.match(await action(p, 'connect', 'east').getAttribute('title'), /#生产.*\n部署说明 <示例> &/)
    await menu.click()
    await action(p, 'pinhost', 'east').click()
    const pinned = p.locator('#hostlist details[data-group=""] [data-host=east]')
    await pinned.waitFor()
    assert.equal(await p.locator('#hostlist [data-host=east]').count(), 1)
    assert.equal(await p.locator('#total').textContent(), '2')
    await p.keyboard.press('Control+k')
    const input = p.locator('#jump-search')
    await input.fill('#doCKER')
    assert.equal(await p.locator('#jump-results [role=option]').count(), 2)
    await input.press('Enter')
    assert.equal(await p.locator('#jump-results [aria-selected=true]').count(), 0)
    await input.fill('#生产')
    assert.equal(await p.locator('#jump-results [aria-selected=true]').getAttribute('data-id'), 'east')
    await input.press('Escape')
    await menu.click()
    await action(p, 'pinhost', 'east').click()
    await p.locator('#hostlist [data-group=Oracle] [data-host=east]').waitFor()
    await edit()
    assert.equal(await note.inputValue(), text)
    await share.check()
    await save.click()
    await p.locator('dialog .error:visible').waitFor()
    assert.equal(await note.inputValue(), text)
    assert.deepEqual(changes.slice(1, 3), [{ pinned: true }, { pinned: false }])
    assert.equal(changes[3].baseRevision, 'first')
    assert.equal(changes[3].shareNote, true)
    assert.deepEqual(connections, ['cloud'])
  })

  test('organizer: refreshing other hosts keeps the selected sidebar control and menu action', async (t) => {
    const east = host('east'), west = host('west')
    const hosts = [east, west]
    const { p, connections } = await targetFixture(t, hosts)
    const menu = action(p, 'hostmenu', 'east')
    const refresh = async () => {
      west.name += 'x'
      await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
      await action(p, 'connect', 'west').filter({ hasText: west.name }).waitFor()
    }
    await menu.focus()
    await refresh()
    assert.ok(await menu.evaluate((b) => b === document.activeElement))
    await p.keyboard.press('Enter')
    await p.keyboard.press('ArrowDown')
    await refresh()
    assert.ok(await action(p, 'pinhost', 'east').evaluate((b) => b === document.activeElement))
    await p.keyboard.press('Escape')
    assert.ok(await menu.evaluate((b) => b === document.activeElement))
    await menu.click()
    east.pinned = true
    await refresh()
    assert.equal(await p.locator('#host-menu').count(), 0)
    assert.ok(await menu.evaluate((b) => b === document.activeElement))
    await menu.click()
    hosts.shift()
    await refresh()
    assert.equal(await p.locator('#host-menu').count(), 0)
    assert.ok(await p.locator('.jump').evaluate((b) => b === document.activeElement))
    assert.deepEqual(connections, ['cloud'])
  })

  test('organizer: a stray dismissal keeps the note draft and counts Unicode as the server does', async (t) => {
    const { p, connections } = await targetFixture(t, [host('east')])
    const edit = async () => {
      await action(p, 'hostmenu', 'east').click()
      await action(p, 'hostnote', 'east').click()
    }
    const writes = []
    p.on('request', (r) => {
      if (r.method() === 'PUT') writes.push(r.url())
    })
    await edit()
    await p.keyboard.press('Escape')
    await p.locator('dialog').waitFor({ state: 'hidden' })
    await edit()
    const draft = '⭐ 维护提醒 🕒\n部署目录 /srv/orders'
    const note = p.locator('[name=note]')
    await note.fill(draft)
    await p.locator('#memo-tag').fill('生产')
    await p.locator('[name=shareNote]').check()
    await note.focus()
    await note.evaluate((el) => el.setSelectionRange(3, 7))
    await p.mouse.click(2, 2)
    await p.getByRole('button', { name: '继续编辑' }).click()
    assert.deepEqual(await note.evaluate((el) => [el === document.activeElement, el.selectionStart, el.selectionEnd]), [true, 3, 7])
    assert.equal(await note.inputValue(), draft)
    assert.equal(await p.inputValue('#memo-tag'), '生产')
    assert.equal(await p.locator('[name=shareNote]').isChecked(), true)
    assert.equal(await p.locator('#memo-count').textContent(), [...draft].length + ' / 2000')
    // Browsers can make a subsequent native dialog cancellation non-cancelable.
    // Repeated Escape must never count as explicit consent to discard text.
    await p.locator('#memo-tag').focus()
    for (let n = 0; n < 3; n++) {
      await p.keyboard.press('Escape')
      await p.locator('.memo-discard').waitFor()
      await p.keyboard.press('Escape')
      assert.ok(await p.locator('dialog').evaluate((el) => el.open))
      assert.equal(await p.evaluate(() => document.activeElement.id), 'memo-tag')
      assert.equal(await note.inputValue(), draft)
    }
    await note.fill('🕒'.repeat(2000))
    assert.equal(await note.evaluate((el) => el.validity.valid), true)
    assert.equal(await p.locator('#memo-count').textContent(), '2000 / 2000')
    await note.fill('🕒'.repeat(2001))
    assert.equal(await note.evaluate((el) => el.validity.valid), false)
    await p.keyboard.press('Escape')
    await p.getByRole('button', { name: '放弃修改' }).click()
    await p.locator('dialog').waitFor({ state: 'hidden' })
    assert.deepEqual(writes, [])
    assert.deepEqual(connections, ['cloud'])
  })

  test('organizer: pasted tags keep their boundaries and invalid tags stay editable', async (t) => {
    const east = host('east')
    const { p } = await targetFixture(t, [east, { ...host('west'), memo: { tags: ['Docker'] } }])
    const writes = []
    await p.route('**/api/hosts/east/note', (r) => {
      const memo = r.request().postDataJSON()
      writes.push(memo.tags)
      east.memo = memo
      return r.fulfill({ json: east })
    })
    await action(p, 'hostmenu', 'east').click()
    await action(p, 'hostnote', 'east').click()
    const tag = p.locator('#memo-tag')
    const chips = p.locator('#memo-tags button')
    // Use an isolated paste event so this test never touches the OS clipboard.
    await tag.fill('临时')
    await tag.evaluate((el) => {
      el.select()
      const text = '生产\r\n#数据库\n生产'
      const paste = new Event('paste', { bubbles: true, cancelable: true })
      Object.defineProperty(paste, 'clipboardData', { value: { getData: () => text } })
      if (el.dispatchEvent(paste)) {
        el.setRangeText(text)
        el.dispatchEvent(new Event('input'))
      }
    })
    assert.deepEqual(await chips.allTextContents(), ['生产', '数据库'])
    const long = '🕒'.repeat(24) + '多'
    await tag.fill(long)
    await tag.press('Enter')
    assert.equal(await tag.inputValue(), long)
    assert.equal(await tag.evaluate((el) => el.validity.valid), false)
    await tag.fill('🕒'.repeat(24))
    await tag.press('Enter')
    assert.equal(await chips.count(), 3)
    await tag.fill('1,2,3,4,5,6,7,8,9,')
    assert.equal(await chips.count(), 12)
    assert.equal(await p.locator('#memo-suggestions button').count(), 0)
    await tag.fill('扩容')
    await p.locator('dialog [type=submit]').click()
    assert.equal(await tag.inputValue(), '扩容')
    assert.equal(await tag.evaluate((el) => el.validity.valid), false)
    assert.deepEqual(writes, [])
    await p.getByRole('button', { name: '移除标签 9', exact: true }).click()
    assert.equal(await tag.evaluate((el) => el.validity.valid), true)
    await p.locator('dialog [type=submit]').click()
    await p.locator('dialog').waitFor({ state: 'hidden' })
    assert.deepEqual(writes, [['生产', '数据库', '🕒'.repeat(24), '1', '2', '3', '4', '5', '6', '7', '8', '扩容']])
  })

  test('organizer: lost host responses verify the pin and the exact sharing choice without resubmitting', async (t) => {
    const east = host('east')
    const { p, connections } = await targetFixture(t, [east])
    const menu = async (name) => {
      await action(p, 'hostmenu', 'east').click()
      await action(p, name, 'east').click()
    }
    const pinned = p.locator('details[data-group=""] [data-host=east]')
    const save = p.locator('dialog [type=submit]')
    const share = p.locator('[name=shareNote]')
    const writes = []
    await p.route('**/api/hosts/east/*', async (r) => {
      const body = r.request().postDataJSON()
      writes.push(body)
      if ('pinned' in body) east.pinned = body.pinned
      else if (writes.length === 2) {
        east.memo = { note: body.note.trim(), tags: body.tags }
        east.shareNote = body.shareNote
        east.noteRevision = 'saved'
      }
      // The final request to disable sharing never reached the server.
      await r.abort()
    })
    await menu('pinhost')
    await pinned.waitFor()
    await menu('hostnote')
    await p.locator('[name=note]').fill('  备份位置  ')
    await p.locator('#memo-tag').fill('归档')
    await share.check()
    await save.click()
    await p.locator('dialog').waitFor({ state: 'hidden' })
    await menu('hostnote')
    assert.equal(await p.inputValue('[name=note]'), '备份位置')
    await p.getByRole('button', { name: '移除标签 归档' }).waitFor()
    assert.equal(await share.isChecked(), true)
    await share.uncheck()
    await save.click()
    await p.locator('dialog .error:visible').waitFor()
    assert.equal(await share.isChecked(), false)
    assert.match(await p.locator('dialog .error').textContent(), /共享/)
    assert.equal(east.shareNote, true)
    assert.equal(writes.length, 3)
    assert.deepEqual(connections, ['cloud'])
  })

  test('organizer: a real task can be starred, found and pasted without Enter, then unstarred in host history', async (t) => {
    const { p, firstKey } = await targetFixture(t, [])
    const detail = 'echo favorite-test'
    const response = await p.request.post(url + '/api/tasks', {
      headers: { Origin: url }, data: { target: 'cloud', command: detail }, failOnStatusCode: true,
    })
    const { id } = await response.json()
    const row = p.locator('[data-event="' + id + '"]')
    const search = p.locator('#command-search')
    await action(p, 'commands').click()
    await search.fill('#' + id)
    await row.locator('[data-act=favorite]').click()
    await row.locator('[data-act=favorite][aria-pressed=true]').waitFor()
    await p.keyboard.press('Escape')
    await action(p, 'commands').click()
    await p.locator('[data-mode=favorites]').click()
    await search.fill('FAVORITE-TEST')
    await row.locator('mark').waitFor()
    await search.press('ArrowDown')
    await p.keyboard.press('Enter')
    assert.equal(await p.locator('#command-value').textContent(), detail)
    await row.locator('[data-fill]').click()
    assert.deepEqual(await firstKey, ['cloud', detail])
    await action(p, 'history', 'cloud').click()
    await p.selectOption('#kind', 'favorites')
    await p.locator('#rows [data-act=detail][data-id="' + id + '"]').click()
    await p.locator('dialog [data-act=favorite][aria-pressed=true]').click()
    await p.locator('dialog [data-act=favorite][aria-pressed=false]').waitFor()
    await p.keyboard.press('Escape')
    await p.locator('#rows .no-records').waitFor()
    await p.selectOption('#kind', 'commands')
    await p.locator('#rows [data-act=favorite][data-id="' + id + '"][aria-pressed=false]').waitFor()
  })

  test('organizer: fast switch to favorites refreshes after a slow star and keeps the host filter', async (t) => {
    const { p } = await targetFixture(t, [host('east')])
    const item = command(412, 'uname -a', 'east')
    let saved = false, release
    const hold = new Promise((resolve) => { release = resolve })
    await p.route('**/api/events?**', (r) => {
      const q = new URL(r.request().url()).searchParams
      const match = (!q.get('target') || q.get('target') === item.target) && (!q.has('favorites') || saved)
      return r.fulfill({ json: match ? [{ ...item, favorite: saved }] : [] })
    })
    await p.route('**/api/events/412/favorite', async (r) => {
      await hold
      saved = true
      await r.fulfill({ json: { id: 412, favorite: true } })
    })
    await action(p, 'commands').click()
    await p.selectOption('#command-target', 'east')
    try {
      await Promise.all([p.waitForRequest('**/api/events/412/favorite'), action(p, 'favorite', '412').click()])
      await p.locator('[data-mode=favorites]').click()
      await p.locator('.command-empty').waitFor()
    } finally {
      release()
    }
    await p.locator('[data-event="412"] [aria-pressed=true]').waitFor()
    assert.equal(await p.inputValue('#command-target'), 'east')
    assert.equal(await p.locator('.command-row').count(), 1)
  })

  test('organizer: stale results, IME, pagination, private command summaries and cross-host paste', async (t) => {
    const { p, firstKey } = await targetFixture(t, [host('east')])
    const queries = []
    const job = { ...command(96, 'review'), kind: 'task', state: 'pending' }
    // The shared test server can already have an unrelated completed event
    // with this ID. Keep the status poll on the same fixture as the list.
    const watch = '**/api/counts?watch=*'
    await p.route(watch, (r) => r.fulfill({ json: {
      pending: 1, running: 0, states: [{ id: job.id, state: job.state }],
    } }))
    let release
    const held = new Promise((resolve) => { release = resolve })
    await p.route('**/api/events?**', async (r) => {
      const q = new URL(r.request().url()).searchParams
      const text = q.get('q')
      queries.push(q)
      if (text === 'old') await held
      const list = [command(100, 'line1\nline2'), command(99, 'token=••••••'), command(98, 'echo\tterminal'),
        command(97, 'echo <tag> & test', 'east'), job]
      const json = q.has('before') ? [command(50, 'older')] : text ? [command(101, text)] :
        [...list, ...Array.from({ length: 45 }, (_, i) => command(95 - i, 'test-' + i))]
      await r.fulfill({ json })
    })
    const search = p.locator('#command-search')
    const row = (id) => p.locator('[data-event="' + id + '"]')
    await action(p, 'commands').click()
    await row(51).waitFor()
    await action(p, 'commandmore').click()
    await row(50).waitFor()
    assert.equal(queries.at(-1).get('before'), '51')
    assert.equal(queries.at(-1).get('kind'), 'commands')
    const [poll] = await Promise.all([p.waitForResponse(watch),
      p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))])
    assert.equal(new URL(poll.url()).searchParams.get('watch'), JSON.stringify([job.id]))
    await search.dispatchEvent('compositionstart')
    await search.evaluate((el) => {
      el.value = 'pin'
      el.dispatchEvent(new InputEvent('input', { isComposing: true }))
    })
    assert.equal(await p.locator('.command-summary').count(), 0)
    await search.dispatchEvent('compositionend')
    try {
      await Promise.all([p.waitForRequest(/events\?.*q=old/), search.fill('old')])
      await search.fill('new')
      await row(101).filter({ hasText: 'new' }).waitFor()
    } finally {
      release()
    }
    assert.equal(queries.some((q) => q.get('q') === 'pin'), false)
    await p.locator('.command-filters [data-act=clearsearch]').click()
    for (const id of [100, 99, 98, 96]) {
      await row(id).locator('.command-summary').click()
      assert.equal(await row(id).locator('[data-fill]').count(), 0)
    }
    for (const id of [99, 96]) assert.equal(await row(id).locator('.command-star').count(), 0)
    await p.setViewportSize({ width: 360, height: 770 })
    await row(97).locator('.command-summary').click()
    const fill = row(97).locator('[data-fill]')
    await fill.click()
    await p.getByRole('button', { name: '确认填入 CloudShell' }).waitFor()
    assert.deepEqual(await p.locator('#paste-review bdi').allTextContents(), ['east', 'CloudShell'])
    assert.equal(await p.locator('dialog').evaluate((el) => el.scrollWidth > el.clientWidth + 1), false)
    await fill.click()
    assert.deepEqual(await firstKey, ['cloud', 'echo <tag> & test'])
  })

  test('organizer: cross-host review keeps both endpoints legible and cancel clears the confirmation', async (t) => {
    const name = '订单中心 · 华南机房 · '
    const target = { ...host('east'), name: name + '主节点', address: '2001:db8::123', port: 2208 }
    const { p, firstKey } = await targetFixture(t, [target])
    const from = name + '备节点'
    const endpoint = 'ops@backup-orders.example.com:22'
    const item = { ...command(3890021, 'df -h', 'removed'), label: from + ' · ' + endpoint, actor: '管理员' }
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [item] }))
    await action(p, 'connect', 'east').click()
    await p.locator('#tabs .active .dot.open').waitFor()
    await action(p, 'commands').click()
    await p.setViewportSize({ width: 320, height: 640 })
    await p.locator('.command-summary').click()
    assert.ok(await p.locator('.command-meta span').evaluate((actor) =>
      actor.clientWidth > 0 && actor.scrollWidth <= actor.clientWidth + 1))
    const fill = p.locator('[data-fill]')
    const review = p.locator('#paste-review')
    const checkButtons = async () => {
      const ok = await p.locator('.command-actions').evaluate((actions) => {
        const buttons = [...actions.querySelectorAll('button')].map((b) => b.getBoundingClientRect())
        return actions.scrollWidth <= actions.clientWidth + 1 &&
          buttons.every((b, i) => i === 0 || b.top >= buttons[i - 1].bottom || b.left >= buttons[i - 1].right)
      })
      assert.ok(ok, 'overlapping or overflowing actions')
    }
    await checkButtons()
    await fill.click()
    assert.deepEqual(await review.locator('bdi').allTextContents(), [from, target.name])
    assert.deepEqual(await review.locator('code').allTextContents(), [endpoint, 'ops@[2001:db8::123]:2208'])
    for (const width of [320, 390, 844]) {
      await p.setViewportSize({ width, height: width === 844 ? 390 : 640 })
      await checkButtons()
      assert.ok(await review.evaluate((el) => [...el.querySelectorAll('bdi,code')].every((label) =>
        label.scrollWidth <= label.clientWidth + 1 && label.scrollHeight <= label.clientHeight + 1)))
    }
    await p.locator('[data-cancel-fill]').click()
    assert.equal(await review.count(), 0)
    assert.ok(await fill.evaluate((el) => el === document.activeElement && !el.hasAttribute('data-confirm')))
    await fill.click()
    await review.waitFor()
    await fill.click()
    assert.deepEqual(await firstKey, ['east', 'df -h'])
  })

  test('organizer: narrow results show the match inside a long command and keep the host legible', async (t) => {
    const { p } = await targetFixture(t, [])
    const term = '查询日志'
    // Lowercasing İ adds a combining dot. The rocket crosses the preview's
    // 130-code-unit boundary, before the literal match in the original text.
    const text = 'docker compose İ'.padEnd(129, '备') + '🚀 ' + term + ' /srv/app'
    const item = { ...command(101, text, 'us15'), actor: '第一组运维自动化指令服务' }
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [item] }))
    await action(p, 'commands').click()
    await p.locator('#command-search').fill(term)
    await p.locator('.command-summary mark').waitFor()
    assert.equal(await p.locator('.command-summary mark').textContent(), term)
    assert.ok((await p.locator('.command-summary > code').textContent()).includes('🚀…'))
    for (const width of [320, 390, 820]) {
      await p.setViewportSize({ width, height: 700 })
      const shown = await p.locator('.command-summary').evaluate((row) => {
        const heading = row.querySelector('code').getBoundingClientRect()
        const match = row.querySelector('mark')
        const hit = match.getBoundingClientRect()
        const host = row.querySelector('bdi')
        return hit.left >= heading.left - 1 && hit.right <= heading.right + 1 &&
          match.scrollWidth <= match.clientWidth + 1 && host.scrollWidth <= host.clientWidth + 1
      })
      assert.ok(shown, 'match or short hostname clipped at ' + width)
    }
    await p.locator('.command-summary').click()
    assert.equal(await p.locator('#command-value').textContent(), text)
  })

  test('organizer: an open search updates finished tasks without refreshing the list or fetching output', async (t) => {
    const { p } = await targetFixture(t, [])
    const jobs = ['pending', 'running', 'success'].map((state, i) =>
      ({ ...command(150 - i, 'echo task-' + i), kind: 'task', state }))
    let reads = 0, details = 0, requested
    await p.route('**/api/events?**', (r) => {
      reads++
      return r.fulfill({ json: jobs })
    })
    await p.route('**/api/events/*', (r) => { details++; return r.abort() })
    await action(p, 'commands').click()
    await p.locator('[data-event="150"] .command-summary').click()
    assert.equal(await p.locator('[data-fill]').count(), 0)
    const polling = '**/api/counts*'
    await p.route(polling, (r) => {
      const watch = JSON.parse(new URL(r.request().url()).searchParams.get('watch') || '[]')
      requested = watch
      const states = watch.map((id) => ({ id, state: id === 150 ? 'success' : 'failed', updated: Date.now() }))
      return r.fulfill({ json: { pending: 0, running: 0, states } })
    })
    await Promise.all([p.waitForResponse(polling), p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))])
    assert.deepEqual(requested, [150, 149])
    await p.locator('[data-event="150"] .status.success').waitFor()
    await p.locator('[data-event="149"] .status.failed').waitFor()
    await action(p, 'favorite', 150).waitFor()
    await p.locator('[data-event="150"] [data-fill]').waitFor()
    assert.equal(await p.locator('#command-value').textContent(), jobs[0].detail)
    assert.equal(reads, 1)
    assert.equal(details, 0)
  })

  test('organizer: an old detail cannot reopen approval after the search has observed rejection', async (t) => {
    const { p } = await targetFixture(t, [])
    const job = { ...command(158, 'echo pending'), kind: 'task', state: 'pending' }
    const final = { ...job, state: 'rejected', updated: job.at + 1000 }
    let release, reads = 0
    const hold = new Promise((resolve) => { release = resolve })
    const path = '**/api/events/158'
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [job] }))
    await p.route(path, async (r) => {
      const first = ++reads === 1
      if (first) await hold
      await r.fulfill({ json: first ? job : final })
    })
    await action(p, 'commands').click()
    await p.locator('.command-summary').click()
    try {
      await Promise.all([p.waitForRequest(path), action(p, 'detail', job.id).click()])
      await p.route('**/api/counts?watch=*', (r) => r.fulfill({ json: {
        pending: 0, running: 0, states: [{ id: job.id, state: final.state, updated: final.updated }],
      } }))
      await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
      await p.locator('.command-row .status.rejected').waitFor()
    } finally {
      release()
    }
    await p.locator('#cmdview').waitFor()
    assert.equal(await p.locator('dialog [data-act=approve], dialog [data-act=reject]').count(), 0)
    assert.equal(await p.locator('dialog .status.rejected').count(), 1)
    assert.match(await p.locator('dialog .log-heading').first().textContent(), /未执行/)
    assert.equal(await p.locator('dialog #output').count(), 0)
    assert.equal(reads, 2)
    await p.keyboard.press('Escape')
    await p.locator('.command-preview').waitFor()
    assert.equal(await p.locator('.command-row .status.rejected').count(), 1)
  })

  test('organizer: a queued task that becomes rejected loses reuse actions and leaves all favorites views', async (t) => {
    const { p } = await targetFixture(t, [])
    const queued = { ...command(157, 'echo queued'), kind: 'task', state: 'queued', favorite: true }
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [queued] }))
    const watch = '**/api/counts?watch=*'
    const reject = async () => {
      await p.route(watch, (r) => r.fulfill({ json: {
        pending: 0, running: 0, states: [{ id: queued.id, state: 'rejected', updated: queued.at + 1000 }],
      } }), { times: 1 })
      await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    }
    await action(p, 'commands').click()
    await p.locator('.command-summary').click()
    await p.locator('[data-fill]').focus()
    await reject()
    await p.locator('.command-row .status.rejected').waitFor()
    assert.equal(await p.locator('.command-star, [data-fill], .command-actions [data-act=copycode]').count(), 0)
    assert.equal(await p.textContent('#command-value'), queued.detail)
    assert.ok(await action(p, 'detail', queued.id).evaluate((el) => el === document.activeElement))
    await p.locator('[data-mode=favorites]').click()
    await p.locator('.command-summary').click()
    await reject()
    await p.locator('.command-empty').waitFor()
    await p.keyboard.press('Escape')
    for (const host of [true, false]) {
      if (host) await action(p, 'history', 'cloud').click()
      else await p.locator('nav [data-id=events]').click()
      await p.selectOption('#kind', 'favorites')
      await p.locator('#rows .status.queued').waitFor()
      await reject()
      await p.locator('#rows .no-records').waitFor()
    }
  })

  test('organizer: a failed related record keeps the live command and its return row up to date', async (t) => {
    const { p } = await targetFixture(t, [])
    const item = { ...command(160, 'echo live'), state: 'running', parent: 159 }
    const final = { ...item, state: 'success', code: 0, updated: item.at + 2000 }
    let finished = false
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [item] }))
    await p.route('**/api/events/160', (r) => r.fulfill({ json: finished ? final : item }))
    await p.route('**/api/events/159', (r) => r.fulfill({ status: 503, json: { error: '读取失败' } }))
    await action(p, 'commands').click()
    await p.locator('.command-summary').click()
    await action(p, 'detail', item.id).click()
    await action(p, 'detail', item.parent).click()
    await p.locator('dialog .error:visible').waitFor()
    finished = true
    await p.route('**/api/counts?watch=*', (r) => r.fulfill({ json: {
      pending: 0, running: 0, states: [{ id: item.id, state: final.state, code: 0, updated: final.updated }],
    } }))
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('dialog .status.success').waitFor()
    assert.equal(await p.locator('dialog dd').last().textContent(), '0')
    await p.keyboard.press('Escape')
    await p.locator('.command-preview').waitFor()
    assert.equal(await p.locator('.command-row .status.success').count(), 1)
    assert.equal(await p.locator('[data-live]').count(), 0)
  })

  test('organizer: a slow detail cannot replace a new search or a different preview', async (t) => {
    const { p } = await targetFixture(t, [])
    const old = command(101, 'docker compose ps')
    const next = command(100, 'uptime')
    await p.route('**/api/events?**', (r) => {
      const q = new URL(r.request().url()).searchParams.get('q')
      return r.fulfill({ json: q ? [next] : [old, next] })
    })
    const path = '**/api/events/101'
    let release
    const hold = new Promise((resolve) => { release = resolve })
    await p.route(path, async (r) => {
      await hold
      await r.fulfill({ json: old })
    })
    await action(p, 'commands').click()
    await p.locator('[data-event="101"] .command-summary').click()
    await Promise.all([p.waitForRequest(path), action(p, 'detail', '101').click()])
    const search = p.locator('#command-search')
    await search.fill('uptime')
    await p.locator('.command-summary mark').waitFor()
    await p.locator('.command-summary').click()
    const response = p.waitForResponse(path)
    release()
    await (await response).finished()
    await p.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))))
    assert.equal(await p.locator('#cmdview').count(), 0)
    assert.equal(await search.inputValue(), 'uptime')
    assert.equal(await p.locator('#command-value').textContent(), next.detail)
  })

  test('organizer: a delayed detail keeps a star changed while reading, also after going back', async (t) => {
    const { p } = await targetFixture(t, [])
    const item = command(101, 'docker compose ps')
    const path = '**/api/events/101'
    let release
    const hold = new Promise((resolve) => { release = resolve })
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [item] }))
    await p.route(path, async (r) => {
      await hold
      await r.fulfill({ json: item })
    })
    await p.route(path + '/favorite', (r) => r.fulfill({ json: { id: item.id, favorite: true } }))
    await action(p, 'commands').click()
    await p.locator('.command-summary').click()
    try {
      await Promise.all([p.waitForRequest(path), action(p, 'detail', item.id).click()])
      await action(p, 'favorite', item.id).click()
      await p.locator('.command-star[aria-pressed=true]').waitFor()
    } finally {
      release()
    }
    await p.locator('#cmdview').waitFor()
    assert.equal(await action(p, 'favorite', item.id).getAttribute('aria-pressed'), 'true')
    await p.locator('dialog footer [data-act=close]').click()
    await p.locator('.command-preview').waitFor()
    assert.equal(await action(p, 'favorite', item.id).getAttribute('aria-pressed'), 'true')
  })

  test('organizer: repeated detail returns preserve the selected command line across rotation', async (t) => {
    const { p } = await targetFixture(t, [])
    const item = command(144, Array.from({ length: 70 }, (_, i) => 'cat /srv/worker/region-' + i + '/app.log').join('\n'))
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [item] }))
    await p.route('**/api/events/144', (r) => r.fulfill({ json: item }))
    await action(p, 'commands').click()
    await p.locator('.command-summary').click()
    const detail = action(p, 'detail', item.id)
    const line = p.locator('#command-value [data-hl]').filter({ hasText: 'region-38/' })
    await detail.focus()
    await line.evaluate((el) => {
      const pre = el.closest('pre')
      pre.scrollTop += el.getBoundingClientRect().top - pre.getBoundingClientRect().top - 25
      getSelection().setBaseAndExtent(el.firstChild, el.textContent.length, el.firstChild, 0)
    })
    // A second native cancel can be non-cancelable and close the restored list.
    for (const step of ['rotate', 'keyboard', 'mouse']) {
      if (step === 'mouse') await detail.click()
      else await detail.press('Enter')
      await p.locator('#cmdview').waitFor()
      if (step === 'rotate') await p.setViewportSize({ width: 320, height: 650 })
      await p.keyboard.press('Escape')
      await line.waitFor()
      const [text, reverse, offset] = await line.evaluate((el) => [getSelection().toString(),
        getSelection().anchorOffset > getSelection().focusOffset,
        el.getBoundingClientRect().top - el.closest('pre').getBoundingClientRect().top])
      assert.equal(text, '/srv/worker/region-38/app.log')
      assert.ok(reverse && Math.abs(offset - 25) < 2)
      assert.ok(await detail.evaluate((el) => el === document.activeElement))
    }
  })

  test('organizer: returning from a detail keeps the filtered favorite list, scroll and original target', async (t) => {
    const { p, connections } = await targetFixture(t, [host('east')])
    const list = Array.from({ length: 62 }, (_, i) => ({ ...command(120 - i, 'docker inspect ' + i, 'east'), favorite: true }))
    await p.route('**/api/events?**', (r) => {
      const q = new URL(r.request().url()).searchParams
      const before = Number(q.get('before')) || Infinity
      return r.fulfill({ json: list.filter((v) => v.id < before).slice(0, 50) })
    })
    await p.route('**/api/events/65', (r) => r.fulfill({ json: list.find((v) => v.id === 65) }))
    await p.route('**/api/events/65/favorite', (r) => r.fulfill({ json: { id: 65, favorite: false } }))
    await action(p, 'commands').click()
    await p.locator('[data-mode=favorites]').click()
    await p.selectOption('#command-target', 'east')
    await p.locator('#command-search').fill('docker')
    await p.locator('.command-summary mark').first().waitFor()
    await action(p, 'commandmore').click()
    const row = p.locator('[data-event="65"]')
    await row.locator('.command-summary').click()
    await row.locator('[data-fill]').click()
    await row.getByRole('button', { name: '确认填入 CloudShell' }).waitFor()
    await row.locator('[data-act=detail]').click()
    await p.locator('#cmdview').waitFor()
    await p.keyboard.press('Escape')
    await row.locator('.command-preview').waitFor()
    assert.equal(await p.inputValue('#command-search'), 'docker')
    assert.equal(await p.inputValue('#command-target'), 'east')
    assert.equal(await p.locator('[data-mode=favorites]').getAttribute('aria-pressed'), 'true')
    assert.equal(await row.locator('[data-fill]').textContent(), '填入 CloudShell')
    assert.equal(await row.locator('#paste-review').count(), 0)
    assert.ok(await row.evaluate((el) => {
      const r = el.getBoundingClientRect(), b = el.parentElement.getBoundingClientRect()
      return r.top >= b.top - 1 && r.bottom <= b.bottom + 1
    }))
    await row.locator('[data-act=detail]').click()
    await p.locator('#cmdview').waitFor()
    await action(p, 'favorite', 65).click()
    await p.locator('dialog .command-star[aria-pressed=false]').waitFor()
    await p.keyboard.press('Escape')
    await p.locator('#command-results').waitFor()
    assert.equal(await row.count(), 0)
    assert.equal(await p.evaluate(() => document.activeElement.closest('[data-event]')?.dataset.event), '64')
    assert.equal(await p.inputValue('#command-search'), 'docker')
    assert.equal(await p.inputValue('#command-target'), 'east')
    await p.keyboard.press('Escape')
    await p.locator('dialog').waitFor({ state: 'hidden' })
    assert.deepEqual(connections, ['cloud'])
  })

  test('organizer: new stars join filtered pages without dropping the preview or its scroll position', async (t) => {
    const { p } = await targetFixture(t, [host('east')])
    const item = (id) => ({ ...command(id, 'docker inspect ' + id, 'east'), favorite: true })
    const list = Array.from({ length: 55 }, (_, i) => item(100 - i))
    const checks = []
    await p.route('**/api/events?**', (r) => {
      const q = new URL(r.request().url()).searchParams
      if (q.has('id')) {
        checks.push([q.get('id'), q.get('target'), q.get('q'), q.get('favorites')])
        return r.fulfill({ json: [item(Number(q.get('id')))] })
      }
      const before = Number(q.get('before')) || Infinity
      return r.fulfill({ json: list.filter((v) => v.id < before).slice(0, 50) })
    })
    await p.route('**/api/events/70', (r) => r.fulfill({ json: item(70) }))
    await action(p, 'commands').click()
    await p.locator('[data-mode=favorites]').click()
    await p.selectOption('#command-target', 'east')
    await p.fill('#command-search', 'docker')
    const row = p.locator('[data-event="70"]')
    await row.locator('.command-summary:has(mark)').click()
    const top = () => row.evaluate((el) => el.getBoundingClientRect().top)
    const start = await top()
    await notifyStar(p, 102)
    await p.locator('[data-event="102"]').waitFor()
    assert.ok(Math.abs(await top() - start) < 2)
    assert.equal(await p.textContent('#command-value'), item(70).detail)
    await action(p, 'commandmore').click()
    await p.locator('[data-event="46"]').waitFor()
    await action(p, 'detail', 70).click()
    await p.locator('#cmdview').waitFor()
    await notifyStar(p, 101)
    await p.keyboard.press('Escape')
    await p.locator('[data-event="101"]').waitFor()
    await notifyStar(p, 103)
    await p.locator('[data-event="103"]').waitFor()
    const ids = await p.locator('.command-row').evaluateAll((rows) => rows.map((v) => Number(v.dataset.event)))
    assert.deepEqual(ids, [103, 102, 101, ...list.map((v) => v.id)])
    assert.deepEqual(checks, [102, 101, 103].map((id) => [String(id), 'east', 'docker', '1']))
    assert.equal(await p.textContent('#command-value'), item(70).detail)
  })

  test('organizer: canceling IME search keeps new favorites and previously loaded pages', async (t) => {
    const { p } = await targetFixture(t, [host('east')])
    const item = (id) => ({ ...command(id, 'echo ' + id, 'east'), favorite: true })
    const reads = []
    await p.route('**/api/events?**', (r) => {
      const q = new URL(r.request().url()).searchParams
      if (!q.has('favorites')) return r.fulfill({ json: [] })
      reads.push([q.get('target'), q.get('q'), q.get('before'), q.get('id')])
      const start = Number(q.get('before') || 101) - 1
      const json = q.has('id') ? [item(Number(q.get('id')))] : Array.from({ length: 50 }, (_, i) => item(start - i))
      return r.fulfill({ json })
    })
    await action(p, 'history', 'east').click()
    await p.selectOption('#kind', 'favorites')
    await action(p, 'more').click()
    await p.locator('#rows .record[data-id="1"]').waitFor()
    const query = p.locator('#query')
    await query.focus()
    await query.dispatchEvent('compositionstart')
    await query.evaluate((el) => {
      el.value = 'fabu'
      el.dispatchEvent(new InputEvent('input', { isComposing: true }))
    })
    await notifyStar(p, 101)
    await query.evaluate((el) => {
      el.value = ''
      el.dispatchEvent(new CompositionEvent('compositionend'))
    })
    await action(p, 'more').waitFor()
    await action(p, 'detail', 101).waitFor()
    assert.equal(await p.locator('#rows .record').count(), 101)
    assert.ok(await query.evaluate((el) => document.activeElement === el))
    assert.deepEqual(reads, [['east', '', null, null], ['east', '', '51', null], ['east', '', null, '101']])
  })

  test('organizer: paged host favorites ignore a late result after a newer unstar', async (t) => {
    const { p } = await targetFixture(t, [host('east')])
    const at = Date.now()
    const item = (id) => ({ ...command(id, 'echo ' + id, 'east'), at, favorite: true })
    const list = Array.from({ length: 54 }, (_, i) => item(100 - i))
    let release
    const hold = new Promise((resolve) => { release = resolve })
    await p.route('**/api/events?**', async (r) => {
      const q = new URL(r.request().url()).searchParams
      if (q.get('target') !== 'east' || !q.has('favorites')) return r.fulfill({ json: [] })
      if (q.has('id')) {
        if (q.get('id') === '101') await hold
        return r.fulfill({ json: [item(Number(q.get('id')))] })
      }
      const before = Number(q.get('before')) || Infinity
      return r.fulfill({ json: list.filter((v) => v.id < before).slice(0, 50) })
    })
    await action(p, 'history', 'east').click()
    await p.selectOption('#kind', 'favorites')
    await action(p, 'more').click()
    await action(p, 'detail', 47).waitFor()
    const focused = action(p, 'favorite', 48)
    await focused.focus()
    const path = /\/api\/events\?.*\bid=101\b/
    const response = p.waitForResponse(path)
    try {
      await Promise.all([p.waitForRequest(path), notifyStar(p, 101)])
      await notifyStar(p, 101, false)
    } finally {
      release()
    }
    await (await response).finished()
    await notifyStar(p, 102)
    await action(p, 'detail', 102).waitFor()
    assert.equal(await action(p, 'detail', 101).count(), 0)
    assert.equal(await p.locator('#rows .record').count(), list.length + 1)
    assert.equal(await p.locator('#rows h2').count(), 1)
    assert.ok(await focused.evaluate((el) => document.activeElement === el))
    await notifyStar(p, 102, false)
    await action(p, 'detail', 102).waitFor({ state: 'detached' })
    assert.ok(await focused.evaluate((el) => document.activeElement === el))
  })

  test('organizer: unstarring commands on both sides of a pending page keeps both removed', async (t) => {
    const { p } = await targetFixture(t, [host('east')])
    let list = Array.from({ length: 54 }, (_, i) => ({
      ...command(100 - i, 'echo ' + (100 - i), 'east'), favorite: true,
    }))
    let release
    const hold = new Promise((resolve) => { release = resolve })
    await p.route('**/api/events?**', async (r) => {
      const q = new URL(r.request().url()).searchParams
      if (!q.has('favorites')) return r.fulfill({ json: [] })
      const before = Number(q.get('before')) || Infinity
      const rows = list.filter((v) => v.id < before).slice(0, 50)
      if (q.has('before')) await hold
      return r.fulfill({ json: rows })
    })
    await action(p, 'history', 'east').click()
    await p.selectOption('#kind', 'favorites')
    try {
      await Promise.all([p.waitForRequest(/\/api\/events\?.*\bbefore=51\b/), action(p, 'more').click()])
      list = list.filter((v) => v.id !== 100 && v.id !== 50)
      await notifyStar(p, 100, false)
      await action(p, 'detail', 100).waitFor({ state: 'detached' })
      await notifyStar(p, 50, false)
    } finally {
      release()
    }
    await action(p, 'detail', 47).waitFor()
    const ids = await p.locator('#rows .record').evaluateAll((rows) => rows.map((r) => Number(r.dataset.id)))
    assert.deepEqual(ids, list.map((v) => v.id))
  })

  test('organizer: a star cannot replace a failed favorites page with a partial list', async (t) => {
    const { p } = await targetFixture(t, [])
    const list = [103, 102].map((id) => ({ ...command(id, 'echo ' + id), favorite: true }))
    let failed = false
    await p.route('**/api/events?**', (r) => {
      const q = new URL(r.request().url()).searchParams
      if (q.has('favorites') && !failed) {
        failed = true
        return r.fulfill({ status: 503, json: { error: '暂时不可用' } })
      }
      return r.fulfill({ json: q.has('id') ? list.slice(0, 1) : list })
    })
    await action(p, 'commands').click()
    await p.locator('[data-mode=favorites]').click()
    await action(p, 'commandretry').waitFor()
    await notifyStar(p, 103)
    await p.locator('[data-event="103"]').waitFor()
    assert.equal(await p.locator('.command-row').count(), 2)
    assert.equal(await p.locator('dialog .error:visible').count(), 0)
  })

  test('organizer: losing a successful star response reconciles the saved flag without repeating the write', async (t) => {
    const { p } = await targetFixture(t, [])
    const item = command(100, 'uptime')
    let writes = 0
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [item] }))
    await p.route('**/api/events/100/favorite', async (r) => {
      writes++
      item.favorite = r.request().postDataJSON().favorite
      await r.abort()
    })
    await action(p, 'commands').click()
    await action(p, 'favorite', '100').click()
    await p.locator('.command-star[aria-pressed=true]').waitFor()
    assert.equal(writes, 1)
    assert.equal(await p.locator('dialog .error:visible').count(), 0)
  })

  test('organizer: an earlier star reply cannot undo a later unstar in another window', async (t) => {
    const { p } = await targetFixture(t, [])
    const response = await p.request.post(url + '/api/tasks', {
      headers: { Origin: url }, data: { target: 'cloud', command: 'echo second-window' }, failOnStatusCode: true,
    })
    const { id } = await response.json()
    const second = await p.context().newPage()
    second.setDefaultTimeout(8000)
    await second.routeWebSocket('**/api/terminal/**', (ws) => ws.send(JSON.stringify({ state: 'open', message: '1' })))
    await second.goto(url)
    await second.locator('.connection.open').waitFor()
    const path = '**/api/events/' + id + '/favorite'
    let release, committed
    const hold = new Promise((resolve) => { release = resolve })
    const saved = new Promise((resolve) => { committed = resolve })
    await p.route(path, async (r) => {
      const result = await r.fetch()
      committed()
      await hold
      await r.fulfill({ response: result })
    })
    await p.evaluate((id) => {
      const bus = new BroadcastChannel('aissh-updates')
      bus.onmessage = ({ data }) => {
        if (data?.type === 'favorite' && data.id === id && !data.favorite) {
          bus.close()
          window.receivedUnstar = true
        }
      }
    }, id)
    try {
      await action(p, 'commands').click()
      await action(p, 'favorite', id).click()
      await saved
      await action(second, 'commands').click()
      const star = action(second, 'favorite', id)
      assert.equal(await star.getAttribute('aria-pressed'), 'true')
      await star.click()
      await p.waitForFunction(() => window.receivedUnstar)
    } finally {
      release()
    }
    await p.locator('[data-act=favorite][data-id="' + id + '"]:not([aria-disabled=true])').waitFor()
    for (const tab of [p, second]) assert.equal(await action(tab, 'favorite', id).getAttribute('aria-pressed'), 'false')
    await second.close()
  })

  test('organizer: holding Enter cannot confirm a paste or forward a return to the terminal', { timeout: 30000 }, async (t) => {
    const received = []
    let finish
    const done = new Promise((resolve) => { finish = resolve })
    const p = await login(t, { direct: false, prepare: async (page) => {
      await page.routeWebSocket('**/api/terminal/**', (ws) => {
        ws.onMessage((data) => {
          if (!Buffer.isBuffer(data)) return
          received.push(data.toString())
          if (data.toString() === 'z') finish()
        })
        ws.send(JSON.stringify({ state: 'open', message: '1' }))
      })
      await page.route('**/api/events?**', (r) => r.fulfill({ json: [
        command(102, 'echo other', 'east'), command(101, 'echo same'),
      ] }))
    } })
    const enter = () => p.keyboard.down('Enter')
    const release = () => p.keyboard.up('Enter')
    const ready = () => p.locator('.xterm-helper-textarea:focus').waitFor()
    const open = async (id) => {
      await action(p, 'commands').click()
      await p.locator('[data-event="' + id + '"] .command-summary').click()
      await p.locator('[data-fill]').focus()
    }
    await open(102)
    await enter()
    await p.locator('[data-fill][data-confirm]').waitFor()
    await enter()
    await release()
    assert.equal(await p.locator('[data-fill][data-confirm]').count(), 1)
    assert.deepEqual(received, [])
    for (const id of [102, 101]) {
      if (id === 101) await open(id)
      await enter()
      await ready()
      await enter()
      await release()
    }
    await p.keyboard.press('Control+k')
    await p.locator('#jump-search').fill('CloudShell')
    await enter()
    await ready()
    await enter()
    await release()
    // A separate press that starts in the terminal still works normally.
    await p.keyboard.press('Enter')
    await p.keyboard.press('z')
    await done
    assert.deepEqual(received, ['echo other', 'echo same', '\r', 'z'])
  })

  test('organizer: closing a connection with history open blocks a stale paste', async (t) => {
    const received = []
    let socket
    const p = await login(t, { direct: false, prepare: async (page) => {
      await page.routeWebSocket('**/api/terminal/**', (ws) => {
        socket = ws
        ws.onMessage((data) => { if (Buffer.isBuffer(data)) received.push(data) })
        ws.send(JSON.stringify({ state: 'open', message: '1' }))
      })
      await page.route('**/api/events?**', (r) => r.fulfill({ json: [command(80, 'do not send', 'east')] }))
    } })
    const offer = await p.evaluateHandle(async () => (await import('/term.js')).pasteDestination())
    await action(p, 'commands').click()
    await p.locator('.command-summary').click()
    await p.locator('[data-fill]').click()
    await p.locator('[data-fill][data-confirm]').waitFor()
    socket.send(Buffer.from('\x1b[?1049heditor'))
    await p.locator('[data-fill]').waitFor({ state: 'detached' })
    assert.equal(await p.locator('#paste-review').count(), 0)
    socket.send(Buffer.from('\x1b[?1049l'))
    await p.locator('[data-fill]:not([data-confirm])').click()
    await p.locator('[data-fill][data-confirm]').focus()
    await socket.close()
    await p.locator('.connection.closed').waitFor()
    assert.equal(await p.locator('[data-fill], #paste-review').count(), 0)
    assert.ok(await p.locator('[data-act=copycode][data-id=command-value]').isVisible())
    assert.equal(await p.locator('#command-value:focus').textContent(), 'do not send')
    // Keep the send-time guard even if an old UI callback is still queued.
    await assert.rejects(offer.evaluate((destination) => destination.paste('do not send')), /请重新选择终端/)
    await offer.dispose()
    assert.deepEqual(received, [])
  })
}
