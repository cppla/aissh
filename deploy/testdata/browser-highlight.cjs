const { test } = require('node:test')
const assert = require('node:assert/strict')

const rows = '.screen .xterm-rows'
const prompt = 'ops@web-01:/srv/app$ '

async function write(p, data) {
  await p.evaluate(async (data) => {
    const { term } = (await import('/term.js')).tabs[0]
    await new Promise((done) => term.write(data, done))
    await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
  }, data)
}

async function resizeTerminal(p, width, height) {
  const tab = await p.evaluateHandle(async () => (await import('/term.js')).tabs[0])
  const cols = await tab.evaluate((t) => t.term.cols)
  await p.setViewportSize({ width, height })
  await p.waitForFunction(({ tab, width, cols }) => {
    return innerWidth === width && tab.term.cols !== cols && tab.term.cols === tab.fit.proposeDimensions()?.cols
  }, { tab, width, cols })
  await tab.dispose()
}

module.exports = ({ login, targetFixture, id }) => {
  test('highlight: automatic on load and theme changes, preserving echo, selection and ANSI', async (t) => {
    const sent = []
    let socket, connections = 0
    const p = await login(t, { direct: false, colorScheme: 'light', prepare: (page) =>
      page.routeWebSocket('**/api/terminal/**', (ws) => {
        socket = ws
        connections++
        ws.onMessage((data) => {
          if (!Buffer.isBuffer(data)) return
          sent.push(data)
          ws.send(data)
        })
        ws.send(JSON.stringify({ state: 'open', message: '1' }))
        ws.send(Buffer.from('\x1b[2J\x1b[H' + prompt))
      }) })
    const screen = p.locator(rows)
    const host = screen.locator('[data-hl=host]')
    await host.waitFor()
    // xterm replaces the row on theme changes. Read the live elements in
    // one browser turn so a detached marker cannot yield an empty color.
    const colors = () => p.evaluate((selector) => {
      const screen = document.querySelector(selector)
      const preview = document.querySelector('.type-sample [data-hl=host]')
      return {
        host: getComputedStyle(screen.querySelector('[data-hl=host]')).color,
        text: getComputedStyle(screen).color,
        preview: preview && getComputedStyle(preview).color,
      }
    }, rows)
    const light = await colors()
    assert.ok(light.host && light.host !== light.text)
    await p.locator('.screen textarea:focus').waitFor({ state: 'attached' })
    const typed = 'tail -f app.log'
    await p.keyboard.type(typed)
    await screen.locator('[data-hl=flag]').filter({ hasText: '-f' }).waitFor()
    const output = Buffer.from('\r\n09:41:02 \x1b[35mERROR\x1b[0m WARN 中文\r\nSUCCESS')
    const cut = output.indexOf('中') + 1
    for (const part of [output.subarray(0, cut), output.subarray(cut)]) socket.send(part)
    await screen.locator('[data-hl=success]').waitFor()
    assert.equal(await screen.locator('[data-hl=warn]').textContent(), 'WARN')
    assert.equal(await screen.locator('[data-hl=error]').count(), 0)
    const native = screen.locator('.xterm-fg-5')
    assert.equal(await native.textContent(), 'ERROR')
    assert.match(await screen.textContent(), /ERROR WARN 中文/)
    // A program may color only the first or last part of a word.
    await write(p, '\r\n\x1b[36mERR\x1b[0mOR ER\x1b[36mROR\x1b[0m OK')
    assert.equal(await screen.locator('[data-hl=error]').count(), 0)
    assert.deepEqual(await screen.locator('.xterm-fg-6').allTextContents(), ['ERR', 'ROR'])
    assert.equal(await screen.locator('[data-hl=success]').last().textContent(), 'OK')
    const selected = await p.evaluate(async () => {
      const { term } = (await import('/term.js')).tabs[0]
      term.select(0, term.buffer.active.baseY, term.cols)
      return term.getSelection()
    })
    assert.equal(selected, prompt + typed)
    await p.evaluate(async () => (await import('/term.js')).tabs[0].term.clearSelection())
    await p.locator('[data-act=settings]').click()
    assert.equal(await p.locator('dialog [role=switch], dialog input[type=checkbox]').count(), 0)
    await p.locator('dialog [data-appearance]').click()
    assert.equal(await native.textContent(), 'ERROR')
    const dark = await colors()
    assert.ok(dark.host && dark.host !== dark.text)
    assert.notEqual(light.host, dark.host)
    assert.equal(dark.preview, dark.host)
    await p.setViewportSize({ width: 320, height: 700 })
    await p.locator('#size').selectOption('20')
    assert.ok(await p.locator('.type-sample').evaluate((el) => el.scrollWidth <= el.clientWidth))
    assert.equal(connections, 1)
    assert.equal(Buffer.concat(sent).toString(), typed)
    await p.reload()
    await host.filter({ hasText: 'ops@web-01' }).waitFor()
    const restored = await colors()
    assert.equal(restored.host, dark.host)
    assert.notEqual(restored.host, restored.text)
    assert.equal(connections, 2)
    assert.equal(Buffer.concat(sent).toString(), typed)
  })

  test('highlight: long files, wrapped commands and primary or alternate screen applications', async (t) => {
    const { p } = await targetFixture(t, [])
    const screen = p.locator(rows)
    const clear = '\x1b[2J\x1b[H'
    await p.locator('.screen textarea').focus()
    await write(p, clear + prompt + 'echo "open')
    assert.deepEqual(await screen.locator('[data-hl=string]').allTextContents(), ['"open'])
    await write(p, clear + prompt + 'ls -lha\x1b[2D')
    assert.deepEqual(await screen.locator('[data-hl=flag]').allTextContents(), ['-l', 'a'])
    assert.equal(await screen.locator('.xterm-cursor').textContent(), 'h')
    await write(p, clear + prompt + 'cat setup.sh\r\n' + 'echo "job"\r\n'.repeat(65) + prompt)
    assert.ok(await screen.locator('[data-hl=command]').count() > 3)
    await write(p, '\x1b[?1049h' + clear + 'ERROR in an editor')
    assert.match(await screen.textContent(), /in an editor/)
    assert.equal(await screen.locator('[data-hl]').count(), 0)
    await write(p, '\x1b[?1049l')
    assert.ok(await screen.locator('[data-hl=command]').count() > 3)
    await write(p, '\x1b[?1h\x1b=\x1b[?25l' + clear + 'top - 10:10:10\r\nTasks: 212 total\r\nWARN')
    assert.equal(await screen.locator('[data-hl]').count(), 0)
    await write(p, '\x1b[?1l\x1b>\x1b[?25h' + clear + prompt + 'echo "' + '中文'.repeat(40) + '" | grep -i ok')
    assert.equal(await screen.locator('[data-hl=flag]').textContent(), '-i')
    assert.equal((await screen.locator('[data-hl=string]').allTextContents()).join(''), '"' + '中文'.repeat(40) + '"')
    await write(p, '\r\nWARN\r\x1b[KOK')
    assert.equal(await screen.locator('[data-hl=warn]').count(), 0)
    assert.equal(await screen.locator('[data-hl=success]').textContent(), 'OK')
    await write(p, '\r\n09:41:04 [警告] 请求超时\r\n0 failed')
    assert.equal(await screen.locator('[data-hl=warn]').textContent(), '警告')
    assert.equal(await screen.locator('[data-hl=error]').count(), 0)
    // Scroll only the first half of a wrapped command out of the viewport.
    const { cols, height } = await p.evaluate(async () => {
      const { term } = (await import('/term.js')).tabs[0]
      return { cols: term.cols, height: term.rows }
    })
    await write(p, clear + prompt + 'cat /' + 'x'.repeat(cols) + '.sh\r\n' + 'echo "job"\r\n'.repeat(height - 2) + prompt)
    assert.match(await screen.locator('[data-hl=path]').first().textContent(), /^x+\.sh$/)
    assert.equal(await screen.locator('[data-hl=command]').count(), height - 2)
  })

  test('highlight: service, disk, ping and configuration fields follow their own prompts', async (t) => {
    const { p } = await targetFixture(t, [])
    const screen = p.locator(rows)
    const lines = [prompt + 'systemctl status api',
      '     Active: active (running) since Tue 2026-12-29 10:15:08 CST',
      '# cat service.yaml', '  端口: 5432', '# df -hT', '/dev/vdb1 ext4 200G  138G   62G  69% /srv/data',
      '# ping -c 1 edge.example', '64 bytes from 192.0.2.15: icmp_seq=1 ttl=56 time=8.94 ms',
      '1 packets transmitted, 1 received, 0% packet loss',
      'rtt min/avg/max/mdev = 8.893/8.916/8.939/0.023 ms', prompt]
    await write(p, '\x1bc' + lines.join('\r\n'))
    const tokens = (kind) => screen.locator('[data-hl=' + kind + ']').allTextContents()
    assert.deepEqual(await tokens('time'), ['2026-12-29 10:15:08'])
    assert.deepEqual(await tokens('key'), ['Active', '端口', 'avg'])
    assert.deepEqual(await tokens('value'), ['5432', '69%', '8.94 ms', '8.916'])
    assert.deepEqual(await tokens('success'), ['active', '0% packet loss'])
    assert.ok((await tokens('path')).includes('/srv/data'))
  })

  test('highlight: wrapped access logs use the response status and keep native colors', async (t) => {
    const { p } = await targetFixture(t, [])
    await resizeTerminal(p, 390, 844)
    const lines = [
      prompt + 'sudo -u app cat /etc/api.env', 'PORT=8080',
      prompt + 'tail access.log',
      '192.0.2.1 - - [29/Dec/2026:09:40:01 +0800] "GET /?q=ERROR HTTP/1.1" 200 91',
      'HTTP/2 503', 'HTTP/2 \x1b[36m502\x1b[0m', prompt,
    ]
    await write(p, '\x1bc' + lines.join('\r\n'))
    const screen = p.locator(rows)
    const text = (name) => screen.locator('[data-hl=' + name + ']').allTextContents()
    assert.ok((await text('command')).includes('cat'))
    assert.deepEqual(await text('key'), ['PORT'])
    assert.equal((await text('success')).join(''), '200')
    assert.deepEqual(await text('error'), ['503'])
    assert.equal(await screen.locator('.xterm-fg-6').textContent(), '502')
  })

  test('highlight: resizing a live terminal keeps the log line and its selected text', async (t) => {
    const { p } = await targetFixture(t, [])
    const lines = Array.from({ length: 160 }, (_, n) =>
      '@' + n + ': ' + (n === 75 ? 'ERROR 接口超时' : 'INFO 服务正常') + ' /api/' + 'x'.repeat(107))
    await write(p, '\x1bc' + lines.join('\r\n') + '\r\n$ ')
    const line = await p.evaluate(async () => {
      const { term } = (await import('/term.js')).tabs[0]
      const buffer = term.buffer.active
      for (let y = 0; y < buffer.length; y++) {
        if (!buffer.getLine(y).translateToString(true).startsWith('@75:')) continue
        term.scrollToLine(y)
        const box = term.element.querySelector('.xterm-screen').getBoundingClientRect()
        return { x: box.x, y: box.y + box.height / term.rows / 2, cell: box.width / term.cols }
      }
    })
    await p.locator(rows + ' > div').first().locator('[data-hl=error]').waitFor()
    await p.mouse.move(line.x + 5.2 * line.cell, line.y)
    await p.mouse.down()
    await p.mouse.move(line.x + 19 * line.cell, line.y, { steps: 5 })
    await p.mouse.up()
    async function check() {
      await p.locator('.screen .xterm-selection div').first().waitFor()
      const [first, selected] = await p.evaluate(async () => {
        const { term } = (await import('/term.js')).tabs[0]
        const buffer = term.buffer.active
        return [buffer.getLine(buffer.viewportY).translateToString(true), term.getSelection()]
      })
      assert.ok(first.startsWith('@75: ERROR'), first)
      assert.equal(selected, 'ERROR 接口超时')
    }
    await check()
    for (const [width, height] of [[390, 844], [844, 390], [1200, 700]]) {
      await resizeTerminal(p, width, height)
      await check()
    }
    await p.locator('[data-act=settings]').click()
    await p.locator('#size').selectOption('20')
    await p.keyboard.press('Escape')
    await check()
  })

  test('terminal: repeated reflow keeps the same cell visible while a log is still growing', async (t) => {
    const { p } = await targetFixture(t, [])
    const cols = await p.evaluate(async () => (await import('/term.js')).tabs[0].term.cols)
    const first = p.locator(rows + ' > div').first()
    for (const trim of [false, true]) {
      await write(p, '\x1bc' + 'x'.repeat(cols * 16) + '@' + 'y'.repeat(1400) + '\r\nend'.repeat(50))
      await p.evaluate(async (trim) => {
        const { term } = (await import('/term.js')).tabs[0]
        if (trim) term.options.scrollback = 80
        term.scrollToLine(16)
        if (trim) term.select(0, 16, 7)
      }, trim)
      await first.filter({ hasText: /^@/ }).waitFor()
      for (const width of [1190, 1030, 390, 925, 1280]) {
        await resizeTerminal(p, width, 720)
        // Output also fires a scroll event. A trimmed prefix can change the
        // final column of @, but it should still be in the first visible row.
        await write(p, '\r\nnext')
        assert.match(await first.textContent(), !trim && width === 1280 ? /^@/ : /@/)
        if (trim) {
          const [partial, selected] = await p.evaluate(async () => {
            const { term } = (await import('/term.js')).tabs[0]
            return [term.buffer.active.getLine(0).isWrapped, term.getSelection()]
          })
          if (width === 390) assert.ok(partial)
          assert.equal(selected, '@yyyyyy')
        }
      }
    }
  })

  test('highlight: trimmed scrollback never transfers a selection to another log entry', async (t) => {
    const { p } = await targetFixture(t, [])
    await p.evaluate(async () => { (await import('/term.js')).tabs[0].term.options.scrollback = 360 })
    const lines = Array.from({ length: 300 }, (_, n) => String(n).padStart(3, '0') + ' ERROR ' + 'x'.repeat(84))
    for (const y of [265, 2]) {
      await write(p, '\x1bc' + lines.join('\r\n') + '\r\n$ ')
      assert.equal(await p.evaluate(async (y) => {
        const { term } = (await import('/term.js')).tabs[0]
        term.scrollToLine(y)
        term.select(4, y, 5)
        return term.getSelection()
      }, y), 'ERROR')
      for (const [w, h] of [[320, 568], [844, 390], [1280, 720]]) {
        await resizeTerminal(p, w, h)
        const [top, first, selected] = await p.evaluate(async () => {
          const { term } = (await import('/term.js')).tabs[0]
          const buffer = term.buffer.active
          return [buffer.viewportY, buffer.getLine(buffer.viewportY).translateToString(true), term.getSelection()]
        })
        if (y === 265) assert.match(first, /^265 ERROR/)
        else assert.equal(top, 0, `trimmed log at ${w}×${h}`)
        assert.equal(selected, y === 265 ? 'ERROR' : '')
      }
    }
  })

  test('terminal: return to bottom follows new output without sending input', async (t) => {
    const { p, firstKey } = await targetFixture(t, [])
    const bottom = p.getByRole('button', { name: '回到底部' })
    await write(p, '\x1bc' + 'app log\r\n'.repeat(150) + 'last')
    assert.equal(await bottom.count(), 0)
    await p.evaluate(async () => (await import('/term.js')).tabs[0].term.scrollLines(-90))
    await bottom.waitFor()
    await write(p, '\x1b[?1049hfull screen')
    assert.equal(await bottom.count(), 0)
    await write(p, '\x1b[?1049l\r\nnew output')
    await bottom.click()
    await write(p, '\r\nnew tail')
    assert.equal(await bottom.count(), 0)
    assert.match(await p.locator(rows).textContent(), /new tail/)
    assert.equal(await p.locator('.screen textarea:focus').count(), 1)
    await p.keyboard.press('x')
    assert.deepEqual(await firstKey, ['cloud', 'x'])
  })

  test('highlight: seeking a recording rebuilds colors from the original split frames', async (t) => {
    const p = await login(t, { direct: false })
    const chunks = [prompt + 'cat app.yaml\r\nport: 8080', '\r\n' + prompt + 'tail app.log\r\nER', 'ROR network']
    const times = [0, 1200, 1210]
    await p.route('**/api/recordings/*', (r) => r.fulfill({ json: chunks.map((text, i) =>
      ({ ms: times[i], data: Buffer.from(text).toString('base64') })) }))
    await p.locator('#statusbar [data-act=detail]').click()
    const error = p.locator('#player [data-hl=error]')
    await error.waitFor()
    assert.equal(await error.textContent(), 'ERROR')
    assert.equal(await p.locator('#player [data-hl=key]').textContent(), 'port')
    const progress = p.locator('#player input[type=range]')
    const end = await p.locator('.replay-time').textContent()
    await progress.press('ArrowLeft')
    // A backward seek queues a reset before it repaints the target frame.
    // The empty reset screen also has no ERROR, so wait for the actual text.
    await p.locator('#player .xterm-rows').filter({ hasText: /ER\s*$/ }).waitFor()
    assert.equal(await error.count(), 0)
    assert.notEqual(await p.locator('.replay-time').textContent(), end)
    assert.match(await progress.getAttribute('aria-valuetext'), /第 2 帧，共 3 帧/)
    await progress.press('ArrowRight')
    await error.waitFor()
    assert.equal(await p.locator('.replay-time').textContent(), end)
    await progress.press('ArrowDown')
    assert.equal(await progress.inputValue(), '1200')
    await progress.press('ArrowUp')
    assert.equal(await progress.inputValue(), '1210')
    await p.keyboard.press('Escape')
    await p.locator('#player').waitFor({ state: 'detached' })
  })

  test('highlight: rotating a task log follows the tail or holds a selected error in place', async (t) => {
    const task = { id, kind: 'task', state: 'failed', at: 1, actor: 'demo', target: 'cloud', detail: 'tail app.log',
      output: Array.from({ length: 160 }, (_, n) =>
        '09:40:01 ' + (n === 76 ? 'ERROR' : 'INFO') + ' GET /v1/orders/' + n + ' ' + 'x'.repeat(42)).join('\n') }
    const p = await login(t, { prepare: async (page) => {
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{events,tasks}/' + id, (r) => r.fulfill({ json: task }))
    } })
    const output = p.locator('#output')
    const frame = () => p.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))))
    const resize = async (width, height) => {
      await p.setViewportSize({ width, height })
      await frame()
    }
    await output.locator('[data-hl=error]').waitFor()
    await resize(390, 844)
    assert.ok(await output.evaluate((el) => el.scrollHeight - el.scrollTop - el.clientHeight < 2))
    await resize(1240, 720)
    await output.evaluate((el) => {
      const error = el.querySelector('[data-hl=error]')
      el.scrollTop += error.getBoundingClientRect().top - el.getBoundingClientRect().top - 45
      getSelection().selectAllChildren(error)
    })
    await frame()
    for (const [w, h] of [[320, 700], [844, 390], [1240, 720]]) {
      await resize(w, h)
      const [text, offset] = await output.evaluate((el) => [getSelection().toString(),
        el.querySelector('[data-hl=error]').getBoundingClientRect().top - el.getBoundingClientRect().top])
      assert.equal(text, 'ERROR')
      assert.ok(Math.abs(offset - 45) < 2, 'selected row at ' + offset + 'px')
    }
  })

  test('highlight: live task updates preserve a selected log excerpt only while its text matches', async (t) => {
    const task = { id, kind: 'task', state: 'running', at: 1, actor: 'demo', target: 'cloud', detail: 'tail app.log',
      output: '09:30:00 INFO started\n'.repeat(80) + '09:40:01 WARN 服务繁忙\n' }
    const p = await login(t, { prepare: async (page) => {
      await page.clock.install()
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{events,tasks}/' + id, (r) => r.fulfill({ json: task }))
    } })
    const output = p.locator('#output')
    const select = () => output.evaluate((el) => {
      const warn = el.querySelector('[data-hl=warn]')
      const last = warn.nextSibling
      const first = warn.previousElementSibling
      getSelection().setBaseAndExtent(last, 5, first.firstChild, 0)
      return el.scrollTop
    })
    const read = () => output.evaluate((el) => [getSelection().toString(), el.scrollTop])
    const update = async (tail) => {
      task.output += tail + '\n'
      await p.clock.fastForward(1600)
      await output.filter({ hasText: tail }).waitFor()
    }
    const excerpt = '09:40:01 WARN 服务繁忙'
    const top = await select()
    assert.ok(top > 0)
    assert.deepEqual(await read(), [excerpt, top])
    await update('09:40:02 INFO retry')
    assert.deepEqual(await read(), [excerpt, top])
    task.output = task.output.replace('服务繁忙', '重新连接')
    await update('09:40:03 INFO waiting')
    assert.equal((await read())[0], '')
    await select()
    task.state = 'success'
    await update('09:40:04 SUCCESS ready')
    assert.deepEqual(await read(), ['09:40:01 WARN 重新连接', top])
  })

  test('highlight: select all stays in the focused code block, even as a task finishes', async (t) => {
    const task = { id, kind: 'task', state: 'running', at: 1, actor: 'demo', target: 'cloud', source: 'Web',
      detail: 'tail -n 80 /srv/app.log', output: '09:40:01 INFO 处理中\n'.repeat(80) + '09:40:02 WARN 等待重试\n' }
    const p = await login(t, { prepare: async (page) => {
      await page.clock.install()
      await page.addInitScript(() => Object.defineProperty(navigator, 'clipboard', {
        value: { writeText: async () => { throw Error('denied') } },
      }))
      await page.route(/\/api\/(tasks|events)\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
    } })
    const select = async (selector, key, text) => {
      await p.locator(selector).click({ position: { x: 33, y: 20 } })
      await p.keyboard.press(key)
      assert.equal(await p.evaluate(() => getSelection().getRangeAt(0).toString()), text)
    }
    await select('#cmdview', 'Control+a', task.detail)
    const excerpt = task.output
    await select('#output', 'Meta+a', excerpt)
    task.output += '09:40:04 SUCCESS 完成\n'
    task.state = 'success'
    await p.clock.fastForward(1600)
    await p.locator('dialog .status.success').waitFor()
    assert.equal(await p.evaluate(() => document.activeElement.id), 'output')
    assert.equal(await p.evaluate(() => getSelection().getRangeAt(0).toString()), excerpt)
    await p.keyboard.press('Escape')
    await p.locator('nav [data-id=terminal]').click()
    await p.locator('[data-act=commands]').click()
    await p.locator('.command-summary').click()
    await select('#command-value', 'Control+a', task.detail)
    await p.evaluate(() => getSelection().removeAllRanges())
    await p.locator('.command-actions [data-act=copycode]').click()
    await p.locator('.command-actions [role=status]').filter({ hasText: '手动复制' }).waitFor()
    assert.equal(await p.evaluate(() => getSelection().getRangeAt(0).toString()), task.detail)
    const search = p.locator('#command-search')
    await search.fill('tail')
    await search.press('ControlOrMeta+a')
    assert.deepEqual(await search.evaluate((el) => [el.selectionStart, el.selectionEnd]), [0, 4])
  })

  test('highlight: a denied second copy clears the check and selects only its log', async (t) => {
    const task = { id, kind: 'task', state: 'running', at: 1, actor: 'demo', target: 'cloud', source: 'Web',
      label: 'CloudShell', ip: '127.0.0.1', timeout: 60,
      detail: 'cat /srv/app.log', output: '09:40:01 INFO 开始\n'.repeat(70) + '09:40:03 ERROR 超时\n' }
    const p = await login(t, { viewport: { width: 320, height: 568 }, prepare: async (page) => {
      await page.clock.install()
      await page.addInitScript(() => Object.defineProperty(navigator, 'clipboard', {
        value: { writeText: async (text) => {
          if (window.deny) throw Error('disabled')
          window.copied = text
        } },
      }))
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
    } })
    const copy = p.getByRole('button', { name: '复制执行输出' })
    const heading = p.locator('.log-heading').filter({ has: copy })
    const log = p.locator('#output')
    const top = await log.evaluate((el) => {
      el.scrollTop = 280
      return el.scrollTop
    })
    const icon = await copy.innerHTML()
    await copy.press('Enter')
    await heading.getByText('已复制').waitFor()
    assert.equal(await p.evaluate(() => window.copied), task.output)
    await p.evaluate(() => { window.deny = true })
    await copy.press('Enter')
    await heading.getByText(/手动复制/).waitFor()
    assert.equal(await copy.innerHTML(), icon)
    assert.equal(await p.evaluate(() => getSelection().getRangeAt(0).toString()), task.output)
    assert.equal(await log.evaluate((el) => el.scrollTop), top)
    assert.ok(await heading.evaluate((el) => el.scrollWidth <= el.clientWidth))
    const command = p.getByRole('button', { name: '复制命令' })
    await command.press('Enter')
    await p.locator('.log-heading').filter({ has: command }).getByText(/手动复制/).waitFor()
    assert.equal(await p.evaluate(() => getSelection().getRangeAt(0).toString()), task.detail)
    await copy.focus()
    task.state = 'success'
    await p.clock.fastForward(1600)
    await p.locator('dialog .status.success').waitFor()
    assert.ok(await copy.evaluate((el) => document.activeElement === el))
    assert.equal(await log.evaluate((el) => el.scrollTop), top)
    // In landscape the copy button can fit just above the edge of the
    // dialog while the entire selection is out of sight.
    await p.setViewportSize({ width: 568, height: 320 })
    const inner = await log.evaluate((el) => {
      el.closest('dialog').scrollTop = 0
      return el.scrollTop
    })
    await copy.click()
    await heading.getByText(/手动复制/).waitFor()
    assert.ok(await log.evaluate((el) => {
      const panel = el.closest('dialog').getBoundingClientRect()
      const box = el.getBoundingClientRect()
      const style = getComputedStyle(el)
      const visible = Math.min(panel.bottom, box.bottom) - Math.max(panel.top, box.top)
      return visible >= parseFloat(style.paddingTop) + 2 * parseFloat(style.lineHeight)
    }), 'at least two lines of selected text should be in view')
    assert.equal(await log.evaluate((el) => el.scrollTop), inner)
  })

  test('highlight: a slow clipboard result respects a newer copy or manual selection', async (t) => {
    const task = { id, kind: 'task', state: 'success', at: 1, actor: 'demo', target: 'cloud', source: 'Web',
      detail: 'cat app.log', output: '09:40:03 ERROR 超时\n' }
    const p = await login(t, { prepare: async (page) => {
      await page.addInitScript(() => Object.defineProperty(navigator, 'clipboard', {
        value: { writeText: (text) => text.startsWith('cat') ? Promise.resolve() :
          new Promise((_, reject) => { window.refuse = () => reject(Error('denied')) }) },
      }))
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
    } })
    const copy = p.getByRole('button', { name: '复制执行输出' })
    const refuse = async () => {
      await p.evaluate(() => window.refuse())
      await p.locator('[data-id=output][data-act=copycode]:not([aria-disabled])').waitFor()
    }
    await copy.click()
    await p.getByRole('button', { name: '复制命令' }).click()
    await refuse()
    assert.equal(await p.locator('.log-heading [role=status]').first().textContent(), '已复制')
    assert.equal(await p.getByText(/手动复制/).count(), 0)
    await copy.click()
    await p.locator('#output [data-hl=error]').evaluate((el) => getSelection().selectAllChildren(el))
    await refuse()
    assert.equal(await p.evaluate(() => getSelection().toString()), 'ERROR')
  })

  test('highlight: a growing log flags omissions outside the copied text and retires a stale checkmark', async (t) => {
    const task = { id, kind: 'task', state: 'running', at: 1, actor: 'demo', target: 'cloud',
      detail: 'tail app.log', output: 'first\n' }
    const p = await login(t, { viewport: { width: 320, height: 568 }, prepare: async (page) => {
      await page.clock.install()
      await page.clock.pauseAt(new Date(await page.evaluate(() => Date.now()) + 500))
      await page.addInitScript(() => Object.defineProperty(navigator, 'clipboard', {
        value: { writeText: async (text) => { window.copied = text } },
      }))
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
    } })
    const copy = p.getByRole('button', { name: '复制执行输出' })
    const notice = p.getByText('中段已省略')
    await copy.click()
    await p.locator('.log-heading [data-copied]').waitFor()
    assert.equal(await notice.isVisible(), false)
    task.output += '\n[中间输出已省略，保留开头和结尾各 512 KiB]\nlast\n'
    task.middle_omitted = true
    await p.clock.fastForward(1500)
    await notice.waitFor()
    assert.equal(await copy.getAttribute('data-copied'), null)
    assert.equal(await copy.getAttribute('aria-describedby'), await notice.getAttribute('id'))
    await copy.click()
    await p.locator('.log-heading [data-copied]').waitFor()
    assert.equal(await p.evaluate(() => window.copied), task.output)
    assert.equal(await p.locator('#output').textContent(), task.output)
  })

  test('highlight: a delayed copy distinguishes the requested output from newer log lines', async (t) => {
    const task = { id, kind: 'task', state: 'running', at: 1, actor: 'demo', target: 'cloud', source: 'Web',
      detail: 'tail app.log', output: 'first' }
    const p = await login(t, { viewport: { width: 320, height: 568 }, prepare: async (page) => {
      await page.clock.install()
      await page.addInitScript(() => Object.defineProperty(navigator, 'clipboard', {
        value: { writeText: (text) => new Promise((resolve, reject) => {
          window.finishCopy = (ok) => {
            if (!ok) return reject(Error('denied'))
            window.copied = text
            resolve()
          }
        }) },
      }))
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
    } })
    const copy = p.getByRole('button', { name: '复制执行输出' })
    const heading = p.locator('.log-heading').filter({ has: copy })
    for (const ok of [true, false]) {
      const original = task.output
      await copy.click()
      task.output += ok ? '\nsecond' : '\nthird'
      await p.clock.fastForward(1600)
      await p.locator('#output').filter({ hasText: task.output }).waitFor()
      await p.evaluate((ok) => window.finishCopy(ok), ok)
      await heading.getByText(ok ? /已复制.*更新/ : /更新.*重试/).waitFor()
      assert.equal(await p.evaluate(() => getSelection().isCollapsed), true)
      assert.ok(await heading.evaluate((el) => el.scrollWidth <= el.clientWidth))
      if (ok) assert.equal(await p.evaluate(() => window.copied), original)
    }
  })

  test('highlight: task detail and command favorites preserve raw, copyable text', async (t) => {
    const detail = 'printf "%s" "<b>中文 & data</b>" | grep -i data'
    const output = '09:42:10 WARN <em>slow</em>\r\n' + '09:42:14 INFO ok\n'.repeat(4000) + 'ERROR timeout\n'
    const task = { id, kind: 'task', state: 'success', detail, output, favorite: true, actor: 'demo',
      at: Date.now(), target: 'cloud', source: 'Web' }
    const p = await login(t, { prepare: async (page) => {
      await page.addInitScript(() => Object.defineProperty(navigator, 'clipboard', {
        value: { writeText: async (text) => { window.copied = text } },
      }))
      await page.route(/\/api\/tasks\?/, (r) => r.fulfill({ json: [task] }))
      await page.route('**/api/{tasks,events}/' + id, (r) => r.fulfill({ json: task }))
      await page.route('**/api/events?**', (r) => r.fulfill({ json: [task] }))
    } })
    assert.equal(await p.locator('#cmdview [data-hl=flag]').textContent(), '-i')
    assert.equal(await p.locator('#output [data-hl=warn]').textContent(), 'WARN')
    assert.equal(await p.locator('#output [data-hl=error]').textContent(), 'ERROR')
    assert.ok(await p.locator('#output [data-hl]').count() <= 2048)
    assert.equal(await p.locator('#output em, #cmdview b:not([data-hl])').count(), 0)
    for (const [name, text] of [['cmdview', detail], ['output', output]]) {
      await p.locator('dialog [data-act=copycode][data-id=' + name + ']').click()
      assert.ok(await p.evaluate((text) => window.copied === text, text))
    }
    await p.keyboard.press('Escape')
    await p.locator('nav [data-id=terminal]').click()
    await p.locator('[data-act=commands]').click()
    await p.locator('[data-mode=favorites]').click()
    await p.locator('.command-summary').click()
    assert.equal(await p.locator('#command-value').textContent(), detail)
    assert.equal(await p.locator('#command-value [data-hl=flag]').textContent(), '-i')
  })
}
