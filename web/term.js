import { tr } from './i18n.js'
import { serviceText } from './server-text.js'
import { device } from './brand.js'
import { hostUsage, metricsBar, renderMetrics } from './metrics.js'
import { TerminalHighlight } from './highlight.js'
import { $, i, ib, h, hosts, page, api, currentHost, toast, standalone, sshLabel, tabName, tabCaption, targetDetail, ready } from './app.js'
export const tabs = []
let sequence = 0,
  chosen = '',
  inputNotice = '',
  focusRequest,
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
  if (player?.term) player.term.options.theme = palette()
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

// A tab exposed by a passive close is visible but was never chosen as
// the destination for a new command, including a background task.
export function selectedTerminalTarget() {
  return inputNotice ? '' : current()?.host.id || ''
}

// Bind the offer to the exact session visible when history was opened.
// A reconnect can keep the same tab and host ID but replace the socket.
export function pasteDestination() {
  const tab = current()
  const socket = tab?.socket
  const name = tab?.host.name
  const available = () => tab && tab === current() && tab.host.name === name && page === 'terminal' && !inputNotice &&
    !$('.shell.mobile-open') && tab.state === 'open' && tab.socket === socket && socket?.readyState === 1 &&
    tab.term.buffer.active.type !== 'alternate'
  if (!available()) return
  return {
    id: tab.host.id, name, available,
    endpoint: tab.host.workspace ? tab.host.id : tab.host.id === 'cloud' ? '' : sshLabel(tab.host),
    paste(text) {
      if (!available()) throw Error(tr('终端已切换、断开或正在使用全屏程序。请重新选择终端。'))
      if (!singleLine(text)) throw Error(tr('只能填入完整的单行命令。'))
      tab.term.paste(text)
    },
  }
}
export function singleLine(text) {
  return !!text?.trim() && !text.includes('••••••') && !/[\p{C}\p{Zl}\p{Zp}]/u.test(text)
}

// Tab must not silently enter a fallback terminal, even if its socket
// finishes opening after the selected terminal has disappeared.
function syncTabStop(t) {
  t.term.textarea.tabIndex = t.uid === chosen && !inputNotice && t.state === 'open' ? 0 : -1
}

const remoteOpen = (t) => t?.state === 'open' && t.host.id !== 'cloud' && !t.host.workspace
// Command input, a reconnect or a full-screen application invalidates the
// prompt shown in a batch draft. Nothing arms a persistent broadcast mode.
function batchChanged() {
  $('#batch-work')?.dispatchEvent(new Event('targetschange'))
}
function stopBatch(t) {
  t.prompt = ''
  t.batchWait?.finish()
}

// The server consumes the exact Bash prompt ticket and probes Readline
// before forwarding the line. A missing acknowledgment is never retried.
export function sendTerminalLine({ tab, socket, prompt, binding }, command) {
  if (!prompt || tab.prompt !== prompt || tab.batchWait || !tabs.includes(tab) ||
      !remoteOpen(tab) || tab.socket !== socket || socket.readyState !== 1 ||
      tab.connection !== binding.connection || tab.host.id !== binding.target || !tab.tracked ||
      tab.term.buffer.active.type !== 'normal' || Number(tab.record) !== binding.terminal)
    return { state: 'blocked', message: tr('终端已变化，未发送。') }
  tab.prompt = ''
  return new Promise((resolve) => {
    const timer = setTimeout(() => finish(), 8000)
    function finish(reply) {
      clearTimeout(timer)
      delete tab.batchWait
      resolve(!reply ? { state: 'unknown', message: tr('未收到确认，请先核对原终端，切勿直接重发。') }
        : reply.message ? { state: 'blocked', message: serviceText(reply.message) } : { state: 'sent' })
      batchChanged()
    }
    tab.batchWait = { prompt, finish }
    try {
      socket.send(JSON.stringify({ batch: { ...binding, prompt, command } }))
    } catch {
      finish()
    }
  })
}

const probeInterval = 5000
let metricsTimer, probeSequence = 0
function showMetrics(t) {
  const bar = $('#statusbar .ssh-metrics')
  if (bar && t === current()) renderMetrics(bar, t.latency, t.stats)
}
// Keep the per-socket rate limit, but invalidate both replies on a tab change.
function clearMetrics(t) {
  t.latency = t.stats = undefined
  t.pendingProbe = t.pendingStats = 0
  if (t === current()) {
    clearTimeout(metricsTimer)
    showMetrics(t)
  }
}
function refreshMetrics() {
  clearTimeout(metricsTimer)
  const t = current()
  if (!remoteOpen(t)) return
  if (document.hidden || page !== 'terminal' || t.socket?.readyState !== 1) return clearMetrics(t)
  const now = Date.now()
  if (!t.nextProbe || now >= t.nextProbe) {
    // A suspended browser can miss a whole interval without a visibility event.
    const stale = t.nextProbe && now - t.nextProbe >= probeInterval
    if (t.pendingProbe || (t.latency != null && stale)) t.latency = null
    if (t.pendingStats || (t.stats && stale)) t.stats = null
    showMetrics(t)
    t.pendingStats = t.pendingProbe = ++probeSequence
    t.socket.send(JSON.stringify({ latency: true, stats: true, probe: t.pendingProbe }))
    t.nextProbe = now + probeInterval
  }
  metricsTimer = setTimeout(refreshMetrics, t.nextProbe - now)
}
document.addEventListener('visibilitychange', refreshMetrics)

// Queue RIS (ESC c) with the output bytes so pending writes and partial UTF-8 end before reset.
const resetSequence = new Uint8Array([0x1b, 0x63])
// Full-screen programs such as Vim own their Escape key.
export function inAlternateScreen(target) {
  const t = current()
  return t?.node.contains(target) && t.term.buffer.active.type === 'alternate'
}
function updateScrollButton(t) {
  if (chosen !== t.uid || t.state !== 'open') return
  const buffer = t.term.buffer.active
  const hide = buffer.type !== 'normal' || buffer.viewportY >= buffer.baseY
  const button = document.getElementById('to-bottom')
  if (button && button.hidden !== hide) button.hidden = hide
}
export function scrollBottom(uid) {
  const t = current()
  if (t?.uid === uid && t.state === 'open' && t.term.buffer.active.type === 'normal')
    t.term.scrollToBottom()
}
function terminalPath(host) {
  if (host.workspace) return host.name + ' · ' + (host.workspace.network ? tr('允许联网') : tr('网络关闭'))
  if (host.id === 'cloud') return standalone ? 'CloudShell · ' + host.user : sshLabel(host)
  return targetDetail(host)
}
function status() {
  const t = current(),
    bar = $('#statusbar')
  if (!bar) return
  if (!t) {
    bar.replaceChildren()
    return
  }
  const focused = $('button:focus', bar)?.dataset
  const online = t.state === 'open',
    lost = t.state === 'closed'
  const destination = terminalPath(t.host)
  bar.innerHTML = `<span class="connection ${t.state}"><b></b>${online ? tr('已连接') : lost ? tr('已断开') : tr('连接中')}</span>
 <span class="path" title="${h(destination)}">${h(destination)}</span>
 ${remoteOpen(t) ? metricsBar() : ''}
 ${lost && ready(t.host) ? `<button data-act="reconnect" data-id="${t.uid}" aria-description="${h(disconnectReason(t.reason))}">${i('RefreshCw', 13)}${tr('重新连接')}</button>` : ''}
 <span class="spacer"></span>
 ${online ? `<button id="to-bottom" data-act="bottom" data-id="${t.uid}" title="${tr('回到底部')}" aria-label="${tr('回到底部')}" hidden>${i('ChevronsDown', 16)}<span>${tr('回到底部')}</span></button>` : ''}
 ${t.record ? `<span class="audit-type" title="${t.tracked ? tr('Bash 命令与终端输出') : tr('当前仅记录终端输出，后台任务始终逐条记录')}">${t.tracked ? tr('Bash 命令') : tr('仅输出')} · ${t.limited ? tr('回放已满') : tr('回放')}</span>` : ''}${t.record ? `<button data-act="detail" title="${tr('查看终端记录')}" data-id="${h(t.record)}">${i('FileClock', 14)} ${tr('记录 #{0}', h(t.record))}</button>` : ''}
 <span class="size">${t.term.cols} × ${t.term.rows}</span><span class="encoding">UTF-8</span>`
  if (remoteOpen(t)) showMetrics(t)
  if (online) {
    // Keep existing terminal focus on mouse clicks, without focusing a
    // passive tab or opening the on-screen keyboard on touch devices.
    $('#to-bottom', bar).onmousedown = (e) => e.preventDefault()
    updateScrollButton(t)
  }
  if (focused) {
    const button = $('button[data-act="' + focused.act + '"]', bar)
    if (button?.dataset.id === focused.id) button.focus({ preventScroll: true })
  }
}
const compactTabs = matchMedia('(max-width: 665px)')
function revealTab() {
  const bar = $('#tabs')
  const active = $('.tab.active')
  if (!active) return
  // Reuse the native session picker when desktop tabs overflow. Measure
  // the strip without it so that growing the window hides it again.
  const picker = $('.tab-picker')
  bar.classList.remove('paged')
  if (picker) {
    if (compactTabs.matches) {
      picker.hidden = false
      if (!active.contains(picker)) active.insertBefore(picker, $('.ib', active))
    } else {
      if (bar.contains(picker)) bar.after(picker)
      picker.hidden = true
      if (bar.scrollWidth > bar.clientWidth) {
        picker.hidden = false
        // Keep whole tabs in view, including their own close buttons.
        bar.style.setProperty('--slots', Math.max(1, Math.min(tabs.length, Math.floor(bar.clientWidth / 142))))
        bar.classList.add('paged')
      }
    }
  }
  active.scrollIntoView({ block: 'nearest', inline: 'nearest' })
}
const tabTitle = (host) =>
  host.id === 'cloud' || host.workspace ? tabName(host) : host.name + ' · ' + targetDetail(host)
function labelTerminal(t) {
  t.term.textarea.setAttribute('aria-label', tr('终端输入 · {0}', tabTitle(t.host)))
  if (t.state === 'connecting') {
    const overlay = $('.connecting-overlay span', t.node)
    if (overlay) overlay.textContent = tr('正在连接 {0}…', t.host.name)
  }
}
const tabLabel = (t, j) => {
  const state = t.state === 'open' ? tr('已连接') : t.state === 'closed' ? tr('已断开') : tr('连接中')
  return `${j + 1}. ${tabTitle(t.host)} · ${state}`
}
// A background socket opening or closing shouldn't replace a focused tab
// or dismiss the native picker while the user is choosing a session.
function connectionChanged(t) {
  batchChanged()
  $('.connecting-overlay', t.node)?.remove()
  const button = $('#tabs [data-act=activate][data-id="' + t.uid + '"]')
  const select = $('.tab-picker select')
  const index = tabs.indexOf(t)
  if (button) {
    $('.dot', button).className = 'dot ' + t.state
    button.setAttribute('aria-label', tabLabel(t, index))
  }
  if (select && index >= 0) select.options[index].text = tabLabel(t, index)
  currentHost(current()?.host.id || '')
  $('#jump-search')?.dispatchEvent(new Event('targetschange'))
  if (current() !== t) return
  $('#command-results')?.dispatchEvent(new Event('terminalchange'))
  const marker = $('.tab-picker .dot')
  if (marker) marker.className = 'dot ' + t.state
  status()
  refreshMetrics()
}
export function layout() {
  const bar = $('#tabs'),
    screens = $('#screens')
  if (!bar) return
  const focus = $('.shell').classList.contains('focus')
  const toggle = $('.focus-mode')
  toggle.innerHTML = i(focus ? 'Minimize' : 'Maximize')
  toggle.title = focus ? tr('退出专注模式 (Esc)') : tr('专注模式')
  toggle.setAttribute('aria-label', focus ? tr('退出专注模式') : tr('专注模式'))
  toggle.setAttribute('aria-pressed', focus)
  $('[data-act=clear]').hidden = !tabs.length
  const focused = $('button:focus', bar)?.dataset
  const picking = $('.tab-picker select:focus')
  $('.tabbar > .tab-picker')?.remove()
  bar.innerHTML = tabs
    .map(
      (t, j) => `<div class="tab ${chosen === t.uid ? 'active' : ''}">
 <button data-act="activate" aria-pressed="${chosen === t.uid}" aria-label="${h(tabLabel(t, j))}" data-id="${t.uid}" title="${h(tabTitle(t.host))}">${i(t.host.id === 'cloud' || t.host.workspace ? 'Cloud' : 'SquareTerminal', 16)}${tabCaption(t.host)}<b class="dot ${t.state}"></b></button>
 ${ib('X', tr('关闭终端 ') + (j + 1) + ' · ' + tabName(t.host), 'closetab', t.uid)}</div>`,
    )
    .join('')
  // A native picker keeps every session reachable on narrow touch screens
  // without exposing another tab's close control at the edge of the strip.
  if (tabs.length > 1) {
    const tab = current()
    const picker = document.createElement('label')
    picker.className = 'tab-picker'
    picker.title = tr('切换终端')
    picker.innerHTML = `<b class="dot ${tab.state}"></b>${tabCaption(tab.host)}
      <small>${tabs.indexOf(tab) + 1}/${tabs.length}</small>${i('ChevronDown', 13)}
      <select aria-label="${tr('切换终端')}"></select>`
    const select = $('select', picker)
    tabs.forEach((t, j) => select.add(new Option(tabLabel(t, j), t.uid, false, t === tab)))
    // Let touch users explicitly reselect the visible fallback, too.
    if (inputNotice) select.selectedIndex = -1
    select.onchange = () => activate(select.value)
    $('.tab.active', bar).insertBefore(picker, $('.tab.active .ib', bar))
  }
  revealTab()
  // A host update in another window should not reset keyboard navigation.
  if (focused) {
    const button = $(`button[data-act="${focused.act}"][data-id="${focused.id}"]`, bar)
    button?.focus({ preventScroll: true })
  }
  if (picking) $('.tab-picker select')?.focus({ preventScroll: true })
  $('#no-tab')?.remove()
  if (!tabs.length) {
    const first = !hosts.length
    const hint = first ? tr('添加 SSH 主机后，即可从浏览器连接。')
      : hosts.some((x) => x.id === 'cloud' || x.workspace)
        ? tr('选择 CloudShell 工作空间或 SSH 主机。') : tr('从主机列表中选择要连接的服务器。')
    screens.innerHTML = `<div id="no-tab" class="empty">${device()}
      <h3>${first ? tr('连接第一台主机') : tr('打开终端')}</h3><p>${hint}</p>
      <button class="btn primary" data-act="${first ? 'addhost' : 'palette'}">${i('Plus')}${first ? tr('添加主机') : tr('新建终端')}</button></div>`
  }
  for (const t of tabs) {
    t.node.hidden = t.uid !== chosen
    labelTerminal(t)
    syncTabStop(t)
  }
  currentHost(current()?.host.id || '')
  status()
  refreshMetrics()
  batchChanged()
}
// A landscape keyboard can leave less room than the PTY's minimum three rows.
function keepCursorVisible(t) {
  const el = t.term.element
  if (!el || !t.node.clientHeight) return
  const row = el.clientHeight / t.term.rows
  const top = el.offsetTop + t.term.buffer.active.cursorY * row
  t.node.scrollTop = Math.max(top + row - t.node.clientHeight, Math.min(top, t.node.scrollTop))
}
// Stay inside terminal.go's PTY limits. Out-of-range sizes fall back to 100×28.
function fitTerminal(t) {
  const size = t.fit.proposeDimensions()
  if (!size || !Number.isFinite(size.cols) || !Number.isFinite(size.rows)) return
  const cols = Math.min(500, Math.max(10, size.cols))
  const rows = Math.min(200, Math.max(3, size.rows))
  if (cols !== t.term.cols || rows !== t.term.rows) {
    const view = captureTerminalView(t)
    t.term.resize(cols, rows)
    if (view) restoreTerminalView(t, view)
  }
  if (size.rows < 3) {
    t.followCursor ??= t.term.onRender(() => keepCursorVisible(t))
    keepCursorVisible(t)
  } else if (t.followCursor) {
    t.followCursor.dispose()
    t.followCursor = null
    t.node.scrollTop = 0
  }
}
// Reflow and reconnect notifications are passive. Only an explicit visit to
// this terminal may move keyboard input into it, even if opening takes time.
export function fit(focus = false) {
  const t = current()
  if (!t) return
  if (focus && inputNotice) toast(inputNoticeText())
  else if (focus) focusRequest = { tab: t, from: document.activeElement }
  requestAnimationFrame(() => {
    if (t !== current() || page !== 'terminal' || t.node.hidden || !t.node.clientWidth) return
    fitTerminal(t)
    if (focusRequest?.tab !== t || t.state === 'connecting') return
    const { from } = focusRequest
    focusRequest = null
    if ($('#dialog').open || $('.shell')?.classList.contains('mobile-open') ||
        (document.activeElement !== from && document.activeElement !== document.body)) return
    if (t.state === 'open') t.term.focus()
    else $('#statusbar [data-act=reconnect]')?.focus({ preventScroll: true })
  })
}
export function pauseInput() {
  focusRequest = null
  current()?.term.blur()
}
export function leaveTerminal() {
  pauseInput()
  const t = current()
  if (remoteOpen(t)) clearMetrics(t)
}
function disconnectReason(reason) {
  return reason ? serviceText(reason) : tr('连接已断开，可点击下方重新连接。')
}
function inputNoticeText() {
  return tr('{0} 已关闭，请选中终端后继续输入', inputNotice)
}
function clearInputNotice() {
  if (!inputNotice) return
  const notice = $('#toast')
  if (notice.textContent === inputNoticeText()) notice.classList.remove('visible')
  inputNotice = ''
}
export function activate(uid) {
  // Closing Quick Connect restores focus to the old textarea. Hiding it
  // only blurs it on the next frame, so release input before switching.
  if (chosen !== uid) leaveTerminal()
  chosen = uid
  clearInputNotice()
  layout()
  fit(true)
}
export function full() {
  $('.shell').classList.toggle('focus')
  layout()
  fit(true)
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
    t.term.clearSelection()
    t.term.clear()
    if (t.state === 'open') fit(true)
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
    ? tr('临时目录 · ') + new Date(expires).toLocaleString('sv-SE') + tr(' 到期删除')
    : tr('持久化目录')
  const home = standalone ? '/config/workspaces/' + t.host.id : '/home/shell'
  t.term.writeln(indent + muted + home + ' · ' + mode + end)
  if (t.host.workspace && !t.host.workspace.network)
    t.term.writeln(indent + muted + tr('此空间未联网，ping 和 SSH 等网络命令不可用。') + end)
  t.term.writeln('')
}
function attach(t) {
  const term = t.term
  term.options.disableStdin = true
  syncTabStop(t)
  fitTerminal(t)
  const { cols, rows } = term
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  t.node.insertAdjacentHTML('beforeend', `<div class="connecting-overlay" role="status">
    ${i('LoaderCircle', 18)}<span></span></div>`)
  labelTerminal(t)
  const sock = new WebSocket(
    `${scheme}://${location.host}/api/terminal/${encodeURIComponent(t.host.id)}?cols=${cols}&rows=${rows}`,
  )
  t.socket = sock
  sock.binaryType = 'arraybuffer'
  const disconnected = (message) => {
    if (t.socket !== sock || t.state === 'closed') return
    t.state = 'closed'
    stopBatch(t)
    t.reason = message
    term.options.disableStdin = true
    syncTabStop(t)
    term.blur()
    term.writeln('\r\n\x1b[33m' + disconnectReason(message) + '\x1b[0m')
    connectionChanged(t)
  }
  sock.onmessage = (e) => {
    if (t.socket !== sock) return
    if (typeof e.data !== 'string') {
      term.write(new Uint8Array(e.data))
      return
    }
    const msg = JSON.parse(e.data)
    if (msg.state === 'prompt') {
      t.prompt = msg.message
      batchChanged()
    } else if (msg.state === 'batch') {
      if (t.batchWait?.prompt === msg.prompt) t.batchWait?.finish(msg)
    } else if (msg.state === 'latency' || msg.state === 'stats') {
      // Each part can arrive first, time out, or be unavailable independently.
      const pending = msg.state === 'latency' ? 'pendingProbe' : 'pendingStats'
      if (!t[pending] || msg.probe !== t[pending] || Date.now() >= t.nextProbe ||
          t !== current() || !remoteOpen(t) || document.hidden || page !== 'terminal') return
      t[pending] = 0
      if (msg.state === 'latency') t.latency = Number.isInteger(msg.ms) && msg.ms >= 0 ? msg.ms : null
      else t.stats = hostUsage(msg, t.stats)
      showMetrics(t)
    } else if (msg.state === 'audit' || msg.state === 'limit') {
      if (msg.state === 'audit') t.tracked = true
      else {
        t.limited = true
        const message = serviceText(msg.message)
        toast(t === current() && page === 'terminal' ? message : `${t.host.name} · #${t.record} · ${message}`)
      }
      if (t === current()) status()
    } else if (msg.state === 'open') {
      t.state = 'open'
      if (term.cols !== cols || term.rows !== rows)
        sock.send(JSON.stringify({ cols: term.cols, rows: term.rows }))
      term.options.disableStdin = false
      syncTabStop(t)
      t.record = msg.message
      t.connection = msg.connection
      banner(t)
      connectionChanged(t)
      if (t === current()) fit()
    } else disconnected(msg.message)
  }
  sock.onclose = () => disconnected('')
}
// A temporary space can expire without any change to the host payload.
export function refreshReconnect() {
  const t = current()
  if (t?.state === 'closed' && t.host.workspace &&
      !!$('#statusbar [data-act=reconnect]') !== ready(t.host)) status()
}
export function reconnect(uid) {
  const t = tabs.find((t) => t.uid === uid)
  if (!t || t.state !== 'closed') return
  if (!ready(t.host)) {
    refreshReconnect()
    toast(tr('工作空间当前不可用，请查看空间状态。'))
    return
  }
  t.socket?.close()
  t.term.write(resetSequence)
  t.state = 'connecting'
  t.reason = ''
  clearMetrics(t)
  t.nextProbe = 0
  t.record = null
  t.connection = null
  t.tracked = false
  t.limited = false
  activate(uid)
  attach(t)
}
export function openTerminal(host) {
  const node = document.createElement('div')
  node.className = 'screen'
  $('#screens').append(node)
  const term = terminal(),
    addon = new FitAddon.FitAddon()
  const t = { uid: String(++sequence), host, node, term, fit: addon, state: 'connecting' }
  term.loadAddon(addon)
  term.open(node)
  term.loadAddon(new TerminalHighlight())
  // Clicking the terminal itself also chooses it for input.
  term.textarea.addEventListener('focus', () => {
    if (!inputNotice || t !== current() || page !== 'terminal') return
    clearInputNotice()
    syncTabStop(t)
    const picker = $('.tab-picker select')
    if (picker) picker.value = t.uid
  })
  // Some IMEs report the real candidate key instead of the usual keyCode 229.
  // Let the IME commit the composition before xterm sends any input to SSH.
  term.attachCustomKeyEventHandler((e) => {
    if (!e.isComposing || e.keyCode === 229) return true
    if (e.key === 'Enter' || e.key === ' ') e.preventDefault()
    return false
  })
  term.onData((data) => {
    if (t.socket?.readyState === 1 && t.state === 'open') {
      if (t.prompt) {
        t.prompt = ''
        batchChanged()
      }
      const raw = new TextEncoder().encode(data)
      for (let k = 0; k < raw.length; k += 32768) t.socket.send(raw.subarray(k, k + 32768))
    }
  })
  term.onResize((size) => {
    if (t.state === 'open' && t.socket?.readyState === 1) t.socket.send(JSON.stringify(size))
    if (current() === t) status()
  })
  term.onScroll(() => updateScrollButton(t))
  term.buffer.onBufferChange(() => {
    if (term.buffer.active.type === 'alternate') t.prompt = ''
    batchChanged()
    updateScrollButton(t)
    if (current() === t) $('#command-results')?.dispatchEvent(new Event('terminalchange'))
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
  stopBatch(t)
  sock?.close()
  t.term.dispose()
  t.node.remove()
}
export function closeTab(uid, byUser = false) {
  const idx = tabs.findIndex((t) => t.uid === uid)
  if (idx < 0) return
  const [t] = tabs.splice(idx, 1)
  dispose(t)
  if (chosen === uid) {
    focusRequest = null
    chosen = tabs[Math.min(idx, tabs.length - 1)]?.uid || ''
    // A passive removal can expose another terminal even while viewing
    // history. Showing that terminal must not authorize it to take input.
    if (!chosen) clearInputNotice()
    else if (!byUser) {
      inputNotice ||= t.host.name
      if (page === 'terminal') toast(inputNoticeText())
    }
  }
  layout()
  fit(byUser)
  if (byUser && !chosen && page === 'terminal') $('#no-tab button')?.focus({ preventScroll: true })
}
export function disposeAll() {
  focusRequest = null
  clearTimeout(metricsTimer)
  observer?.disconnect()
  observer = null
  disposeReplay()
  chosen = ''
  clearInputNotice()
  for (const t of tabs) dispose(t)
  tabs.length = 0
}
export function disposeReplay() {
  if (player) {
    clearTimeout(player.timer)
    clearTimeout(player.refit)
    player.controller.abort()
    player.resize?.disconnect()
    player.term?.dispose()
    player = null
  }
}
function decodeFrame(data) {
  if (Uint8Array.fromBase64) return Uint8Array.fromBase64(data)
  const raw = atob(data)
  const bytes = new Uint8Array(raw.length)
  for (let j = 0; j < raw.length; j++) bytes[j] = raw.charCodeAt(j)
  return bytes
}
// A resize can evict just the beginning of a wrapped line. Count logical
// lines and terminal cells from their ends so surviving text keeps its place.
function lineEnds(buffer, { through = 0, count = Infinity }) {
  let last = buffer.length - 1
  const cursor = buffer.baseY + buffer.cursorY
  while (last > cursor && !buffer.getLine(last).translateToString(true)) last--
  const ends = []
  for (let y = last; y >= through && ends.length < count; y--)
    if (y === last || !buffer.getLine(y + 1).isWrapped) ends.push(y)
  return ends
}
function usedWidth(term, y) {
  const row = term.buffer.active.getLine(y)
  let width = Math.min(row.length, term.cols), cell
  while (width > 0) {
    cell = row.getCell(width - 1, cell)
    if (cell.getWidth() === 0 || cell.getChars()) break
    width--
  }
  return width
}
function wrappedWidth(term, y) {
  const buffer = term.buffer.active
  const last = buffer.getLine(y).getCell(term.cols - 1)
  // A double-width glyph can leave one unused cell at the right edge.
  return last?.getWidth() === 1 && !last.getChars() && buffer.getLine(y + 1).getCell(0)?.getWidth() === 2
    ? term.cols - 1 : term.cols
}
function captureTerminalView(t) {
  const { term, reflow } = t
  const buffer = term.buffer.active
  // Output also fires onScroll. A marker follows the row through ordinary
  // scrollback trimming, but we only need it between two resizes.
  const topColumn = reflow?.marker.line === buffer.viewportY ? reflow.x : 0
  if (reflow) {
    reflow.marker.dispose()
    t.reflow = null
  }
  if (buffer.type !== 'normal') return
  const scrolled = buffer.viewportY !== buffer.baseY
  const selection = term.getSelectionPosition()
  if (!scrolled && !selection) return
  // Stop at the oldest row we need. Reading a few lines back should not
  // walk the entire scrollback on every resize.
  const through = selection ? Math.min(buffer.viewportY, selection.start.y) : buffer.viewportY
  const ends = lineEnds(buffer, { through })
  function anchor(y, x = 0) {
    const line = ends.findLastIndex((end) => end >= y)
    if (line < 0) return
    let offset = usedWidth(term, ends[line]) - x
    for (; y < ends[line]; y++) offset += wrappedWidth(term, y)
    return { line, offset }
  }
  const view = { count: ends.length, scrolled, top: scrolled && anchor(buffer.viewportY, topColumn) }
  if (selection) {
    const { start, end } = selection
    view.selection = {
      start: anchor(start.y, start.x), end: anchor(end.y, end.x), text: term.getSelection(),
      visible: start.y >= buffer.viewportY && start.y < buffer.viewportY + term.rows,
    }
  }
  return view
}
function restoreTerminalView(t, { count, scrolled, top, selection }) {
  const { term } = t
  const buffer = term.buffer.active
  if (buffer.type !== 'normal') return
  const ends = lineEnds(buffer, { count })
  function point(anchor) {
    if (!anchor || ends[anchor.line] == null) return
    let y = ends[anchor.line], x = usedWidth(term, y) - anchor.offset
    while (x < 0 && y > 0 && buffer.getLine(y).isWrapped) x += wrappedWidth(term, --y)
    if (x >= 0) return { x: Math.min(x, term.cols), y }
  }
  const first = point(top)
  let y = scrolled ? Math.min(buffer.baseY, first?.y ?? 0) : buffer.baseY
  if (selection) {
    const start = point(selection.start), end = point(selection.end)
    const length = start && end ? (end.y - start.y) * term.cols + end.x - start.x : 0
    if (length > 0) term.select(start.x, start.y, length)
    if (length <= 0 || term.getSelection() !== selection.text) term.clearSelection()
    else if (selection.visible && (start.y < y || start.y >= y + term.rows))
      y = Math.min(buffer.baseY, start.y)
  }
  term.scrollToLine(y)
  if (buffer.viewportY !== y) {
    // xterm scrolls relative to the old pixel range until its first scroll
    // event. If the move was clamped, start from the top of the new range.
    term.scrollLines(-term.options.scrollback)
    term.scrollToLine(y)
  }
  // Carry the exact cell across successive wraps during a window drag.
  if (first?.y === y && first.x && y < buffer.baseY)
    t.reflow = { x: first.x, marker: term.registerMarker(y - buffer.baseY - buffer.cursorY) }
}
export function playRecording(id) {
  const root = $('#player')
  const p = (player = { controller: new AbortController(), frames: [] })
  root.innerHTML = `<small>${tr('正在读取会话输出…')}</small>`
  async function read() {
    if (player !== p) return
    const offset = p.frames.length
    const retry = $('#retry-recording', root)
    if (retry) retry.disabled = true
    let frames
    try {
      const path = 'recordings/' + id + (offset ? '?offset=' + offset : '')
      frames = await api(path, null, 'GET', p.controller.signal)
    } catch (err) {
      if (player !== p) return
      const message = offset ? tr('未能加载最后的输出，已保留之前的回放。') : err.message
      if (!offset) root.replaceChildren()
      $('.record-error', root)?.remove()
      root.insertAdjacentHTML('beforeend', `<div class="record-error" role="alert">${i('Unplug')}<span>${h(message)}</span>
        <button class="btn" id="retry-recording">${tr('重试')}</button></div>`)
      $('#retry-recording', root).onclick = refresh
      return
    }
    if (player !== p) return
    $('.record-error', root)?.remove()
    if (frames.length) {
      if (!offset) mountReplay(root, p)
      p.append(frames)
    } else if (!offset) root.innerHTML = `<p class="explain">${tr('暂时没有终端输出')}</p>`
  }
  // A terminal can close while its initial snapshot is still in flight.
  // Wait for that read before asking once for the final, committed tail.
  let request = read()
  function refresh() {
    request = request.then(read)
  }
  root.addEventListener('recordend', refresh, { once: true })
  return request
}
function mountReplay(root, p) {
  const data = p.frames
  root.innerHTML = `<div class="replay-bar">
    <div class="replay-actions">
      <button type="button" class="btn" id="replay"></button>
      <input type="range" min="0" aria-label="${tr('回放进度')}">
      <span class="replay-time"></span>
      <button class="ib" type="button" id="restart" aria-label="${tr('从头回放')}" title="${tr('从头回放')}">${i('RotateCcw', 16)}</button>
    </div><span class="read-only">${i('LockKeyhole', 13)}${tr('只读')}</span>
  </div><div class="replay"></div>`
  const term = terminal(true),
    fit = new FitAddon.FitAddon()
  const surface = $('.replay', root)
  const resize = new ResizeObserver(() => {
    if (player !== p || !surface.clientWidth) return
    clearTimeout(p.refit)
    p.refit = setTimeout(() => {
      if (player !== p || !surface.clientWidth) return
      const size = fit.proposeDimensions()
      if (!size || !Number.isFinite(size.cols) || !Number.isFinite(size.rows) ||
          (size.cols === term.cols && size.rows === term.rows)) return
      const view = captureTerminalView(p)
      fit.fit()
      // Rebuild once after rotation. xterm can truncate the cursor line on shrink.
      draw(position, true)
      if (view) term.write('', () => {
        if (player === p) restoreTerminalView(p, view)
      })
    }, 120)
  })
  p.term = term
  p.resize = resize
  term.loadAddon(fit)
  term.open(surface)
  term.loadAddon(new TerminalHighlight())
  term.textarea.tabIndex = -1
  term.textarea.setAttribute('aria-label', tr('终端回放（只读）'))
  fit.fit()
  resize.observe(surface)
  // Compress idle time like the original replay. Seeking backwards must
  // reapply the byte stream, including escape sequences and split UTF-8.
  let duration = 0
  const actions = $('.replay-actions', root)
  const buttons = [...actions.children]
  const toggle = $('#replay', root)
  const range = $('input', root)
  const clock = $('.replay-time', root)
  // Frames are at least 10 ms apart. Keep consecutive stops distinguishable
  // even if a whole sequence started and finished within the same second.
  const two = (n) => String(n).padStart(2, '0')
  const format = (ms) => Math.floor(ms / 60000) + ':' + two(Math.floor(ms / 1000) % 60) + '.' + two(Math.floor(ms / 10) % 100)
  let next = 0, position = 0, started = 0, playing = false, seeking = false
  function draw(ms, rebuild = false) {
    if (rebuild || ms < position) {
      term.write(resetSequence)
      next = 0
    }
    while (next < data.length && data[next].time <= ms) term.write(data[next++].data)
    position = ms
  }
  range.title = tr('拖动定位，方向键逐帧查看，空格播放或暂停。长停顿已压缩。')
  function progress(ms) {
    range.value = ms
    range.style.setProperty('--played', 100 * ms / duration + '%')
    const text = format(ms) + ' / ' + format(duration)
    if (clock.textContent !== text) clock.textContent = text
    // A drag previews the time, but the frame is only drawn on release.
    range.setAttribute('aria-valuetext', seeking ? text : tr('{0}，第 {1} 帧，共 {2} 帧', text, next, data.length))
  }
  function controls() {
    toggle.innerHTML = playing ? i('Pause', 15) + tr('暂停') : i('Play', 15) + (position === duration ? tr('回放') : tr('继续'))
  }
  function tick() {
    if (player !== p) return
    const time = Math.min(duration, Math.round(performance.now() - started))
    draw(time)
    progress(time)
    if (time === duration) {
      playing = false
      controls()
    } else {
      p.timer = setTimeout(tick, Math.min(100, data[next].time - time))
    }
  }
  function seek(ms, play) {
    if (player !== p) return
    clearTimeout(p.timer)
    seeking = false
    playing = play && ms < duration
    draw(ms)
    progress(ms)
    controls()
    if (playing) {
      started = performance.now() - ms
      tick()
    }
  }
  toggle.onclick = () => seek(position === duration ? 0 : position, !playing)
  $('#restart', root).onclick = () => seek(0, true)
  // Avoid rebuilding a long terminal for every pixel while dragging.
  range.oninput = () => {
    clearTimeout(p.timer)
    seeking = true
    progress(range.valueAsNumber)
  }
  range.onchange = range.onblur = () => {
    if (seeking) seek(range.valueAsNumber, playing)
  }
  range.onkeydown = (e) => {
    if (e.key === ' ') {
      e.preventDefault()
      if (!e.repeat && !seeking) toggle.click()
      return
    }
    const back = e.key === 'ArrowLeft' || e.key === 'ArrowDown'
    if (!back && e.key !== 'ArrowRight' && e.key !== 'ArrowUp') return
    e.preventDefault()
    const index = back ? Math.max(0, next - 2) : Math.min(next, data.length - 1)
    seek(data[index].time, false)
  }
  p.append = (frames) => {
    // Follow the end, but leave an earlier playhead or an active drag alone.
    const follow = !seeking && position === duration
    for (const frame of frames) {
      if (data.length) duration += Math.max(10, Math.min(1200, frame.ms - data.at(-1).ms))
      frame.time = duration
      frame.data = decodeFrame(frame.data)
      data.push(frame)
    }
    if (follow) draw(duration)
    if (!duration) {
      actions.textContent = tr('终端输出')
      return
    }
    if (!range.isConnected) actions.replaceChildren(...buttons)
    range.max = duration
    // Reserve room for the longest position so the slider stays still.
    clock.style.width = (format(duration).length * 2 + 3) + 'ch'
    progress(seeking ? range.valueAsNumber : position)
    controls()
  }
}
