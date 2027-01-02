const { test } = require('node:test')
const assert = require('node:assert/strict')

const ssh = (id) => ({ id, name: id, address: id + '.example', user: 'ops', port: 22 })
const space = { id: 'cs-demo', name: 'db', workspace: { state: 'running', created: Date.now(), cpu: 1, memory: 512 } }

module.exports = ({ targetFixture }) => {
  test('inspection grant identifies same-name targets and keeps copy focus on the same ID', async (t) => {
    const hosts = ['db-east', 'db-west'].map((id) => ({ ...ssh(id), name: '数据库' }))
    const { p } = await targetFixture(t, hosts)
    await p.setViewportSize({ width: 320, height: 568 })
    const grant = { id: 'readonly', name: '巡检', inspect: true, hosts: hosts.map((h) => h.id), expires: Date.now() + 86400000 }
    await p.route('**/api/tokens', (r) => r.fulfill({ json: [grant] }))
    await p.evaluate(() => Object.defineProperty(navigator, 'clipboard', {
      configurable: true, value: { writeText: async (text) => { window.lastCopy = text } },
    }))
    await p.locator('nav [data-id=tokens]').click()
    const summary = p.locator('.grants summary')
    const ids = p.locator('.grants .grant-id code')
    assert.match(await p.locator('.token-name small').innerText(), /令牌 ID/)
    assert.equal(await ids.count(), 0)
    await summary.focus()
    await p.keyboard.press('Enter')
    await ids.first().waitFor()
    assert.match(await p.locator('.grant-id').first().innerText(), /目标 ID/)
    assert.deepEqual(await ids.allTextContents(), ['db-east', 'db-west'])
    const west = p.getByRole('button', { name: '复制目标 ID db-west', exact: true })
    await west.focus()
    await p.keyboard.press('Enter')
    await p.locator('.grant-id [data-copied]').waitFor()
    assert.equal(await p.evaluate(() => window.lastCopy), 'db-west')
    assert.ok(await p.locator('.tokenrow').evaluate((el) => el.scrollWidth <= el.clientWidth))
    grant.hosts.reverse()
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await ids.first().filter({ hasText: 'db-west' }).waitFor()
    assert.ok(await west.evaluate((el) => el === document.activeElement))
    grant.hosts.shift()
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await west.waitFor({ state: 'detached' })
    assert.ok(await summary.evaluate((el) => el === document.activeElement))
    await p.keyboard.press('Space')
    await ids.first().waitFor({ state: 'detached' })
    await summary.click()
    await ids.first().waitFor()
    assert.deepEqual(await ids.allTextContents(), ['db-east'])
    await p.evaluate(() => { navigator.clipboard.writeText = async () => { throw Error('denied') } })
    await p.getByRole('button', { name: '复制目标 ID db-east', exact: true }).click()
    await p.locator('.grant-id .copy-result').filter({ hasText: '请手动复制' }).waitFor()
    assert.equal(await p.evaluate(() => window.getSelection().toString()), 'db-east')
  })

  test('inspection grant stays disabled if the last target disappears during submission', async (t) => {
    const hosts = ['app', 'db'].map(ssh)
    const { p } = await targetFixture(t, hosts)
    const posted = []
    let release
    const hold = new Promise((resolve) => { release = resolve })
    await p.route('**/api/tokens', async (r) => {
      if (r.request().method() === 'GET') return r.fulfill({ json: [] })
      posted.push(r.request().postDataJSON().hosts)
      await hold
      return r.fulfill({ status: 404, json: { error: '目标已移除' } })
    })
    await p.locator('nav [data-id=tokens]').click()
    await p.locator('[data-act=newtoken]').click()
    const form = p.locator('#form')
    const submit = form.locator('[type=submit]')
    await form.locator('[name=name]').fill('监控')
    await form.locator('[name=mode]').selectOption('inspect')
    await form.locator('[value=db]').check()
    const sent = p.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith('/api/tokens'))
    await submit.click()
    await sent
    hosts.pop()
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await form.locator('[value=db]').waitFor({ state: 'detached' })
    assert.ok(await submit.isDisabled())
    release()
    await form.locator('.error').filter({ hasText: '目标已移除' }).waitFor()
    assert.equal(await form.locator('.checks input:checked').count(), 0)
    assert.ok(await submit.isDisabled())
    await form.locator('[value=app]').check()
    assert.ok(await submit.isEnabled())
    assert.deepEqual(posted, [['db']])
  })

  test('grant upgrade: automatic access never inherits targets hidden by a search', async (t) => {
    const { p } = await targetFixture(t, ['app', 'db', 'web', 'api', 'worker', 'storage', 'proxy'].map(ssh))
    const created = []
    await p.route('**/api/tokens', (r) => {
      if (r.request().method() === 'GET') return r.fulfill({ json: [] })
      created.push(r.request().postDataJSON())
      return r.fulfill({ json: { id: 'grant-test', token: 'fixture-only', expires: Date.now() + 86400000 } })
    })
    await p.locator('nav [data-id=tokens]').click()
    await p.locator('[data-act=newtoken]').click()
    const form = p.locator('#form')
    await form.locator('[name=name]').fill('维护')
    await form.locator('[value=db]').check()
    await form.locator('#grant-search').fill('web')
    await form.locator('[value=web]').check()
    assert.match(await form.locator('#targets-count').textContent(), /1 项未显示/)
    await form.locator('[name=mode]').selectOption('auto')
    assert.equal(await form.locator('.checks input:checked').count(), 0)
    assert.equal(await form.locator('#grant-search').inputValue(), '')
    assert.match(await form.locator('#warning').textContent(), /重新选择/)
    const submit = form.getByRole('button', { name: '创建自动执行令牌' })
    assert.ok(await submit.isDisabled())
    await form.locator('[value=web]').check()
    await submit.click()
    await p.locator('dialog .snippet').waitFor()
    assert.deepEqual(created.map((v) => [v.auto, v.hosts]), [[true, ['web']]])
  })

  test('inspection grant keeps only SSH targets, including filtered selections on a narrow screen', async (t) => {
    const hosts = ['db', 'db-backup', 'web', 'worker', 'metrics', 'proxy', 'cache'].map(ssh)
    const { p } = await targetFixture(t, [space, ...hosts])
    await p.emulateMedia({ colorScheme: 'dark' })
    await p.setViewportSize({ width: 320, height: 700 })
    const requests = []
    const result = { id: 'inspection-test', expires: Date.now() + 86400000 }
    await p.route('**/api/tokens', (r) => {
      if (r.request().method() === 'GET')
        return r.fulfill({ json: requests.map((x) => ({ ...x, ...result })) })
      requests.push(r.request().postDataJSON())
      return r.fulfill({ json: { ...result, token: 'fixture-only' } })
    })
    await p.locator('nav [data-id=tokens]').click()
    await p.locator('[data-act=newtoken]').click()
    const mode = p.locator('#form [name=mode]')
    assert.equal(await mode.inputValue(), 'review')
    await p.locator('#form [name=name]').fill('监控')
    for (const id of ['cloud', 'cs-demo', 'web']) await p.locator('.checks [value=' + id + ']').check()
    const search = p.locator('#grant-search')
    await search.fill('proxy')
    await mode.selectOption('inspect')
    assert.equal(await search.inputValue(), '')
    assert.equal(await p.locator('.checks [value=cloud], .checks [value=cs-demo]').count(), 0)
    assert.equal(await p.locator('.checks input:checked').getAttribute('value'), 'web')
    assert.match(await p.locator('#warning').textContent(), /名称.*ID.*不能执行命令.*CloudShell/)
    assert.ok(await p.locator('dialog').evaluate((el) => {
      const button = el.querySelector('[type=submit]').getBoundingClientRect()
      return el.scrollWidth <= el.clientWidth && button.bottom <= el.getBoundingClientRect().bottom
    }))
    // Reaching the end of the list on a small phone must actually reveal the last checkbox.
    await p.setViewportSize({ width: 320, height: 568 })
    assert.ok(await p.locator('.checks').evaluate((el) => {
      el.scrollTop = el.scrollHeight
      const last = el.querySelector('label:last-of-type input')
      const rect = last.getBoundingClientRect()
      return document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2) === last
    }))
    // The workspace with the same name must not cause an ambiguous search.
    await search.fill('db')
    await search.press('Enter')
    assert.equal(await p.locator('.checks input:focus').getAttribute('value'), 'db')
    await p.keyboard.press('Space')
    await p.locator('#form [type=submit]').click()
    await p.locator('dialog .snippet').waitFor()
    assert.equal(requests.length, 1)
    const { request_id, ...body } = requests[0]
    assert.ok(request_id)
    assert.deepEqual(body, { name: '监控', days: 30, inspect: true, auto: false, hosts: ['db', 'web'] })
    assert.match(await p.locator('dialog dl').innerText(), /只读巡检/)
    await p.locator('dialog footer [data-act=close]').click()
    assert.equal(await p.locator('.tokenrow .permission').innerText(), '只读巡检')
    await p.locator('.grants summary').click()
    await p.locator('.grants li').first().waitFor()
    assert.match(await p.locator('.grants').innerText(), /不能执行命令/)
    assert.equal(await p.locator('.grants li').count(), 2)
    assert.ok(await p.locator('.tokenrow').evaluate((el) => el.scrollWidth <= el.clientWidth))
  })

  test('inspection grant drops a preselected workspace and requires a new choice for command access', async (t) => {
    const hosts = [space]
    const { p } = await targetFixture(t, hosts)
    await p.locator('#sidebar [data-act=managespace]').click()
    await p.locator('[data-act=spacetoken]').click()
    const mode = p.locator('#form [name=mode]')
    const submit = p.locator('#form [type=submit]')
    assert.ok(await p.locator('.checks [value=cs-demo]').isChecked())
    await mode.selectOption('inspect')
    assert.equal(await p.locator('.checks input').count(), 0)
    assert.match(await p.locator('.grant-empty').innerText(), /SSH 主机/)
    assert.ok(await submit.isDisabled())
    hosts.push(ssh('web'))
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('.checks [value=web]').check()
    assert.ok(await submit.isEnabled())
    for (const permission of ['auto', 'review']) {
      await mode.selectOption(permission)
      assert.equal(await p.locator('.checks input:checked').count(), 0)
      assert.match(await p.locator('#warning').textContent(), /重新选择/)
      await p.locator('.checks [value=web]').check()
      assert.doesNotMatch(await p.locator('#warning').textContent(), /重新选择/)
      await mode.selectOption('inspect')
      assert.ok(await p.locator('.checks [value=web]').isChecked())
    }
    hosts.pop()
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('#form .error:visible').waitFor()
    assert.ok(await submit.isDisabled())
    assert.equal(await p.locator('.checks input').count(), 0)
  })

  test('inspection grant recovery distinguishes an otherwise identical manual or automatic grant', async (t) => {
    const { p } = await targetFixture(t, [ssh('web')])
    const requests = []
    await p.route('**/api/tokens', (r) => {
      if (r.request().method() === 'GET') return r.fulfill({ json: [] })
      const body = r.request().postDataJSON()
      requests.push(body)
      if (requests.length === 1) return r.abort()
      const expires = Date.now() + 86400000
      return r.fulfill({ json: body.inspect ? { id: 'readonly', expires, replayed: true, revoked: 0 }
        : { id: 'normal', expires, token: 'fixture-only' } })
    })
    await p.locator('nav [data-id=tokens]').click()
    async function create(mode) {
      await p.locator('[data-act=newtoken]').click()
      await p.locator('#form [name=name]').fill('同名授权')
      await p.locator('#form [name=mode]').selectOption(mode)
      await p.locator('.checks [value=web]').check()
      await p.locator('#form [type=submit]').click()
    }
    await create('inspect')
    await p.getByRole('button', { name: '重试原请求' }).waitFor()
    assert.match(await p.locator('dialog dl').textContent(), /只读巡检/)
    await p.keyboard.press('Escape')
    assert.match(await p.locator('.pending-grant').textContent(), /只读巡检/)
    for (const mode of ['review', 'auto']) {
      await create(mode)
      await p.locator('dialog .snippet').waitFor()
      const body = requests.at(-1)
      assert.equal(body.auto, mode === 'auto')
      assert.equal(body.inspect, undefined)
      assert.notEqual(body.request_id, requests[0].request_id)
      await p.keyboard.press('Escape')
    }
    await create('inspect')
    const retry = p.getByRole('button', { name: '重试原请求' })
    await retry.waitFor()
    assert.equal(requests.length, 3)
    await retry.click()
    await p.locator('dialog [data-act=revoke][data-id=readonly]').waitFor()
    assert.deepEqual(requests[3], requests[0])
    assert.equal(await p.locator('dialog .snippet, .pending-grant').count(), 0)
    assert.match(await p.locator('dialog dl').textContent(), /只读巡检/)
  })

  test('inspection audit is named and filterable in both audit and host history', async (t) => {
    const { p } = await targetFixture(t, [ssh('web')])
    const record = { id: 712, kind: 'inspect', target: 'web', label: 'web', actor: '巡检工具', source: 'MCP',
      owner: 'test-grant', at: Date.now(), detail: '读取系统状态', state: 'success' }
    await p.route('**/api/events?**', (r) => {
      const q = new URL(r.request().url()).searchParams
      return r.fulfill({ json: q.get('kind') === 'inspect' ? [record] : [] })
    })
    await p.route('**/api/events/712', (r) => r.fulfill({ json: record }))
    await p.locator('nav [data-id=events]').click()
    for (const target of ['', 'web']) {
      assert.equal(await p.locator('#kind option[value=inspect]').textContent(), '主机巡检')
      const [request] = await Promise.all([
        p.waitForRequest((r) => new URL(r.url()).searchParams.get('kind') === 'inspect'),
        p.locator('#kind').selectOption('inspect'),
      ])
      assert.equal(new URL(request.url()).searchParams.get('target'), target)
      const row = p.locator('#rows .record[data-id="712"]')
      assert.match(await row.textContent(), /主机巡检/)
      await row.click()
      assert.match(await p.locator('#dialog-title').textContent(), /主机巡检.*712/)
      if (!target) await p.locator('dialog [data-act=history]').click()
    }
  })
}
