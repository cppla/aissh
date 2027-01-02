const { test } = require('node:test')
const assert = require('node:assert/strict')

const host = (id) => ({ id, name: id, user: 'ops', address: id + '.example', port: 22, revision: 'v1' })
const trigger = (p, id) => p.locator(`#hostlist [data-act=hostmenu][data-id="${id}"]`)
const overview = (p) => p.getByRole('dialog', { name: '主机概览' })
async function open(p, id) {
  await trigger(p, id).click()
  await p.getByRole('button', { name: '主机概览' }).click()
  await overview(p).waitFor()
}
const GiB = 2 ** 30
const info = {
  os: 'Debian GNU/Linux 12', arch: 'aarch64', uptime_seconds: 90000, latency_ms: 0,
  cpu_cores: 4, cpu_percent: 0, memory_total: 8 * GiB, memory_available: 3 * GiB, load: [0, .3, 1.12],
  disks: [{ mount: '/', used: 0, total: GiB }, { mount: '/data/<demo>', used: 85 * GiB, total: 100 * GiB }],
  disks_truncated: true,
}

module.exports = ({ targetFixture, login, id }) => {
  test('inspect: approval reads a saved snapshot, without a command or a new collection', async (t) => {
    const task = { id, kind: 'task', inspection: true, state: 'pending', target: 'east', label: 'east',
      owner: 'grant-01', actor: '只读检查', source: 'MCP', at: Date.now(), timeout: 5 }
    let approvals = 0, collections = 0
    const p = await login(t, { viewport: { width: 375, height: 760 }, prepare: async (page) => {
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
      await page.route('**/api/inspect*', (r) => { collections++; return r.abort() })
      await page.route('**/api/tasks/' + id + '/approve', (r) => {
        approvals++
        task.state = 'success'
        task.updated = Date.now()
        task.output = JSON.stringify({ info, target: task.target, state: task.state, collected_at: task.updated })
        return r.fulfill({ json: task })
      })
    } })
    const dialog = p.locator('dialog')
    const unsafeControls = dialog.locator('[data-act=copycode], [data-act=repeat], [data-act=favorite], [name=command]')
    assert.match(await dialog.textContent(), /仅采集系统指标/)
    assert.equal(await unsafeControls.count(), 0)
    await dialog.getByRole('button', { name: '批准巡检' }).click()
    await dialog.locator('.inspect-stamp').waitFor()
    const report = dialog.locator('.inspection-summary')
    assert.match(await report.textContent(), /Debian GNU\/Linux 12/)
    assert.match(await report.textContent(), /\/data\/<demo>/)
    assert.equal(await report.locator('demo').count(), 0)
    assert.ok(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1))
    assert.equal(await unsafeControls.count(), 0)
    assert.equal(approvals, 1)
    assert.equal(collections, 0)
  })

  test('inspect: one SSH host, keyboard, zero readings, disk warning and server cache', async (t) => {
    const { p, connections } = await targetFixture(t, [host('east'), {
      id: 'cs-demo', name: '临时空间', workspace: { state: 'running' },
    }])
    const posts = []
    const at = Date.now()
    await p.route('**/api/inspect*', (r) => {
      posts.push([r.request().method(), new URL(r.request().url()).search, r.request().postDataJSON()])
      return r.fulfill({ json: { results: [
        { target: 'east', state: 'success', collected_at: at, cached: posts.length > 1, info },
      ] } })
    })
    assert.equal(await p.locator('#cloud [data-act=hostmenu], #cloud [data-act=inspect]').count(), 0)
    await trigger(p, 'east').press('Enter')
    await p.keyboard.press('ArrowDown')
    await p.keyboard.press('ArrowDown')
    assert.equal(await p.locator('#host-menu :focus').textContent(), '主机概览')
    assert.deepEqual(posts, [])
    await p.keyboard.press('Enter')
    const panel = overview(p)
    await panel.locator('.inspect-disk[data-level=warning]').waitFor()
    assert.equal(await panel.locator('.inspect-host code').textContent(), 'ops@east.example:22')
    assert.deepEqual(await panel.locator('.inspect-metric strong').allTextContents(), ['0%', '62.5%'])
    assert.equal(await panel.locator('.inspect-disk[data-level=warning] code').textContent(), '/data/<demo>')
    assert.equal(await panel.locator('demo').count(), 0)
    assert.deepEqual(await panel.locator('.inspect-load dd').allTextContents(), ['0.00', '0.30', '1.12'])
    const text = await panel.textContent()
    for (const part of ['SSH 延迟 <1 ms', '已运行 1 天 1 小时', '5 GiB / 8 GiB', '警告', '仅显示部分挂载点'])
      assert.ok(text.includes(part), part)
    const stamp = await panel.locator('footer span').first().textContent()
    await panel.getByRole('button', { name: '刷新' }).click()
    await panel.getByText('已复用 15 秒缓存').waitFor()
    assert.equal(await panel.locator('footer span').first().textContent(), stamp)
    assert.deepEqual(posts, Array(2).fill(['POST', '', { targets: ['east'] }]))
    await p.keyboard.press('Escape')
    await panel.waitFor({ state: 'hidden' })
    assert.ok(await trigger(p, 'east').evaluate((b) => b === document.activeElement))
    assert.deepEqual(connections, ['cloud'])
  })

  test('inspect: expiry changes the timestamp hint without a background SSH request', async (t) => {
    const { p } = await targetFixture(t, [host('east')], () => {})
    let reads = 0
    const sample = { ...info, latency_ms: null, memory_total: 10000, memory_available: 1501,
      disks: [{ mount: '/', total: 10000, used: 9499 }] }
    await p.route('**/api/inspect', (r) => {
      reads++
      return r.fulfill({ json: { results: [{
        target: 'east', state: 'success', collected_at: Date.now(), info: sample,
      }] } })
    })
    await open(p, 'east')
    const panel = overview(p)
    await panel.getByText('15 秒内复用').waitFor()
    assert.match(await panel.locator('.inspect-system').textContent(), /SSH 延迟 —/)
    assert.equal(await panel.locator('.inspect-metric[data-level=warning] strong').textContent(), '85%')
    assert.equal(await panel.locator('.inspect-disk[data-level=critical] progress').getAttribute('aria-valuetext'), '95%')
    await p.clock.fastForward(16000)
    await panel.getByText('可重新采集').waitFor()
    assert.equal(reads, 1)
    await panel.getByRole('button', { name: '刷新' }).click()
    await panel.locator('.inspect-content:not([aria-busy])').waitFor()
    assert.equal(reads, 2)
  })

  test('inspect: errors, mismatched responses, no data, partial readings and retry', async (t) => {
    const { p } = await targetFixture(t, [host('east'), host('west')])
    const answers = [
      { state: 'timeout', message: 'internal detail' },
      { state: 'failed', message: 'internal detail' },
      { target: 'west', info: { os: 'internal detail' } },
      null,
      { info: {} },
      { info: { os: 'Debian', memory_total: GiB, cpu_cores: 1 } },
    ]
    await p.route('**/api/inspect', (r) => {
      const next = answers.shift()
      return next ? r.fulfill({ json: { results: [{ target: 'east', state: 'success', ...next }] } })
        : r.fulfill({ status: 503, json: { error: 'internal detail' } })
    })
    await open(p, 'east')
    const panel = overview(p)
    const retry = panel.getByRole('button', { name: '重试' })
    for (const message of ['巡检超时', '无法读取主机信息', '无法读取主机信息', '无法读取主机信息', '暂无主机数据']) {
      await panel.locator('.inspect-content:not([aria-busy])').waitFor()
      assert.equal(await panel.locator('.inspect-notice strong').textContent(), message)
      assert.doesNotMatch(await panel.textContent(), /internal detail/)
      await (message === '暂无主机数据' ? panel.getByRole('button', { name: '刷新' }) : retry).click()
    }
    await panel.getByText('暂无磁盘数据').waitFor()
    assert.deepEqual(await panel.locator('.inspect-metric strong').allTextContents(), ['—', '—'])
    assert.equal(await panel.locator('progress').count(), 0)
    assert.equal(answers.length, 0)
  })

  test('inspect: explain known failures without echoing the server text or retrying a changed host key', async (t) => {
    const { p } = await targetFixture(t, [host('east')])
    const errors = [
      ['ssh_unreachable', '无法连接 SSH'],
      ['ssh_login_failed', 'SSH 登录失败'],
      ['metrics_unavailable', '无法采集系统指标'],
      ['host_key_mismatch', 'SSH 主机指纹不匹配'],
    ]
    let reads = 0
    await p.route('**/api/inspect', (r) => r.fulfill({ json: { results: [{
      target: 'east', state: 'failed', message: 'internal detail', reason: errors[reads++]?.[0],
    }] } }))
    await open(p, 'east')
    const panel = overview(p)
    const retry = panel.getByRole('button', { name: '重试' })
    for (const [reason, title] of errors) {
      await panel.getByText(title, { exact: true }).waitFor()
      assert.doesNotMatch(await panel.innerText(), /internal detail/)
      if (reason !== 'host_key_mismatch') await retry.press('Enter')
    }
    assert.equal(await retry.count(), 0)
    assert.match(await panel.innerText(), /核实主机身份/)
    assert.ok(await panel.getByRole('button', { name: '关闭' }).evaluate((b) => b === document.activeElement))
    await p.keyboard.press('Enter')
    await panel.waitFor({ state: 'hidden' })
    assert.equal(reads, 4)
  })

  test('inspect: cancel the read on close or host replacement and ignore a delayed reply', async (t) => {
    const east = host('east'), west = host('west')
    const { p, connections } = await targetFixture(t, [east, west])
    // Resolve even a canceled fetch to model a response already buffered by the browser.
    await p.evaluate(() => {
      const original = window.fetch
      window.reads = []
      window.fetch = (input, options) => {
        if (input !== '/api/inspect') return original(input, options)
        const [target] = JSON.parse(options.body).targets
        return new Promise((resolve) => {
          reads.push({ signal: options.signal, finish: () => resolve(Response.json({
            results: [{ target, state: 'success', info: { os: target + ' result' } }],
          })) })
        })
      }
    })
    await open(p, 'east')
    await overview(p).getByText('正在读取主机信息…').waitFor()
    await p.locator('.inspect-refresh').evaluate((b) => b.click())
    assert.equal(await p.evaluate(() => reads.length), 1)
    await p.keyboard.press('Escape')
    await overview(p).waitFor({ state: 'hidden' })
    assert.ok(await p.evaluate(() => reads[0].signal.aborted))
    await open(p, 'west')
    await p.evaluate(() => reads[1].finish())
    await overview(p).getByText('west result').waitFor()
    await p.evaluate(() => reads[0].finish())
    assert.equal(await overview(p).locator('.inspect-system').textContent().then((s) => s.trim()), 'west result')
    await overview(p).getByRole('button', { name: '刷新' }).click()
    west.revision = 'v2'
    west.address = 'other.example'
    await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await overview(p).waitFor({ state: 'hidden' })
    assert.ok(await p.evaluate(() => reads[2].signal.aborted))
    assert.deepEqual(connections, ['cloud'])
  })

  test('inspect: CPU, memory and disk pressure use visible severity labels in the shared summary', async (t) => {
    const { p, connections } = await targetFixture(t, [host('east')])
    const samples = [
      { cpu_percent: 85 }, { memory_total: 100, memory_available: 5 },
      { cpu_percent: 95, memory_total: 100, memory_available: 15 },
      { disks: [849, 850, 950, 1000].map((used) => ({ mount: '/' + used, total: 1000, used })) },
    ]
    const labels = await p.evaluate(async (samples) => {
      const { inspectionSummary } = await import('/inspect.js')
      const box = document.createElement('div')
      return samples.map((info) => {
        box.innerHTML = inspectionSummary(info)
        return [...box.querySelectorAll('.inspect-alert')].map((badge) => [badge.textContent, !!badge.querySelector('svg')])
      })
    }, samples)
    const warn = ['警告', true], severe = ['严重', true]
    assert.deepEqual(labels, [[warn], [severe], [severe, warn], [warn, severe, severe]])
    assert.deepEqual(connections, ['cloud'])
  })

  test('inspect: long host names and mounts fit phone, landscape and desktop', async (t) => {
    const name = '演示节点-' + 'region'.repeat(8)
    const { p } = await targetFixture(t, [{ ...host('east'), name }])
    const mount = '/data/' + 'example'.repeat(16)
    const sample = { ...info, cpu_percent: 95, memory_available: GiB, disks: [{ mount, used: 915, total: 1000 }] }
    await p.route('**/api/inspect', (r) => r.fulfill({ json: {
      results: [{ target: 'east', state: 'success', info: sample, collected_at: Date.now(), cached: true }],
    } }))
    await p.setViewportSize({ width: 320, height: 568 })
    await p.locator('.side-toggle').click()
    await open(p, 'east')
    const panel = overview(p)
    await panel.locator('.inspect-disk').waitFor()
    assert.equal(await panel.locator('.inspect-disk code').textContent(), mount)
    // WebKit needs an explicit tab stop to scroll the report from the keyboard.
    await panel.getByRole('button', { name: '关闭' }).press('Tab')
    const report = panel.getByRole('region', { name: '主机资源' })
    assert.ok(await report.evaluate((el) => el === document.activeElement))
    await p.keyboard.press('PageDown')
    await p.waitForFunction(() => document.querySelector('#inspection .body').scrollTop > 0)
    for (const [width, height, theme] of [[320, 568, 'dark'], [844, 390, 'light'], [1280, 800, 'dark']]) {
      await p.setViewportSize({ width, height })
      await p.emulateMedia({ colorScheme: theme, reducedMotion: 'reduce' })
      await p.waitForFunction((v) => document.documentElement.dataset.theme === v, theme)
      await panel.locator('.inspect-disk progress').scrollIntoViewIfNeeded()
      const layout = await panel.evaluate((dialog) => {
        const bounds = (s) => dialog.querySelector(s).getBoundingClientRect()
        const percent = dialog.querySelector('.inspect-disk strong')
        return {
          overflow: [...dialog.querySelectorAll('.body, .inspect-metric, .inspect-metric h3, .inspect-disk, .inspect-host, footer')]
            .some((el) => el.scrollWidth > el.clientWidth + 1),
          wrapped: percent.clientHeight > parseFloat(getComputedStyle(percent).lineHeight) + 1,
          visible: bounds('.inspect-refresh').top >= 0 && bounds('footer').bottom <= innerHeight + 1 &&
            bounds('.inspect-disk progress').bottom <= bounds('footer').top + 1,
        }
      })
      assert.deepEqual(layout, { overflow: false, wrapped: false, visible: true }, String(width))
    }
    await panel.getByRole('button', { name: '关闭' }).click()
    await panel.waitFor({ state: 'hidden' })
  })
}
