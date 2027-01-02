import { tr } from './i18n.js'
import { h, i, toast } from './app.js'
import { clientGuide } from './client-guide.js'

function choices(options) {
  return Object.entries(options).map(([key, name]) =>
    `<button type="button" data-id="${key}" aria-pressed="false">${name}${key === 'remote' ? `<span aria-hidden="true">${tr('推荐')}</span>` : ''}</button>`).join('')
}

function copyButton(action) {
  const label = action.startsWith(tr('复制')) ? action : (/^[A-Za-z]/.test(action) ? tr('复制 ') : tr('复制')) + action
  return `<button type="button" class="ib" aria-label="${h(label)}" title="${h(label)}">${i('Copy', 16)}</button>`
}

// Keep URLs and flags intact when they fit. On narrow phones allow the
// path to wrap before splitting the hostname. Copy uses the original command.
function commandText(command) {
  return command.split(/(\s+)/).map((word) => {
    const text = h(word)
    if (/^['"]?https?:\/\//.test(word))
      return `<span>${text.replace(/(:\/\/[^/]+)\//, '$1<wbr>/')}</span>`
    if (word.startsWith('--')) return `<span>${text.replace('=', '=<wbr>')}</span>`
    return text.replace(/\.(?=\w)/g, '.<wbr>')
  }).join('')
}

function commandBlock({ command, label }) {
  return `<div class="guide-command"><code>${commandText(command)}</code>${copyButton(label)}</div>`
}

export function mountGuide(container, previous) {
  let mode = previous?.querySelector('.clients [aria-pressed=true]')?.dataset.id || 'remote'
  let tool = previous?.querySelector('.guide-tools [aria-pressed=true]')?.dataset.id || 'codex'
  // Restore a blocked copy by purpose. Never copy again or reuse text from a
  // different language, client or address.
  const restore = previous?.querySelector('.guide-manual:not([hidden])')?.dataset.source
  const modes = { remote: tr('远程 MCP'), api: 'API' }
  const tools = { codex: 'Codex', claude: 'Claude Code', manual: tr('手动配置') }
  container.classList.add('guide', 'connection-guide')
  container.setAttribute('aria-label', tr('连接工具'))
  container.innerHTML = `
    <div class="guide-head">
      <h3>${i('Cable', 19)}${tr('连接工具')}</h3>
      <span class="guide-summary">${tr('无需安装 AiSSH')}</span>
      <button type="button" class="btn guide-ai" title="${tr('复制当前配置说明，不含令牌')}">${i('Copy', 16)}${tr('复制给 AI')}</button>
    </div>
    <div class="guide-choices">
      <div class="clients" role="group" aria-label="${tr('选择接入方式')}">${choices(modes)}</div>
      <div class="guide-tools" role="group" aria-label="${tr('选择接入工具')}">${choices(tools)}</div>
    </div>
    <div class="guide-manual" hidden>
      <div><span role="status">${tr('浏览器未允许自动复制，请手动复制')}</span>
        <button type="button" class="ib" aria-label="${tr('关闭手动复制')}">${i('X', 16)}</button></div>
      <textarea readonly spellcheck="false" aria-label="${tr('手动复制')}"></textarea>
    </div>
    <div class="guide-content"></div>
    <div class="guide-privacy">${i('ShieldCheck', 15)}${tr('复制给 AI 的说明不含令牌。请勿将令牌发到对话中。')}</div>`

  const find = (selector) => container.querySelector(selector)
  const manual = find('.guide-manual')
  const field = find('textarea')
  const content = find('.guide-content')
  // Keep the controls mounted so changing the instructions never takes keyboard focus.
  let version = 0, copySource

  function hideManual() {
    manual.hidden = true
    field.value = ''
  }
  function closeManual() {
    hideManual()
    copySource?.focus()
  }
  manual.querySelector('button').onclick = closeManual
  manual.onkeydown = (event) => {
    if (event.key === 'Escape') closeManual()
  }

  function manualCopy(button, value) {
    copySource = button
    manual.dataset.source = button.dataset.copy
    field.value = value
    manual.hidden = false
  }
  function bindCopy(button, key, value, restoreKey) {
    button.dataset.copy = key
    button.onclick = () => copy(button, value)
    if (restoreKey === key) manualCopy(button, value)
  }
  async function copy(button, value) {
    // A delayed clipboard response must not replace a newer selection.
    const request = ++version
    hideManual()
    try {
      await navigator.clipboard.writeText(value)
    } catch {
      if (version !== request || !button.isConnected) return
      manualCopy(button, value)
      field.focus({ preventScroll: true })
      field.select()
      manual.scrollIntoView({ block: 'nearest' })
      return
    }
    if (version !== request || !button.isConnected) return
    toast(button.classList.contains('guide-ai') ? tr('已复制接入说明，不含令牌') : tr('已复制'))
  }

  function render(restoreKey) {
    version++
    hideManual()
    const { endpoint, steps, prompt } = clientGuide(location.origin, mode, tool)
    find('.guide-tools').hidden = mode !== 'remote'
    for (const button of container.querySelectorAll('.guide-choices button')) {
      const key = button.dataset.id
      button.setAttribute('aria-pressed', key === mode || key === tool)
    }
    const ai = find('.guide-ai')
    ai.hidden = !endpoint
    if (endpoint) bindCopy(ai, 'prompt', prompt, restoreKey)
    const address = mode === 'remote' ? tr('MCP 地址') : tr('API 地址')
    content.innerHTML = (endpoint ? `
      <div class="guide-address">${i('Globe', 15)}<span>${address}</span><code>${h(endpoint)}</code>
        ${copyButton(address)}</div>` : '') +
      '<ol>' + steps.map((step) => {
        const { title, hint, command } = step
        return `<li><div class="guide-step"><strong>${h(title)}</strong><span>${h(hint)}</span></div>
          ${command ? commandBlock(step) : ''}</li>`
      }).join('') + '</ol>'
    const endpointButton = find('.guide-address button')
    if (endpointButton) bindCopy(endpointButton, 'endpoint', endpoint, restoreKey)
    content.querySelectorAll('li').forEach((row, index) => {
      const button = row.querySelector(':scope > .guide-command button')
      if (button) bindCopy(button, 'step-' + index, steps[index].command, restoreKey)
    })
  }

  for (const group of container.querySelectorAll('.guide-choices [role=group]')) {
    const buttons = [...group.querySelectorAll('button')]
    for (const button of buttons) button.onclick = () => {
      if (button.getAttribute('aria-pressed') === 'true') return
      if (group.classList.contains('clients')) mode = button.dataset.id
      else tool = button.dataset.id
      render()
    }
    group.onkeydown = (event) => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
      const index = buttons.indexOf(event.target)
      let next
      if (event.key === 'ArrowLeft') next = buttons.at(index - 1)
      else if (event.key === 'ArrowRight') next = buttons[(index + 1) % buttons.length]
      else if (event.key === 'Home') next = buttons[0]
      else if (event.key === 'End') next = buttons.at(-1)
      else return
      event.preventDefault()
      next.focus()
      next.click()
    }
  }
  render(restore)
}
