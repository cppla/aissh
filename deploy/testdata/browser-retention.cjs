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
}
