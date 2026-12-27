import { device } from './brand.js'
import { $, i, ib, h, hosts, page, api, currentHost, toast, standalone, sshLabel } from './app.js'
export const tabs = []
let sequence = 0,
  chosen = '',
  observer,
  player
const palettes = {
  light: {
    background: '#ffffff', foreground: '#292b30',
    cursor: '#e9571c', cursorAccent: '#ffffff', selectionBackground: '#ef681c32',
    black: '#16212b', red: '#be3137', green: '#097354', yellow: '#916115',
    blue: '#2559ac', magenta: '#9a4088', cyan: '#056e87', white: '#e0e6ea',
    brightBlack: '#666972', brightRed: '#cf3644', brightGreen: '#007963', brightYellow: '#bf4510',
    brightBlue: '#175fbe', brightMagenta: '#8544b4', brightCyan: '#087688', brightWhite: '#ffffff',
  },
  dark: {
    background: '#101113', foreground: '#e1e2e5',
    cursor: '#ff773d', cursorAccent: '#101113', selectionBackground: '#ff844f54',
    black: '#25262a', red: '#ff8184', green: '#65d5ab', yellow: '#eab96a',
    blue: '#8aafff', magenta: '#dc9dd4', cyan: '#83d9e9', white: '#e2e9ed',
    brightBlack: '#9fa2ab', brightRed: '#ffa0a3', brightGreen: '#75e6bc', brightYellow: '#ff9965',
    brightBlue: '#99c1ff', brightMagenta: '#cfb3ff', brightCyan: '#a1ebfe', brightWhite: '#ffffff',
  },
}
const palette = () => palettes[document.documentElement.dataset.theme]
document.addEventListener('appearancechange', () => {
  for (const t of tabs) t.term.options.theme = palette()
  if (player) player.term.options.theme = palette()
})
export let fontSize = 14
try {
  const saved = Number(localStorage.getItem('font'))
  if (saved >= 12 && saved <= 20) fontSize = saved
} catch {}
const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)')
reducedMotion.addEventListener('change', () => {
  for (const t of tabs) t.term.options.cursorBlink = !reducedMotion.matches
})
function terminal(readOnly = false) {
  return new Terminal({
    fontFamily: '"SFMono-Regular", Menlo, Monaco, Consolas, "Liberation Mono", monospace',
    fontSize: readOnly ? 13 : fontSize,
    theme: palette(),
    minimumContrastRatio: 4.5,
    cursorBlink: !readOnly && !reducedMotion.matches,
    cursorStyle: 'block',
    cursorInactiveStyle: 'none',
    scrollback: 10000,
    allowProposedApi: false,
    disableStdin: readOnly,
    lineHeight: 1.4,
    macOptionIsMeta: true,
  })
}
const current = () => tabs.find((t) => t.uid === chosen)

const remoteOpen = (t) => t?.state === 'open' && t.host.id !== 'cloud' && !t.host.workspace
const probeInterval = 5000
let latencyTimer
function showLatency(t) {
  const el = $('#statusbar .latency')
  if (!el || t !== current()) return
  const ms = t.latency
  el.textContent = ms == null ? '—' : (ms === 0 ? '<1' : ms) + ' ms'
  el.dataset.level = ms == null ? '' : ms >= 250 ? 'high' : ms >= 100 ? 'medium' : 'low'
  el.title = ms === null ? '暂时无法测量延迟' : 'AiSSH 服务端到当前主机的往返延迟'
}
function refreshLatency() {
  clearTimeout(latencyTimer)
  const t = current()
  if (document.hidden || page !== 'terminal' || !remoteOpen(t) || t.socket?.readyState !== 1) return
  const now = Date.now()
  if (!t.nextProbe || now >= t.nextProbe) {
    if (now - t.sampledAt > 2 * probeInterval) {
      t.latency = undefined
      showLatency(t)
    }
    t.socket.send('{"latency":true}')
    t.nextProbe = now + probeInterval
  }
  latencyTimer = setTimeout(refreshLatency, t.nextProbe - now)
}
document.addEventListener('visibilitychange', refreshLatency)

// Queue RIS (ESC c) with the output bytes so pending writes and partial UTF-8 end before reset.
const resetSequence = new Uint8Array([0x1b, 0x63])
// Full-screen programs such as Vim own their Escape key.
export function inAlternateScreen(target) {
  const t = current()
  return t?.node.contains(target) && t.term.buffer.active.type === 'alternate'
}
function status() {
  const t = current(),
    bar = $('#statusbar')
  if (!bar) return
  if (!t) {
    bar.replaceChildren()
    return
  }
  const online = t.state === 'open',
    lost = t.state === 'closed'
  bar.innerHTML = `<span class="connection ${t.state}"><b></b>${online ? '已连接' : lost ? '已断开' : '连接中'}</span>
 <span class="path">${t.host.workspace ? h(t.host.name) + ' · ' + (t.host.workspace.network ? '允许联网' : '网络关闭') : standalone && t.host.id === 'cloud' ? 'CloudShell · ' + h(t.host.user) : h(sshLabel(t.host))}</span>
 ${remoteOpen(t) ? '<span class="latency"></span>' : ''}
 ${lost ? `<button data-act="reconnect" data-id="${t.uid}">${i('RefreshCw', 13)}重新连接</button>` : ''}
 <span class="spacer"></span>${t.record ? `<span class="audit-type" title="${t.tracked ? 'Bash 命令与终端输出' : '当前仅记录终端输出，后台任务始终逐条记录'}">${t.tracked ? 'Bash 命令' : '仅输出'} · ${t.limited ? '回放已满' : '回放'}</span>` : ''}${t.record ? `<button data-act="detail" title="查看终端记录" data-id="${h(t.record)}">${i('FileClock', 14)} 记录 #${h(t.record)}</button>` : ''}
 <span class="size">${t.term.cols} × ${t.term.rows}</span><span class="encoding">UTF-8</span>`
  if (remoteOpen(t)) showLatency(t)
}
function revealTab() {
  $('.tab.active')?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
}
export function layout() {
  const bar = $('#tabs'),
    screens = $('#screens')
  if (!bar) return
  const focus = $('.shell').classList.contains('focus')
  const toggle = $('.focus-mode')
  toggle.innerHTML = i(focus ? 'Minimize' : 'Maximize')
  toggle.title = focus ? '退出专注模式 (Esc)' : '专注模式'
  toggle.setAttribute('aria-label', focus ? '退出专注模式' : '专注模式')
  $('[data-act=clear]').hidden = !tabs.length
  bar.innerHTML = tabs
    .map(
      (t) => `<div class="tab ${chosen === t.uid ? 'active' : ''}">
 <button data-act="activate" aria-pressed="${chosen === t.uid}" data-id="${t.uid}" title="${h(t.host.name)}">${i(t.host.id === 'cloud' || t.host.workspace ? 'Cloud' : 'SquareTerminal', 16)}<span>${h(t.host.name)}</span><b class="dot ${t.state}"></b></button>
 ${ib('X', '关闭终端 · ' + t.host.name, 'closetab', t.uid)}</div>`,
    )
    .join('')
  // A native picker keeps every session reachable on narrow touch screens
  // without exposing another tab's close control at the edge of the strip.
  if (tabs.length > 1) {
    const tab = current()
    const picker = document.createElement('label')
    picker.className = 'tab-picker'
    picker.innerHTML = `<b class="dot ${tab.state}"></b><span>${h(tab.host.name)}</span>
      <small>${tabs.indexOf(tab) + 1}/${tabs.length}</small>${i('ChevronDown', 13)}
      <select aria-label="切换终端"></select>`
    const select = $('select', picker)
    tabs.forEach((t, j) => {
      const state = t.state === 'open' ? '已连接' : t.state === 'closed' ? '已断开' : '连接中'
      select.add(new Option(`${j + 1}. ${t.host.name} · ${state}`, t.uid, false, t === tab))
    })
    select.onchange = () => activate(select.value)
    $('.tab.active', bar).insertBefore(picker, $('.tab.active .ib', bar))
  }
  revealTab()
  $('#no-tab')?.remove()
  if (!tabs.length) {
    const first = !hosts.length
    const hint = first ? '添加 SSH 主机后，即可从浏览器连接。'
      : hosts.some((x) => x.id === 'cloud' || x.workspace)
        ? '选择 CloudShell 工作空间或 SSH 主机。' : '从主机列表中选择要连接的服务器。'
    screens.innerHTML = `<div id="no-tab" class="empty">${device()}
      <h3>${first ? '连接第一台主机' : '打开终端'}</h3><p>${hint}</p>
      <button class="btn primary" data-act="${first ? 'addhost' : 'palette'}">${i('Plus')}${first ? '添加主机' : '新建终端'}</button></div>`
  }
  for (const t of tabs) t.node.hidden = t.uid !== chosen
  currentHost(current()?.host.id || '')
  status()
  refreshLatency()
}
export function fit() {
  requestAnimationFrame(() => {
    const t = current()
    if (!t || page !== 'terminal' || t.node.hidden || !t.node.clientWidth) return
    t.fit.fit()
    status()
    if (t.state === 'open' && !$('#dialog').open && !$('.shell')?.classList.contains('mobile-open'))
      t.term.focus()
  })
}
export function activate(uid) {
  chosen = uid
  layout()
  fit()
}
export function full() {
  $('.shell').classList.toggle('focus')
  layout()
  fit()
}
export function sendSize(size) {
  fontSize = Number(size)
  try {
    localStorage.setItem('font', size)
  } catch {}
  for (const t of tabs) t.term.options.fontSize = fontSize
  fit()
}
export function clearTerminal() {
  const t = current()
  if (t) {
    t.term.clear()
    if (t.state === 'open') t.term.focus()
  }
}
function banner(t) {
  if (t.host.id !== 'cloud' && !t.host.workspace) return
  // Indexed ANSI colors also update scrollback when the user changes themes.
  const accent = '\x1b[38;5;208m',
    muted = '\x1b[90m',
    end = '\x1b[0m'
  t.term.writeln('')
  const label = t.host.workspace ? ' · ' + t.host.name.replace(/[\p{C}\p{Zl}\p{Zp}]/gu, '') : ''
  const system = standalone ? ' · Debian 13' : ''
  const indent = t.term.cols >= 68 ? '   ' : ''
  t.term.writeln(accent + '>_ ' + end + '\x1b[1mAiSSH ' + end + 'CloudShell' + system + label)
  const expires = t.host.workspace?.expires
  const mode = expires
    ? '临时目录 · ' + new Date(expires).toLocaleString('sv-SE') + ' 到期删除'
    : '持久化目录'
  const home = standalone ? '/config/workspaces/' + t.host.id : '/home/shell'
  t.term.writeln(indent + muted + home + ' · ' + mode + end)
  if (t.host.workspace && !t.host.workspace.network)
    t.term.writeln(indent + muted + '此空间未联网，ping 和 SSH 等网络命令不可用。' + end)
  t.term.writeln('')
}
function attach(t) {
  const term = t.term,
    fitAddon = t.fit
  term.options.disableStdin = true
  term.textarea.tabIndex = -1
  fitAddon.fit()
  const { cols, rows } = term
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  const sock = new WebSocket(
    `${scheme}://${location.host}/api/terminal/${encodeURIComponent(t.host.id)}?cols=${cols}&rows=${rows}`,
  )
  t.socket = sock
  sock.binaryType = 'arraybuffer'
  const disconnected = (message) => {
    if (t.socket !== sock || t.state === 'closed') return
    t.state = 'closed'
    term.options.disableStdin = true
    term.textarea.tabIndex = -1
    term.blur()
    term.writeln('\r\n\x1b[33m' + message + '\x1b[0m')
    layout()
  }
  sock.onmessage = (e) => {
    if (t.socket !== sock) return
    if (typeof e.data !== 'string') {
      term.write(new Uint8Array(e.data))
      return
    }
    const msg = JSON.parse(e.data)
    if (msg.state === 'latency') {
      t.latency = Number.isInteger(msg.ms) && msg.ms >= 0 ? msg.ms : null
      t.sampledAt = Date.now()
      showLatency(t)
    } else if (msg.state === 'audit' || msg.state === 'limit') {
      if (msg.state === 'audit') t.tracked = true
      else {
        t.limited = true
        toast(msg.message)
      }
      status()
    } else if (msg.state === 'open') {
      t.state = 'open'
      if (term.cols !== cols || term.rows !== rows)
        sock.send(JSON.stringify({ cols: term.cols, rows: term.rows }))
      term.options.disableStdin = false
      term.textarea.tabIndex = 0
      t.record = msg.message
      banner(t)
      layout()
      if (t === current()) fit()
    } else disconnected(msg.message)
  }
  sock.onclose = () => disconnected('连接已断开，可点击下方重新连接。')
}
export function reconnect(uid) {
  const t = tabs.find((t) => t.uid === uid)
  if (!t) return
  t.socket?.close()
  t.term.write(resetSequence)
  t.state = 'connecting'
  t.latency = undefined
  t.sampledAt = 0
  t.nextProbe = 0
  t.record = null
  t.tracked = false
  t.limited = false
  activate(uid)
  attach(t)
}
export function openTerminal(host) {
  if (tabs.length >= 16) {
    toast('最多同时打开 16 个终端')
    return
  }
  const node = document.createElement('div')
  node.className = 'screen'
  $('#screens').append(node)
  const term = terminal(),
    addon = new FitAddon.FitAddon()
  const t = { uid: String(++sequence), host, node, term, fit: addon, state: 'connecting' }
  term.loadAddon(addon)
  term.open(node)
  term.onData((data) => {
    if (t.socket?.readyState === 1 && t.state === 'open') {
      const raw = new TextEncoder().encode(data)
      for (let k = 0; k < raw.length; k += 32768) t.socket.send(raw.subarray(k, k + 32768))
    }
  })
  term.onResize((size) => {
    if (t.state === 'open' && t.socket?.readyState === 1) t.socket.send(JSON.stringify(size))
    if (current() === t) status()
  })
  tabs.push(t)
  activate(t.uid)
  attach(t)
  if (!observer) {
    // A viewport or sidebar change can hide the selected tab without
    // changing the terminal list. Keep it visible in the scroll strip.
    observer = new ResizeObserver(() => {
      revealTab()
      fit()
    })
    observer.observe($('#screens'))
  }
}
function dispose(t) {
  const sock = t.socket
  t.socket = null
  sock?.close()
  t.term.dispose()
  t.node.remove()
}
export function closeTab(uid) {
  const idx = tabs.findIndex((t) => t.uid === uid)
  if (idx < 0) return
  const [t] = tabs.splice(idx, 1)
  dispose(t)
  if (chosen === uid) chosen = tabs[Math.min(idx, tabs.length - 1)]?.uid || ''
  layout()
  fit()
}
export function disposeAll() {
  clearTimeout(latencyTimer)
  observer?.disconnect()
  observer = null
  disposeReplay()
  chosen = ''
  for (const t of tabs) dispose(t)
  tabs.length = 0
}
export function disposeReplay() {
  if (player) {
    clearTimeout(player.timer)
    player.resize.disconnect()
    player.term?.dispose()
    player = null
  }
}
export async function playRecording(id) {
  const root = $('#player')
  root.innerHTML = '<small>正在读取会话输出…</small>'
  let data
  try {
    data = await api('recordings/' + id)
  } catch (err) {
    if (!root.isConnected) return
    root.replaceChildren()
    throw err
  }
  if (!root.isConnected) return
  if (!data.length) {
    root.innerHTML = '<p class="explain">暂时没有终端输出</p>'
    return
  }
  root.innerHTML = `<div class="replay-actions"><span>终端输出 · 只读</span><button class="btn" id="replay">${i('Play', 15)}回放</button></div><div class="replay"></div>`
  const term = terminal(true),
    fit = new FitAddon.FitAddon()
  const surface = $('.replay', root)
  const resize = new ResizeObserver(() => {
    if (player === p && surface.clientWidth) fit.fit()
  })
  const p = (player = { term, resize })
  term.loadAddon(fit)
  term.open(surface)
  term.textarea.tabIndex = -1
  fit.fit()
  resize.observe(surface)
  const write = (b) => term.write(Uint8Array.from(atob(b.data), (x) => x.charCodeAt(0)))
  for (const frame of data) write(frame)
  const b = $('#replay')
  b.onclick = () => {
    clearTimeout(p.timer)
    term.write(resetSequence)
    let index = 0
    b.innerHTML = i('RotateCcw', 15) + '重新回放'
    function step() {
      if (player !== p) return
      write(data[index])
      index++
      if (index < data.length)
        p.timer = setTimeout(step, Math.max(10, Math.min(1200, data[index].ms - data[index - 1].ms)))
      else b.innerHTML = i('Play', 15) + '回放'
    }
    step()
  }
}
