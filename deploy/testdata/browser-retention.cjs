const { test } = require('node:test')
const assert = require('node:assert/strict')

module.exports = ({ login }) => {
  // Keep changes local to each browser context. The mock dates deliberately
  // disagree with the browser's clock so the server must drive confirmation.
  const policy = {
    period: '5y', revision: 'first',
    choices: [
      { value: '30d', label: '30 天', before: '2032-01-06' },
      { value: '5y', label: '5 年', before: '2027-02-05' },
      { value: '10y', label: '10 年', before: '2022-02-05' },
    ],
  }
  const command = (id) => ({
    id, at: Date.now(), kind: 'command', detail: 'sample-' + id, state: 'success',
    target: 'cloud', label: 'CloudShell', actor: 'demo', source: 'Web', favorite: true,
  })
  async function cleanupPoll(p, current, verify) {
    await p.route('**/api/counts*', (r) => {
      const ids = new URL(r.request().url()).searchParams.get('watch')
      if (ids) return verify ? verify(r, JSON.parse(ids)) : r.continue()
      return r.fulfill({ json: { pending: 0, running: 0, cleanup: current() } })
    })
    return () => p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
  }

  test('history retention shows the server default and a reversible selection before confirmation', async (t) => {
    const p = await login(t, { direct: false, viewport: { width: 320, height: 568 } })
    const writes = []
    await p.route('**/api/settings/history', (r) => {
      if (r.request().method() === 'GET') return r.continue()
      writes.push(r.request().method())
      return r.abort()
    })
    await p.locator('[data-act=settings]').click()
    const select = p.getByRole('combobox', { name: '历史记录保留期限' })
    await p.locator('#retention:enabled').waitFor()
    assert.equal(await select.inputValue(), '5y')
    await select.selectOption('30d')
    assert.match(await p.locator('#retention-status').innerText(), /永久删除 \d{4}-\d\d-\d\d/)
    const confirm = p.getByRole('button', { name: '确认缩短' })
    const box = await confirm.boundingBox()
    assert.ok(box.x >= 0 && box.x + box.width <= 320 && box.y >= 0 && box.y + box.height <= 568)
    assert.ok(await p.locator('dialog').evaluate((d) => d.scrollWidth <= d.clientWidth))
    await p.locator('#retention-cancel').click()
    assert.equal(await select.inputValue(), '5y')
    assert.equal(await confirm.isVisible(), false)
    assert.deepEqual(writes, [])
  })

  test('history retention rereads on stale dates and lost replies without replaying a write', async (t) => {
    const p = await login(t, { direct: false, viewport: { width: 844, height: 390 } })
    let current = policy
    const puts = []
    await p.route('**/api/settings/history', (r) => {
      if (r.request().method() === 'GET') return r.fulfill({ json: current })
      puts.push(r.request().postDataJSON())
      if (puts.length === 1) {
        current = { ...policy, period: '10y', revision: 'second' }
        return r.fulfill({ status: 409, json: { error: '过期' } })
      }
      current = { ...policy, period: '30d', revision: 'third' }
      return r.abort()
    })
    await p.locator('[data-act=settings]').click()
    for (const [text, period] of [['请重新选择', '10y'], ['已重新读取', '30d']]) {
      await p.locator('#retention:enabled').selectOption('30d')
      await p.getByText(/永久删除 2032-01-06/).waitFor()
      await p.locator('#retention-apply').click()
      await p.locator('#retention-status').filter({ hasText: text }).waitFor()
      assert.equal(await p.locator('#retention').inputValue(), period)
      assert.equal(await p.locator('#retention-apply').isVisible(), false)
    }
    assert.deepEqual(puts, ['first', 'second'].map((revision) => ({ period: '30d', revision, confirm_before: '2032-01-06' })))
  })

  test('history retention read failure offers only a retry, extending does not send a deletion cutoff', async (t) => {
    const p = await login(t, { direct: false })
    let reads = 0
    const writes = []
    await p.route('**/api/settings/history', (r) => {
      if (r.request().method() === 'GET') return ++reads === 1 ? r.abort() : r.fulfill({ json: policy })
      writes.push([r.request().method(), r.request().postDataJSON()])
      return r.fulfill({ json: { ...policy, period: '10y', revision: 'extended' } })
    })
    await p.locator('[data-act=settings]').click()
    const retry = p.getByRole('button', { name: '重新读取' })
    await retry.waitFor()
    assert.ok(await p.locator('#retention').isDisabled())
    await retry.click()
    await p.locator('#retention:enabled').selectOption('10y')
    await p.locator('#retention-apply').click()
    await p.locator('#retention-status.saved').waitFor()
    assert.equal(await p.locator('#retention').inputValue(), '10y')
    assert.equal(reads, 2)
    assert.deepEqual(writes, [['PUT', { period: '10y', revision: 'first' }]])
  })

  test('history retention retires stale confirmation and reports retry outcomes while open', async (t) => {
    const p = await login(t, { direct: false })
    let current = policy, writes = 0
    await p.route('**/api/settings/history', (r) => {
      if (r.request().method() !== 'GET') writes++
      return r.fulfill({ json: current })
    })
    const poll = await cleanupPoll(p, () => current.cleanup)
    await p.locator('[data-act=settings]').click()
    await p.locator('#retention:enabled').selectOption('30d')
    await p.getByText('从 5 年 缩短至 30 天').waitFor()
    current = { ...policy, period: '10y', revision: 'next', cleanup: { revision: 'next', failed: true, records: 256 } }
    await poll()
    await p.getByText('自动清理未完成，本次已清理 256 条记录。系统将在 1 分钟后重试。').waitFor()
    assert.equal(await p.locator('#retention').inputValue(), '10y')
    assert.equal(await p.locator('#retention-apply').isVisible(), false)
    current.cleanup = { revision: 'next', records: 3, archives: 2 }
    await poll()
    await p.getByText('自动重试完成，本次已清理 3 条记录和 2 份审计归档。').waitFor()
    assert.equal(writes, 0)
  })

  test('history retention verifies multiple pages by ID and retries a failed check without dropping retained rows', async (t) => {
    const p = await login(t, { direct: false })
    const rows = Array.from({ length: 205 }, (_, i) => command(900 - i))
    const removed = [900, 775, 696]
    let cleanup, reads = 0
    const batches = []
    const poll = await cleanupPoll(p, () => cleanup, (r, ids) => {
      batches.push(ids.length)
      if (batches.length === 2) return r.fulfill({ status: 503, json: { error: 'retry' } })
      return r.fulfill({ json: { states: ids.filter((id) => !removed.includes(id)).map((id) => ({ id })) } })
    })
    await p.route('**/api/events?*', (r) => {
      reads++
      const before = Number(new URL(r.request().url()).searchParams.get('before')) || Infinity
      return r.fulfill({ json: rows.filter((v) => v.id < before).slice(0, 50) })
    })
    await p.locator('nav [data-id=events]').click()
    for (let i = 1; i <= 4; i++) {
      await p.locator('#rows .record').nth(i * 50 - 1).waitFor()
      await p.locator('[data-act=more]').click()
    }
    const last = p.locator('#rows .record[data-id="696"]')
    await last.waitFor()
    cleanup = { revision: 'cleaned', pruned: 901 }
    await Promise.all([p.waitForResponse((r) => r.url().includes('counts?watch=') && r.status() === 503), poll()])
    assert.equal(await p.locator('#rows .record').count(), 205)
    await poll()
    await last.waitFor({ state: 'detached' })
    assert.equal(await p.locator('#rows .record').count(), 202)
    assert.deepEqual(batches, [200, 5, 200, 5])
    assert.equal(reads, 5)
    assert.equal(await p.locator('#rows .record').last().getAttribute('data-id'), '697')
  })

  test('history retention distinguishes cleanup from approvals and shows the final audit result in place', async (t) => {
    const p = await login(t, { direct: false })
    const audit = { ...command(702), kind: 'access', state: 'running', owner: 'system', actor: '系统', source: 'AiSSH',
      detail: '按保留期限清理', favorite: false, target: '', label: '' }
    const poll = await cleanupPoll(p, () => null, (r) => r.fulfill({ json: { states: [audit] } }))
    await p.route('**/api/events?*', (r) => {
      const type = new URL(r.request().url()).searchParams.get('kind')
      return r.fulfill({ json: type === 'cleanup' ? [audit] : [] })
    })
    await p.route('**/api/events/702', (r) => r.fulfill({ json: audit }))
    await p.locator('nav [data-id=events]').click()
    await p.locator('#kind').selectOption({ label: '历史清理' })
    const row = p.locator('#rows .record[data-id="702"]')
    await row.locator('.record-meta').filter({ hasText: '历史清理' }).click()
    await p.getByRole('heading', { name: '历史清理 #702' }).waitFor()
    await p.locator('dialog .status.running').waitFor()
    audit.state = 'failed'
    audit.message = '已清理 256 条操作记录和 0 份审计归档，清理未完成，将自动重试'
    await poll()
    await p.getByText(audit.message).waitFor()
    await row.locator('.status.failed').waitFor()
    await p.locator('dialog .status.failed').waitFor()
  })

  test('history retention closes an expired recording and removes its playback controls', async (t) => {
    const p = await login(t, { direct: false })
    const terminal = { ...command(701), kind: 'terminal', detail: '终端回放', favorite: false }
    let cleanup
    const poll = await cleanupPoll(p, () => cleanup, (r) => r.fulfill({ json: { states: [] } }))
    await p.route('**/api/events?*', (r) => r.fulfill({ json: [terminal] }))
    await p.route('**/api/events/701', (r) => r.fulfill({ json: terminal }))
    await p.route('**/api/recordings/701*', (r) => r.fulfill({
      json: [{ ms: 0, data: 'YQ==' }, { ms: 60000, data: 'Yg==' }],
    }))
    await p.locator('nav [data-id=events]').click()
    const row = p.locator('#rows .record[data-id="701"]')
    await row.click()
    await p.locator('#player input[type=range]').focus()
    cleanup = { revision: 'cleaned', pruned: 702 }
    await poll()
    await p.getByText('记录已清理').waitFor()
    assert.equal(await p.locator('#player').count(), 0)
    assert.equal(await row.count(), 0)
    await p.locator('dialog footer [data-act=close]').click()
    assert.equal(await p.locator('dialog').isVisible(), false)
  })

  for (const view of ['preview', 'detail']) {
    test('history retention removes an expired favorite from the open ' + view + ' and its return list', async (t) => {
      const p = await login(t, { direct: false })
      const rows = [command(55), command(54)]
      let cleanup
      const poll = await cleanupPoll(p, () => cleanup, (r) => r.fulfill({ json: { states: [{ id: 54 }] } }))
      await p.route('**/api/events?*', (r) => r.fulfill({ json: rows }))
      await p.route('**/api/events/55', (r) => r.fulfill({ json: rows[0] }))
      await p.locator('[data-act=commands]').click()
      await p.locator('[data-mode=favorites]').click()
      const old = p.locator('[data-event="55"]')
      await old.locator('.command-summary').click()
      await old.locator('[data-use]').waitFor()
      if (view === 'detail') {
        await old.locator('[data-act=detail]').click()
        await p.locator('#cmdview').waitFor()
      }
      cleanup = { revision: 'cleaned', pruned: 56 }
      await poll()
      if (view === 'detail') {
        await p.getByText('记录已清理').waitFor()
        assert.equal(await p.locator('dialog [data-act=copycode]').count(), 0)
        await p.getByRole('button', { name: '返回收藏' }).click()
      }
      await old.waitFor({ state: 'detached' })
      await p.locator('[data-event="54"]').waitFor()
      assert.equal(await p.locator('.command-preview').count(), 0)
    })
  }
}
