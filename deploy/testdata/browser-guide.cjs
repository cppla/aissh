const { test } = require('node:test')
const assert = require('node:assert/strict')
const downloads = 'https://github.com/cppla/aissh/releases/latest'
const retiredMCP = /本地\s*MCP|\bstdio\b|aissh-local|AISSH_PROFILE|\.config\/aissh\/(codex|claude)\.json|\baissh["']?\s+mcp\b/

module.exports = ({ login, url }) => {
  const codexRegister = `codex mcp add aissh-remote --bearer-token-env-var=AISSH_MCP_TOKEN --url '${url}/mcp'`

  async function open(t, { denied = false, rows = [], ...options } = {}) {
    const p = await login(t, {
      ...options, direct: false,
      prepare: async (page) => {
        // Everything in this test, including the one-time value, is a UI fixture.
        await page.routeWebSocket('**/api/terminal/**', (ws) => {
          ws.send(JSON.stringify({ state: 'open', message: '1' }))
        })
        await page.route('**/api/tokens', (route) => {
          if (route.request().method() === 'GET') return route.fulfill({ json: rows })
          const row = { ...route.request().postDataJSON(), id: 'fixture-id', expires: Date.now() + 86400000 }
          rows.push(row)
          return route.fulfill({ json: { ...row, token: 'fixture-only' } })
        })
        await page.addInitScript((blocked) => {
          Object.defineProperty(navigator, 'clipboard', {
            value: { async writeText(text) {
              if (blocked) throw Error('clipboard disabled')
              window.copied = text
            } },
          })
        }, denied)
      },
    })
    await p.locator('nav [data-id=tokens]').click()
    await p.locator(rows.length ? '.tokenrow' : '.token-start').first().waitFor()
    return p
  }

  test('connection guide defaults to remote MCP and keeps grant data out of copied instructions', async (t) => {
    const p = await open(t)
    const g = p.locator('.connection-guide')
    const button = (name) => g.getByRole('button', { name, exact: true })
    const copy = async (name) => {
      await p.evaluate(() => { window.copied = null })
      await button(name).click()
      const text = await p.evaluate(() => window.copied)
      assert.ok(text && !text.includes('fixture-'))
      assert.doesNotMatch(text, retiredMCP)
      return text
    }
    const checkMode = async (mode, endpoint) => {
      assert.equal(await g.locator('.clients [aria-pressed=true]').getAttribute('data-id'), mode)
      assert.equal(await g.locator('.guide-address code').textContent(), endpoint)
      assert.equal(await g.locator('.guide-tools').isVisible(), mode === 'remote')
      assert.equal(await g.locator(`a[href="${downloads}"]`).count(), mode === 'cli' ? 1 : 0)
      assert.equal(await button('复制安装命令').count(), mode === 'cli' ? 1 : 0)
      const content = await g.locator('.guide-content').innerText()
      assert.doesNotMatch(content, retiredMCP)
      if (mode !== 'remote') assert.doesNotMatch(content, /mcp add|AISSH_MCP_TOKEN|\/mcp\b/)
      if (mode !== 'cli') assert.doesNotMatch(content, /\.local\/bin|install -m 755/)
      if (mode !== 'api') assert.doesNotMatch(content, /\/api\/doctor/)
    }
    await checkMode('remote', url + '/mcp')
    assert.equal(await copy('复制 MCP 地址'), url + '/mcp')
    const first = await copy('复制给 AI')
    assert.match(first, /list_hosts/)
    assert.doesNotMatch(first, /go install|aissh login/)
    await p.locator('[data-act=newtoken]').click()
    await p.locator('#form [name=name]').fill('fixture-display')
    await p.locator('.checks [value=cloud]').check()
    assert.equal(await p.locator('#form [name=mode]').inputValue(), 'review')
    await p.locator('#form [type=submit]').click()
    await p.getByText('保存访问令牌', { exact: true }).waitFor()
    assert.doesNotMatch(await p.locator('dialog .explain').innerText(), /aissh login/)
    await p.locator('dialog footer [data-act=close]').click()
    await p.locator('.tokenrow').waitFor()
    assert.equal(await copy('复制给 AI'), first)
    for (const tool of ['Codex', 'Claude Code']) {
      await button(tool).click()
      const register = await copy('复制注册命令')
      if (tool === 'Codex') assert.equal(register, codexRegister)
      else assert.match(register, /^claude mcp add --transport http aissh-remote /)
      assert.ok(register.includes(url + '/mcp') && register.includes('AISSH_MCP_TOKEN'))
      assert.equal(register, await g.locator('.guide-command code').first().textContent())
      assert.ok((await copy('复制给 AI')).includes(register))
    }
    await button('手动配置').click()
    await checkMode('remote', url + '/mcp')
    const manual = await copy('复制给 AI')
    assert.match(manual, /Streamable HTTP.*Bearer/)
    assert.doesNotMatch(manual, /mcp add|AISSH_MCP_TOKEN/)
    assert.equal(await g.locator('.guide-command').count(), 0)
    await button('Claude Code').click()
    await button('CLI').click()
    await checkMode('cli', url)
    assert.equal(await g.locator('.guide-links a').first().getAttribute('href'), downloads)
    assert.match(await copy('复制安装命令'), /install -m 755 \.\/aissh/)
    const check = g.locator('.guide-check')
    assert.equal(await check.locator('p').isVisible(), false)
    await check.locator('summary').press('Enter')
    await check.locator('p').filter({ hasText: '保留只读权限' }).waitFor()
    assert.equal(await copy('复制巡检检查命令'), '"$HOME/.local/bin/aissh" inspect -h')
    assert.ok((await copy('复制登录命令')).includes(url))
    const cli = await copy('复制给 AI')
    assert.ok(cli.includes(downloads))
    assert.match(cli, /inspect -h.*未知命令.*升级到 v2\.1\.0/)
    assert.doesNotMatch(cli, /mcp add|AISSH_MCP_TOKEN/)
    await button('API').click()
    await checkMode('api', url + '/api/doctor')
    assert.equal(await check.count(), 0)
    assert.equal(await copy('复制 API 地址'), url + '/api/doctor')
    assert.ok((await copy('复制自检命令')).includes(url + '/api/doctor'))
    const api = await copy('复制给 AI')
    assert.ok(api.includes(url + '/api/doctor'))
    assert.doesNotMatch(api, /releases\/latest|\.local\/bin|mcp add|AISSH_MCP_TOKEN/)
    await g.locator('.clients [data-id=remote]').click()
    await checkMode('remote', url + '/mcp')
    await button('Codex').click()
    assert.equal(await copy('复制给 AI'), first)
    assert.deepEqual(await g.locator('.clients button').evaluateAll(nodes => nodes.map(b => b.dataset.id)), ['remote', 'cli', 'api'])
  })

  test('connection guide can be reached directly below a long grant list', async (t) => {
    const rows = Array.from({ length: 8 }, (_, n) => ({
      id: 'client-' + n, name: 'Client ' + n, hosts: ['cloud'], expires: Date.now() + 86400000,
    }))
    const p = await open(t, { rows, viewport: { width: 320, height: 660 } })
    await p.getByRole('button', { name: '接入指南' }).click()
    const selected = p.locator('.clients [aria-pressed=true]')
    assert.ok(await selected.evaluate((el) => {
      const r = el.getBoundingClientRect()
      return el === document.activeElement && r.top > 0 && r.bottom < innerHeight
    }))
    for (const id of ['cli', 'api', 'remote']) {
      await selected.press('ArrowRight')
      assert.equal(await selected.getAttribute('data-id'), id)
      assert.ok(await selected.evaluate(el => el === document.activeElement))
    }
    assert.ok(await p.locator('#content').evaluate((el) => el.scrollWidth <= el.clientWidth + 1))
  })

  test('connection guide on a phone offers manual copy and restores keyboard focus', async (t) => {
    const p = await open(t, { denied: true, viewport: { width: 320, height: 660 }, colorScheme: 'dark' })
    const g = p.locator('.connection-guide')
    const field = g.locator('textarea')
    const ai = g.locator('.guide-ai')
    const register = g.locator('.guide-command').first()
    assert.equal(await register.locator('code').textContent(), codexRegister)
    await register.getByRole('button', { name: '复制注册命令' }).click()
    await field.waitFor()
    assert.equal(await field.inputValue(), codexRegister)
    await field.press('Escape')
    await ai.click()
    await field.waitFor()
    assert.ok((await field.inputValue()).split('\n').includes(codexRegister))
    assert.ok(await g.evaluate(node => node.scrollWidth <= node.clientWidth + 1))
    assert.ok(await field.evaluate((el) => el.selectionStart === 0 && el.selectionEnd === el.value.length))
    await field.press('Escape')
    assert.ok(await ai.evaluate((el) => el === document.activeElement))
    await g.locator('[data-id=codex]').press('ArrowRight')
    await ai.click()
    await field.waitFor()
    assert.match(await field.inputValue(), /claude mcp add/)
    for (const key of ['api', 'cli', 'remote', 'manual']) {
      await g.locator('[data-id=' + key + ']').click()
      assert.equal(await field.isVisible(), false)
      assert.equal(await field.inputValue(), '')
      assert.ok(await g.evaluate((node) => node.scrollWidth <= node.clientWidth + 1))
      await ai.click()
      await field.waitFor()
      const prompt = await field.inputValue()
      assert.doesNotMatch(prompt, retiredMCP)
      assert.equal(prompt.includes(downloads), key === 'cli')
      assert.equal(prompt.includes(url + '/mcp'), key === 'remote' || key === 'manual')
      assert.equal(prompt.includes(url + '/api/doctor'), key === 'api')
      if (key === 'manual') assert.doesNotMatch(prompt, /mcp add|AISSH_MCP_TOKEN/)
    }
  })
}
