import { h, i, toast } from './app.js'
import { clientGuide, downloads, instructions } from './client-guide.js'

const modes = { remote: '远程 MCP', local: '本地 MCP', cli: 'CLI', api: 'API' }
const tools = { codex: 'Codex', claude: 'Claude Code', manual: '手动配置' }

function choices(options) {
  return Object.entries(options).map(([key, name]) =>
    `<button type="button" data-id="${key}" aria-pressed="false">${name}${
      key === 'remote' ? '<span aria-hidden="true">推荐</span>' : ''
    }</button>`).join('')
}

function copyButton(action) {
  const label = action.startsWith('复制') ? action : (/^[A-Za-z]/.test(action) ? '复制 ' : '复制') + action
  return `<button type="button" class="ib" aria-label="${h(label)}" title="${h(label)}">${i('Copy', 16)}</button>`
}

// Wrap before a long option instead of separating the two dashes on narrow screens.
function commandText(command) {
  return h(command).replace(/(^|\s)(--[\w-]*)/g, '$1<span>$2</span>')
    .replace(/\.(?=\w)/g, '.<wbr>')
}

export function mountGuide(container) {
  container.classList.add('guide', 'connection-guide')
  container.setAttribute('aria-label', '连接工具')
  container.innerHTML = `
    <div class="guide-head">
      <h3>${i('Cable', 19)}连接工具</h3>
      <span class="guide-summary"></span>
      <button type="button" class="btn guide-ai" title="复制当前配置说明，不含令牌">${i('Copy', 16)}复制给 AI</button>
    </div>
    <div class="guide-choices">
      <div class="clients" role="group" aria-label="选择接入方式">${choices(modes)}</div>
      <div class="guide-tools" role="group" aria-label="选择接入工具">${choices(tools)}</div>
    </div>
    <div class="guide-manual" hidden>
      <div><span role="status">浏览器未允许自动复制，请手动复制</span>
        <button type="button" class="ib" aria-label="关闭手动复制">${i('X', 16)}</button></div>
      <textarea readonly spellcheck="false" aria-label="手动复制"></textarea>
    </div>
    <div class="guide-content"></div>
    <div class="guide-privacy">${i('ShieldCheck', 15)}复制给 AI 的说明不含令牌。请勿将令牌发到对话中。</div>`

  const find = (selector) => container.querySelector(selector)
  const manual = find('.guide-manual')
  const field = find('textarea')
  const content = find('.guide-content')
  // Keep the controls mounted so changing the instructions never takes keyboard focus.
  let mode = 'remote', tool = 'codex', manualSetup = false, version = 0, copySource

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

  async function copy(button, value) {
    // A delayed clipboard response must not replace a newer selection.
    const request = ++version
    hideManual()
    try {
      await navigator.clipboard.writeText(value)
    } catch {
      if (version !== request || !button.isConnected) return
      copySource = button
      field.value = value
      manual.hidden = false
      field.focus({ preventScroll: true })
      field.select()
      manual.scrollIntoView({ block: 'nearest' })
      return
    }
    if (version !== request || !button.isConnected) return
    toast(button.classList.contains('guide-ai') ? '已复制接入说明，不含令牌' : '已复制')
  }

  function render() {
    version++
    hideManual()
    const current = mode === 'remote' && manualSetup ? 'manual' : tool
    const { endpoint, steps, prompt } = clientGuide(location.origin, mode, current)
    const group = find('.guide-tools')
    group.hidden = mode !== 'remote' && mode !== 'local'
    find('[data-id="manual"]').hidden = mode !== 'remote'
    for (const button of container.querySelectorAll('.guide-choices button')) {
      const key = button.dataset.id
      button.setAttribute('aria-pressed', key === mode || key === current)
    }
    find('.guide-summary').textContent = mode === 'remote' ? '无需安装 aissh' : ''
    const ai = find('.guide-ai')
    ai.hidden = !endpoint
    ai.onclick = () => copy(ai, prompt)
    const address = mode === 'remote' ? 'MCP 地址' : mode === 'api' ? 'API 地址' : '服务地址'
    const install = mode === 'cli' || mode === 'local'
    const links = install ? `<div class="guide-links">
        <a href="${downloads}" rel="noopener noreferrer" target="_blank">下载 AiSSH · macOS / Linux</a>
        <a href="${instructions}" rel="noopener noreferrer" target="_blank">校验与安装指南</a>
      </div>` : ''
    content.innerHTML = (endpoint ? `
      <div class="guide-address">${i('Globe', 15)}<span>${address}</span><code>${h(endpoint)}</code>
        ${copyButton(address)}</div>` : '') +
      '<ol>' + steps.map(({ title, hint, command, label }, index) => {
        return `<li><div class="guide-step"><strong>${h(title)}</strong><span>${h(hint)}</span></div>
          ${index === 0 && command ? links : ''}
          ${command ? `<div class="guide-command"><code>${commandText(command)}</code>${copyButton(label)}</div>` : ''}</li>`
      }).join('') + '</ol>'
    const endpointButton = find('.guide-address button')
    if (endpointButton) endpointButton.onclick = () => copy(endpointButton, endpoint)
    content.querySelectorAll('li').forEach((row, index) => {
      const button = row.querySelector('button')
      if (button) button.onclick = () => copy(button, steps[index].command)
    })
  }

  for (const group of container.querySelectorAll('.guide-choices [role=group]')) {
    const buttons = [...group.querySelectorAll('button')]
    for (const button of buttons) button.onclick = () => {
      if (button.getAttribute('aria-pressed') === 'true') return
      if (group.classList.contains('clients')) mode = button.dataset.id
      else {
        manualSetup = button.dataset.id === 'manual'
        if (!manualSetup) tool = button.dataset.id
      }
      render()
    }
    group.onkeydown = (event) => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
      const delta = event.key === 'ArrowLeft' ? -1 : event.key === 'ArrowRight' ? 1 : 0
      if (!delta) return
      event.preventDefault()
      const visible = buttons.filter((b) => !b.hidden)
      const next = visible[(visible.indexOf(event.target) + delta + visible.length) % visible.length]
      next.focus()
      next.click()
    }
  }
  render()
}
