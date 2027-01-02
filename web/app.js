import { historyEntry, historyIdentity, historyPage } from './history.js'
import { closeHostMenu, focusSidebar, hostMenu, hostNote, hostTitle, pinHost } from './host-tools.js'
import { commandBrowser, favoriteButton, matchingFavorite, paintFavorite, reusable } from './commands.js'
import { openBatch } from './batch.js'
import { inspectionReceipt, openInspection } from './inspect.js'
import { captureCodeView, showCode } from './highlight.js'
import { outputMode } from './syntax.js'
import { logo } from './brand.js'
import { mountGuide } from './guide.js'
import { mountRetention } from './retention.js'
import icons from './vendor/icons.js'
import {
  openTerminal,
  tabs,
  activate,
  selectedTerminalTarget,
  pauseInput,
  leaveTerminal,
  closeTab,
  fit,
  sendSize,
  fontSize,
  clearTerminal,
  scrollBottom,
  full,
  inAlternateScreen,
  reconnect,
  refreshReconnect,
  playRecording,
  disposeReplay,
  disposeAll,
  layout,
} from './term.js'

export const $ = (s, root = document) => root.querySelector(s)
const all = (s, root = document) => [...root.querySelectorAll(s)]
// Locate a case-insensitive match in the original text. Lowercasing e.g.
// İ expands one character to two, shifting every subsequent offset.
export function searchRange(text, query) {
  if (!query) return
  const lower = text.toLowerCase()
  const needle = query.toLowerCase()
  const start = lower.indexOf(needle)
  if (start < 0) return
  const end = start + needle.length
  if (lower.length === text.length) return [start, end]
  let from = 0, to = 0, offset = 0
  for (const ch of text) {
    offset += ch.toLowerCase().length
    to += ch.length
    if (offset <= start) from = to
    if (offset >= end) return [from, to]
  }
}
export const h = (s = '') =>
  String(s ?? '').replace(
    /[&<>"']/g,
    (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c],
  )
export const i = (name, size = 17) =>
  `<svg width="${size}" height="${size}" class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${icons[name]}</svg>`
export const ib = (name, label, action, id = '', cls = '') =>
  `<button type="button" class="ib ${cls}" title="${h(label)}" aria-label="${h(label)}" data-act="${action}" data-id="${h(id)}">${i(name)}</button>`
const btn = (name, label, action, id = '', cls = '') =>
  `<button type="button" class="btn ${cls}" data-act="${action}" data-id="${h(id)}">${name ? i(name, 16) : ''}${h(label)}</button>`
export { btn, date, newRequestID, seconds, kindIcons, kinds, options, search, states, status, formModal, modal, dismiss, hostOptions, active, advancesRecord }
const jumpKey = /Mac|iPhone|iPad/.test(navigator.platform) ? '⌘ K' : 'Ctrl K'
const prefersDark = matchMedia('(prefers-color-scheme: dark)')
function appearanceTitle() {
  const { mode, theme } = document.documentElement.dataset
  const dark = theme === 'dark'
  const action = dark ? '切换到明亮模式' : '切换到黑暗模式'
  if (mode === 'system') return action + '（当前跟随系统）'
  return dark !== prefersDark.matches ? action + '并恢复跟随系统' : action
}
const appearanceIcon = () => i(document.documentElement.dataset.theme === 'dark' ? 'Sun' : 'Moon', 19)
function appearance(settings = false) {
  const title = appearanceTitle()
  return `<button type="button" class="appearance${settings ? ' appearance-setting' : ''}"
    data-appearance title="${title}" aria-label="${title}">${appearanceIcon()}</button>`
}
function updateAppearance(event) {
  const title = appearanceTitle()
  for (const button of all('[data-appearance]')) {
    button.title = title
    button.setAttribute('aria-label', title)
    if (event.type === 'appearancechange') button.innerHTML = appearanceIcon()
  }
}
document.addEventListener('appearancechange', updateAppearance)
// A manual theme stays put, but the next click may now resume following the OS.
prefersDark.addEventListener('change', updateAppearance)
// Leave typing in place. Canceling pointerdown also suppresses a tap's click in WebKit.
document.addEventListener('mousedown', (event) => {
  if (!event.target.closest?.('[data-appearance]')) return
  if (document.activeElement?.matches('.screen textarea, .signin input')) event.preventDefault()
})
const root = $('#app'),
  dialog = $('#dialog')
export let hosts = [],
  standalone = false,
  page = 'terminal'
let toastTimer,
  loggedIn = false,
  usernameRequired = false,
  adminName = '',
  poll,
  session = new AbortController(),
  dialogVersion = 0,
  dialogOrigin,
  commandOrigin,
  historyView,
  visitNumber = Date.now(),
  taskFragment = '',
  queuedViewLink = '',
  tokenRequest = 0,
  returnPosition,
  filterKey = '',
  nextCursor = null,
  paginated = false,
  loadingRows = false,
  records = [],
  filterTimer,
  requestNumber = 0,
  rowController,
  rowButton,
  recordRevision = 0,
  countRequest = 0,
  countRefreshPending = false,
  checkedPrune = 0,
  checkingPrune = false,
  watchOffset = 0,
  modalTimer,
  activeTarget = '',
  spaceLimit = 0,
  hostVersion = 0,
  spaceVersion = 0,
  spaceRefreshPending = false,
  serverOffset = 0,
  oldCounts = {}
const updates = typeof BroadcastChannel === 'function' ? new BroadcastChannel('aissh-updates') : null
const taskRequests = new Map()
const favoriteWrites = new Map()
const favoriteChecks = new Map()
const detailReads = new Set()
const kinds = {
  task: '后台任务',
  command: '交互命令',
  terminal: '终端会话',
  ssh: 'SSH 登录',
  inspect: '主机巡检',
  login: '网页登录',
  host: '主机管理',
  workspace: 'CloudShell 管理',
  access: '授权与审批',
  cleanup: '历史清理',
}
const kindIcons = {
  task: 'ListChecks', command: 'Terminal', terminal: 'SquareTerminal', ssh: 'Server', inspect: 'Activity',
  login: 'User', host: 'HardDrive', workspace: 'Cloud', access: 'ShieldCheck', cleanup: 'History',
}
function recordKind(v) {
  return v.kind === 'access' && v.owner === 'system' && v.source === 'AiSSH' ? 'cleanup' : v.kind
}
const states = {
  pending: '待审批',
  queued: '排队中',
  running: '运行中',
  canceling: '取消中',
  canceled: '已取消',
  rejected: '已拒绝',
  interrupted: '已中断',
  timeout: '已超时',
  failed: '失败',
  success: '成功',
}
const pages = {
  terminal: ['SquareTerminal', '终端'],
  tasks: ['ListChecks', '任务'],
  events: ['History', '审计'],
  tokens: ['Bot', 'AI 接入'],
}
const stateIcons = {
  pending: 'Clock3', queued: 'Clock', running: 'Activity', canceling: 'CircleStop',
  canceled: 'CircleStop', rejected: 'CircleX', interrupted: 'AlertCircle',
  timeout: 'Clock3', failed: 'CircleX', success: 'CircleCheck',
}
const status = (s) => `<span class="status ${h(s)}">${i(stateIcons[s] || 'CircleHelp', 14)}${h(states[s] || s)}</span>`
const dateTime = new Intl.DateTimeFormat('sv-SE', {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
})
const date = (t) => (t ? dateTime.format(t) : '—')
export const serverNow = () => Date.now() + serverOffset
const compact = (t) => date(t).slice(5, 16)
const seconds = (ms) =>
  ms < 1000
    ? ms + ' ms'
    : ms < 60000
      ? (ms / 1000).toFixed(1) + ' 秒'
      : Math.floor(ms / 60000) + ' 分 ' + Math.floor((ms / 1000) % 60) + ' 秒'
export const findHost = (id) => hosts.find((x) => x.id === id)
export function sshLabel({ user, address, port }, withPort = true) {
  const host = address?.includes(':') && !address.startsWith('[') ? '[' + address + ']' : address
  return user + '@' + host + (withPort ? ':' + port : '')
}
const groupName = (g) => g || '未分组'
// Only qualify shared names. A short distinguishing field fits a tab;
// pickers can show the full endpoint. Fall back to IDs for identical entries.
const nameHints = new Map()
function setHosts(items) {
  hosts = items
  nameHints.clear()
  const groups = new Map()
  for (const host of items) {
    const name = host.name.toLowerCase()
    if (!groups.has(name)) groups.set(name, [])
    groups.get(name).push(host)
  }
  for (const group of groups.values()) {
    if (group.length < 2) continue
    const remote = group.filter((x) => !x.workspace && x.id !== 'cloud')
    const endpoints = new Map()
    for (const host of remote) {
      const key = sshLabel(host)
      endpoints.set(key, (endpoints.get(key) || 0) + 1)
    }
    const field = ['address', 'user', 'port'].find((key) => new Set(remote.map((x) => x[key])).size === endpoints.size)
    for (const host of group) {
      const byID = !!host.workspace || host.id === 'cloud' || endpoints.get(sshLabel(host)) > 1
      const short = byID ? host.id : field ? host[field] : sshLabel(host)
      nameHints.set(host.id, { byID, byPort: !byID && field === 'port', short })
    }
  }
}
const sharedName = (host) => nameHints.has(host.id)
export function tabName(host) {
  const hint = nameHints.get(host.id)
  return hint ? host.name + (hint.byPort ? ':' : ' · ') + hint.short : host.name
}
// Only shorten the shared name when the port distinguishes two SSH targets.
export function tabCaption(host) {
  const hint = nameHints.get(host.id)
  return hint?.byPort
    ? `<span class="tab-endpoint"><bdi>${h(host.name)}</bdi>:${h(hint.short)}</span>`
    : `<span>${h(tabName(host))}</span>`
}
export function targetDetail(host) {
  if (host.workspace || host.id === 'cloud') return host.id
  return (nameHints.get(host.id)?.byID ? host.id + ' · ' : '') + sshLabel(host)
}
const targetLabel = (host) => sharedName(host) ? host.name + ' · ' + targetDetail(host) : host.name
const options = (items, value) =>
  Object.entries(items)
    .map(([id, name]) => `<option value="${h(id)}" ${id === value ? 'selected' : ''}>${h(name)}</option>`)
    .join('')
const hostOptions = (value, runnable = false) =>
  hosts
    .map(
      (x) =>
        `<option value="${h(x.id)}" ${x.id === value ? 'selected' : ''} ${runnable && !ready(x) ? 'disabled' : ''}>${h(targetLabel(x))}${runnable && !ready(x) ? '（不可用）' : ''}</option>`,
    )
    .join('')
const field = (name, content, extra = '') =>
  `<label class="field"><span>${h(name)}</span>${content}${extra}</label>`
const info = (text, icon = 'ShieldCheck') =>
  `<div class="note${icon === 'TriangleAlert' ? ' warning' : ''}">${i(icon, 16)}<div>${text}</div></div>`
const errorBox = '<div class="error" role="alert" hidden></div>'
const password = (name, auto, placeholder = '', required = true) =>
  `<div class="input icon-input">${i('LockKeyhole')}<input name="${name}" type="password" ${required ? 'required' : ''} placeholder="${h(placeholder)}" autocomplete="${auto}">${ib('Eye', '显示密码', 'reveal')}</div>`
const search = (id, placeholder) =>
  `<div class="input search">${i('Search', 16)}<input autocomplete="off" spellcheck="false" id="${id}" type="search" placeholder="${h(placeholder)}" aria-label="${h(placeholder)}">${ib('X', '清空搜索', 'clearsearch')}</div>`
const active = (v) => ['queued', 'running', 'canceling'].includes(v.state)
const newRequestID = () => crypto.randomUUID?.() ?? crypto.getRandomValues(new Uint32Array(4)).join('-')
const empty = (icon, name, hint, action = '') =>
  `<div class="empty"><div class="emptyicon">${i(icon, 27)}</div><h3>${h(name)}</h3><p>${h(hint)}</p>${action}</div>`
export function toast(text) {
  const el = $('#toast')
  el.textContent = text
  el.classList.add('visible')
  clearTimeout(toastTimer)
  toastTimer = setTimeout(() => el.classList.remove('visible'), 3200)
}
export async function api(path, body, method = body ? 'POST' : 'GET', signal = session.signal) {
  let res, data
  try {
    res = await fetch('/api/' + path, {
      method,
      signal,
      headers: { 'Content-Type': 'application/json' },
      body: body ? JSON.stringify(body) : undefined,
      cache: 'no-store',
    })
    data = await res.json()
  } catch (e) {
    signal.throwIfAborted()
    if (res && e.name === 'SyntaxError') {
      if (res.status === 401 && loggedIn) logoutUI()
      throw Error(res.ok ? '服务返回的内容无法读取，请稍后重试。' : `服务暂时无法响应（HTTP ${res.status}），请稍后重试。`)
    }
    if (e.name === 'TypeError') throw Error('连接服务失败，请检查网络或稍后重试。')
    throw e
  }
  signal.throwIfAborted()
  if (!res.ok) {
    if (res.status === 401 && loggedIn) {
      logoutUI()
      toast('登录已过期')
    }
    throw Object.assign(new Error(data.error || '请求失败'), { status: res.status })
  }
  return data
}
function showError(el, err) {
  if (err.name === 'AbortError' || !el.isConnected) return
  // A toast outside a modal is blurred by its backdrop.
  if (el === dialog && !$('.error', el)) $('.body', el)?.insertAdjacentHTML('beforeend', errorBox)
  const error = $('.error', el)
  if (error && error.isConnected) {
    error.textContent = err.message
    error.hidden = false
    error.scrollIntoView({ block: 'nearest' })
  } else toast(err.message)
}
function bindForm(form, fn) {
  form.onsubmit = async (event) => {
    event.preventDefault()
    const b = $('[type=submit]', form)
    if (b.disabled) return
    const label = b.textContent
    const lock = form.dataset.wait
    // Inert keeps the submitted snapshot visible and includes checked values
    // in FormData, even when the target list is redrawn during the request.
    const body = lock && $('.body', form)
    const controls = lock ? all('[data-act=close]:enabled, footer [type=button]:enabled', dialog) : []
    if (lock) {
      body.inert = true
      b.textContent = lock
      controls.forEach((el) => (el.disabled = true))
    }
    b.disabled = true
    form.setAttribute('aria-busy', 'true')
    const el = $('.error', form)
    if (el) el.hidden = true
    try {
      await fn(Object.fromEntries(new FormData(form)), form)
    } catch (err) {
      showError(form, err)
    } finally {
      if (lock) {
        body.inert = false
        b.textContent = form.dataset.retry || label
        controls.forEach((el) => (el.disabled = false))
      }
      form.removeAttribute('aria-busy')
      b.disabled = false
      // A live form may have lost a required selection while it was locked.
      if (form.isConnected) form.dispatchEvent(new Event('submitend'))
    }
  }
}
const recordDialog = () => $('#cmdview, [data-act=retrytask]', dialog)
function modal(title, html, cls = '', icon = '') {
  closeHostMenu()
  const returning = cls === 'command-browser' && commandOrigin
  if (cls !== 'detail' && cls !== 'large') commandOrigin = null
  $('#batch-work')?.dispatchEvent(new Event('dispose'))
  $('#command-search')?.dispatchEvent(new Event('dispose'))
  $('#inspection')?.dispatchEvent(new Event('dispose'))
  clearTimeout(modalTimer)
  dialogVersion++
  disposeReplay()
  dialog.className = cls
  if (cls.includes('danger-confirm')) icon = 'TriangleAlert'
  dialog.innerHTML = `<div class="modal-title"><h2 id="dialog-title">${icon ? i(icon, 20) : ''}${h(title)}</h2>${ib('X', '关闭', 'close')}</div>${html}`
  if (!dialog.open) {
    // A settings panel or draft can interrupt a deep link's first read.
    // Resume it on dismissal, without replacing the user's new dialog.
    if (taskFragment && location.hash === taskFragment && !recordDialog()) {
      queuedViewLink = location.href
      taskFragment = ''
    }
    dialogOrigin = focusedRecord()
    dialog.showModal()
    // A connection completing behind the dialog no longer owns input.
    if (page === 'terminal') pauseInput()
  }
  // Let the restored command row receive focus without reopening a mobile keyboard.
  const focus = (!returning && $('input:not([type=hidden]):not([readonly]):not(:disabled),textarea', dialog))
    || $('[data-act=close]', dialog)
  // Let touch users check the target before the keyboard covers the form.
  if (!focus.matches('textarea') || !matchMedia('(any-pointer: coarse)').matches)
    focus.focus({ preventScroll: true })
  dialog.scrollTop = 0
}
function dismiss() {
  commandOrigin = null
  $('#batch-work')?.dispatchEvent(new Event('dispose'))
  $('#command-search')?.dispatchEvent(new Event('dispose'))
  $('#inspection')?.dispatchEvent(new Event('dispose'))
  clearTimeout(modalTimer)
  dialogVersion++
  disposeReplay()
  dialog.close()
  resetTaskLink()
  dialog.replaceChildren()
  if (loggedIn && document.activeElement === document.body) focusRecord(dialogOrigin)
  dialogOrigin = null
  if (page === 'terminal' && loggedIn) fit()
  if (queuedViewLink) {
    const link = queuedViewLink
    queuedViewLink = ''
    if (loggedIn && (!location.hash || location.hash === historyView?.fragment || location.href === link)) {
      if (location.href !== link) history.replaceState(null, '', link)
      // Let the action closing the dialog finish its own navigation first.
      queueMicrotask(openLinkedView)
    }
  }
}
function closeDialog() {
  if ($('form[data-wait][aria-busy], [data-op=start][aria-disabled=true]', dialog)) return
  const form = $('#form, #batch-work, #command-search', dialog)
  if (form && !form.dispatchEvent(new Event('cancel', { cancelable: true }))) return
  if (commandOrigin && recordDialog()) return commandBrowser(commandOrigin)
  dismiss()
}
dialog.addEventListener('cancel', (e) => {
  e.preventDefault()
  closeDialog()
})
dialog.addEventListener('keydown', (e) => {
  if (e.isComposing || e.keyCode === 229) return
  if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 'a' &&
      e.target.matches('.log-panel pre, .command-preview pre, #batch-preview')) {
    e.preventDefault()
    getSelection().selectAllChildren(e.target)
    return
  }
  // A repeated native cancel can be non-cancelable. Intercept Escape before
  // it closes a draft or the history list we just restored inside this dialog.
  if (e.key !== 'Escape' || e.defaultPrevented) return
  if (!dialog.matches('.host-note, .batch-dialog, .batch-picker') && !(commandOrigin && recordDialog()) &&
      !(e.repeat && dialog.classList.contains('command-browser'))) return
  e.preventDefault()
  if (!e.repeat) closeDialog()
})
// After confirmation the smaller result panel can put the backdrop
// (or its Close button) under the second click of the same double-click.
dialog.addEventListener('click', (e) => {
  if (e.detail > 1 && dialog.matches('.batch-dialog, .batch-picker') &&
      (e.target === dialog || e.target.closest('button'))) {
    e.preventDefault()
    e.stopPropagation()
  }
}, true)
dialog.addEventListener('click', (e) => {
  if (e.target === dialog) {
    const r = dialog.getBoundingClientRect()
    if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) closeDialog()
  }
})
function formModal(title, html, submit, fn, cls = '', extra = '', icon = '') {
  modal(
    title,
    `<form id="form"><div class="body">${html}${errorBox}</div><footer>${extra}${btn('', '取消', 'close')}<button class="btn primary" type="submit">${h(submit)}</button></footer></form>`,
    cls,
    icon,
  )
  bindForm($('#form'), fn)
}
function confirmAction(title, text, label, fn) {
  formModal(
    title,
    `<p class="explain">${h(text)}</p>`,
    label,
    async (_, form) => {
      await fn()
      if (form.isConnected) dismiss()
    },
    'compact danger-confirm',
  )
  $('#form').dataset.wait = '正在' + label + '…'
}
// Only the most recent copy can show a result. In particular, a second
// attempt may be denied while the first one's check mark is still visible.
let copyRequest = 0, copyTimer
function clearCopyResult() {
  clearTimeout(copyTimer)
  const done = $('[data-copied]')
  if (done) {
    done.removeAttribute('data-copied')
    done.querySelector('.icon').innerHTML = icons.Copy
  }
  for (const el of all('.copy-result, .setup-command [role=status]')) el.textContent = ''
}
function copyPosition() {
  const { anchorNode, anchorOffset, focusNode, focusOffset } = getSelection()
  return [document.activeElement, anchorNode, anchorOffset, focusNode, focusOffset]
}
async function copyCode(id, button) {
  clearCopyResult()
  const request = ++copyRequest
  const version = dialogVersion
  const current = () => request === copyRequest && button.isConnected && version === dialogVersion
  const owner = button.closest('dialog') || root
  const source = id ? document.getElementById(id) : button.parentNode
  const text = id ? source.textContent : source.textContent.trim()
  const hint = $('.copy-result, .setup-command [role=status]', button.parentNode)
  const position = copyPosition()
  const message = '浏览器不允许自动复制，请选中内容手动复制'
  try {
    await navigator.clipboard.writeText(text)
  } catch {
    if (!current()) return
    // A previous manual copy may still be selected. Replace that selection
    // unless the user moved it or switched controls during the permission prompt.
    const changed = id && source.textContent !== text
    if (hint?.classList.contains('copy-result')) {
      hint.textContent = changed ? '内容已更新，请重试' : '请手动复制'
      if (!changed && copyPosition().every((part, index) => part === position[index])) {
        getSelection().selectAllChildren(source)
        button.parentNode.scrollIntoView({ block: 'nearest' })
      }
    } else showError(owner, Error(message))
    return
  }
  if (!current()) return
  const error = $('.error', owner)
  if (error?.textContent === message) error.hidden = true
  if (hint) hint.textContent = source.textContent === text ? '已复制' : '已复制，内容有更新'
  else if (owner !== dialog) toast('已复制')
  button.dataset.copied = ''
  button.querySelector('.icon').innerHTML = icons.Check
  copyTimer = setTimeout(clearCopyResult, 1600)
}

const composeSetup = {
  source: 'docker compose exec aissh aissh setup-code',
  image: 'docker compose -f compose.images.yaml exec aissh aissh setup-code',
}
function setupCommands() {
  const command = (id, name, text, picker = '') =>
    `<div class="setup-command"><div><small>${name}${picker}<span role="status"></span></small><code id="setup-${id}">${text}</code></div>
      ${ib('Copy', '复制' + name + '命令', 'copycode', 'setup-' + id)}</div>`
  const picker = `<span class="compose-picker" role="group" aria-label="Compose 部署方式">
    <button type="button" data-act="composefile" data-id="source" aria-pressed="true" title="compose.yaml">源码</button>
    <button type="button" data-act="composefile" data-id="image" aria-pressed="false" title="compose.images.yaml">镜像</button></span>`
  return `<div class="setup-commands" aria-label="在服务器上获取初始化码" role="group">
    ${standalone ? command('docker', 'Docker 单容器', 'docker exec aissh aissh setup-code') :
      command('compose', 'Docker Compose', composeSetup.source, picker) +
      command('native', '直接运行（项目目录）', 'bin/aissh setup-code')}
  </div>`
}
// Keep the reveal button outside the label so its name is read separately.
function loginField(name, label, hint, autocomplete, icon = 'LockKeyhole') {
  const secret = name === 'password' || name === 'confirm'
  return `<div class="field">
    <label for="access-${name}">${label}</label>
    <div class="input icon-input">${i(icon)}
      <input id="access-${name}" name="${name}" type="${secret ? 'password' : 'text'}" required
        autocomplete="${autocomplete}" autocapitalize="none" spellcheck="false" placeholder="${hint}">
      ${secret ? ib('Eye', '显示密码', 'reveal') : ''}
    </div>
  </div>`
}
function loginView(setup) {
  const title = setup ? '初始化工作台' : '登录工作台'
  const named = !setup && usernameRequired
  const secure = location.protocol === 'https:'
  document.title = title + ' · AiSSH'
  root.innerHTML = `<main class="auth${setup ? ' setup' : ''}">
 <header>${logo}${appearance()}</header>
 <div class="auth-sky" aria-hidden="true"><div class="horizon"></div></div>
 <section class="auth-pane" aria-labelledby="access-title">
 <form class="signin">
 <div class="welcome">
  <h1 id="access-title">${title}</h1>
  <p class="endpoint" title="${h(location.origin)}">${i(secure ? 'LockKeyhole' : 'Globe', 15)}<span>${h(location.origin).replaceAll('.', '.<wbr>')}</span></p>
 </div>
 ${setup ? loginField('setup', '一次性初始化码', '在服务器上执行命令获取', 'off', 'KeyRound') + setupCommands() : ''}
 ${named ? loginField('username', '管理员账号', '请输入账号', 'username', 'User') : '<input type="hidden" name="username" autocomplete="username" value="admin">'}
 ${setup
   ? loginField('password', '设置密码', '至少 12 个字符', 'new-password') + loginField('confirm', '确认密码', '再次输入密码', 'new-password')
   : loginField('password', named ? '密码' : '管理员密码', '请输入密码', 'current-password')}
 <button class="btn primary wide" type="submit"><span>${setup ? '创建并进入工作台' : '登录'}</span>${i('ArrowRight', 19)}${i('LoaderCircle', 19)}</button>
 ${errorBox}
 </form></section></main>`

  bindForm($('.signin'), async ({ username, password, confirm, setup: code }) => {
    if (setup && password !== confirm) throw Error('两次输入的密码不一致')
    const auth = await api('login', { username: named ? username.trim() : undefined, password, setup: code })
    adminName = auth.username || ''
    await workspace().catch((err) => workspaceError(err, setup ? '初始化已完成。' : '已登录。'))
  })
}
function logoutUI() {
  closeHostMenu()
  session.abort()
  session = new AbortController()
  loggedIn = false
  adminName = ''
  clearInterval(poll)
  clearTimeout(filterTimer)
  beginRowRequest()
  tokenRequest++
  pendingGrants.clear()
  favoriteWrites.clear()
  favoriteChecks.clear()
  dismiss()
  disposeAll()
  setHosts([])
  activeTarget = ''
  hostVersion++
  spaceVersion++
  spaceRefreshPending = false
  spaceLimit = 0
  records = []
  historyView = null
  historyVisits.clear()
  returnPosition = null
  page = 'terminal'
  oldCounts = {}
  checkedPrune = 0
  checkingPrune = false
  root.className = ''
  loginView(false)
}
async function workspace() {
  const [allHosts, cloud] = await Promise.all([api('hosts'), api('workspaces')])
  setHosts(allHosts)
  standalone = cloud.standalone
  spaceLimit = cloud.enabled ? cloud.limit : 0
  serverOffset = cloud.now - Date.now()
  loggedIn = true
  $('#toast').classList.remove('visible')
  root.innerHTML = `<div class="shell">
  <header class="top"><div class="identity">${logo}</div>
  <nav aria-label="主导航">${Object.entries(pages)
    .map(([id, [icon, label]]) => {
      const link = `<button data-act="page" data-id="${id}">${i(icon, 20)}<span>${label}</span></button>`
      return id === 'tasks'
        ? `<div class="task-nav">${link}<button id="counts" data-act="counts" hidden><span></span></button></div>`
        : link
    })
    .join('')}</nav>
  <div class="user">${ib('Search', '快速连接 (' + jumpKey + ')', 'palette', '', 'quick')}
  ${appearance()}
  <button class="avatar" data-act="settings" title="账户与设置" aria-label="账户与设置">${accountIcon()}<span>${i('Settings', 13)}</span></button></div>
  </header>
  <div class="terminal-page"><aside id="sidebar" aria-label="连接目标">
   <div class="quick-bar"><button class="jump" data-act="palette" title="快速连接 (${jumpKey})">${i('Search', 16)}快速连接<kbd>${jumpKey}</kbd></button>
    ${ib('X', '收起主机栏', 'sidebar', '', 'close-side')}</div>
   <div class="side-head space-head">工作空间${spaceLimit ? `<button data-act="newspace" title="新建 CloudShell" aria-label="新建 CloudShell">${i('Plus', 15)}新建</button>` : ''}</div><div id="cloud"></div>
   <div class="side-head hosts-label">SSH 主机 <span id="total"></span></div>
   <div id="hostlist"></div>
   <div class="side-foot">${btn('Plus', '添加主机', 'addhost', '', 'outline')}</div></aside>
   <button type="button" class="backdrop" data-act="sidebar" aria-label="收起主机栏"></button>
   <main class="console"><div class="tabbar">
    <button class="ib side-toggle" data-act="sidebar" aria-controls="sidebar"></button>
    <div id="tabs" role="group" aria-label="终端标签"></div>${ib('Plus', '新建终端', 'palette')}<div class="tools">
    <button type="button" class="ib library-open" data-act="commands" title="全局历史与命令收藏" aria-label="全局历史与命令收藏">${i('History')}<span>命令历史</span></button>
    ${ib('Eraser', '清空终端', 'clear')}${ib('Maximize', '专注模式', 'full', '', 'focus-mode')}
    <div class="divider"></div>
    <button type="button" class="ib batch-open" data-act="batch" title="批量执行" aria-label="批量执行">${i('Layers')}<span>批量执行</span></button>
    <button class="btn" data-act="newtask" title="后台执行" aria-label="后台执行">${i('Play', 15)}<span>后台执行</span></button>
   </div></div><div id="screens"></div><div id="statusbar"></div></main></div>
  <main id="content" hidden></main></div>`
  renderHosts()
  // A reload or sign-in has no live source page to return to.
  const origin = history.state?.hostOrigin
  if (location.hash.startsWith('#hosts/') && Object.hasOwn(pages, origin)) page = origin
  if (!openLinkedView()) {
    const initial = findHost('cloud')
    if (initial) connect(initial.id)
    else go('terminal')
  }
  updateCounts()
  clearInterval(poll)
  poll = setInterval(refreshWorkspace, 3500)
}
function resetTaskLink() {
  if (loggedIn && taskFragment && location.hash === taskFragment)
    history.replaceState(null, '', location.pathname + location.search)
  taskFragment = ''
}
// Keep host identity separate from the editable filters. Opening a history
// is read-only, including on a direct link before any terminal is connected.
function historyHost() {
  const { id, label } = historyView
  const host = findHost(id)
  if (host) return host
  const at = label.lastIndexOf(' · ')
  return { id, removed: true, name: at > 0 ? label.slice(0, at) : label || id }
}
function refreshHistoryIdentity() {
  const identity = $('.history-identity')
  if (!historyView || !identity) return
  const host = historyHost()
  if (!host.removed) {
    const detail = host.workspace ? host.id : host.id === 'cloud' ? host.user : sshLabel(host)
    historyView.label = host.name + ' · ' + detail
  }
  document.title = host.name + ' · 操作历史 · AiSSH'
  identity.innerHTML = historyIdentity(host)
}
function hydrateHistoryLabel(label) {
  if (historyView && !historyView.label && label) {
    historyView.label = label
    refreshHistoryIdentity()
  }
}
// Keep only recent navigation state in memory. The browser receives a
// visit number and a page name, never search text or records.
const historyVisits = new Map()
function listPosition() {
  const content = $('#content')
  const focus = dialogOrigin || focusedRecord()
  const row = focus && $('.record[data-id="' + focus.id + '"]', content)
  const offset = row ? row.getBoundingClientRect().top - content.getBoundingClientRect().top : null
  const query = $('#query')
  const caret = document.activeElement === query ? [query.selectionStart, query.selectionEnd] : null
  return { filters: listFilters(), scroll: content.scrollTop, focus, offset, caret }
}
function saveHistoryVisit() {
  if (!historyView?.visit) return
  const { visit, id, label } = historyView
  historyVisits.set(visit, { id, label, selection: listPosition() })
  if (historyVisits.size > 20) historyVisits.delete(historyVisits.keys().next().value)
}
function showHistory(id, label = '', push = false) {
  if (!id) return
  const fragment = '#hosts/' + id + '/history'
  // Forward revisits the history filters, but its caller may now be a
  // different page. Capture that page before closing a linked task.
  const origin = historyView?.origin || page
  const source = historyView ? historyView.source : $('#rows') ? listPosition() : null
  if (push) history.pushState({ hostHistory: ++visitNumber, hostOrigin: origin }, '', fragment)
  const visit = history.state?.hostHistory
  if (visit && history.state.hostOrigin !== origin)
    history.replaceState({ hostHistory: visit, hostOrigin: origin }, '')
  const saved = historyVisits.get(visit)
  const resume = saved?.id === id ? saved : null
  if (dialog.open) dismiss()
  saveHistoryVisit()
  historyView = { visit, id, label: label || resume?.label || '', origin, fragment, source }
  selectPage('history')
  const back = '返回' + pages[origin][1]
  listPage('history', '', historyPage(historyHost(), back), resume?.selection)
  refreshHistoryIdentity()
  if (push || resume) $('[data-act=historyBack]').focus({ preventScroll: true })
}
function returnFromHistory() {
  const { origin, source } = historyView
  go(origin, '', source)
  if (source?.caret) {
    const query = $('#query')
    query.focus({ preventScroll: true })
    query.setSelectionRange(...source.caret)
  }
}
function historyBack() {
  if (history.state?.hostHistory) history.back()
  else returnFromHistory()
}
// Read fragments only after login. Links can inspect a task or a host,
// but cannot execute a command or open an SSH connection.
function openLinkedView() {
  if (!loggedIn) return false
  const fragment = location.hash
  const hostLink = fragment.startsWith('#hosts/')
  const linked = hostLink || fragment.startsWith('#tasks/')
  if (!linked && !taskFragment && !historyView) return false
  if ((taskFragment && fragment === taskFragment) || fragment === historyView?.fragment) return true
  // Keep drafts and one-time credentials visible until dismissed.
  queuedViewLink = ''
  if (dialog.open && !recordDialog()) {
    if (linked) {
      queuedViewLink = fragment
      history.replaceState(null, '', historyView?.fragment || location.pathname + location.search)
    } else if (historyView) {
      // Back has already changed the URL. Defer leaving until the draft closes.
      queuedViewLink = location.href
    }
    return false
  }
  if (dialog.open || taskFragment) dismiss()
  if (!linked) {
    if (historyView) returnFromHistory()
    return false
  }
  if (hostLink) {
    const id = /^#hosts\/([A-Za-z0-9_-]{1,128})\/history$/.exec(fragment)?.[1]
    if (id) showHistory(id)
    else {
      history.replaceState(null, '', location.pathname + location.search)
      go('terminal')
      toast('无效的主机历史链接')
    }
    return true
  }
  go('tasks')
  taskFragment = fragment
  const id = /^#tasks\/([1-9]\d*)$/.exec(fragment)?.[1]
  if (!id || !Number.isSafeInteger(Number(id))) {
    resetTaskLink()
    toast('无效的任务编号')
    return true
  }
  readTaskLink(id)
  return true
}
async function readTaskLink(id) {
  const fragment = '#tasks/' + id
  if (taskFragment !== fragment || location.hash !== fragment) return
  try {
    await showDetail(id, 'tasks')
  } catch (e) {
    if (taskFragment !== fragment || location.hash !== fragment) return
    if ([400, 403, 404, 410].includes(e.status)) {
      if (dialog.open) dismiss()
      else resetTaskLink()
      return showError(root, e)
    }
    modal('未能打开任务 #' + id,
      `<div class="body"><p class="explain" role="alert">${h(e.message)}</p></div>
       <footer>${btn('', '关闭', 'close')}${btn('RefreshCw', '重试', 'retrytask', id, 'primary')}</footer>`,
      'compact', 'Unplug')
  }
}
// Back can leave a deferred link even when both entries have the same URL.
window.addEventListener('popstate', () => { queuedViewLink = '' })
window.addEventListener('hashchange', openLinkedView)
function refreshWorkspace() {
  if (document.hidden || !loggedIn) return
  refreshTokenExpiry()
  if (!countRefreshPending) updateCounts()
  if (spaceLimit && !spaceRefreshPending) syncSpaces().catch(() => {})
}
document.addEventListener('visibilitychange', () => {
  refreshWorkspace()
  if (!document.hidden && loggedIn) syncHosts().catch(() => {})
  if (!document.hidden && loggedIn && page === 'tokens') refreshTokens()
})
if (updates) updates.onmessage = ({ data }) => {
  if (!loggedIn) return
  if (data === 'logout') logoutUI()
  if (data === 'hosts') syncHosts().catch((e) => showError(root, e))
  if (data?.type === 'favorite') favoriteChanged(data)
  if (data === 'tokens' && page === 'tokens') refreshTokens(true)
}
const compactScreen = matchMedia('(max-width: 820px)')
function syncSidebar() {
  const shell = $('.shell')
  const button = $('.side-toggle')
  const mobile = compactScreen.matches
  const open = mobile ? shell.classList.contains('mobile-open') : !shell.classList.contains('collapsed')
  button.title = open ? '收起主机栏' : '展开主机栏'
  button.setAttribute('aria-label', button.title)
  button.setAttribute('aria-expanded', open)
  $('.quick').hidden = page === 'terminal' && open
  button.innerHTML = i(open ? 'PanelLeftClose' : 'PanelLeftOpen', 18)
  $('.console').inert = mobile && open
}
compactScreen.addEventListener('change', () => {
  if (!loggedIn) return
  $('.shell').classList.remove('mobile-open')
  syncSidebar()
  fit()
})
// Once per actual cleanup, verify cached IDs against the server. Dates alone
// cannot tell us which rows survived a partial or interrupted sweep. Keep
// the user's filters, loaded pages, selection and unrelated dialogs intact.
async function reconcileHistory(pruned) {
  if (!pruned || pruned <= checkedPrune || checkingPrune) return
  const login = session
  checkingPrune = true
  try {
    const ids = new Set(records.map((v) => v.id))
    for (const v of detailReads) ids.add(v.id)
    for (const id of commandOrigin?.events.keys() || []) ids.add(id)
    for (const row of all('#command-results [data-event]')) ids.add(Number(row.dataset.event))
    for (const row of all('#batch-work [data-task-id]')) ids.add(Number(row.dataset.taskId))
    ids.add(Number($('#cmdview', dialog)?.dataset.recordId))
    // Invalidate reads started before the cleanup, including "load more".
    recordRevision++
    favoriteChecks.clear()
    $('#command-results')?.dispatchEvent(new Event('prunecheck'))
    const watch = [...ids].filter((id) => id > 0 && id < pruned)
    const gone = new Set()
    for (let pos = 0; pos < watch.length; pos += 200) {
      const group = watch.slice(pos, pos + 200)
      const c = await api('counts?' + new URLSearchParams({ watch: JSON.stringify(group) }))
      if (session !== login || !Array.isArray(c.states)) return
      const present = new Set(c.states.map((v) => v.id))
      for (const id of group) if (!present.has(id)) gone.add(id)
    }
    if (gone.size) {
      for (const read of detailReads) if (gone.has(read.id)) read.expired = true
      for (const id of gone) {
        commandOrigin?.events.delete(id)
        commandOrigin?.missing.delete(id)
      }
      updateRecords([], gone)
      $('#command-results')?.dispatchEvent(new CustomEvent('pruned', { detail: gone }))
      $('#batch-work')?.dispatchEvent(new CustomEvent('pruned', { detail: gone }))
      const id = Number($('#cmdview', dialog)?.dataset.recordId)
      if (gone.has(id)) {
        modal('记录已清理', `<div class="body"><p id="cmdview" role="status">记录 #${id} 已超过保留期限，无法继续查看。</p></div>
          <footer>${commandOrigin ? btn('ArrowLeft', commandOrigin.favorites ? '返回收藏' : '返回历史', 'close') : btn('', '关闭', 'close')}</footer>`, 'detail', 'History')
      }
    }
    checkedPrune = pruned
  } finally {
    if (login === session) checkingPrune = false
  }
}
async function updateCounts() {
  try {
    const request = ++countRequest
    const version = dialogVersion
    const snapshot = records
    const listRequest = requestNumber
    const paged = page === 'tasks' && paginated && (records.length > 0 || nextCursor != null)
    const detail = $('#cmdview[data-watch]', dialog)
    const commands = $('#command-results', dialog)
    let watch = detail ? [Number(detail.dataset.watch)] : []
    if (commands || ((paged || page === 'events' || page === 'history') && !dialog.open && !loadingRows)) {
      const ids = commands ? all('[data-live]', commands).map((row) => Number(row.dataset.event)) :
        records.filter((v) => active(v) || v.state === 'pending').map((v) => v.id)
      if (watchOffset >= ids.length) watchOffset = 0
      watch = ids.slice(watchOffset, watchOffset + 200)
      watchOffset += watch.length
    }
    const query = watch.length ? '?' + new URLSearchParams({ watch: JSON.stringify(watch) }) : ''
    countRefreshPending = true
    const c = await api('counts' + query).finally(() => {
      if (request === countRequest) countRefreshPending = false
    })
    const badge = $('#counts')
    if (!badge || request !== countRequest) return
    badge.hidden = !c.pending && !c.running
    badge.className = c.pending ? 'pending' : 'running'
    const count = c.pending || c.running
    $('span', badge).textContent = count > 99 ? '99+' : count
    badge.title = c.pending ? `查看 ${c.pending} 个待审批任务` : `查看全部任务（${c.running} 个进行中）`
    badge.setAttribute('aria-label', badge.title)
    if (oldCounts.pending != null && c.pending > oldCounts.pending && page !== 'tasks')
      toast('有新的 AI 任务等待审批')
    oldCounts = c
    if (c.cleanup) {
      if (version === dialogVersion) $('.preferences .retention')?.dispatchEvent(new CustomEvent('cleanup', { detail: c.cleanup }))
      // A failed check leaves checkedPrune unchanged for the next poll.
      reconcileHistory(c.cleanup.pruned).catch(() => {})
    }
    // Update the badge, but don't let a late watch supersede a newer list read.
    if (version !== dialogVersion) return
    if (commands && c.states?.length) {
      commands.dispatchEvent(new CustomEvent('recordchange', { detail: c.states }))
      return
    }
    if (detail) {
      const change = c.states?.find((v) => v.id === watch[0])
      if (change && !active(change)) detail.dispatchEvent(new CustomEvent('recordchange', { detail: change }))
      return
    }
    if (dialog.open || snapshot !== records || listRequest !== requestNumber) return
    if (c.states) updateRecords(c.states)
    if (page === 'tasks' && !paged) await refreshRows(true)
  } catch {}
}
function go(id, state = '', source) {
  if (!pages[id]) return
  selectPage(id)
  if (id === 'terminal') {
    layout()
    fit(true)
  } else if (id === 'tokens') refreshTokens()
  else listPage(id, state, '', source)
}
function selectPage(id) {
  closeHostMenu()
  favoriteChecks.clear()
  if (page === 'terminal' && id !== 'terminal') leaveTerminal()
  resetTaskLink()
  if (historyView && id !== 'history') {
    if (location.hash === historyView.fragment) {
      history.replaceState(null, '', location.pathname + location.search)
    } else saveHistoryVisit()
    historyView = null
  }
  dialogVersion++
  page = id
  returnPosition = null
  beginRowRequest()
  clearTimeout(filterTimer)
  $('.shell').classList.remove('mobile-open', 'focus')
  const section = id === 'history' ? 'events' : id
  document.title = pages[section][1] + ' · AiSSH'
  syncSidebar()
  for (const b of all('nav [data-act=page]')) {
    if (b.dataset.id === section) b.setAttribute('aria-current', 'page')
    else b.removeAttribute('aria-current')
  }
  $('.terminal-page').hidden = id !== 'terminal'
  $('#content').hidden = id === 'terminal'
  $('#content').scrollTop = 0
  if (id === 'terminal' || id === 'tokens') $('#content').replaceChildren()
}
function revealHost() {
  const row = $('#sidebar .host.current')
  // Preserve a group's collapsed state when switching tabs or using quick connect.
  const item = row?.closest('details:not([open])') || row
  item?.scrollIntoView({ block: 'nearest' })
}
export function currentHost(id) {
  const changed = activeTarget !== id
  activeTarget = id
  const connected = new Set(tabs.filter((t) => t.state === 'open').map((t) => t.host.id))
  for (const row of all('.host')) {
    const current = row.dataset.host === id
    row.classList.toggle('current', current)
    row.classList.toggle('connected', connected.has(row.dataset.host))
    const button = $('.host-main', row)
    if (button.getAttribute('aria-current') !== String(current)) button.setAttribute('aria-current', current)
  }
  if (changed) revealHost()
}
function hostRow(x) {
  const cloud = x.id === 'cloud'
  const identity = x.name + ' · ' + (cloud ? '默认空间' : targetDetail(x))
  const historyAction = ib('History', '操作历史 · ' + identity, 'history', x.id, 'host-history-link')
  if (x.workspace) {
    const label = spaceLabel(x.workspace)
    return `<div data-host="${h(x.id)}" class="host cloud managed ${x.id === activeTarget ? 'current' : ''}">
      <button class="host-main" data-act="connect" data-id="${h(x.id)}" title="${h(x.name + ' · ' + label)}">
      <span class="cloud-glyph ${ready(x) ? 'online' : ''}">${i(x.workspace.expires ? 'Clock3' : 'Layers', 18)}<b></b></span>
      <span>${h(x.name)}<small>${h(label)}</small></span></button>
      ${historyAction}${ib('Ellipsis', '管理 ' + x.name, 'managespace', x.id)}</div>`
  }
  const hint = !cloud && nameHints.get(x.id)
  const name = hint?.byPort ? tabName(x) : x.name
  const subtitle = hint ? h(hint.byPort ? x.address : hint.short).replace(/[.@:]/g, '$&<wbr>')
    : cloud ? '默认空间' : h(sshLabel(x, false))
  return `<div data-host="${h(x.id)}" class="host ${cloud ? 'cloud' : ''} ${x.id === activeTarget ? 'current' : ''}">
 <button class="host-main" data-act="connect" data-id="${h(x.id)}" title="${cloud ? 'CloudShell · 默认空间' : h(hostTitle(x))}"${hint ? ' aria-label="' + h(identity) + '"' : ''}>
 <span class="cloud-glyph">${i(cloud ? 'Cloud' : 'Server', 18)}</span>
 <span>${h(name)}<small${hint ? ' class="host-endpoint"' : ''}>${subtitle}</small></span></button>
 ${historyAction}${cloud ? '' : ib('Ellipsis', '更多操作 · ' + targetLabel(x), 'hostmenu', x.id)}</div>`
}
function restoreSidebarButton(list, focused) {
  if (!focused) return
  const { id, act } = focused.dataset
  focusSidebar(all('button', list).find((b) => b.dataset.id === id && b.dataset.act === act))
}
function renderSpaces() {
  const cloud = findHost('cloud')
  const html = (cloud ? hostRow(cloud) : '') + spaces().map(hostRow).join('')
  const list = $('#cloud')
  const focused = $('button:focus', list)
  list.innerHTML = html
  $('.space-head').hidden = !html && !spaceLimit
  currentHost(activeTarget)
  restoreSidebarButton(list, focused)
}
function renderHosts() {
  renderSpaces()
  const groups = new Map()
  const remote = hosts.filter((x) => x.id !== 'cloud' && !x.workspace)
  // An empty key cannot collide with a real group, even one called 置顶.
  const pinned = remote.filter((x) => x.pinned)
  if (pinned.length) groups.set('', pinned)
  for (const x of remote) {
    if (x.pinned) continue
    const g = groupName(x.group)
    if (!groups.has(g)) groups.set(g, [])
    groups.get(g).push(x)
  }
  $('#total').textContent = remote.length
  const list = $('#hostlist')
  $('#sidebar').classList.toggle('without-hosts', !remote.length)
  const collapsed = new Set(all('details:not([open])', list).map((el) => el.dataset.group))
  const scroll = list.scrollTop
  const focusedGroup = $('summary:focus', list)?.parentElement.dataset.group
  const focused = $('button:focus', list)
  list.innerHTML =
    [...groups]
      .map(
        ([group, items]) =>
          `<details data-group="${h(group)}" ${collapsed.has(group) ? '' : 'open'}><summary>${i('ChevronRight', 14)}${group ? '' : i('Pin', 13)}<span>${h(group || '置顶')}</span> <small>${items.length}</small></summary>${items.map(hostRow).join('')}</details>`,
      )
      .join('') ||
    `<div class="no-hosts">
       <svg viewBox="0 0 72 56" fill="none" aria-hidden="true">
         <g stroke="currentColor" stroke-linejoin="round">
           <path d="m6 26 21-9 39 8v14L45 51 6 42Z" fill="var(--panel)"/>
           <path d="m6 29 39 9 21-12M45 38v13M10 37l13 3m27-1 12-7m-12 11 12-7"/>
           <path d="m6 13 21-9 39 8v12L45 36 6 27Z" fill="var(--panel)"/>
           <path d="m6 13 39 9 21-10M45 22v14M10 21l13 3m27-1 12-7m-12 11 12-7"/>
         </g>
         <g fill="var(--signal)"><circle cx="37" cy="27" r="2"/><circle cx="37" cy="43" r="2"/></g>
       </svg>
       <p>还没有 SSH 主机</p>
       <small>添加后，点主机名即可连接。</small></div>`
  list.scrollTop = scroll
  if (focusedGroup != null)
    all('summary', list).find((el) => el.parentElement.dataset.group === focusedGroup)?.focus({ preventScroll: true })
  currentHost(activeTarget)
  restoreSidebarButton(list, focused)
  $('#host-menu')?.dispatchEvent(new Event('targetschange'))
}
function refreshTargets() {
  if (historyView) refreshHistoryIdentity()
  $('#jump-search')?.dispatchEvent(new Event('targetschange'))
  $('#command-search')?.dispatchEvent(new Event('targetschange'))
  $('#inspection')?.dispatchEvent(new Event('targetschange'))
  $('.checks', dialog)?.dispatchEvent(new Event('targetschange'))
  if (page === 'tokens') refreshTokens()
  const filter = $('#target')
  if (filter) {
    const id = filter.value
    filter.innerHTML = '<option value="">全部目标</option>' + hostOptions(id)
    if (id && !findHost(id)) filter.add(new Option('已移除的目标', id, true, true))
  }
  refreshTaskTargets()
}
function refreshTaskTargets() {
  // Preserve the target of a draft. A disappearing server must never
  // cause the browser to select the first available server instead.
  const target = $('select[name=target]', dialog)
  if (target) {
    const id = target.value
    target.innerHTML = taskTargets(ready(findHost(id)) ? id : '')
    target.dispatchEvent(new Event('change'))
  }
}
// These writes return the saved public host (or confirm its removal).
// Apply it immediately. A failed list refresh must not invite another write,
// and a list request started before the write must not undo the result.
function savedTarget(id, saved) {
  const original = findHost(id)
  if (!original && !saved) return
  const next = saved && original ? hosts.map((x) => x.id === id ? saved : x) : hosts.filter((x) => x.id !== id)
  if (saved && !original) next.push(saved)
  if ((saved || original).workspace) {
    spaceVersion++
    spaceRefreshPending = false
    applySpaces(next.filter((x) => x.workspace))
  } else {
    hostVersion++
    applyHosts(next.filter((x) => !x.workspace))
    updates?.postMessage('hosts')
    syncHosts().catch(() => {})
  }
}
async function syncHosts() {
  const seq = ++hostVersion
  const remote = (await api('hosts')).filter((x) => !x.workspace)
  if (!loggedIn || seq !== hostVersion) return
  applyHosts(remote)
  return remote
}
function applyHosts(remote) {
  if (JSON.stringify(remote) === JSON.stringify(hosts.filter((x) => !x.workspace))) return
  setHosts([...remote, ...spaces()])
  for (const t of [...tabs]) {
    if (t.host.workspace) continue
    const updated = findHost(t.host.id)
    if (!updated) closeTab(t.uid)
    else t.host = updated
  }
  renderHosts()
  layout()
  refreshTargets()
}
const terminalLimit = 16
function connect(id, fresh = false, saved = '') {
  const host = findHost(id)
  if (!host) return
  if (!ready(host)) return manageSpace(id)
  const old = !fresh && tabs.find((t) => t.host.id === id && t.state !== 'closed')
  if (!old && tabs.length >= terminalLimit) {
    // Keep a search in place, but never leave an already saved form active.
    if (saved && dialog.open) dismiss()
    pauseInput()
    const message = `最多同时打开 ${terminalLimit} 个终端，请先关闭一个再连接。`
    if (dialog.open) {
      showError(dialog, Error(message))
      $('#jump-search')?.focus({ preventScroll: true })
    } else toast(saved ? saved + '。' + message : message)
    return
  }
  if (dialog.open) dismiss()
  // Both paths lay out and focus the chosen terminal. Do not render the old one first.
  selectPage('terminal')
  if (old) activate(old.uid)
  else openTerminal(host)
  if (saved) toast(saved)
}
// Search the same visible fields for both connection and authorization.
// Workspace addresses double as opaque IDs. Only a complete ID can match.
function hostMatches(value, preferPins = false, candidates = hosts) {
  const query = value.toLowerCase()
  const exact = [], partial = [], pinned = []
  const tagSearch = query.startsWith('#')
  const matchesTag = (tag) => tag.toLowerCase().includes(query.slice(1))
  for (const x of candidates) {
    const name = x.name.toLowerCase()
    const ssh = !x.workspace && x.id !== 'cloud'
    if (name === query || x.id === value) exact.push(x)
    else if (preferPins && !query && x.pinned) pinned.push(x)
    else if (tagSearch ? x.memo?.tags?.some(matchesTag) : name.includes(query) ||
      (ssh && groupName(x.group).toLowerCase().includes(query)) ||
      (ssh && sshLabel(x).toLowerCase().includes(query))) partial.push(x)
  }
  const found = exact.concat(pinned, partial)
  const ambiguous = exact.length > 1 || (tagSearch && found.length > 1)
  return { query, tagSearch, matchesTag, exact, found, ambiguous }
}
function palette() {
  modal(
    '快速连接',
    `<div class="body">${search('jump-search', '搜索主机、地址、分组或 #标签')}
     <div class="matches"><div id="jump-results" role="listbox" aria-label="连接目标"></div>
     <div class="host-hint" role="status" hidden>${i('Search', 22)}<strong>没有匹配的连接</strong><span>试试其他主机名、地址或分组</span></div>
     </div>
     <div class="palette-actions">${spaceLimit ? btn('Cloud', '新建 CloudShell', 'newspace') : ''}
     ${btn('Plus', '添加主机', 'addhost')}</div></div>
     <footer><kbd>↑</kbd><kbd>↓</kbd>选择<kbd id="jump-enter">Enter</kbd><span id="jump-action">新建终端</span><kbd>Esc</kbd>关闭</footer>`,
    'palette',
    'Search',
  )
  const input = $('#jump-search')
  const results = $('#jump-results')
  const hint = document.createElement('span')
  hint.id = 'jump-hint'
  hint.setAttribute('role', 'status')
  $('#dialog-title').after(hint)
  input.setAttribute('aria-describedby', hint.id)
  input.setAttribute('role', 'combobox')
  input.setAttribute('aria-controls', results.id)
  input.setAttribute('aria-autocomplete', 'list')
  input.setAttribute('aria-expanded', 'true')
  const matches = $('.matches', dialog)
  let index = 0, picked = false
  function inView(item) {
    const row = item.getBoundingClientRect()
    const view = matches.getBoundingClientRect()
    // Scrolling can round a fractional viewport edge to the nearest pixel.
    // A long endpoint may be taller than the list on a landscape phone.
    return view.height > 0 && row.top >= view.top - 1 && row.top + Math.min(row.height, view.height) <= view.bottom + 1
  }
  // Rotation can clip the highlighted row without changing the selection.
  let listSize
  const resize = new ResizeObserver(([{ contentRect }]) => {
    if (!matches.isConnected) return resize.disconnect()
    const shrank = listSize && (contentRect.height < listSize.height || contentRect.width < listSize.width)
    listSize = contentRect
    if (!shrank || index < 0) return
    const item = results.children[index]
    if (!inView(item)) item.scrollIntoView({ block: 'nearest' })
  })
  resize.observe(matches)
  function select(next, scroll = false) {
    const items = results.children
    if (!items.length || (next < 0 && !scroll)) {
      index = -1
      input.removeAttribute('aria-activedescendant')
      $('#jump-enter').hidden = true
      $('#jump-action').textContent = ''
      return
    }
    hint.textContent = ''
    $('#jump-enter').hidden = false
    items[index]?.setAttribute('aria-selected', 'false')
    index = (next + items.length) % items.length
    const item = items[index]
    item.setAttribute('aria-selected', 'true')
    input.setAttribute('aria-activedescendant', item.id)
    $('#jump-action').textContent = ready(findHost(item.dataset.id)) ? '新建终端' : '管理空间'
    if (scroll) item.scrollIntoView({ block: 'nearest' })
  }
  function draw(keepSelection = false) {
    if (!keepSelection) picked = false
    const selected = keepSelection ? results.children[index] : null
    const previous = selected?.dataset.id
    // Rows above can rewrap without changing the index. Respect manual scrolling away.
    const keepVisible = selected && inView(selected)
    const value = input.value.trim()
    const { query, tagSearch, matchesTag, found, ambiguous } = hostMatches(value, true)
    const connected = new Set(tabs.filter((t) => t.state === 'open').map((t) => t.host.id))
    const highlight = (text) => {
      const match = searchRange(text, query)
      if (!match) return h(text)
      const [start, end] = match
      return h(text.slice(0, start)) + '<mark>' + h(text.slice(start, end)) + '</mark>' + h(text.slice(end))
    }
    results.innerHTML = found.map((x, j) => {
      const cloud = x.id === 'cloud' || x.workspace
      const detail = x.workspace ? spaceLabel(x.workspace) : cloud ? '默认空间' : sshLabel(x)
      const group = cloud ? '' : groupName(x.group)
      const withID = x.id === value || nameHints.get(x.id)?.byID
      const details = [withID && x.id, group, detail].filter(Boolean)
      if (tagSearch) details.push(...(x.memo?.tags || []).filter(matchesTag).map((tag) => '#' + tag))
      const label = [x.name, ...details].join(' · ')
      return `<button role="option" id="jump-${j}" aria-selected="false" tabindex="-1" data-act="newtab" data-id="${h(x.id)}" title="${h(label)}">
        <span class="record-icon">${i(cloud ? 'Cloud' : x.pinned ? 'Pin' : 'Server')}</span>
        <span class="match-text"><strong>${highlight(x.name)}</strong>
          <small>${details.map(highlight).join(' · ')}</small></span>
        ${connected.has(x.id) ? '<span class="live-session">已连接</span>' : ''}
        ${i(ready(x) ? 'ArrowRight' : 'Settings', 15)}</button>`
    }).join('')
    const noResults = $('.host-hint', matches)
    noResults.hidden = !!found.length
    if (!found.length) {
      $('strong', noResults).textContent = tagSearch ? '没有匹配的标签' : '没有匹配的连接'
      $('span', noResults).textContent = tagSearch ? '在主机旁点「…」→「主机备注」添加标签' : '试试其他主机名、地址或分组'
    }
    if (!keepSelection) matches.scrollTop = 0
    // A name can also be another host's ID. Don't guess between exact hits.
    const initial = ambiguous ? -1 : 0
    let next = keepSelection ? found.findIndex((x) => x.id === previous) : initial
    // Only an explicit choice can follow a host past a new first match.
    // An automatic suggestion must not survive a newly ambiguous search.
    if (keepSelection && !picked && (ambiguous || next !== 0)) next = -1
    let message = ''
    if (next < 0 && found.length) message = ambiguous ? '匹配多项，请选择' : '目标已变，请重选'
    else if (previous && !found.length) message = '目标已变，请重搜'
    if (hint.textContent !== message) hint.textContent = message
    select(next, next >= 0 && keepVisible)
  }
  results.onclick = (event) => {
    const item = event.target.closest('button')
    if (item) {
      picked = true
      select([...results.children].indexOf(item))
    }
  }
  input.oninput = () => draw()
  input.addEventListener('targetschange', () => draw(true))
  input.onkeydown = (e) => {
    if (e.isComposing || e.keyCode === 229) return
    if (e.key === 'Escape') {
      // Native search inputs may consume Escape just to clear their text.
      e.preventDefault()
      closeDialog()
    } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      picked = true
      select(index < 0 ? 0 : index + (e.key === 'ArrowDown' ? 1 : -1), true)
    } else if (e.key === 'Enter') {
      e.preventDefault()
      const item = results.children[index]
      if (!item) return
      // Scrolling the list doesn't change the keyboard selection. Show a
      // hidden destination before allowing a fresh Enter to connect to it.
      if (!inView(item)) {
        hint.textContent = '请核对后再按回车'
        item.scrollIntoView({ block: 'start' })
        return
      }
      item.click()
    }
  }
  draw()
  input.focus()
}

const spaceStates = {
  running: '运行中',
  stopped: '已停止',
  creating: '创建中',
  updating: '处理中',
  missing: '空间缺失',
  deleting: '清理中',
  error: '未就绪',
}
const spaces = () => hosts.filter((x) => x.workspace)
const remaining = (s) => Math.ceil((s.expires - Date.now() - serverOffset) / 60000)
export const ready = (x) =>
  !!x &&
  (!x.workspace || (x.workspace.state === 'running' && (!x.workspace.expires || remaining(x.workspace) > 0)))
function spaceLabel(s) {
  if (s.expires && remaining(s) <= 0) return '已到期 · 清理中'
  const mode = s.expires ? '临时' : '持久'
  if (s.state !== 'running') return mode + ' · ' + (spaceStates[s.state] || '未知状态')
  if (!s.expires) return mode + ' · ' + (s.network ? '允许联网' : '网络关闭')
  const minutes = remaining(s)
  const time =
    minutes <= 60 ? minutes + ' 分钟' : Math.floor(minutes / 60) + ' 小时 ' + (minutes % 60) + ' 分'
  return mode + ' · 剩余 ' + time
}
async function syncSpaces() {
  const seq = ++spaceVersion
  spaceRefreshPending = true
  const data = await api('workspaces').finally(() => {
    if (seq === spaceVersion) spaceRefreshPending = false
  })
  if (seq !== spaceVersion || !loggedIn) return
  serverOffset = data.now - Date.now()
  refreshTokenExpiry()
  applySpaces(data.items)
  return true
}
function applySpaces(items) {
  const before = spaces()
  const changed = JSON.stringify(before) !== JSON.stringify(items)
  const hadSharedName = changed && before.some(sharedName)
  const old = before.map((x) => x.id)
  const removed = old.filter((id) => !items.some((x) => x.id === id))
  if (changed) setHosts([...hosts.filter((x) => !x.workspace), ...items])
  for (const t of [...tabs]) {
    if (!t.host.workspace) continue
    const updated = findHost(t.host.id)
    if (!updated || updated.workspace.state === 'stopped') closeTab(t.uid)
    else t.host = updated
  }
  refreshReconnect()
  if (changed) refreshTargets()
  refreshGrantTargets()
  if (!loggedIn) return
  if (changed) {
    // Adding or removing a namesake can change an SSH label as well.
    if (hadSharedName || items.some(sharedName)) {
      renderHosts()
      layout()
    } else renderSpaces()
    $('#cloud .current')?.scrollIntoView({ block: 'nearest' })
  }
  // A temporary space can expire while its last server record still
  // says running. Only refresh the controls whose visible data changed.
  let labelsChanged = false, availabilityChanged = false
  for (const x of items) {
    const sub = $('#cloud [data-host="' + x.id + '"] small')
    if (sub) {
      const label = spaceLabel(x.workspace)
      const button = sub.closest('button')
      if (sub.textContent !== label) {
        labelsChanged = true
        sub.textContent = label
        button.title = x.name + ' · ' + label
      }
      const icon = $('.cloud-glyph', button)
      if (icon.classList.contains('online') !== ready(x)) {
        availabilityChanged = true
        icon.classList.toggle('online', ready(x))
      }
    }
  }
  if (!changed && labelsChanged) $('#jump-search')?.dispatchEvent(new Event('targetschange'))
  if (!changed && availabilityChanged) refreshTaskTargets()
  const restart = $('form[data-restart-space]', dialog)
  if (restart) checkRestart(restart, restart.hasAttribute('aria-busy'))
  const summary = $('.space-summary', dialog)
  const modalID = summary?.dataset.space
  if (modalID && removed.includes(modalID)) dismiss()
  else if (modalID && !dialog.querySelector('[data-op][aria-disabled=true]')) {
    const s = findHost(modalID)?.workspace
    if (!s) dismiss()
    else if (summary.dataset.state !== (s.expires && remaining(s) <= 0 ? 'expired' : s.state))
      manageSpace(modalID)
  }
  if (before.some((x) => removed.includes(x.id) && x.workspace.expires && remaining(x.workspace) <= 0)) {
    toast('临时 CloudShell 已到期，文件已清理')
  }
}
// A poll overlapping a write may already reflect a later stop or removal.
// In that case read the current state before touching tabs or connecting.
async function acceptSpace(saved, snapshot, version, message) {
  if (!loggedIn || version !== dialogVersion) return false
  if (!saved.replayed && snapshot === spaceVersion) {
    savedTarget(saved.id, saved)
  } else {
    const synced = await syncSpaces().catch(() => false)
    if (!loggedIn || version !== dialogVersion) return false
    if (!synced || saved.replayed) {
      dismiss()
      toast(message + (synced ? '，本次重试未重复执行。' : '，当前状态未能确认，请刷新后查看。'))
      return false
    }
  }
  if (!loggedIn || version !== dialogVersion) return false
  const current = findHost(saved.id)
  if (saved.workspace.state === current?.workspace?.state &&
      (saved.workspace.state !== 'running' || ready(current))) return true
  dismiss()
  toast('「' + saved.name + '」' + (current ? '状态已更新，请查看空间列表。' : '已移除。'))
  return false
}
function newSpace() {
  if (!spaceLimit) throw Error('未启用 CloudShell 管理服务')
  if (spaces().length >= spaceLimit)
    throw Error('已达到 ' + spaceLimit + ' 个空间的上限，请先删除不再使用的空间')
  formModal(
    '新建 CloudShell',
    `
    ${field('空间名称', '<input name="name" required maxlength="40" autocomplete="off" placeholder="例如 Codex 开发环境">')}
    <div class="space-types cols" role="radiogroup" aria-label="保留方式">
      <label><input type="radio" name="mode" value="persistent" checked>${i('HardDrive', 18)}<strong>持久</strong><small>保留文件，直至手动删除</small></label>
      <label><input type="radio" name="mode" value="temporary">${i('Clock3', 18)}<strong>临时</strong><small>到期后自动删除所有文件</small></label>
    </div>
    <div id="ttl" hidden>${field('保留时长', `<select name="ttlMinutes">${options({ 5: '5 分钟', 15: '15 分钟', 30: '30 分钟', 60: '1 小时', 240: '4 小时', 720: '12 小时', 1440: '1 天', 4320: '3 天', 10080: '7 天' }, '60')}</select>`)}</div>
    <div class="cols">
      ${field(standalone ? '可用逻辑核数' : 'CPU 上限', `<select name="cpu">${(standalone ? [1, 2, 4] : [0.5, 1, 1.5, 2, 4]).map(n => `<option value="${n}"${n === 1 ? ' selected' : ''}>${n} 核</option>`).join('')}</select>`)}
      ${field(standalone ? '单进程地址空间' : '内存上限', `<select name="memory">${options({ 256: '256 MiB', 512: '512 MiB', 768: '768 MiB', 1024: '1 GiB', 2048: '2 GiB', 4096: '4 GiB' }, '512')}</select>`)}
    </div>
    <label class="space-network"><input type="checkbox" name="network"><span>允许联网<small>使用 ping、SSH 等需要联网。开启后可访问互联网及服务器所在的内网。</small></span></label>
    <div id="space-tip"></div>`,
    '创建并打开',
    async (data, form) => {
      const version = dialogVersion
      const snapshot = spaceRefreshPending ? null : spaceVersion
      const x = await api('workspaces', {
        name: data.name.trim(),
        mode: data.mode,
        ttlMinutes: data.mode === 'temporary' ? Number(data.ttlMinutes) : 0,
        cpu: Number(data.cpu),
        memory: Number(data.memory),
        network: !!data.network,
      })
      const message = x.name + ' 已创建'
      if (await acceptSpace(x, snapshot, version, message) && form.isConnected) connect(x.id, false, message)
    },
    'space-form',
    '',
    'Cloud',
  )
  $('#form').dataset.wait = '正在创建…'
  const explain = () => {
    const temp = $('[name=mode]:checked').value === 'temporary'
    $('#ttl').hidden = !temp
    $('#space-tip').innerHTML = temp
      ? info('创建后开始计时，停止或重启不续期。到期将中断任务并删除文件，审计记录保留。', 'Clock3')
      : info(standalone
          ? '每个空间使用独立用户和工作目录，共享容器资源。文件保存在宿主机，新空间需单独授权给 AI。'
          : '独立容器和工作目录，重建保留 /home/shell。新空间需要单独授权给 AI。')
  }
  for (const el of all('[name=mode]')) el.onchange = explain
  explain()
  $('[name=name]').focus()
}
function manageSpace(id) {
  const x = findHost(id)
  if (!x?.workspace) return toast('工作空间不存在或已到期')
  const s = x.workspace
  const running = ready(x)
  const expired = s.expires && remaining(s) <= 0
  const busy = expired || ['updating', 'creating', 'deleting'].includes(s.state)
  const control = (op, icon, label, cls = '') =>
    `<button type="button" class="btn ${cls}" data-act="spaceaction" data-op="${op}" data-id="${h(id)}">${i(icon, 15)}${label}</button>`
  modal(
    '管理 CloudShell',
    `<div class="body">
    <div class="space-summary" data-space="${h(id)}" data-state="${h(expired ? 'expired' : s.state)}"><div class="emptyicon">${i(s.expires ? 'Clock3' : 'Cloud', 23)}</div>
      <div><h3>${h(x.name)}</h3><small>${s.expires ? '临时' : '持久'} · ${s.network ? '允许联网' : '网络关闭'}</small></div>
      <span class="status ${running ? 'success' : ''}"><b></b>${expired ? '已到期' : spaceStates[s.state]}</span>
    </div>
    ${dl([['资源上限', s.cpu + (standalone ? ' 逻辑核 · 单进程地址空间 ' : ' 核 CPU · ') + s.memory + ' MiB'], ['工作目录', standalone ? '/config/workspaces/' + id : '/home/shell'], ['创建时间', date(s.created)], ...(s.expires ? [['到期时间', date(s.expires)]] : [])])}
    <div class="space-id"><small>CLI / MCP 目标 ID</small><div class="code">${h(id)}${ib('Copy', '复制目标 ID', 'copycode')}</div></div>
    ${s.expires ? info('到期时会中断所有任务并删除工作文件，审计记录保留。', 'Clock3') : ''}
    ${s.state === 'missing' || s.state === 'error' ? info('请检查管理服务与数据挂载，然后尝试重建。原工作目录会保留。', 'TriangleAlert') : ''}
    ${
      busy
        ? ''
        : `<div class="space-controls">
      ${running ? control('stop', 'Power', '停止') + control('restart', 'RefreshCw', '重启') : ''}
      ${control('rebuild', 'ListRestart', '重建')}
      ${running ? btn('KeyRound', '授权 AI', 'spacetoken', id) : ''}
    </div>`
    }
    ${errorBox}</div><footer>
    ${!busy ? control('delete', 'Trash2', '删除', 'danger push') : ''}
    ${btn('', '关闭', 'close')}
    ${running ? btn('SquareTerminal', '打开终端', 'connect', id, 'primary') : !busy && s.state === 'stopped' ? control('start', 'Play', '启动并打开', 'primary') : ''}
    </footer>`,
    'space-detail',
    'CloudCog',
  )
}
function checkRestart(form, pending = false) {
  if (!form.isConnected) return false
  const x = findHost(form.dataset.restartSpace)
  const s = x?.workspace
  const expired = s?.expires && remaining(s) <= 0
  // A poll can observe our own restart while the manager is working.
  if (s && !expired && (s.state === 'running' || (pending && s.state === 'updating'))) return true
  const state = !s ? '已移除' : expired ? '已到期' : s.state === 'stopped' ? '已停止' : '状态已变化'
  if (expired) renderSpaces()
  dismiss()
  toast((x ? '「' + x.name + '」' : '此空间') + state + '，重启确认已失效。')
  return false
}
async function spaceAction(id, op) {
  const x = findHost(id)
  if (!x?.workspace) return toast('工作空间不存在或已到期')
  const remove = op === 'delete'
  const restart = op === 'restart'
  const label = { start: '启动', stop: '停止', restart: '重启', rebuild: '重建', delete: '删除' }[op]
  // Only a new confirmation creates a new intent, even if the first response was lost.
  const request = restart || op === 'rebuild' ? { request_id: newRequestID() } : {}
  const run = async (confirm, form) => {
    if (restart && !checkRestart(form)) return
    const version = dialogVersion
    const snapshot = spaceRefreshPending ? null : spaceVersion
    const path = 'workspaces/' + id
    let saved
    try {
      saved = remove ? await api(path, { confirm }, 'DELETE') : await api(path + '/' + op, request)
    } catch (err) {
      if (!request.request_id || !form.isConnected || err.name === 'AbortError') throw err
      if (!err.status || err.status >= 500) {
        form.dataset.retry = '重试原请求'
        throw Error('未能确认' + label + '结果。可重试原请求，已完成的操作不会重复执行。')
      }
      if (![404, 409, 410].includes(err.status)) throw err
      const refreshed = await syncSpaces().then(() => true, () => false)
      if (!form.isConnected) return
      dismiss()
      // 409 can also mean a busy workspace. Only 404/410 confirm it is unavailable.
      if (!refreshed && err.status !== 409) savedTarget(id, null)
      toast(refreshed ? err.message : err.message + '（空间列表刷新失败）')
      return
    }
    const message = x.name + ' 已' + label
    if (remove) savedTarget(id, null)
    else if (!(await acceptSpace(saved, snapshot, version, message))) return
    if (!loggedIn || version !== dialogVersion) return
    for (const t of [...tabs]) if (t.host.id === id) closeTab(t.uid)
    dismiss()
    if (!remove && op !== 'stop') connect(id, false, message)
    else toast(message)
  }
  if (op === 'start') {
    const start = $('[data-op=start]', dialog)
    const label = start.innerHTML
    const controls = all('[data-op], [data-act=close]', dialog)
    controls.forEach((button) => (button.disabled = true))
    $('.error', dialog).hidden = true
    start.textContent = '正在启动…'
    try {
      await run()
    } finally {
      start.innerHTML = label
      controls.forEach((button) => (button.disabled = false))
    }
    return
  }
  const note = remove
    ? '将永久删除空间和所有工作文件，撤销该空间的 AI 授权。此操作无法撤销。保留期内仍可在「审计」中搜索原空间名，查看操作历史。'
    : op === 'rebuild'
      ? '将重置运行环境。工作目录中的文件、空间 ID 和 AI 授权会保留。'
      : '工作目录会保留。' + (x.workspace.expires ? '临时空间的到期时间不变。' : '')
  formModal(
    label + ' CloudShell',
    `
     <p class="explain">确定${label}「${h(x.name)}」吗？这会断开该空间的终端连接。${note}</p>
     ${remove ? field('输入完整的空间名称确认删除', '<input name="confirm" required autocomplete="off" placeholder="' + h(x.name) + '">') : ''}`,
    remove ? '永久删除' : '确认' + label,
    (data, form) => run(data.confirm, form),
    'compact' + (remove ? ' danger-confirm' : ''),
    '',
    'CloudCog',
  )
  const form = $('#form')
  form.dataset.wait = '正在' + label + '…'
  if (restart) form.dataset.restartSpace = id
}

async function changeHost(path, body, method) {
  try {
    return await api(path, body, method)
  } catch (err) {
    // Refresh the next editor without holding the current form open on a slow read.
    if (body.baseRevision !== undefined && loggedIn && (err.status === 404 || err.status === 409))
      syncHosts().catch(() => {})
    throw err
  }
}
export async function savePreference(id, kind, data) {
  const original = findHost(id)
  if (!original) throw Error('这台主机已被移除。')
  let saved
  try {
    saved = await changeHost('hosts/' + encodeURIComponent(id) + '/' + kind, data, 'PUT')
  } catch (err) {
    if (err.name === 'AbortError' || (err.status && err.status < 500)) throw err
  }
  if (saved?.id === id && findHost(id) === original) return savedTarget(id, saved)

  // A lost receipt can already have changed AI visibility. Confirm all fields
  // against a fresh list, also when another window changed this host meanwhile.
  const remote = await syncHosts().catch((err) => {
    if (err.name === 'AbortError') throw err
  })
  if (!remote) throw Error(kind === 'pin' ? '暂时无法确认置顶状态，请刷新后核对。' :
    '暂时无法确认备注和共享设置是否已保存。请保留草稿，恢复连接后核对。')
  const current = remote.find((host) => host.id === id)
  if (!current) throw Error('这台主机已被移除。')
  if (kind === 'pin') {
    if (!!current.pinned !== data.pinned) throw Error('置顶状态与操作不一致，请核对后重试。')
  } else {
    const note = data.note.trim()
    const shared = !!(data.shareNote && (note || data.tags.length))
    if ((current.memo?.note || '') !== note || JSON.stringify(current.memo?.tags || []) !== JSON.stringify(data.tags) ||
        !!current.shareNote !== shared)
      throw Error('服务端的备注或共享设置与草稿不同。当前' + (current.shareNote ? '已开启' : '已关闭') + ' AI 共享，请核对后再保存。')
  }
  updates?.postMessage('hosts')
}
function hostForm(id) {
  const x = findHost(id),
    editing = !!x
  const text = (name, value, ph, req = 'required') =>
    `<input name="${name}" autocomplete="off" autocapitalize="none" spellcheck="false" value="${h(value)}" placeholder="${h(ph)}" ${req}>`
  let pin = x?.fingerprint || '', revision = 0
  formModal(
    editing ? '编辑主机' : '添加主机',
    `
 <div class="cols">${field('主机名称', text('name', x?.name, '例如 web-01'))}
 ${field('分组', text('group', x?.group, '可选', 'list="groups"') + `<datalist id="groups">${[...new Set(hosts.map((v) => v.group).filter(Boolean))].map((g) => `<option value="${h(g)}">`).join('')}</datalist>`)}</div>
 <div class="cols addr">${field('主机地址', text('address', x?.address, 'IP 地址或域名', editing ? 'readonly' : 'required'))}
 ${field('端口', `<input type="number" required name="port" min="1" max="65535" value="${x?.port || 22}" ${editing ? 'readonly' : ''}>`)}</div>
 <div class="cols">${field('SSH 用户', text('user', x?.user, '用户名', editing ? 'readonly' : 'required'))}
 ${field('认证方式', `<select name="auth">${options({ key: 'SSH 私钥', password: '密码' }, x?.auth)}</select>`)}</div>
 <div id="credentials"></div>
 <div id="pin" role="status"></div>
 ${editing ? info('地址、端口、用户和指纹与授权绑定。如需更改，请创建新主机。') : info('首次连接先读取指纹，确认后才发送凭据。')}`,
    editing ? '验证并保存' : '获取主机指纹',
    async (data, form) => {
      const v = { ...data, id, port: Number(data.port), fingerprint: pin }
      if (v.passphrase && !v.secret) throw Error('更换私钥口令时请一并填写私钥')
      if (!pin) {
        const request = revision
        const { name, address, port, user, auth, group } = v
        let result
        try {
          result = await api('hosts/fingerprint', { name, address, port, user, auth, group })
        } catch (err) {
          if (revision !== request) return
          throw err
        }
        if (!form.isConnected || revision !== request) return
        pin = result.fingerprint
        form.dataset.wait = '正在连接…'
        $('#pin').innerHTML =
          `<div class="pin">${i('Fingerprint')}<div>请在服务器控制台核对 ${h(sshLabel(v))} 的指纹
            <div class="pin-value"><code id="host-fingerprint">${h(pin)}</code>${ib('Copy', '复制主机指纹', 'copycode', 'host-fingerprint')}</div>
          </div></div>`
        $('footer', form).scrollIntoView({ block: 'nearest' })
        $('[type=submit]', form).setAttribute('aria-describedby', 'pin')
        $('[type=submit]', form).textContent = '信任指纹并连接'
        return
      }
      if (editing) {
        const latest = findHost(id)
        if (!latest) throw Error('这台主机已被移除，无法保存编辑。')
        if (latest.revision !== x.revision || latest.name !== x.name || latest.group !== x.group || latest.auth !== x.auth)
          throw Error('这台主机已被修改，本次编辑未保存。请重新打开主机，核对后再编辑。')
        v.baseRevision = x.revision || ''
      }
      const saved = await changeHost('hosts', v)
      savedTarget(saved.id, saved)
      if (!form.isConnected) return
      if (!editing) return connect(saved.id, false, '主机已添加')
      dismiss()
      toast('主机已更新')
    },
    '',
    editing ? btn('Trash2', '删除', 'removehost', id, 'danger push') : '',
    'Server',
  )
  function credentials() {
    const type = $('[name=auth]').value,
      keep = x?.auth === type
    $('#credentials').innerHTML =
      type === 'password'
        ? field(
            '登录密码',
            password('secret', 'new-password', keep ? '留空以保留原凭据' : '请输入 SSH 密码', !keep),
          )
        : field(
            'SSH 私钥',
            `<textarea spellcheck="false" name="secret" rows="4" ${keep ? '' : 'required'} placeholder="${keep ? '留空以保留原凭据' : '-----BEGIN OPENSSH PRIVATE KEY-----'}"></textarea>`,
          ) + field('私钥口令', password('passphrase', 'new-password', '未加密可留空', false))
  }
  credentials()
  if (pin) $('#form').dataset.wait = '正在保存…'
  if (editing) $('[data-act=removehost]', dialog).dataset.revision = x.revision || ''
  $('[name=auth]').onchange = credentials
  if (!editing)
    for (const name of ['address', 'port', 'user'])
      $('[name=' + name + ']').oninput = () => {
        revision++
        pin = ''
        delete $('#form').dataset.wait
        $('#pin').innerHTML = ''
        $('#form .error').hidden = true
        $('#form [type=submit]').removeAttribute('aria-describedby')
        $('#form [type=submit]').textContent = '获取主机指纹'
      }
}
function removeHost(id, button) {
  const baseRevision = button.dataset.revision
  const current = () => {
    const host = findHost(id)
    if (!host) throw Error('这台主机已被移除。')
    if ((host.revision || '') !== baseRevision) throw Error('这台主机已被修改，未执行删除。请重新打开主机并核对。')
    return host
  }
  const { name } = current()
  const editor = [...dialog.children]
  const scroll = dialog.scrollTop
  confirmAction(
    '删除主机',
    '确定移除「' + name + '」、备注、保存的凭据和该主机的 AI 授权吗？只授权此主机的令牌将失效。操作历史和命令收藏将保留至到期。',
    '删除',
    async () => {
      current()
      await changeHost('hosts/' + id, { revokeGrants: true, baseRevision }, 'DELETE')
      savedTarget(id)
      toast('主机已移除')
    },
  )
  // Keep the actual controls and their handlers only until the user decides.
  $('#form').addEventListener('cancel', (event) => {
    event.preventDefault()
    dialogVersion++
    dialog.className = ''
    dialog.replaceChildren(...editor)
    dialog.scrollTop = scroll
    $('[data-act=removehost]', dialog).focus({ preventScroll: true })
  })
}
function taskForm(previous) {
  if (!hosts.length) {
    hostForm('')
    return
  }
  if (!hosts.some(ready)) {
    toast('没有可用的执行目标，请先启动 CloudShell 或添加主机')
    return
  }
  // Don't silently redirect a draft to an unrelated host.
  const requested = previous?.target || selectedTerminalTarget()
  const target = ready(findHost(requested)) ? requested : ''
  // Retrying a timed-out POST must never trigger a second execution.
  const attempts = new Map()
  const timeout = previous?.timeout || 900
  const timeouts = { 60: '1 分钟', 900: '15 分钟', 3600: '1 小时', 21600: '6 小时', 86400: '24 小时' }
  // CLI and MCP accept any whole number of seconds, including non-presets.
  timeouts[timeout] ??= timeout + ' 秒'
  formModal(
    '后台执行',
    `${field('执行目标', `<select name="target" required>${taskTargets(target)}</select>`, '<code id="task-endpoint" hidden></code>')}
 <div id="task-expiry" role="status" hidden></div>
 ${field('命令', '<textarea name="command" class="cmd" rows="5" spellcheck="false" autocapitalize="off" autocorrect="off" autocomplete="off" placeholder="例如 df -h" required></textarea>')}
 ${field('超时时间', `<select name="timeout">${options(timeouts, String(timeout))}</select>`)}
 ${info('在独立 SSH 会话中执行，关闭浏览器不影响任务。不继承终端的当前目录和环境变量。请勿把密钥或密码写进命令。', 'Clock3')}`,
    '提交任务',
    async (data, form) => {
      if (!ready(findHost(data.target))) {
        refreshTaskTargets()
        throw Error('执行目标已不可用，请重新选择')
      }
      const content = JSON.stringify(data)
      if (!attempts.has(content)) attempts.set(content, newRequestID())
      let v
      try {
        v = await api('tasks', {
          ...data,
          timeout: Number(data.timeout),
          request_id: attempts.get(content),
        })
      } catch (err) {
        if (err.name === 'AbortError' || (err.status && err.status < 500 && err.status !== 408)) throw err
        throw Error('未能确认提交结果。请原样重试以核对原任务，修改内容后提交会创建新任务。')
      }
      if (!form.isConnected) return
      if (!matchesRecord(v, { kind: 'task', target: data.target }) || v.state === 'pending')
        throw Error('任务回执与提交内容不符。请原样重试或到「任务」核对，避免重复执行。')
      // Replace the form in place, so a deferred review link opens only
      // after the user closes the submitted task.
      go('tasks')
      try {
        await showDetail(v.id, 'events', null, v)
      } catch {
        // A replayed receipt may be final, but never contains the stored log.
        if (form.isConnected) await displayDetail(v, null, { incomplete: true })
      }
    },
    'task-form',
    '',
    'SquareTerminal',
  )
  $('#form').dataset.wait = '正在提交…'
  // The HTML parser removes an initial newline inside a textarea.
  if (previous) $('[name=command]', dialog).value = previous.detail
  const select = $('[name=target]')
  const endpoint = $('#task-endpoint')
  let hadTarget = !!(previous?.target || activeTarget)
  select.onchange = () => {
    const selected = findHost(select.value)
    endpoint.textContent = selected && (sharedName(selected) || (!selected.workspace && selected.id !== 'cloud'))
      ? targetDetail(selected) : ''
    endpoint.hidden = !endpoint.textContent
    select.title = selected ? targetLabel(selected) : ''
    if (selected) hadTarget = true
    if (!ready(selected) && hadTarget) {
      $('#task-expiry').hidden = false
      $('#task-expiry').innerHTML = info('原执行目标已不可用。请核对命令，手动选择其他目标。', 'TriangleAlert')
      return
    }
    const expires = selected?.workspace?.expires
    $('#task-expiry').hidden = !expires
    if (expires)
      $('#task-expiry').innerHTML = info(
        '临时空间将于 ' + date(expires) + ' 到期，届时未完成的任务也会中断。',
        'Clock3',
      )
  }
  select.onchange()
  if (!target) select.focus()
}
function taskTargets(value) {
  return (value ? '' : '<option value="" disabled selected>请选择执行目标</option>') + hostOptions(value, true)
}
function pageTitle(title, desc, actions = '') {
  return `<div class="page-title"><div><h1>${h(title)}</h1><p>${h(desc)}</p></div><div class="actions">${actions}</div></div>`
}
function listPage(id, state, markup = '', restore) {
  const savedFilters = restore?.filters
  const jobs = id === 'tasks'
  records = []
  watchOffset = 0
  nextCursor = null
  paginated = false
  loadingRows = false
  filterKey = ''
  $('#content').innerHTML = markup || `<section class="wrap">
 ${pageTitle(jobs ? '后台任务' : '操作审计', jobs ? '审批 AI 请求，查看独立于浏览器运行的任务。' : '查找登录、终端、命令、巡检和授权记录，查看会话回放。', ib('RefreshCw', '刷新', 'refresh') + (jobs ? btn('Plus', '新建任务', 'newtask', '', 'primary') : btn('Download', '导出记录', 'exportLogs')))}
 <div class="filters"><div class="filter-search">
 ${search('query', jobs ? '任务、主机、发起方或 #编号' : '命令、主机、来源 IP 或 #编号')}
 ${ib('RotateCcw', '重置全部筛选', 'resetfilters')}</div>
 ${jobs ? '' : `<select id="kind" aria-label="类型"><option value="">全部类型</option>${options({ commands: '全部命令', favorites: '命令收藏', ...kinds })}</select>`}
 <select id="target" aria-label="目标"><option value="">全部目标</option>${hostOptions()}</select>
 <select id="state" aria-label="状态"><option value="">全部状态</option>${options(states, state)}</select></div>
 <div class="table"><div class="thead row"><span>${jobs ? '任务 / 命令' : '操作记录'}</span><span>目标</span><span>发起方</span><span>状态</span><span>开始时间</span><span></span></div><div id="rows"></div></div>
 <div class="more" hidden>${btn('ChevronDown', '加载更多', 'more')}</div></section>`
  if (savedFilters) {
    $('#query').value = savedFilters.get('q') || ''
    for (const select of all('.filters select')) {
      const value = select.id === 'kind' && savedFilters.has('favorites') ? 'favorites' : savedFilters.get(select.id)
      if (value == null) continue
      select.value = value
      if (select.id === 'target' && value && !select.value)
        select.add(new Option('已移除的目标', value, true, true))
    }
    if (id === 'history') setInitiator(savedFilters.get('initiator') || '')
  }
  for (const b of all('.filters select')) b.onchange = () => refreshRows()
  const query = $('#query')
  function scheduleSearch(event) {
    if (!query.isConnected) return
    clearTimeout(filterTimer)
    beginRowRequest()
    loadingRows = 'manual'
    $('.more').hidden = true
    // Keep polls and a pending debounce from submitting an IME candidate.
    if (event.isComposing || event.type === 'compositionstart') return
    filterTimer = setTimeout(() => {
      // If the user undid their edit, keep all pages and their cursor.
      if (records.length && listFilters().toString() === filterKey) {
        loadingRows = false
        $('.more').hidden = !nextCursor
      } else refreshRows()
    }, 220)
  }
  query.oninput = scheduleSearch
  query.addEventListener('compositionstart', scheduleSearch)
  query.addEventListener('compositionend', scheduleSearch)
  returnPosition = restore
  refreshRows()
}
// Never pull extra pages just to restore focus. If the original record is
// older, follow the user as they request more pages with the keyboard.
function restoreListPosition(rows, keyboard = false) {
  const saved = returnPosition
  returnPosition = null
  if (!saved || dialog.open) return false
  const active = document.activeElement
  // Restoring the search caret before the rows arrive should not cancel
  // restoration of the list's scroll position.
  const inSearch = saved.caret && active === $('#query')
  if (!keyboard && !inSearch && active !== document.body && !active?.matches('[data-act=historyBack]')) return false
  const record = saved.focus && $('.record[data-id="' + saved.focus.id + '"]', rows)
  if (saved.focus && !record) {
    if (nextCursor && nextCursor > saved.focus.id) {
      returnPosition = saved
      const more = $('.more [data-act=more]')
      more.focus()
      more.scrollIntoView({ block: 'nearest' })
      return true
    }
    if (!keyboard) focusRecord(saved.focus)
    return false
  }
  const content = $('#content')
  if (record && saved.offset != null) {
    // Newer events may have moved this row while the history was open.
    content.scrollTop += record.getBoundingClientRect().top - content.getBoundingClientRect().top - saved.offset
  } else content.scrollTop = saved.scroll
  if (record) {
    record.focus({ preventScroll: true })
    record.scrollIntoView({ block: 'nearest' })
  }
  return true
}
// List controls belong to the latest request. A slower previous filter must
// neither keep the new view locked nor unlock a newer click when it settles.
function beginRowRequest(button) {
  // Cancel an obsolete search immediately, including on input, navigation and logout.
  rowController?.abort()
  rowController = null
  rowButton?.removeAttribute('aria-disabled')
  rowButton = button
  rowButton?.setAttribute('aria-disabled', 'true')
  return ++requestNumber
}
function setInitiator(id) {
  for (const b of all('#initiator [data-act=pickInitiator]')) b.setAttribute('aria-pressed', b.dataset.id === id)
}
function listFilters() {
  const q = new URLSearchParams({
    kind: $('#kind')?.value || '',
    q: $('#query').value.trim(),
    target: page === 'history' ? historyView.id : $('#target').value,
    state: $('#state').value,
  })
  if (q.get('kind') === 'favorites') {
    q.set('kind', 'commands')
    q.set('favorites', '1')
  }
  if (page === 'history') q.set('initiator', $('#initiator [aria-pressed=true]').dataset.id)
  return q
}
function hasListFilters(q) {
  return q.get('kind') || q.get('state') || q.get(page === 'history' ? 'initiator' : 'target')
}
async function refreshRows(quiet = false, button, keyActivation = false) {
  const jobs = page === 'tasks'
  const rows = $('#rows')
  const more = button?.dataset.act === 'more'
  // Don't supersede a slow poll with the next poll. Manual actions still take priority.
  if (!rows || (quiet && loadingRows) || (more && loadingRows === 'manual')) return
  if (!quiet && !more) {
    clearTimeout(filterTimer)
    if (filterKey) returnPosition = null
  }
  const q = listFilters()
  const key = q.toString()
  $('.filters [data-act=resetfilters]').hidden = !hasListFilters(q)
  if (more && (!nextCursor || key !== filterKey)) return
  if (more) q.set('before', nextCursor)
  const seq = beginRowRequest(button)
  loadingRows = quiet ? 'poll' : 'manual'
  if (filterKey !== key) {
    favoriteChecks.clear()
    filterKey = key
    records = []
    nextCursor = null
    paginated = false
    rows.innerHTML = loading('正在读取记录…')
    $('.more').hidden = true
  }
  const revision = recordRevision
  const scroll = more && $('#content').scrollTop
  const stale = () => seq !== requestNumber || !rows.isConnected
  try {
    rowController = new AbortController()
    const list = await api((jobs ? 'tasks?' : 'events?') + q, null, 'GET', rowController.signal)
    if (stale()) return
    // A task or favorite can change on either side of the cursor while
    // this page is in flight. Re-read only that page, keeping earlier rows.
    if (revision !== recordRevision) {
      loadingRows = false
      return refreshRows(quiet, button, keyActivation)
    }
    if (page === 'history' && !more) hydrateHistoryLabel(list[0]?.label)
    // An empty probe after exactly 50 rows is still the live first page.
    // Keep a confirmed end hidden while the first page has the same tail.
    const tail = list.length >= 50 ? list.at(-1).id : null
    if (!quiet || nextCursor || tail !== records.at(-1)?.id) nextCursor = tail
    paginated = more && (paginated || list.length > 0)
    // Firefox can keep a restored button focused without matching
    // :focus-visible, even when the next click comes from Enter.
    // Scrolling away during a slow request takes precedence over refocusing.
    const keyboard = more && Math.abs($('#content').scrollTop - scroll) < 2 &&
      (button.matches(':focus-visible') || (keyActivation && document.activeElement === button))
    const lastPage = keyboard && !nextCursor
    if (more && !keyboard) returnPosition = null
    const previous = records.length
    $('.more').hidden = !nextCursor
    if (more && previous) {
      records = records.concat(list)
      rows.insertAdjacentHTML('beforeend', listHTML(list, previous))
      if (keyboard && restoreListPosition(rows, true)) return
      if (lastPage) {
        const el = rows.children[previous] || rows.lastElementChild
        const record = $('.record', el) || el
        record.focus()
      }
      return
    }
    // Streaming output advances updated without changing any visible column.
    const visible = (v) => active(v) ? { ...v, updated: 0 } : v
    const same = list.length > 0 && list.length === records.length &&
      JSON.stringify(list.map(visible)) === JSON.stringify(records.map(visible))
    records = list
    if (dialog.open) $('#cmdview', dialog)?.dispatchEvent(new Event('recordchange'))
    if (same || (quiet && !list.length && rows.querySelector('.no-records'))) return
    const restore = lastPage || rows.contains(document.activeElement) && !previous
    renderRows(quiet)
    if (!quiet && restoreListPosition(rows, keyboard)) return
    if (restore) ($('.record', rows) || $('#query')).focus()
  } catch (e) {
    if (!stale() && !quiet) {
      if (records.length) toast(e.message)
      else {
        const retry = rows.contains(document.activeElement)
        rows.innerHTML = empty('Unplug', '未能读取记录', e.message, btn('RefreshCw', '重试', 'refresh'))
        if (retry) $('button', rows).focus()
      }
    }
  } finally {
    if (seq === requestNumber) {
      rowController = null
      loadingRows = false
      rowButton?.removeAttribute('aria-disabled')
      rowButton = null
    }
  }
}
function loading(message) {
  return `<div class="loading" role="status">${i('LoaderCircle')}${h(message)}</div>`
}
// Polling can replace a focused row, or remove it from a live filter
// while the dialog is open. Keep focus on the same record or its neighbor.
function focusedRecord() {
  const el = document.activeElement
  if (!el?.matches('#rows .record, #rows .command-star')) return
  return { page, id: Number(el.dataset.id), star: el.matches('.command-star') }
}
function focusRecord(saved) {
  if (saved?.page !== page) return
  if (saved.star) {
    const star = $('#rows .command-star[data-id="' + saved.id + '"]')
    if (star) return star.focus({ preventScroll: true })
  }
  const rows = all('#rows .record')
  // IDs descend even if several rows before the focused one disappeared.
  const el = rows.find((b) => Number(b.dataset.id) <= saved.id) || rows.at(-1) || $('#query')
  el?.focus({ preventScroll: true })
}
function listHTML(list, start = 0) {
  return page === 'history'
    ? list.map((row, index) => historyEntry(row, records[start + index - 1])).join('')
    : list.map(recordHTML).join('')
}
function renderRows(quiet = false) {
  const jobs = page === 'tasks'
  const q = new URLSearchParams(filterKey)
  const rows = $('#rows')
  const focused = focusedRecord()
  if (!records.length) {
    const filtered = q.get('q') || hasListFilters(q)
    const heading = nextCursor ? '本页记录的状态已更新' : filtered ? '没有匹配的记录'
      : page === 'history' ? '暂无操作记录' : jobs ? '暂无后台任务' : '暂无审计记录'
    const message = nextCursor ? '可继续加载更早的记录。' : filtered ? '请尝试其他关键词或筛选条件。'
      : page === 'history' ? (findHost(historyView.id) ? '这里会显示你和 AI 的操作。' : '当前审计记录中未找到这个目标的操作。')
      : jobs ? '你和 AI 提交的后台任务会出现在这里。' : '登录、连接和执行命令后，可在这里查看记录。'
    rows.innerHTML = `<div class="no-records">${empty(jobs ? 'ListChecks' : 'History', heading, message,
      filtered && !nextCursor ? btn('RotateCcw', '清除筛选', 'resetfilters') : '')}</div>`
    focusRecord(focused)
    return
  }
  // A first-page poll can prepend newer tasks while the user reads older ones.
  const content = $('#content')
  let anchor
  if (quiet && content.scrollTop) {
    const top = content.getBoundingClientRect().top
    if (rows.getBoundingClientRect().top < top)
      anchor = all('.record', rows).find((el) => el.getBoundingClientRect().bottom > top)
  }
  const y = anchor?.getBoundingClientRect().top
  rows.innerHTML = listHTML(records)
  if (anchor) {
    const el = $('[data-id="' + anchor.dataset.id + '"]', rows)
    if (el) content.scrollTop += el.getBoundingClientRect().top - y
  }
  focusRecord(focused)
}
function recordHTML(v) {
  const jobs = page === 'tasks'
  const kind = recordKind(v)
  const stamp = date(v.at)
  const duration = jobs && v.updated > v.at && !active(v) && v.state !== 'pending'
    ? ' · ' + seconds(v.updated - v.at) : ''
  const detail = v.inspection ? '只读巡检 · 主机概览' : v.detail || kinds[kind]
  const label = v.label || '工作台'
  const split = label.lastIndexOf(' · ')
  const target = split > 0 ? label.slice(0, split) : label
  const address = split > 0 ? label.slice(split + 3) : ''
  return `<button class="row record" data-act="detail" data-id="${v.id}">
      <div class="record-main">
        ${jobs ? '' : `<span class="record-icon">${i(kindIcons[v.inspection ? 'inspect' : kind] || 'FileText', 17)}</span>`}
        <div><span class="cmdline">${h(detail)}</span>
        <small class="record-meta"><code>#${v.id}</code>${jobs ? duration : ' · ' + h(kinds[kind])}${v.code != null ? ' · exit ' + v.code : ''}</small></div>
      </div>
      <span class="record-context">
        <span class="record-target" title="${h(label)}">${h(target)}${address ? `<small>${h(address)}</small>` : ''}</span>
        <span class="record-actor" title="${h(v.actor + ' · ' + v.source)}">${h(v.actor)}<small>${h(v.source)}</small></span>
      </span>
      ${status(v.state)}<span class="date" title="${stamp}">${stamp.slice(5, 16)}</span>${i('ChevronRight', 15)}</button>`
}
const dl = (items) => `<dl>${items.map(([k, v, target]) => {
  if (!target) return `<dt>${h(k)}</dt><dd>${h(v)}</dd>`
  const title = h('操作历史 · ' + v)
  return `<dt>${h(k)}</dt><dd class="detail-target"><span>${h(v)}</span>
    <button type="button" data-act="history" data-id="${h(target)}" data-label="${h(v)}"
      title="${title}" aria-label="${title}">${i('History', 15)}操作历史</button></dd>`
}).join('')}</dl>`
function olderTask(v, known) {
  return known?.kind === 'task' && advancesRecord(v, known)
}
const listedRecord = (id) => records.find((row) => row.id === Number(id))
function matchesRecord(v, expected) {
  return Number.isSafeInteger(v?.id) && v.id > 0 &&
    (v.kind !== 'task' || (v.target && Object.hasOwn(states, v.state))) &&
    (!expected || (v.kind === expected.kind && v.target === expected.target))
}
// A detail read (including a live task poll) can start before a star changes
// and finish afterwards. Keep the confirmed change for that read only.
async function readDetail(id, collection = 'events', expected) {
  const read = { id: Number(id) }
  detailReads.add(read)
  try {
    const v = await api(collection + '/' + id)
    if (read.expired) throw Object.assign(Error('记录已超过保留期限，已自动清理。'), { status: 410 })
    if (v?.id !== read.id || (collection === 'tasks' && v.kind !== 'task') || !matchesRecord(v, expected))
      throw Error('记录编号或目标不一致，请刷新后重试。')
    if (read.favorite != null) v.favorite = read.favorite
    return v
  } finally {
    detailReads.delete(read)
  }
}
async function showDetail(id, collection = 'events', button, receipt) {
  if (collection !== 'tasks') resetTaskLink()
  const request = ++dialogVersion
  // A refresh or resize can replace the button without changing what the
  // user is viewing. Match the list filters or the specific terminal record.
  const preview = button?.closest('.command-preview')
  const filters = button?.closest('#rows') && filterKey
  const bar = button?.closest('#statusbar')
  const origin = preview ? {} : null
  const stale = () => request !== dialogVersion || (preview && !preview.isConnected) ||
    (filters && (filterKey !== filters || listFilters().toString() !== filters)) ||
    (bar && $('[data-act=detail]', bar)?.dataset.id !== id)
  const listed = listedRecord(id)
  const decision = taskRequests.get(Number(id))
  try {
    // A newer page can arrive while opening a row, even removing it from
    // a live filter. Read once more before displaying a stale approval.
    for (let attempt = 0; attempt < 2; attempt++) {
      const v = await readDetail(id, collection, receipt || listed)
      if (stale()) return
      // The command browser has its own live summaries. Capture the latest
      // selection after the read, before accepting any pending actions.
      if (origin) $('#command-search').dispatchEvent(new CustomEvent('remember', { detail: origin }))
      if (v.kind === 'task' || v.kind === 'terminal' || v.kind === 'command') {
        const row = listedRecord(id)
        const known = origin?.events.get(v.id) || row || listed
        if (olderTask(v, receipt) || (known && advancesRecord(v, known)) || (!attempt && listed && !row)) continue
        if (row ? advancesRecord(row, v) : loadingRows && v.state !== 'pending') updateRecords([v])
      }
      if (origin) {
        origin.view = captureCodeView($('#command-value', preview))
        commandOrigin = origin
      }
      return displayDetail(v, null, { decision })
    }
    throw Error('任务状态已变化，请重新打开详情')
  } catch (e) {
    if (stale()) return
    if (preview) return showError(dialog, e)
    if (dialog.open || collection === 'tasks') throw e
    // The original button may have been replaced by the page refresh.
    showError(root, e)
  }
}
function detailLine(v) {
  const duration = !active(v) && v.state !== 'pending' && v.updated > v.at
    ? `<span>${i('Clock3', 14)}${v.kind === 'task' ? '总耗时 ' : ''}${seconds(v.updated - v.at)}</span>`
    : ''
  return `<div class="detail-line">${status(v.state)}<time>${date(v.at)}</time>${duration}</div>`
}
function canRepeat(v) {
  return reusable(v) && (v.kind !== 'task' || !active(v)) && !!findHost(v.target)
}
async function displayDetail(v, previousOutput, { incomplete, decision } = {}) {
  const id = v.id
  const kind = recordKind(v)
  const summary = commandOrigin?.events.get(id)
  if (summary) Object.assign(summary, { state: v.state, updated: v.updated, favorite: v.favorite })
  const outputView = captureCodeView(previousOutput, true) || { top: v.state === 'success' ? 0 : null }
  const commandView = previousOutput && captureCodeView($('#cmdview', dialog))
  const dialogTop = previousOutput ? dialog.scrollTop : 0
  const focused = previousOutput && $('.log-panel :focus', dialog)
  const job = v.kind === 'task',
    term = v.kind === 'terminal'
  const pending = v.state === 'pending'
  const rejected = job && v.state === 'rejected'
  const inspection = job && v.inspection
  const probe = v.kind === 'inspect'
  const command = job || v.kind === 'command'
  const reviewHint = inspection
    ? '请核对目标。批准后，发起巡检的令牌可读取这台主机的系统指标。'
    : '请核对目标和完整命令，批准后即提交执行。'
  const action = () => {
    if (incomplete) return ''
    if (v.state === 'pending')
      return btn('X', '拒绝', 'reject', id, 'danger') + btn('Check', inspection ? '批准巡检' : '批准并执行', 'approve', id, 'primary')
    if (job && (v.state === 'queued' || v.state === 'running')) return btn('CircleStop', '取消任务', 'cancel', id, 'danger')
    if (canRepeat(v))
      return btn('RotateCcw', job ? '重新填写' : '转为后台任务', 'repeat', id)
    return ''
  }
  modal(
    (inspection ? '只读巡检' : kinds[kind]) + '  #' + v.id,
    `<div class="body">
 ${detailLine(v)}
 ${dl([['目标', v.label || v.target || '工作台', page !== 'history' && v.target], ['发起方', v.actor + ' · ' + v.source], ...(v.owner && v.owner !== 'admin' && v.owner !== 'system' ? [['令牌 ID', v.owner]] : []), ['来源 IP', v.ip || '—'], ...(v.timeout ? [['执行超时', v.timeout + ' 秒']] : []), ...(v.code != null ? [['退出码', v.code]] : [])])}
 ${pending ? info(decision ? '正在确认审批结果，请稍候。' : reviewHint, 'TriangleAlert') : ''}
 ${inspection ? `<section id="cmdview" class="inspect-content">${inspectionReceipt(v)}</section>` : command ? `<div class="log-panel">
   <div class="log-section">
     <div class="log-heading">${i('Terminal', 16)}${pending ? '待审批命令' : rejected ? '未执行的命令' : '执行命令'}<span class="copy-result" role="status"></span>${incomplete ? '' : favoriteButton(v)}${ib('Copy', '复制命令', 'copycode', 'cmdview')}</div>
     <pre id="cmdview" role="region" tabindex="0" aria-label="命令内容"></pre>
   </div>
   ${job && !pending && !rejected ? `<div class="log-section">
     <div class="log-heading">${i('AlignLeft', 16)}执行输出<small id="output-gap" hidden title="日志仅保留开头和结尾各最多 512 KiB。复制时包含省略标记。">中段已省略</small><span class="copy-result" role="status"></span>${ib('Copy', '复制执行输出', 'copycode', 'output')}</div>
     <pre class="output" id="output" role="region" tabindex="0" aria-label="执行输出" data-empty="${incomplete ? '正在重新读取输出…' : active(v) ? '等待输出…' : '暂无输出'}"></pre>
   </div>` : ''}
 </div>` : term || probe ? `<div class="record-summary" id="cmdview"></div>` :
 `<div class="snippet"><pre id="cmdview"></pre>${ib('Copy', '复制内容', 'copycode', 'cmdview')}</div>`}
 ${term ? '<div id="player"></div>' : ''}
 ${v.parent ? btn('ArrowUpRight', '关联记录 #' + v.parent, 'detail', v.parent) : ''}
 ${errorBox}</div><footer>${commandOrigin ? btn('ArrowLeft', commandOrigin.favorites ? '返回收藏' : '返回历史', 'close') : btn('', '关闭', 'close')}${action()}</footer>`,
    term ? 'large' : 'detail',
    kindIcons[inspection ? 'inspect' : kind],
  )
  const cmd = $('#cmdview', dialog)
  cmd.dataset.recordId = id
  if (command) {
    cmd.dataset.kind = v.kind
    cmd.dataset.target = v.target
  }
  // Restore only the same log control. Footer actions change with task state.
  if (focused) {
    const next = focused.id ? document.getElementById(focused.id) : all('.log-panel button', dialog)
      .find((b) => b.dataset.act === focused.dataset.act && b.dataset.id === focused.dataset.id)
    next?.focus({ preventScroll: true })
  }
  if (probe) cmd.textContent = v.parent ? '巡检由关联任务发起，结果请查看原任务。' : '此记录仅保留巡检状态，不保存主机指标。'
  else if (!command) cmd.textContent = v.detail
  else if (!inspection) showCode(cmd, v.review || v.detail || '', 'command', commandView)
  function showMessage({ state, message }) {
    if (!message) return
    // Only plain, successful exits are routine. Keep any additional reason,
    // including a truncated recording, visible above the player.
    if (term && state === 'success' && (message === '终端已退出' || message === '终端已关闭')) {
      cmd.textContent = [v.detail, message].filter(Boolean).join(' · ')
      return
    }
    const anchor = $('#player, [data-act=detail], .error', dialog)
    const icon = state === 'success' && v.kind === 'access' ? 'Check'
      : state === 'success' && v.kind === 'inspect' ? 'Clock3' : 'TriangleAlert'
    anchor.insertAdjacentHTML('beforebegin', info(h(message), icon))
  }
  showMessage(v)
  const output = $('#output', dialog)
  const copyOutput = $('[data-act=copycode][data-id=output]', dialog)
  function renderOutput(row, view) {
    if (copyOutput.hasAttribute('data-copied')) clearCopyResult()
    showCode(output, row.output || '', outputMode(row.detail), view)
    copyOutput.hidden = !row.output
    $('#output-gap', dialog).hidden = !row.middle_omitted
    if (row.middle_omitted) copyOutput.setAttribute('aria-describedby', 'output-gap')
    else copyOutput.removeAttribute('aria-describedby')
  }
  if (output) {
    renderOutput(v, outputView)
    dialog.scrollTop = dialogTop
  }
  if ((term || probe || v.kind === 'command' || v.kind === 'access') && active(v)) {
    // Opening a related recording advances dialogVersion even on failure.
    // This record keeps its watcher until its actual view is replaced.
    cmd.dataset.watch = id
    cmd.addEventListener('recordchange', async ({ detail }) => {
      const final = detail || listedRecord(id)
      if (!cmd.isConnected || !cmd.dataset.watch || !final || active(final)) return
      delete cmd.dataset.watch
      if (summary) Object.assign(summary, { state: final.state, updated: final.updated, code: final.code })
      if (detail) updateRecords([detail])
      $('.detail-line', dialog).outerHTML = detailLine({ ...v, ...final })
      if (final.code != null) $('dl', dialog).insertAdjacentHTML('beforeend', '<dt>退出码</dt><dd>' + h(final.code) + '</dd>')
      if (term) $('#player', dialog).dispatchEvent(new Event('recordend'))
      // Counts omit the reason a session ended.
      const full = detail ? await api('events/' + id).catch(() => null) : final
      if (cmd.isConnected && full?.id === id) showMessage(full)
    })
  }
  if (term) await playRecording(v.id)
  if (job && (active(v) || pending || incomplete)) {
    const version = dialogVersion
    const error = $('.error', dialog)
    let pollError = '', known = v, checking = !!decision
    if (incomplete) {
      error.textContent = '任务已提交，详情读取失败，正在自动重试。'
      error.hidden = false
    }
    const check = async () => {
      if (version !== dialogVersion || checking) return
      checking = true
      try {
        const b = await readDetail(id, 'events', v)
        if (version !== dialogVersion) return
        if (olderTask(b, known) || olderTask(b, listedRecord(id)))
          throw Error('任务状态已变化。')
        if (pollError && error.textContent === pollError) error.hidden = true
        if (incomplete || decision || v.state !== b.state || known !== v) {
          updateRecords([b])
          return displayDetail(b, output)
        }
        if (output && b.output && b.output !== output.textContent)
          renderOutput(b, captureCodeView(output, true))
      } catch (e) {
        // Keep the reader's scroll position and any unrelated action error.
        if (version === dialogVersion && error.hidden) {
          pollError = e.message + ' 正在自动重试。'
          error.textContent = pollError
          error.hidden = false
        }
      }
      checking = false
      if (version === dialogVersion) modalTimer = setTimeout(check, 1500)
    }
    // A list read started before opening the dialog can finish later
    // with a newer state. Retire old actions until a full read catches up.
    const advance = (row) => {
      if (version !== dialogVersion || !olderTask(known, row)) return
      known = row
      clearTimeout(modalTimer)
      lockTaskActions()
      $('.detail-line .status', dialog).outerHTML = status(row.state)
      if (pending) {
        if (!inspection) showCode(cmd, v.detail)
        $('.note.warning div', dialog).textContent = '任务状态已变化，正在重新读取详情。'
      }
      check()
    }
    cmd.addEventListener('recordchange', () => advance(listedRecord(id)))
    if (decision) {
      // The previous dialog owns this POST. A reopened view may only read
      // its outcome, even when the current filter has dropped the row.
      lockTaskActions()
      decision.then((result) => {
        if (version !== dialogVersion) return
        if (result?.id === id) advance(result)
        checking = false
        check()
      })
      return
    }
    modalTimer = setTimeout(check, 1500)
  }
}
// A worker captures the exit time before its final progress write drains.
// The state can therefore advance even when the timestamp goes backwards.
const liveStates = ['pending', 'queued', 'running', 'canceling']
function advancesRecord(row, v) {
  if (v.state === row.state) return v.code != row.code && v.updated >= row.updated
  const from = liveStates.indexOf(row.state), to = liveStates.indexOf(v.state)
  return from >= 0 && (to < 0 || to > from)
}
function updateRecords(changes, removed) {
  const rows = $('#rows')
  if (!rows || (!changes.length && !removed?.size)) return
  recordRevision++
  const byID = new Map(changes.map((v) => [v.id, v]))
  const state = $('#state').value
  const favorites = $('#kind')?.value === 'favorites'
  const changed = []
  const next = []
  for (const [index, row] of records.entries()) {
    const v = byID.get(row.id)
    const update = v && advancesRecord(row, v)
    const keep = !removed?.has(row.id) && (!update || ((!state || v.state === state) && !(favorites && v.state === 'rejected')))
    // A removed record may pass its day heading on to its successor.
    if (!keep || update || (page === 'history' && next.at(-1) !== records[index - 1]))
      changed.push([rows.children[index], keep ? row : null, next.at(-1)])
    if (!keep) continue
    if (update) Object.assign(row, { state: v.state, updated: v.updated, code: v.code })
    next.push(row)
  }
  if (!changed.length) return
  records = next
  if (!records.length) return renderRows()
  const focused = focusedRecord()
  for (const [el, row, previous] of changed) {
    if (row) el.outerHTML = page === 'history' ? historyEntry(row, previous) : recordHTML(row)
    else el.remove()
  }
  focusRecord(focused)
}
function lockTaskActions() {
  for (const button of all('footer button:not([data-act=close])', dialog)) button.disabled = true
}
async function taskAction(action, id) {
  // A hash change can precede its event. Never act on the previous task.
  if ((location.hash.startsWith('#tasks/') && location.hash !== '#tasks/' + id) ||
      (location.hash.startsWith('#hosts/') && location.hash !== historyView?.fragment)) return openLinkedView()
  const taskID = Number(id)
  if (taskRequests.has(taskID)) return
  const expected = $('#cmdview', dialog).dataset
  const output = $('#output', dialog)
  const version = ++dialogVersion
  clearTimeout(modalTimer)
  lockTaskActions()
  let failure
  const request = api('tasks/' + id + '/' + action, {})
    .then((v) => v?.id === taskID && matchesRecord(v, expected) ? v : null)
    .catch((err) => { failure = err })
  taskRequests.set(taskID, request)
  const result = await request
  taskRequests.delete(taskID)
  const row = listedRecord(id)
  const confirmed = result && olderTask(result, row) ? row : result
  if (result && confirmed === result) updateRecords([result])
  if (version !== dialogVersion) return
  updateCounts()
  if (result && confirmed === result && action !== 'cancel') return displayDetail(result, output)

  // A decision may have taken effect even if its response was lost. A cancel
  // response contains only metadata. Keep the original dialog and lock its
  // actions until a read succeeds. Never retry the mutation.
  const verify = async () => {
    if (version !== dialogVersion) return
    const latest = await readDetail(id, result ? 'tasks' : 'events', expected).catch(() => null)
    if (version !== dialogVersion) return
    if (!latest || olderTask(latest, confirmed) || olderTask(latest, listedRecord(id))) {
      const message = result ? '已收到' + (action === 'cancel' ? '取消请求' : '操作结果') + '，正在重新读取任务详情。'
        : '操作结果尚未确认，正在自动查询，请勿重复提交。'
      if ($('.error', dialog).textContent !== message) {
        const badge = $('.detail-line .status', dialog)
        if (confirmed) badge.outerHTML = status(confirmed.state)
        else badge.innerHTML = i('Clock3', 14) + '状态确认中'
        if (action !== 'cancel') $('.note.warning', dialog)?.remove()
        showError(dialog, Error(message))
      }
      modalTimer = setTimeout(verify, 1500)
      return
    }
    updateRecords([latest])
    await displayDetail(latest, output)
    const unchanged = action === 'cancel' ? ['running', 'queued'].includes(latest.state) : latest.state === 'pending'
    if (failure && unchanged) showError(dialog, failure)
  }
  await verify()
}
function refreshTokenExpiry() {
  if (page !== 'tokens') return
  const now = serverNow()
  for (const el of all('.token-mode [data-expires]')) {
    const expires = Number(el.dataset.expires)
    const expired = expires <= now
    if (expired === el.classList.contains('expired')) continue
    el.classList.toggle('expired', expired)
    el.textContent = expired ? '已过期' : date(expires).slice(0, 10) + ' 到期'
  }
}
const grantModes = {
  review: { label: '逐条审批', icon: 'ShieldCheck', hint: '命令和 SSH 主机巡检都需你在任务页逐条批准。' },
  inspect: {
    label: '只读巡检', icon: 'Activity',
    hint: '无需审批，仅可查看所选 SSH 主机的名称、ID、系统、运行时间、CPU、内存、磁盘、负载和延迟。不能执行命令或查看任务。',
  },
  auto: { label: '自动执行', icon: 'Zap', hint: '可直接巡检 SSH 主机，在授权目标上执行任意命令，无需审批。建议只授权独立低权限账号。' },
}
const grantMode = (t) => t.inspect ? 'inspect' : t.auto ? 'auto' : 'review'
const grantLabel = (request) => grantModes[grantMode(request)].label
const isSSHGrantTarget = (host) => host.id !== 'cloud' && !host.workspace
function grantTargetRows(t, byID) {
  return t.hosts.map((id, index) => {
    const host = byID.get(id)
    const name = host?.name || '已移除主机'
    const detail = host && isSSHGrantTarget(host) ? sshLabel(host) : ''
    const ref = `grant-target-${t.id}-${index}`
    return `<li><div class="grant-endpoint"><bdi>${h(name)}</bdi>${detail ? `<code>${h(detail)}</code>` : ''}</div>
      <div class="grant-id">目标 ID <code dir="ltr" id="${h(ref)}">${h(id)}</code>
        ${ib('Copy', '复制目标 ID ' + id, 'copycode', ref)}<span class="copy-result" role="status"></span>
      </div></li>`
  }).join('')
}
function tokenRow(t, expanded, byID) {
  const mode = grantMode(t)
  const { label, icon, hint } = grantModes[mode]
  const expired = t.expires <= serverNow()
  const names = t.hosts.map((id) => byID.get(id)?.name || '已移除主机')
  return `<div class="tokenrow">
    <div class="emptyicon">${i('KeyRound', 21)}</div>
    <div class="token-name"><strong>${h(t.name)}</strong><small>令牌 ID <code dir="ltr">${h(t.id)}</code></small></div>
    <div class="token-mode">
      <span class="permission ${mode}" title="${h(hint)}">${i(icon, 15)}${label}</span>
      <small data-expires="${h(t.expires)}" class="${expired ? 'expired' : ''}" title="${date(t.expires)}">${expired ? '已过期' : date(t.expires).slice(0, 10) + ' 到期'}</small>
    </div>
    <div class="last-use">上次调用<small title="${date(t.used)}">${t.used ? compact(t.used) : '未使用'}</small></div>
    <button type="button" class="btn danger" data-act="revoke" data-id="${h(t.id)}"
      aria-label="撤销令牌「${h(t.name)}」 ID ${h(t.id)}">撤销</button>
    <details class="grants" data-token="${h(t.id)}" ${expanded ? 'open' : ''}>
      <summary>${i('ChevronRight', 14)}${names.length} 个目标<span>${h(names.join('、'))}</span></summary>
      ${t.inspect ? `<p>${h(hint)}</p>` : ''}
      <ul>${expanded ? grantTargetRows(t, byID) : ''}</ul>
    </details></div>`
}
// Only the original form inputs live here, never the server's response.
// Names alone cannot identify a grant, even after a successful list read.
const pendingGrants = new Map()
function grantKey(request) {
  return JSON.stringify([request.name, request.days, grantMode(request), [...request.hosts].sort()])
}
function tokenPage() {
  const guideLink = '<button type="button" class="btn" id="jump-guide" aria-controls="connection-guide" hidden>接入指南</button>'
  $('#content').innerHTML = `<section class="wrap narrow">
 ${pageTitle('AI 接入', '为每个工具单独授权，选择它可以访问的主机或 CloudShell。', guideLink + btn('Plus', '创建令牌', 'newtoken', '', 'primary'))}
 <div id="pending-grants"></div>
 <div class="tokenlist"></div>
 <section class="guide" id="connection-guide"></section></section>`
  const guide = $('#connection-guide')
  mountGuide(guide)
  $('#jump-guide').onclick = () => {
    guide.scrollIntoView({ block: 'start' })
    $('.clients [aria-pressed=true]', guide).focus({ preventScroll: true })
  }
}
async function refreshTokens(changed = false) {
  if (page !== 'tokens') return
  const seq = ++tokenRequest
  // Leave the guide in place so refreshing grants never interrupts keyboard use.
  const initial = !$('.tokenlist')
  if (initial) tokenPage()
  const panel = $('.tokenlist')
  if (initial || changed) {
    $('#pending-grants').innerHTML = [...pendingGrants.values()].map(({ request }) =>
      `<div class="note warning pending-grant">${i('TriangleAlert', 16)}
       <span role="status">「${h(request.name)}」${grantLabel(request)} · 创建结果待确认</span>
       ${btn('', '核对原请求', 'reviewgrant', request.request_id)}</div>`).join('')
    // Collapsing a long list here would scroll readers to the guide. Keep
    // it in place, but retire old actions until the read completes.
    if (initial) panel.innerHTML = loading('正在读取令牌…')
    else for (const b of all('.tokenrow button', panel)) b.setAttribute('aria-disabled', 'true')
  }
  panel.setAttribute('aria-busy', 'true')
  let list
  try {
    list = await api('tokens')
    if (!Array.isArray(list)) throw Error('未能读取令牌列表，请重新读取。')
  } catch (e) {
    if (seq !== tokenRequest || page !== 'tokens') return
    panel.innerHTML = empty('Unplug', '令牌列表状态未确认', e.message, btn('RefreshCw', '重新读取列表', 'refreshTokens'))
    return
  } finally {
    if (seq === tokenRequest) panel.removeAttribute('aria-busy')
  }
  if (seq !== tokenRequest || page !== 'tokens') return
  // Take the snapshot after the request. The user may have moved or opened
  // another grant while waiting. Match only the original ID, never its name.
  const focused = document.activeElement
  const row = focused?.closest('.tokenrow')
  const id = row && $('.grants', row).dataset.token
  const target = focused?.closest('.grant-id')?.querySelector('code').textContent
  const guide = focused?.closest('#connection-guide')
  const top = (row || guide) && focused.getBoundingClientRect().top
  const opened = new Set(all('.grants[open]', panel).map((el) => el.dataset.token))
  const current = list.filter((x) => !x.revoked)
  $('#jump-guide').hidden = current.length < 3
  const byID = new Map(hosts.map((host) => [host.id, host]))
  const rows = current.map((t) => tokenRow(t, opened.has(t.id), byID)).join('')
  panel.innerHTML = rows || (pendingGrants.size
    ? empty('Clock3', '列表中暂未查到令牌', '请先核对上方待确认的申请。')
    : `<div class="empty token-start"><div class="emptyicon">${i('KeyRound', 21)}</div>
       <div><h3>还没有访问令牌</h3><p>${hosts.length
         ? '仅需查看 SSH 主机状态时，可选「只读巡检」。需要执行命令时，建议保留「逐条审批」。'
         : '请先在「终端」添加主机或配置 CloudShell，再为工具创建令牌。'}</p></div></div>`)
  // Each grant may have 200 targets. Only mount their controls while expanded.
  const grants = all('.grants', panel)
  grants.forEach((el, index) => {
    el.ontoggle = () => {
      const ul = $('ul', el)
      if (!el.open) ul.replaceChildren()
      else if (!ul.childElementCount) {
        ul.innerHTML = grantTargetRows(current[index], byID)
        if ($('[data-act=revoke][aria-disabled=true]', el.parentElement))
          for (const b of all('button', ul)) b.setAttribute('aria-disabled', 'true')
      }
    }
  })
  const same = id && grants.find((el) => el.dataset.token === id)
  let anchor = guide && focused
  if (same) {
    anchor = $('summary', same)
    if (focused.matches('[data-act=revoke]')) anchor = $('[data-act=revoke]', same.parentElement)
    if (target && same.open) {
      const match = all('.grant-id', same).find((el) => $('code', el).textContent === target)
      if (match) anchor = $('button', match)
    }
    anchor.focus({ preventScroll: true })
  }
  if (anchor) {
    $('#content').scrollTop += anchor.getBoundingClientRect().top - top
  }
  return list
}
function reviewGrant(id) {
  const { request, targets } = pendingGrants.get(id)
  const summary = [['令牌名称', request.name], ['授权模式', grantLabel(request)],
    ['有效期', request.days + ' 天']]
  if (targets.length <= 3) summary.push(['授权目标', targets.join('、')])
  formModal(
    '尚未确认创建结果',
    `<p class="explain" role="status">请核对下方设置。若已创建，重试只会确认结果。若尚未创建，重试将提交原申请。关闭后，可在「AI 接入」继续核对。</p>
     ${dl(summary)}${targets.length > 3 ? `<details class="grants"><summary>${i('ChevronRight', 14)}核对 ${targets.length} 个授权目标</summary>
       <ul>${targets.map((name) => `<li>${h(name)}</li>`).join('')}</ul></details>` : ''}`,
    '重试原请求',
    (_, retry) => submitToken(retry, request, targets),
    'compact',
    '',
    'KeyRound',
  )
  $('footer [data-act=close]', dialog).textContent = '关闭'
  $('#form').dataset.wait = '正在确认…'
}
async function submitToken(form, request, targets) {
  const id = request.request_id
  let v
  try {
    v = await api('tokens', request)
    if (!v?.id || !Number.isFinite(v.expires) || (!v.replayed && !v.token)) throw Error()
  } catch (e) {
    if (!form.isConnected || e.name === 'AbortError') return
    if (e.status && e.status < 500 && e.status !== 408) throw e
    // The server may have committed. Only retry the original snapshot, even
    // if a target changes or disappears while the response is in flight.
    pendingGrants.set(id, { request, targets })
    refreshTokens(true)
    return reviewGrant(id)
  }
  pendingGrants.delete(id)
  updates?.postMessage('tokens')
  refreshTokens(true)
  if (!form.isConnected) return
  const identity = dl([['名称', request.name], ['令牌 ID', v.id], ['授权模式', grantLabel(request)]])
  if (v.replayed) {
    const state = v.revoked ? '已撤销' : v.expires <= serverNow() ? '已过期' : ''
    const message = state
      ? '这枚令牌已失效。如需继续授权，请在「AI 接入」创建新令牌。'
      : '本次重试未创建新令牌。密钥仅在首次创建时显示。若未保存，请先撤销此令牌，再到「AI 接入」重新创建。'
    modal(
      state ? '令牌' + state : '令牌已创建',
      `<div class="body">${identity}<p class="explain">${message}</p></div>
       <footer>${state ? '' : btn('', '撤销此令牌', 'revoke', v.id, 'danger push')}${btn('', '知道了', 'close', '', 'primary')}</footer>`,
      'compact',
      'KeyRound',
    )
    if (!state) $('[data-act=revoke]', dialog).dataset.name = request.name
    return
  }
  modal(
    '保存访问令牌',
    `<div class="body">${identity}<p class="explain">此令牌仅显示一次，请先存入密码管理器。连接时只在客户端的令牌栏或终端的隐藏输入提示中粘贴。请勿发给 AI。</p>
  <div class="snippet"><pre>${h(v.token)}</pre>${ib('Copy', '复制令牌', 'copycode')}</div></div><footer>${btn('Check', '已保存', 'close', '', 'primary')}</footer>`,
    '',
    'KeyRound',
  )
}
function newToken(selected = '') {
  if (!hosts.length) {
    toast('请先添加主机或配置 CloudShell')
    return
  }
  const requestId = newRequestID()
  formModal(
    '创建访问令牌',
    `
 <div class="cols">${field('令牌名称', '<input name="name" required maxlength="64" placeholder="例如 Codex">')}
 ${field('有效期', `<select name="days">${options({ 1: '1 天', 7: '7 天', 30: '30 天', 90: '90 天', 365: '1 年' }, '30')}</select>`)}</div>
 ${field('授权模式', `<select name="mode" aria-describedby="warning"><option value="review">逐条审批（推荐）</option><option value="inspect">只读巡检</option><option value="auto">自动执行</option></select>`)}
 <div id="warning" role="status"></div>
 <div class="grant-heading"><span class="section-label" id="targets-label">授权目标</span><small role="status" id="targets-count"></small></div>
 <div class="grant-tools" hidden>
   ${search('grant-search', '搜索主机或 #标签')}
   <button type="button" class="btn" aria-pressed="false">只看已选</button>
 </div>
 <div class="checks" role="group" aria-labelledby="targets-label"></div>`,
    '创建令牌',
    async (data, form) => {
      // Keep submission and recovery independent of the current search order.
      const inspect = data.mode === 'inspect'
      const selected = new Set(new FormData(form).getAll('targets'))
      const chosen = hosts.filter((x) => selected.has(x.id))
      if (!selected.size) throw Error('请选择至少一个授权目标')
      if (chosen.length !== selected.size || chosen.some((x) => !ready(x) || (inspect && !isSSHGrantTarget(x)))) {
        $('.checks', form).dispatchEvent(new Event('targetschange'))
        throw Error('部分已选目标已不可用，请重新核对授权范围。')
      }
      const targets = chosen.map(targetLabel)
      const request = {
        request_id: requestId,
        name: data.name.trim(),
        hosts: chosen.map((x) => x.id),
        days: Number(data.days),
        auto: data.mode === 'auto',
        ...(inspect ? { inspect: true } : {}),
      }
      // Reopening the form must not turn an unresolved retry into a second grant.
      const key = grantKey(request)
      for (const pending of pendingGrants.values()) {
        if (grantKey(pending.request) === key) return reviewGrant(pending.request.request_id)
      }
      return submitToken(form, request, targets)
    },
    'token-form',
    '',
    'KeyRound',
  )
  const form = $('#form')
  form.dataset.wait = '正在创建…'
  // Enter in a text field or a newly focused checkbox can implicitly submit
  // even when a previous selection is hidden by the current search.
  form.onkeydown = (event) => {
    if (event.key === 'Enter' && !event.isComposing && event.keyCode !== 229 && event.target.matches('input'))
      event.preventDefault()
  }
  grantTargets(selected)
}
// A clock update alone can change a temporary target's label and availability.
function refreshGrantTargets() {
  const checks = $('.checks', dialog)
  if (!checks) return
  for (const x of spaces()) {
    if (!x.workspace.expires) continue
    const input = $('input[value="' + x.id + '"]', checks)
    if (!input) continue
    if (input.matches(':enabled') !== ready(x)) {
      checks.dispatchEvent(new Event('targetschange'))
      return
    }
    const label = $('small', input.closest('label'))
    const text = grantTargetDetail(x)
    if (label.textContent !== text) label.textContent = text
  }
}
function grantTargetDetail(host) {
  if (host.workspace) return spaceLabel(host.workspace) + (sharedName(host) ? ' · ' + host.id : '')
  return host.id === 'cloud' ? '默认空间' : targetDetail(host)
}
function grantTargets(selected) {
  const checks = $('.checks', dialog)
  const mode = $('[name=mode]', dialog)
  const submit = $('[type=submit]', dialog)
  let rows, candidates, inspect = false
  const toolbar = $('.grant-tools', dialog)
  const filter = $('input', toolbar)
  filter.title = '按名称、地址、分组、完整 ID 或 #标签搜索'
  filter.setAttribute('aria-label', filter.title)
  const picked = $('button.btn', toolbar)
  const onlyPicked = () => picked.getAttribute('aria-pressed') === 'true'
  const checkedIds = () => new Set(all('input:checked', checks).map((input) => input.value))
  const syncSubmit = () => {
    submit.disabled = submit.form.hasAttribute('aria-busy') || !$('input:checked:enabled', checks)
  }
  submit.form.addEventListener('submitend', syncSubmit)
  let enterTarget
  function filterTargets(reset = false) {
    const value = filter.value.trim()
    const { query, found, exact, ambiguous, tagSearch, matchesTag } = hostMatches(value, false, candidates)
    const matches = new Set(found.map((x) => x.id))
    const priority = new Set(exact.map((x) => x.id))
    const only = onlyPicked()
    let shown = 0, count = 0, hidden = 0
    // Keep the actual checkboxes in visual and keyboard order. Filtering
    // never unchecks a target, even if a different search hides it.
    const ordered = exact.length ? [...rows].sort((a, b) => priority.has(b.host.id) - priority.has(a.host.id)) : rows
    let before = checks.firstElementChild
    for (const { label, host, input, hint } of ordered) {
      if (label !== before) checks.insertBefore(label, before)
      before = label.nextElementSibling
      if (input.checked) count++
      label.hidden = only ? !input.checked : !matches.has(host.id)
      if (label.hidden) {
        if (input.checked) hidden++
        continue
      }
      shown++
      const extra = []
      if (host.id === value && !nameHints.get(host.id)?.byID) extra.push(host.id)
      if (tagSearch) extra.push(...(host.memo?.tags || []).filter(matchesTag).map((tag) => '#' + tag))
      else if (query && host.id !== 'cloud' && !host.workspace && groupName(host.group).toLowerCase().includes(query))
        extra.push(groupName(host.group))
      if (extra.length || hint.textContent) hint.textContent = extra.join(' · ')
    }
    // An unavailable exact target must not silently advance to a partial match.
    enterTarget = ambiguous ? null : ordered.find(({ label }) => !label.hidden)?.input
    const info = $('#targets-count')
    const selection = hidden ? `已选 ${count}，其中 ${hidden} 项未显示` : `已选 ${count} / ${rows.length}`
    const match = ambiguous ? '多项匹配，请手选' : query && !hidden ? '匹配 ' + shown : ''
    info.textContent = match ? match + ' · ' + selection : selection
    info.classList.toggle('selected', count > 0)
    syncSubmit()
    const empty = $('.grant-empty', checks)
    empty.hidden = shown > 0
    if (!shown) empty.textContent = inspect && !rows.length
      ? '暂无 SSH 主机，请先在「终端」添加主机。'
      : only ? '还没有选中目标' : '没有匹配的目标'
    if (reset) checks.scrollTop = 0
  }
  filter.oninput = () => {
    picked.setAttribute('aria-pressed', 'false')
    filterTargets(true)
  }
  filter.onkeydown = (event) => {
    if (event.isComposing || event.keyCode === 229) return
    if (event.key === 'Enter' || event.key === 'ArrowDown') {
      event.preventDefault()
      if (event.key === 'Enter') enterTarget?.focus()
      else $('label:not([hidden]) input:enabled', checks)?.focus()
    } else if (event.key === 'Escape' && filter.value) {
      event.preventDefault()
      filter.value = ''
      filterTargets(true)
    }
  }
  picked.onclick = () => {
    filter.value = ''
    picked.setAttribute('aria-pressed', String(!onlyPicked()))
    filterTargets(true)
  }
  checks.onchange = (event) => {
    $('#warning strong', dialog)?.remove()
    const visible = onlyPicked() && rows.filter(({ label }) => !label.hidden)
    filterTargets()
    if (visible) {
      const index = visible.findIndex(({ input }) => input === event.target)
      const next = visible[index + 1] || visible[index - 1]
      if (next) next.input.focus()
      else picked.focus()
    }
  }
  function showTargets(selectedIds) {
    const focused = $('input:focus', checks)?.value
    const top = checks.scrollTop
    candidates = inspect ? hosts.filter(isSSHGrantTarget) : hosts
    toolbar.hidden = candidates.length <= 6 && !filter.value && !onlyPicked()
    checks.innerHTML = candidates.map((x) => {
      const available = ready(x)
      const detail = grantTargetDetail(x)
      return `<label>
        <input name="targets" type="checkbox" value="${h(x.id)}" ${selectedIds.has(x.id) && available ? 'checked' : ''} ${available ? '' : 'disabled'}>
        <span>${h(x.name)}<small>${h(detail)}</small><span class="grant-hint"></span></span>
      </label>`
    }).join('') + '<p class="grant-empty" role="status" hidden></p>'
    rows = all('label', checks).map((label, j) => ({
      label, host: candidates[j], input: $('input', label), hint: $('.grant-hint', label),
    }))
    filterTargets()
    checks.scrollTop = top
    if (focused) {
      const same = rows.find(({ input, label }) => input.value === focused && !input.disabled && !label.hidden)
      if (same) same.input.focus()
      else if (!toolbar.hidden) filter.focus()
    }
  }
  function describeMode(notice = '') {
    const { hint, icon } = grantModes[mode.value]
    submit.textContent = mode.value === 'auto' ? '创建自动执行令牌' : '创建令牌'
    const warning = $('#warning', dialog)
    warning.classList.toggle('inspect', inspect)
    warning.innerHTML = info(hint + (notice ? `<strong>${notice}</strong>` : ''), mode.value === 'auto' ? 'TriangleAlert' : icon)
    $('#targets-label').textContent = inspect ? '授权 SSH 主机' : '授权目标'
  }
  mode.onchange = () => {
    let notice = ''
    if (inspect !== (mode.value === 'inspect') || mode.value === 'auto') {
      const ids = checkedIds()
      inspect = mode.value === 'inspect'
      filter.value = ''
      picked.setAttribute('aria-pressed', 'false')
      checks.scrollTop = 0
      // Do not carry a selection (including filtered rows) across an
      // increase in privileges. Switching to inspection only narrows it.
      showTargets(inspect ? ids : new Set())
      if (!inspect && ids.size) notice = '权限已扩大，请重新选择目标。'
      if (inspect && checkedIds().size < ids.size) notice = '已取消勾选 CloudShell。'
    }
    describeMode(notice)
  }
  describeMode()
  showTargets(new Set([selected]))
  checks.addEventListener('targetschange', () => {
    const ids = checkedIds()
    showTargets(ids)
    if (checkedIds().size < ids.size)
      showError($('#form'), Error('部分已选目标已不可用，请重新核对授权范围。'))
  })
}
async function revokeGrant(id, name, verify = false) {
  if (!verify) {
    try {
      await api('tokens/' + id, {}, 'DELETE')
    } catch (e) {
      if (!loggedIn || e.name === 'AbortError') return
      if (e.status && e.status < 500 && e.status !== 404 && e.status !== 408) throw e
      verify = true
    }
  }
  if (verify) {
    // A lost receipt or a second tab can leave an already revoked grant on screen.
    // Subsequent attempts here are reads only, even when the list is offline too.
    const list = page === 'tokens' ? await refreshTokens(true) : await api('tokens').catch(() => null)
    if (!loggedIn) return
    if (!Array.isArray(list)) {
      formModal(
        '撤销结果尚未确认',
        `<p class="explain" role="status">暂时无法确认「${h(name)}」的状态。重新核对只会读取列表，不会重复撤销。</p>`,
        '重新核对',
        async (_, form) => {
          await revokeGrant(id, name, true)
          if (form.isConnected) dismiss()
        },
        'compact',
        '',
        'KeyRound',
      )
      $('footer [data-act=close]', dialog).textContent = '关闭'
      $('#form').dataset.wait = '正在核对…'
      return
    }
    if (list.some((t) => t.id === id && !t.revoked)) throw Error('令牌仍在授权列表中，请核对后再撤销。')
  } else refreshTokens(true)
  updates?.postMessage('tokens')
  toast('令牌已撤销')
  updateCounts()
}
function accountIcon() {
  return adminName ? h(Array.from(adminName)[0].toUpperCase()) : i('User', 18)
}
function settings() {
  modal(
    '账户与设置',
    `<div class="body preferences">
 <div class="account"><span class="avatar">${accountIcon()}</span><div><strong>${h(adminName || '管理员')}</strong>${adminName ? '<small>管理员</small>' : ''}</div>${btn('KeyRound', '修改密码', 'passwd')}</div>
 <div class="field"><span>外观</span>${appearance(true)}</div>
 <div class="type-setting">
   ${field('终端字号', `<select id="size">${options(Object.fromEntries([12, 13, 14, 15, 16, 18, 20].map((x) => [x, x + ' px'])), String(fontSize))}</select>`)}
   <div class="type-sample" aria-label="终端字号预览"><code></code><i aria-hidden="true"></i></div>
 </div>
 <div class="retention"></div>
 <div class="shortcuts"><span>${i('Search', 15)}快速连接</span><kbd>${jumpKey}</kbd><span>${i('Minimize', 15)}离开专注模式</span><kbd>Esc</kbd></div>
 ${btn('LogOut', '退出登录', 'logout')}</div>`,
    'compact',
    'Settings',
  )
  const sample = $('.type-sample', dialog)
  mountRetention($('.retention', dialog))
  showCode($('code', sample), 'ops@web:~$ ls -l', '')
  sample.style.fontSize = fontSize + 'px'
  $('#size').onchange = (e) => {
    sendSize(e.target.value)
    sample.style.fontSize = fontSize + 'px'
  }
}
function changePassword() {
  formModal(
    '修改密码',
    field('当前密码', password('current', 'current-password')) +
      field('新密码', password('password', 'new-password', '至少 12 位')) +
      field('再次输入', password('confirm', 'new-password')) +
      info('保存后所有网页登录将失效。已创建的 AI 令牌不受影响。'),
    '保存密码',
    async (d) => {
      if (d.password !== d.confirm) throw Error('两次输入的密码不一致')
      await api('password', { current: d.current, password: d.password })
      updates?.postMessage('logout')
      logoutUI()
      toast('密码已更新，请重新登录')
    },
    'compact',
    '',
    'LockKeyhole',
  )
  $('#form').dataset.wait = '正在保存…'
}
function exportLogs() {
  const params = listFilters()
  const a = document.createElement('a')
  a.href = '/api/export?' + params
  a.download = 'aissh-audit.jsonl'
  a.click()
}
async function addFavoriteRow(id) {
  if ($('#rows [data-act=refresh]')) return refreshRows()
  const v = await matchingFavorite(favoriteChecks, id, filterKey)
  if (!v || listedRecord(id)) return
  records = [...records, v].sort((a, b) => b.id - a.id)
  if (page === 'history') hydrateHistoryLabel(v.label)
  renderRows(true)
}
function favoriteChanged({ id, favorite }) {
  if (!Number.isSafeInteger(id) || typeof favorite !== 'boolean') return
  for (const read of detailReads) if (read.id === id) read.favorite = favorite
  const pending = favoriteWrites.get(id)
  if (pending) pending.changed = true
  const summary = commandOrigin?.events.get(id)
  if (summary) summary.favorite = favorite
  else if (commandOrigin?.favorites) {
    if (favorite) commandOrigin.missing.add(id)
    else commandOrigin.missing.delete(id)
  }
  paintFavorite(id, favorite)
  if (!$('#rows')) return
  favoriteChecks.delete(id)
  recordRevision++
  const row = listedRecord(id)
  if (!row) {
    // Canceling an edit preserves the old pages without another list read.
    // Match new stars against their committed filters, never the IME text.
    const editing = !rowController && records.length > 0
    if (favorite && $('#kind')?.value === 'favorites' && (!nextCursor || id >= nextCursor) &&
      (!loadingRows || editing || rowButton?.dataset.act === 'more')) addFavoriteRow(id)
    return
  }
  row.favorite = favorite
  if (!favorite && $('#kind')?.value === 'favorites') {
    records = records.filter((item) => item !== row)
    renderRows(true)
  }
}
async function toggleFavorite(id, button) {
  const eventID = Number(id)
  if (favoriteWrites.has(eventID)) return
  const favorite = button.getAttribute('aria-pressed') !== 'true'
  const pending = { changed: false }
  favoriteWrites.set(eventID, pending)
  try {
    let failure
    const saved = await api('events/' + id + '/favorite', { favorite }, 'PUT').catch((err) => {
      if (err.name === 'AbortError' || (err.status && err.status < 500)) throw err
      failure = err
    })
    let confirmed = saved
    if (failure || pending.changed) {
      // A lost receipt or a competing window's write makes response order
      // unreliable. Read just this audit summary, never replay the PUT.
      pending.changed = false
      const [row] = await api('events?kind=commands&q=%23' + id)
      if (pending.changed) return
      if (row?.id === eventID) confirmed = { id: eventID, favorite: !!row.favorite }
      else confirmed = null
      if (failure && confirmed?.favorite !== favorite) throw failure
    } else if (saved?.favorite !== favorite) confirmed = null
    if (confirmed?.id !== eventID) throw Error('收藏状态发生变化，请刷新后再试。')
    favoriteChanged(confirmed)
    updates?.postMessage({ type: 'favorite', ...confirmed })
  } finally {
    if (favoriteWrites.get(eventID) === pending) favoriteWrites.delete(eventID)
  }
}
const actions = {
  commands: () => commandBrowser(),
  batch: () => openBatch(),
  favorite: toggleFavorite,
  retry: init,
  exportLogs,
  refreshTokens,
  page: (id) => go(id),
  history: (id, button) => showHistory(id, button.dataset.label, true),
  historyBack,
  counts: () => go('tasks', oldCounts.pending ? 'pending' : ''),
  close: closeDialog,
  settings,
  passwd: changePassword,
  logout: async () => {
    await api('logout', {})
    updates?.postMessage('logout')
    logoutUI()
  },
  reveal: (_, el) => {
    const x = $('input', el.parentNode)
    const visible = x.type === 'password'
    x.type = visible ? 'text' : 'password'
    el.innerHTML = i(visible ? 'EyeOff' : 'Eye')
    el.setAttribute('aria-label', el.title = visible ? '隐藏密码' : '显示密码')
  },
  clearsearch: (_, el) => {
    const input = $('input', el.parentNode)
    input.value = ''
    input.focus()
    input.dispatchEvent(new Event('input'))
  },
  composefile: (id, el) => {
    copyRequest++
    clearCopyResult()
    for (const b of all('button', el.parentNode)) b.setAttribute('aria-pressed', b === el)
    $('#setup-compose').textContent = composeSetup[id]
  },
  copycode: copyCode,
  sidebar: () => {
    if (page !== 'terminal') go('terminal')
    $('.shell').classList.toggle(compactScreen.matches ? 'mobile-open' : 'collapsed')
    syncSidebar()
    if ($('.shell.mobile-open')) $('.jump').focus({ preventScroll: true })
    else fit(true)
    if ($('.side-toggle').getAttribute('aria-expanded') === 'true') revealHost()
  },
  palette,
  newspace: newSpace,
  managespace: manageSpace,
  spaceaction: (id, button) => spaceAction(id, button.dataset.op),
  spacetoken: (id) => newToken(id),
  connect: (id) => connect(id),
  newtab: (id) => connect(id, true),
  activate,
  closetab: (id) => closeTab(id, true),
  reconnect,
  clear: clearTerminal,
  bottom: scrollBottom,
  full,
  addhost: () => hostForm(''),
  hostmenu: hostMenu,
  inspect: openInspection,
  hostnote: hostNote,
  pinhost: pinHost,
  edithost: hostForm,
  removehost: removeHost,
  newtask: () => taskForm(),
  repeat: async (id) => {
    const version = dialogVersion
    const v = await readDetail(id, 'events', $('#cmdview', dialog).dataset)
    if (version !== dialogVersion) return
    if (!canRepeat(v)) throw Error('记录或目标状态已变化，请重新核对。')
    taskForm(v)
  },
  detail: (id, button) => showDetail(id, 'events', button),
  retrytask: readTaskLink,
  refresh: (_, button) => {
    if (historyView && historyView.id !== 'cloud' && !findHost(historyView.id)?.workspace) {
      syncHosts().catch((err) => {
        if (button.isConnected) showError(root, err)
      })
    }
    void refreshRows(false, button)
  },
  pickInitiator: (id, button) => {
    if (button.getAttribute('aria-pressed') === 'true') return
    setInitiator(id)
    refreshRows()
  },
  resetfilters: (_, button) => {
    for (const el of all('.filters input, .filters select')) el.value = ''
    if (page === 'history') setInitiator('')
    $('#query').focus()
    refreshRows(false, button)
  },
  more: (_, button, event) => void refreshRows(false, button, event.detail === 0),
  approve: (id) => taskAction('approve', id),
  reject: (id) => taskAction('reject', id),
  cancel: (id) => taskAction('cancel', id),
  newtoken: newToken,
  reviewgrant: reviewGrant,
  revoke: (id, el) => {
    const name = el.dataset.name ?? $('strong', el.closest('.tokenrow')).textContent
    confirmAction(
      '撤销访问令牌',
      '确定撤销「' + name + '」的令牌 ' + id + ' 吗？该令牌会立即失效，待审批的任务将被拒绝。',
      '撤销',
      () => revokeGrant(id, name),
    )
  },
}
document.addEventListener('click', async (e) => {
  const b = e.target.closest?.('[data-act]')
  if (!b || b.disabled || b.getAttribute('aria-disabled') === 'true') return
  const action = actions[b.dataset.act]
  if (!action) return
  try {
    // Keep keyboard focus for local actions and let <dialog> remember
    // which control opened it. Only lock buttons during async work.
    const result = action(b.dataset.id || '', b, e)
    if (result instanceof Promise) {
      b.setAttribute('aria-disabled', 'true')
      try {
        await result
      } finally {
        b.removeAttribute('aria-disabled')
      }
    }
  } catch (err) {
    if (b.isConnected) showError(b.closest('dialog') || root, err)
  }
})
// A button or quick connection can move focus to xterm while Enter is
// still down. Only a new press may confirm another action or send a return.
let actionEnter = false
document.addEventListener('keydown', (e) => {
  if (e.key === 'Enter') {
    if (!e.repeat) actionEnter = !!e.target.matches?.('button, #jump-search')
    else if (actionEnter) {
      e.preventDefault()
      e.stopPropagation()
      return
    }
  }
  if (!loggedIn || dialog.open || e.isComposing || e.keyCode === 229 || (e.key === 'Escape' && $('#host-menu'))) return
  const jump = (e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 'k'
  const leave = e.key === 'Escape' && $('.shell.focus, .shell.mobile-open')
  if (!jump && !leave) return
  if (!e.metaKey && inAlternateScreen(e.target)) return
  e.preventDefault()
  e.stopPropagation()
  if (jump) {
    palette()
  } else {
    $('.shell').classList.remove('mobile-open', 'focus')
    syncSidebar()
    layout()
    fit(true)
  }
}, true)
function workspaceError(err, message = '') {
  if (err.name === 'AbortError') return
  document.title = '无法打开工作台 · AiSSH'
  root.innerHTML = empty('Unplug', '无法打开工作台', message + err.message, btn('RefreshCw', '重试', 'retry'))
  $('[data-act=retry]', root).focus()
}
async function init() {
  try {
    const auth = await api('session')
    standalone = auth.standalone
    usernameRequired = !!auth.usernameRequired
    adminName = auth.username || ''
    if (auth.loggedIn) await workspace()
    else loginView(auth.setup)
  } catch (e) {
    workspaceError(e)
  }
}
init()
