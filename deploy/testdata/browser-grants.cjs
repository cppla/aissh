const { test } = require('node:test')
const assert = require('node:assert/strict')

module.exports = ({ login }) => {
  test('grant targets: prefer the complete name and do not focus opaque ID fragments', async (t) => {
    const hiddenID = 'a1Db8xV2UeJ9KeLo'
    const names = ['api', 'db-backup', 'db', 'metrics', 'worker', 'cache']
    const p = await login(t, { direct: false, prepare: (page) =>
      page.route('**/api/hosts', async (r) => {
        const hosts = await (await r.fetch()).json()
        hosts.push(...names.map((name, index) => ({
          id: index ? 'node' + index : hiddenID, name, address: name + '.example.net', user: 'ops', port: 22,
          group: 'cluster', memo: index === 2 ? { tags: ['primary'] } : undefined,
        })))
        await r.fulfill({ json: hosts })
      }) })
    await p.locator('nav [data-id=tokens]').click()
    await p.locator('[data-act=newtoken]').click()
    const filter = p.locator('#grant-search')
    const visible = p.locator('.checks label:visible input')
    const ids = () => visible.evaluateAll((inputs) => inputs.map((x) => x.value))
    await filter.fill('DB')
    await filter.press('Enter')
    assert.equal(await p.locator('.checks input:focus').getAttribute('value'), 'node2')
    assert.deepEqual(await ids(), ['node2', 'node1'])
    await p.keyboard.press('Space')
    await filter.fill(hiddenID)
    assert.deepEqual(await ids(), [hiddenID])
    assert.match(await p.locator('#targets-count').innerText(), /已选 1，.*1 项未显示/)
    assert.match(await p.locator('.checks label:visible').innerText(), new RegExp(hiddenID))
    await filter.fill('#primary')
    assert.deepEqual(await ids(), ['node2'])
    assert.ok(await visible.isChecked())
    assert.doesNotMatch(await p.locator('#targets-count').innerText(), /未显示/)
    await filter.fill('cluster')
    assert.deepEqual(await ids(), [hiddenID, 'node1', 'node2', 'node3', 'node4', 'node5'])
    assert.ok((await p.locator('.checks label:visible').first().textContent()).includes('cluster'))
    names[4] = 'DB'
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('.checks label:has([value=node4])').getByText('DB').first().waitFor()
    await filter.fill('db')
    await filter.press('Enter')
    assert.ok(await filter.evaluate((el) => el === document.activeElement))
    assert.match(await p.locator('#targets-count').innerText(), /请手选/)
    assert.deepEqual(await ids(), ['node2', 'node4', 'node1'])
    assert.equal(await p.locator('.checks input:checked').count(), 1)
  })

  test('grant targets: a live change to another row keeps the focused checkbox in view', async (t) => {
    const hosts = ['api', 'db', 'other', 'aux', 'logs', 'web'].map((id) =>
      ({ id, name: id, address: id + '.example', user: 'ops', port: 22 }))
    const p = await login(t, { direct: false, prepare: (page) =>
      page.route('**/api/hosts', async (r) =>
        r.fulfill({ json: [...await (await r.fetch()).json(), ...hosts] })) })
    await p.setViewportSize({ width: 320, height: 740 })
    await p.locator('nav [data-id=tokens]').click()
    await p.locator('[data-act=newtoken]').click()
    const db = p.locator('.checks input[value=db]')
    await db.focus()
    hosts[0].address = 'long-hostname.'.repeat(16) + 'example.org'
    hosts[0].name = '生产'.repeat(30)
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    const api = p.locator('.checks label:has([value=api])')
    await api.getByText(hosts[0].name).waitFor()
    assert.ok(await db.evaluate((el) => {
      const rect = el.getBoundingClientRect(), bounds = el.closest('.checks').getBoundingClientRect()
      return el === document.activeElement && rect.top >= bounds.top && rect.bottom <= bounds.bottom
    }))
    assert.ok(await api.evaluate((el) => Math.abs(el.querySelector('input').getBoundingClientRect().top -
      el.querySelector('span').getBoundingClientRect().top) < 6))
    await p.keyboard.press('Space')
    assert.equal(await p.locator('.checks input:checked').getAttribute('value'), 'db')
  })

  test('grant recovery survives a lost reply, a failed list read and closing the dialog', async (t) => {
    const p = await login(t, { direct: false })
    const attempts = []
    const name = 'Batch demo'
    const grant = { id: 'batch', name, hosts: ['cloud'], expires: Date.now() + 86400000, revoked: 0 }
    let failRead = false
    await p.route('**/api/tokens', (route) => {
      if (route.request().method() === 'GET') {
        if (failRead) {
          failRead = false
          return route.abort()
        }
        return route.fulfill({ json: attempts.length ? [grant] : [] })
      }
      attempts.push(route.request().postDataJSON())
      if (attempts.length === 1) {
        failRead = true
        return route.abort()
      }
      if (attempts.length === 2) return route.fulfill({ json: { id: grant.id, expires: grant.expires, revoked: 0, replayed: true } })
      return route.fulfill({ status: 400, json: { error: '仅验证新申请' } })
    })
    const create = async () => {
      await p.locator('[data-act=newtoken]').click()
      await p.locator('#form [name=name]').fill(name)
      await p.locator('.checks [value=cloud]').check()
      await p.locator('#form [type=submit]').click()
    }
    const tokens = p.locator('nav [data-id=tokens]')
    await tokens.click()
    await p.locator('.tokenlist .empty').waitFor()
    await create()
    await p.getByText('尚未确认创建结果', { exact: true }).waitFor()
    await p.keyboard.press('Escape')
    await p.locator('.tokenlist [data-act=refreshTokens]').waitFor()
    assert.equal(await p.getByText('还没有访问令牌').count(), 0)
    await p.locator('[data-act=reviewgrant]').click()
    await p.locator('dialog footer [data-act=close]').click()
    await p.locator('nav [data-id=tasks]').click()
    await tokens.click()
    await p.locator('.tokenrow').waitFor()
    await create()
    await p.getByText('尚未确认创建结果', { exact: true }).waitFor()
    assert.equal(attempts.length, 1)
    await p.getByRole('button', { name: '重试原请求' }).click()
    await p.locator('dialog [data-act=revoke]').waitFor()
    assert.equal(await p.locator('[data-act=reviewgrant]').count(), 0)
    assert.equal(attempts.length, 2)
    assert.ok(attempts[0].request_id && attempts[0].request_id === attempts[1].request_id)
    await p.keyboard.press('Escape')
    await create()
    await p.getByText('仅验证新申请').waitFor()
    assert.equal(attempts.length, 3)
    assert.notEqual(attempts[2].request_id, attempts[0].request_id)
  })

  test('grant revocation verifies the original ID after a lost reply without repeating DELETE', async (t) => {
    const p = await login(t, { direct: false })
    const grants = ['alpha', 'beta'].map((id) => ({ id, name: 'Review', hosts: ['cloud'], expires: Date.now() + 86400000 }))
    let deletes = 0, missed = false
    await p.route('**/api/tokens', (r) => {
      if (deletes && !missed) {
        missed = true
        return r.abort()
      }
      return r.fulfill({ json: grants })
    })
    await p.route('**/api/tokens/alpha', (r) => {
      assert.equal(r.request().method(), 'DELETE')
      deletes++
      grants[0].revoked = Date.now()
      return r.abort()
    })
    await p.locator('nav [data-id=tokens]').click()
    const revoke = p.locator('.tokenrow [data-act=revoke]')
    await revoke.first().click()
    await p.locator('#form [type=submit]').click()
    await p.getByRole('button', { name: '重新核对' }).click()
    await p.locator('dialog').waitFor({ state: 'hidden' })
    await p.locator('.tokenrow [data-id=beta]').waitFor()
    assert.equal(await revoke.count(), 1)
    assert.equal(deletes, 1)

    // Another tab already revoked the remaining grant. Its stale button must
    // disappear after checking the list, even when the DELETE returns 404.
    await p.route('**/api/tokens/beta', (r) => {
      deletes++
      grants[1].revoked = Date.now()
      return r.fulfill({ status: 404, json: { error: '找不到有效令牌' } })
    })
    await revoke.click()
    await p.locator('#form [type=submit]').click()
    await p.locator('dialog').waitFor({ state: 'hidden' })
    await p.locator('.tokenlist .empty').waitFor()
    assert.equal(await revoke.count(), 0)
    assert.equal(deletes, 2)
  })

  test('grant list refresh keeps API focus and distinguishes revoke buttons', async (t) => {
    const p = await login(t, { direct: false })
    const rows = ['first', 'second'].map((id) => ({ id, name: 'Review', hosts: ['cloud'], expires: Date.now() + 86400000 }))
    await p.route('**/api/tokens', (r) => r.fulfill({ json: rows }))
    await p.locator('nav [data-id=tokens]').click()
    const apiTab = p.getByRole('button', { name: 'API', exact: true })
    await p.locator('.grants summary').first().click()
    await apiTab.focus()
    await p.keyboard.press('Enter')
    rows[0].name = 'Updated'
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.getByText('Updated', { exact: true }).waitFor()
    assert.equal(await apiTab.evaluate((el) => el === document.activeElement), true)
    assert.equal(await apiTab.getAttribute('aria-pressed'), 'true')
    assert.equal(await p.locator('.grants[open]').count(), 1)
    for (const row of rows)
      assert.equal(await p.getByRole('button', { name: new RegExp('撤销.*' + row.name + '.*' + row.id) }).count(), 1)
  })

  test('grant updates keep the same target list in view and never focus a different revoke button', async (t) => {
    const p = await login(t, { direct: false, viewport: { width: 390, height: 844 } })
    const grant = { name: '维护', hosts: ['cloud'], expires: Date.now() + 86400000 }
    const rows = Array.from({ length: 18 }, (_, k) => ({ ...grant, id: 'grant-' + k }))
    await p.route('**/api/tokens', (r) => r.fulfill({ json: rows }))
    const update = async (name) => {
      rows.unshift({ ...grant, id: 'new-' + name, name })
      await p.evaluate(() => {
        const c = new BroadcastChannel('aissh-updates')
        c.postMessage('tokens')
        c.close()
      })
      await p.getByText(name, { exact: true }).waitFor({ state: 'attached' })
    }
    await p.locator('nav [data-id=tokens]').click()
    const target = p.locator('[data-token=grant-14] summary')
    await target.click()
    await target.focus()
    const y = await target.evaluate((el) => {
      el.scrollIntoView({ block: 'center' })
      return el.getBoundingClientRect().top
    })
    await update('added')
    assert.ok(await target.evaluate((el) => el === document.activeElement && el.parentElement.open))
    assert.ok(Math.abs((await target.boundingBox()).y - y) < 3)
    await p.locator('[data-act=revoke][data-id=grant-14]').focus()
    rows.find((v) => v.id === 'grant-14').revoked = Date.now()
    await update('removed')
    assert.equal(await p.locator('[data-act=revoke]:focus').count(), 0)
    assert.equal(await target.count(), 0)
  })

  test('the open token list marks expiry in place even without workspace management', async (t) => {
    const now = Date.now()
    let reads = 0
    const grant = { id: 'demo', name: '临时授权', hosts: ['cloud'], expires: now + 90000 }
    const p = await login(t, { direct: false, prepare: async (page) => {
      await page.clock.install({ time: now })
      await page.route('**/api/workspaces', r => r.fulfill({ json: { enabled: false, now, items: [] } }))
      await page.route('**/api/tokens', r => {
        reads++
        return r.fulfill({ json: [grant] })
      })
    } })
    await p.locator('nav [data-id=tokens]').click()
    const stamp = p.locator('.token-mode small')
    const toggle = p.locator('.grants summary')
    await toggle.click()
    await toggle.focus()
    assert.match(await stamp.textContent(), /到期/)
    await p.clock.fastForward(100000)
    assert.equal(await stamp.textContent(), '已过期')
    assert.equal(await p.locator('.grants[open]').count(), 1)
    assert.ok(await toggle.evaluate(el => el === document.activeElement))
    assert.equal(reads, 1)
  })

  test('grant picker tracks temporary workspace time without a host change', async (t) => {
    const now = Date.now()
    let offset = 0
    const x = { id: 'cs-demo', name: 'Temporary', workspace: { state: 'running', expires: now + 90000 } }
    const p = await login(t, {
      direct: false,
      prepare: async (page) => {
        await page.route('**/api/hosts', (r) => r.fulfill({ json: [{ id: 'cloud', name: 'CloudShell' }, x] }))
        await page.route('**/api/workspaces', (r) => r.fulfill({ json: { enabled: true, limit: 8, items: [x], now: now + offset } }))
      },
    })
    await p.locator('nav [data-id=tokens]').click()
    await p.locator('[data-act=newtoken]').click()
    const target = p.locator('.checks [value=cs-demo]')
    await target.check()
    await p.locator('.checks [value=cloud]').check()
    await p.locator('.checks').getByText(/剩余 2 分钟/).waitFor()
    offset = 60000
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('.checks').getByText(/剩余 1 分钟/).waitFor()
    assert.equal(await target.isChecked(), true)
    offset = 100000
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await p.locator('.checks').getByText(/已到期/).waitFor()
    assert.equal(await target.isChecked(), false)
    assert.equal(await target.isDisabled(), true)
    assert.equal(await p.locator('.checks [value=cloud]').isChecked(), true)
    assert.match(await p.locator('#targets-count').textContent(), /已选 1/)
    await p.locator('#form .error:visible').waitFor()
  })
}
