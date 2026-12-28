const { test } = require('node:test')
const assert = require('node:assert/strict')

module.exports = ({ login, url }) => {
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
      return text
    }
    assert.equal(await g.locator('.clients [aria-pressed=true]').getAttribute('data-id'), 'remote')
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
      assert.ok(register.includes(url + '/mcp') && register.includes('AISSH_MCP_TOKEN'))
      assert.equal(register, await g.locator('.guide-command code').first().textContent())
      assert.ok((await copy('复制给 AI')).includes(register))
    }
    await button('手动配置').click()
    assert.match(await copy('复制给 AI'), /Streamable HTTP.*Bearer/)
    assert.equal(await g.locator('.guide-command').count(), 0)
    await button('本地 MCP').click()
    assert.equal(await button('手动配置').count(), 0)
    assert.match(await copy('复制注册命令'), /aissh-local.*AISSH_PROFILE=.*claude\.json/)
    await button('CLI').click()
    assert.equal(await g.locator('.guide-links a').first().getAttribute('href'), 'https://github.com/cppla/aissh/releases/latest')
    assert.match(await copy('复制安装命令'), /install -m 755 \.\/aissh/)
    assert.ok((await copy('复制登录命令')).includes(url))
    await button('API').click()
    assert.equal(await copy('复制 API 地址'), url + '/api/doctor')
    assert.ok((await copy('复制自检命令')).includes(url + '/api/doctor'))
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
    assert.ok(await p.locator('#content').evaluate((el) => el.scrollWidth <= el.clientWidth + 1))
  })

  test('connection guide on a phone offers manual copy and restores keyboard focus', async (t) => {
    const p = await open(t, { denied: true, viewport: { width: 320, height: 660 }, colorScheme: 'dark' })
    const g = p.locator('.connection-guide')
    const field = g.locator('textarea')
    const ai = g.locator('.guide-ai')
    await ai.click()
    await field.waitFor()
    assert.match(await field.inputValue(), /codex mcp add/)
    assert.ok(await field.evaluate((el) => el.selectionStart === 0 && el.selectionEnd === el.value.length))
    await field.press('Escape')
    assert.ok(await ai.evaluate((el) => el === document.activeElement))
    await g.locator('[data-id=codex]').press('ArrowRight')
    await ai.click()
    await field.waitFor()
    assert.match(await field.inputValue(), /claude mcp add/)
    for (const key of ['api', 'cli', 'local', 'remote', 'manual']) {
      await g.locator('[data-id=' + key + ']').click()
      assert.equal(await field.isVisible(), false)
      assert.equal(await field.inputValue(), '')
      assert.ok(await g.evaluate((node) => node.scrollWidth <= node.clientWidth + 1))
    }
  })
}
