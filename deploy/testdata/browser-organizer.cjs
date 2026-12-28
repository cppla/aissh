const { test } = require('node:test')
const assert = require('node:assert/strict')

const host = (id) => ({ name: id, id, user: 'ops', address: id + '.example', port: 22, group: 'Oracle' })
const action = (p, name, id) => p.locator('[data-act="' + name + '"]' + (id ? '[data-id="' + id + '"]' : ''))
const command = (id, detail, target = 'cloud') => ({
  id, detail, target, label: target, actor: 'demo', source: 'Web', at: Date.now(), kind: 'command', state: 'success',
})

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
    await p.mouse.click(2, 2)
    await p.getByRole('button', { name: '继续编辑' }).click()
    assert.equal(await note.inputValue(), draft)
    assert.equal(await p.inputValue('#memo-tag'), '生产')
    assert.equal(await p.locator('[name=shareNote]').isChecked(), true)
    assert.equal(await p.locator('#memo-count').textContent(), [...draft].length + ' / 2000')
    // Browsers can make a subsequent native dialog cancellation non-cancelable.
    // Repeated Escape must never count as explicit consent to discard text.
    for (let n = 0; n < 3; n++) {
      await p.keyboard.press('Escape')
      await p.locator('.memo-discard').waitFor()
      await p.keyboard.press('Escape')
      assert.ok(await p.locator('dialog').evaluate((el) => el.open))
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
    let release
    const held = new Promise((resolve) => { release = resolve })
    await p.route('**/api/events?**', async (r) => {
      const q = new URL(r.request().url()).searchParams
      const text = q.get('q')
      queries.push(q)
      if (text === 'old') await held
      const list = [command(100, 'line1\nline2'), command(99, 'token=••••••'), command(98, 'echo\tterminal'),
        command(97, 'echo <tag> & test', 'east'), { ...command(96, 'review'), kind: 'task', state: 'pending' }]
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
    await fill.filter({ hasText: '确认填入 CloudShell' }).waitFor()
    assert.equal(await p.locator('dialog').evaluate((el) => el.scrollWidth > el.clientWidth + 1), false)
    await fill.click()
    assert.deepEqual(await firstKey, ['cloud', 'echo <tag> & test'])
  })

  test('organizer: narrow results show the match inside a long command and keep the host legible', async (t) => {
    const { p } = await targetFixture(t, [])
    const term = '查询日志'
    const text = 'docker compose ' + '备份集群'.repeat(16) + term + ' /srv/app'
    const item = { ...command(101, text, 'us15'), actor: '第一组运维自动化指令服务' }
    await p.route('**/api/events?**', (r) => r.fulfill({ json: [item] }))
    await action(p, 'commands').click()
    await p.locator('#command-search').fill(term)
    await p.locator('.command-summary mark').waitFor()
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
    await row.locator('[data-fill]').filter({ hasText: '确认填入 CloudShell' }).waitFor()
    await row.locator('[data-act=detail]').click()
    await p.locator('#cmdview').waitFor()
    await p.keyboard.press('Escape')
    await row.locator('.command-preview').waitFor()
    assert.equal(await p.inputValue('#command-search'), 'docker')
    assert.equal(await p.inputValue('#command-target'), 'east')
    assert.equal(await p.locator('[data-mode=favorites]').getAttribute('aria-pressed'), 'true')
    assert.equal(await row.locator('[data-fill]').textContent(), '填入 CloudShell')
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

  test('organizer: closing a connection with history open blocks a stale paste', async (t) => {
    const received = []
    let socket
    const p = await login(t, { direct: false, prepare: async (page) => {
      await page.routeWebSocket('**/api/terminal/**', (ws) => {
        socket = ws
        ws.onMessage((data) => { if (Buffer.isBuffer(data)) received.push(data) })
        ws.send(JSON.stringify({ state: 'open', message: '1' }))
      })
      await page.route('**/api/events?**', (r) => r.fulfill({ json: [command(80, 'do not send')] }))
    } })
    await action(p, 'commands').click()
    await p.locator('.command-summary').click()
    await socket.close()
    await p.locator('.connection.closed').waitFor()
    await p.locator('[data-fill]').click()
    await p.locator('dialog .error:visible').waitFor()
    assert.deepEqual(received, [])
  })
}
