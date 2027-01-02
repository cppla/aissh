import { tr } from './i18n.js'
import { serviceText } from './server-text.js'
import { $, active, api, btn, dismiss, findHost, h, i, ib, modal, newRequestID, options, page, seconds, sshLabel, states, status, targetDetail } from './app.js'
import { activate, sendTerminalLine, singleLine, tabs } from './term.js'
import { commandBrowser } from './commands.js'
import { captureCodeView, showCode } from './highlight.js'
import { outputMode } from './syntax.js'

const timeouts = () => ({ 60: tr('1 分钟'), 900: tr('15 分钟'), 3600: tr('1 小时'), 21600: tr('6 小时'), 86400: tr('24 小时') })
const action = (key, label, icon = '', cls = '') =>
  `<button type="button" data-batch="${key}" class="${cls}">${icon && i(icon, 15)}${label}</button>`
const note = (text) => `<p class="batch-note">${text}</p>`

function endpoint(host) {
  let address = host.address.toLowerCase().replace(/\.$/, '')
  // A mapped IPv4 and its IPv6 spelling identify the same endpoint.
  const literal = address.includes(':') ? address : /^\d+(?:\.\d+){3}$/.test(address) ? '::ffff:' + address : ''
  if (literal && URL.canParse(`http://[${literal}]`)) address = new URL(`http://[${literal}]`).hostname
  return sshLabel({ ...host, address })
}

// Capture the actual tab and socket. A reconnect can reuse the tab and
// host ID. A new prompt in the same terminal needs fresh consent too.
function candidates(sync, scope) {
  const rows = []
  tabs.forEach((tab, index) => {
    const { host, socket } = tab
    if (host.workspace || host.id === 'cloud' || (scope && !scope.has(host.id))) return
    const target = { target: host.id, terminal: Number(tab.record), connection: tab.connection,
      name: host.name, revision: host.revision || '' }
    const prompt = sync ? tab.prompt : ''
    const reason = tab.state === 'connecting' ? tr('连接中')
      : tab.state !== 'open' || socket?.readyState !== 1 || !Number.isSafeInteger(target.terminal) ||
        target.terminal <= 0 || !findHost(host.id) ? tr('已断开')
      : !tab.connection ? tr('请重新连接') : !sync ? '' : tab.term.buffer.active.type !== 'normal' ? tr('全屏程序')
      : !tab.tracked ? tr('无法确认 Shell')
      : tab.batchWait || !prompt ? tr('忙碌或有输入') : ''
    const row = { tab, socket, binding: target, prompt, reason, position: index + 1, count: 1,
      address: targetDetail(host), endpoint: endpoint(host) }
    // One task per inventory entry. A direct send needs a specific
    // terminal, as each tab can have a different working directory.
    const previous = !sync && rows.find((v) => v.binding.target === host.id)
    if (!previous) rows.push(row)
    else {
      const count = previous.count + 1
      if (previous.reason && !reason) Object.assign(previous, row)
      previous.count = count
    }
  })
  return rows
}
function same(a, b) {
  return a.tab === b.tab && a.socket === b.socket && a.binding.connection === b.binding.connection &&
    a.endpoint === b.endpoint && a.prompt === b.prompt && (!a.prompt || a.position === b.position) &&
    a.binding.terminal === b.binding.terminal && a.binding.target === b.binding.target &&
    a.binding.name === b.binding.name && a.binding.revision === b.binding.revision
}
function available(selection, rows) {
  return page === 'terminal' && selection.every((item) => rows.some((row) => !row.reason && same(item, row)))
}
function commandError(command, sync) {
  if (!command.trim()) return tr('请输入命令。')
  if (new TextEncoder().encode(command).length > 16384) return tr('命令超过 16 KiB，请缩短后再试。')
  if (command.includes('••••••') || /[\p{C}\p{Zl}\p{Zp}]/u.test(command.replace(/[\t\n]/g, '')))
    return tr('命令含隐藏字符或脱敏占位符，请检查原文。')
  if (sync && (!singleLine(command) || command.includes('!')))
    return tr('同步发送只支持单行命令，不含制表符或历史展开符 !。可改用后台执行。')
  return ''
}

function identity(row, sync) {
  const id = sync ? `<small>${tr('标签 {0} · #{1}', row.position, row.binding.terminal || '—')}</small>`
    : row.count > 1 ? `<small>${tr('{0} 个标签 · 仅一次', row.count)}</small>` : ''
  return `<span class="batch-host"><span><bdi>${h(row.binding.name)}</bdi>${id}</span><code>${h(row.address)}</code></span>`
}

export function openBatch(command = '', retry) {
  edit({ sync: false, command, timeout: retry?.timeout || 900, selected: retry?.rows || [],
    scope: retry && new Set(retry.rows.map((r) => r.binding.target)) })
}

function edit(draft, warning = '') {
  const { sync, scope } = draft
  modal(scope ? tr('重试失败主机') : tr('批量执行'), `<div id="batch-work">
    <div class="body">
      <div class="batch-mode">
        ${scope ? '' : `<div class="batch-switch" role="group" aria-label="${tr('执行方式')}">
          ${action('background', tr('后台执行'), 'Layers')}${action('sync', tr('同步发送'), 'Radio')}
        </div>`}
        ${note(scope ? tr('仅列出明确失败的主机。上次命令可能已部分生效，请先核对。')
          : sync ? tr('沿用原终端的目录和环境，发送后自动回车。仅限已确认空闲的 Bash。')
          : tr('每台主机新开独立 SSH 会话，不继承当前目录和环境。关闭页面后继续执行。'))}
      </div>
      <section>
        <div class="batch-head"><h3>${tr('执行目标')}</h3><span id="batch-count" role="status"></span>
          ${action('all', tr('全选'))}${action('invert', tr('反选'))}</div>
        <div id="batch-hosts" role="group" aria-label="${tr('已打开的 SSH 主机')}"></div>
        <p id="batch-warning" role="alert" hidden></p>
      </section>
      <section>
        <div class="batch-head"><label for="batch-command">${tr('命令')}</label>
          ${action('history', tr('历史'), 'History')}${action('favorites', tr('收藏'), 'Star')}</div>
        <div class="field"><textarea id="batch-command" class="cmd" rows="3" autocapitalize="off" autocorrect="off"
          spellcheck="false" autocomplete="off" placeholder="${tr('例如 df -h')}"></textarea></div>
        <div class="error" role="alert" hidden></div>
      </section>
    </div>
    <footer>${sync ? '' : `<label class="batch-timeout">${tr('超时')}<select aria-label="${tr('超时时间')}">${options(timeouts(), String(draft.timeout))}</select></label>`}
      ${btn('', tr('取消'), 'close')}${action('review', tr('核对目标'), 'ArrowRight', 'btn primary')}</footer>
  </div>`, 'batch-dialog', 'Layers')
  const work = $('#batch-work'), box = $('#batch-hosts'), input = $('#batch-command')
  const review = $('[data-batch=review]', work), alert = $('#batch-warning'), error = $('.error', work)
  const switches = $('.batch-switch', work)
  if (switches) for (const b of switches.children)
    b.setAttribute('aria-pressed', (b.dataset.batch === 'sync') === sync)
  input.value = draft.command
  let rows
  const chosen = (r) => draft.selected.some((item) => same(item, r))
  function update() {
    const n = draft.selected.length
    const duplicate = new Set(draft.selected.map((r) => r.endpoint)).size !== n
    alert.textContent = duplicate ? tr('同一账号和地址只能选择一次，请取消重复的标签或主机。') : warning
    alert.hidden = !alert.textContent
    $('#batch-count').textContent = tr('已选 {0} / {1}', n, rows.filter((r) => !r.reason).length)
    const problem = commandError(input.value, sync)
    error.hidden = !problem || !input.value.trim()
    error.textContent = problem
    review.disabled = !n || duplicate || !!problem
    review.lastChild.textContent = n ? tr('核对 {0} 台主机', n) : tr('核对目标')
    for (const item of box.querySelectorAll('input')) item.checked = chosen(rows[Number(item.value)])
  }
  function refresh() {
    const latest = candidates(sync, scope)
    if (!available(draft.selected, latest)) {
      draft.selected = []
      warning = tr('所选连接或主机信息已变化，已清空选择。请重新核对目标。')
    }
    if (rows?.length === latest.length && rows.every((r, k) => same(r, latest[k]) &&
      r.reason === latest[k].reason && r.count === latest[k].count && r.position === latest[k].position && r.address === latest[k].address)) return
    const focused = $('input:focus', box)
    const previous = focused && rows[Number(focused.value)]
    const scroll = box.scrollTop
    rows = latest
    box.innerHTML = rows.length ? rows.map((r, k) =>
      `<label class="batch-target"><input type="checkbox" value="${k}" ${r.reason ? 'disabled' : ''}>
        ${identity(r, sync)}${r.reason ? `<small>${r.reason}</small>` : ''}</label>`).join('')
      : `<div class="batch-empty">${i('Unplug', 20)}${scope ? tr('失败主机已关闭，请在任务页核对。') : tr('请先在本页连接 SSH 主机，CloudShell 不参与批量执行。')}</div>`
    box.scrollTop = scroll
    if (previous) {
      const index = rows.findIndex((r) => same(r, previous) && !r.reason)
      ;(box.querySelectorAll('input')[index] || $('[data-act=close]')).focus()
    }
    for (const b of work.querySelectorAll('[data-batch=all], [data-batch=invert]')) b.disabled = !rows.some((r) => !r.reason)
    update()
  }
  work.addEventListener('targetschange', refresh)
  input.oninput = () => {
    draft.command = input.value
    update()
  }
  if (!sync) $('select', work).onchange = (e) => { draft.timeout = Number(e.target.value) }
  box.onchange = () => {
    warning = ''
    draft.selected = [...box.querySelectorAll('input:checked')].map((el) => rows[Number(el.value)])
    update()
  }
  work.onclick = (event) => {
    const button = event.target.closest('[data-batch]')
    if (!button || button.disabled || event.detail > 1) return
    const key = button.dataset.batch
    draft.command = input.value
    if (key === 'sync' || key === 'background') {
      if ((key === 'sync') === sync) return
      draft.sync = !sync
      draft.selected = []
      edit(draft)
      $('[data-batch=' + key + ']').focus({ preventScroll: true })
    } else if (key === 'history' || key === 'favorites') {
      commandBrowser(null, { favorites: key === 'favorites', choose(command) {
        if (command !== undefined) draft.command = command
        edit(draft, warning)
      } })
    } else if (key === 'all' || key === 'invert') {
      warning = ''
      draft.selected = rows.filter((r) => !r.reason && (key === 'all' || !chosen(r)))
      update()
    } else if (key === 'review') {
      refresh()
      if (!review.disabled && !commandError(draft.command, sync)) confirmBatch(draft)
    }
  }
  refresh()
}

function confirmBatch(draft) {
  const { selected, command, sync, timeout } = draft
  const n = selected.length
  const mode = sync ? tr('同步发送') : tr('后台执行')
  const check = () => available(selected, candidates(sync, draft.scope))
  const back = () => edit(draft)
  if (!check()) return back()
  modal(tr('核对批量命令'), `<div id="batch-work">
    <div class="body">
      <div class="batch-review-heading">${i(sync ? 'Radio' : 'Layers')}<strong>${mode}</strong>
        <span>${sync ? tr('原终端 · 自动回车') : tr('独立 SSH 会话 · 超时 ') + timeouts()[timeout]}</span></div>
      <pre id="batch-preview" tabindex="0" aria-label="${tr('即将执行的命令')}"></pre>
      <section><div class="batch-head"><h3>${tr('{0} 台主机', n)}</h3></div>
        <div class="batch-checklist">${selected.map((r) => `<div>${i('Server', 16)}${identity(r, sync)}</div>`).join('')}</div>
      </section>
      <label class="batch-ack"><input type="checkbox">${tr('已核对以上主机和命令')}</label>
    </div>
    <footer>${action('back', tr('返回修改'), '', 'btn')}
      ${action('run', sync ? tr('发送至 {0} 台', n) : tr('执行 {0} 台', n), sync ? 'Radio' : 'Play', 'btn primary')}</footer>
  </div>`, 'batch-dialog', 'ShieldCheck')
  const work = $('#batch-work'), run = $('[data-batch=run]'), ack = $('.batch-ack input')
  showCode($('#batch-preview'), command)
  run.disabled = true
  ack.onchange = () => { run.disabled = !ack.checked }
  // Consent only applies while this review is in front of the user.
  const clearAck = () => {
    if (!document.hidden) return
    ack.checked = false
    run.disabled = true
  }
  document.addEventListener('visibilitychange', clearAck)
  work.addEventListener('dispose', () => document.removeEventListener('visibilitychange', clearAck), { once: true })
  $('[data-batch=back]').onclick = back
  work.addEventListener('cancel', (e) => {
    e.preventDefault()
    back()
  })
  work.addEventListener('targetschange', () => { if (!check()) back() })
  run.onclick = (event) => {
    if (!work.isConnected || !ack.checked || run.disabled || event.detail > 1 || document.hidden) return
    if (!check()) return back()
    run.disabled = true
    results(draft)
  }
}

function resultRow(row, sync, k) {
  return `<div class="batch-result">
    <button type="button" class="batch-summary" disabled ${sync ? '' : 'aria-expanded="false"'}>
      ${identity(row, sync)}<span class="batch-meta"></span><span class="batch-state"></span>
      ${i(sync ? 'ArrowUpRight' : 'ChevronDown', 16)}
    </button>
    <div class="batch-info" hidden></div>
    ${sync ? '' : `<div class="log-panel" hidden>
      <div class="log-heading">${tr('执行输出')}<small hidden>${tr('中段已省略')}</small><span class="copy-result" role="status"></span>
        ${ib('Copy', tr('复制执行输出'), 'copycode', 'batch-output-' + k)}</div>
      <pre tabindex="0" id="batch-output-${k}" aria-label="${tr('{0} 执行输出', h(row.binding.name))}"></pre>
      <p class="batch-note" role="status"></p>
    </div>`}
  </div>`
}

function results(draft) {
  const { selected, command, sync, timeout } = draft
  const n = selected.length
  modal(sync ? tr('发送结果') : tr('批量任务'), `<div id="batch-work">
    <div class="body">
      <div id="batch-progress" role="status">${sync ? tr('正在核对终端…') : tr('正在提交…')}</div>
      <div class="batch-results">${selected.map((r, k) => resultRow(r, sync, k)).join('')}</div>
      <div class="error" role="alert" hidden></div>
      ${note(sync ? tr('已发送表示命令已写入终端。点选对应标签查看执行结果。')
        : tr('点选主机查看输出。关闭后，可在「任务」中查看进度或取消任务。'))}
    </div>
    <footer>${btn('', tr('关闭'), 'close', '', 'primary')}</footer>
  </div>`, 'batch-dialog', sync ? 'Radio' : 'Layers')
  const work = $('#batch-work'), progress = $('#batch-progress'), error = $('.error', work)
  const rows = [...work.querySelectorAll('.batch-result')]
  const footer = $('footer', work)
  const notify = (el, msg) => {
    el.textContent = msg || ''
    el.hidden = !msg
  }
  if (sync) {
    let sent = 0, remaining = n
    const labels = { sent: tr('已发送'), blocked: tr('未发送'), unknown: tr('待核对') }
    function links() {
      rows.forEach((el, k) => {
        const { tab, socket } = selected[k]
        const linked = tabs.includes(tab) && tab.socket === socket && tab.state === 'open'
        const button = $('button', el)
        button.disabled = !linked
        button.title = linked ? tr('查看原终端') : tr('原连接已关闭')
      })
    }
    work.addEventListener('targetschange', links)
    selected.forEach(async (item, k) => {
      const el = rows[k]
      $('.batch-state', el).textContent = tr('核对中')
      $('button', el).onclick = () => {
        if (!tabs.includes(item.tab) || item.tab.socket !== item.socket || item.tab.state !== 'open') return
        dismiss()
        activate(item.tab.uid)
      }
      const v = await sendTerminalLine(item, command)
      if (!work.isConnected) return
      const label = $('.batch-state', el)
      label.textContent = labels[v.state]
      label.classList.add(v.state)
      notify($('.batch-info', el), serviceText(v.message))
      if (v.state === 'sent') sent++
      remaining--
      progress.textContent = tr('已发送 {0} / {1}{2}', sent, n, remaining ? tr(' · 正在核对 ') + remaining + tr(' 台') : '')
      links()
    })
    return
  }

  const request = newRequestID()
  const controller = new AbortController()
  const { signal } = controller
  // Keep original slots for each host, including while an older response is
  // in flight. A shorter receipt must never shift output to an adjacent host.
  const expired = new Set()
  let slots = [...rows.keys()]
  let timer, list, expanded = -1, reading
  work.addEventListener('dispose', () => {
    clearTimeout(timer)
    controller.abort()
  }, { once: true })
  async function readOutput(k) {
    // Slow output reads must be allowed to finish. If a task finishes
    // while one is pending, read the final result once more afterwards.
    if (reading?.index === k) return
    const request = reading = { index: k }
    const item = list[k], el = rows[k], pre = $('pre', el), hint = $('.batch-note', el)
    const copy = $('[data-act=copycode]', el)
    const current = () => !signal.aborted && expanded === k && reading === request
    if (!pre.textContent) {
      pre.hidden = copy.disabled = true
      notify(hint, tr('正在读取输出…'))
    }
    try {
      const v = await api('tasks/' + item.id, null, 'GET', signal)
      if (!current()) return
      if (v.id !== item.id || v.target !== item.target) throw Error(tr('返回的任务与目标不符。'))
      const text = v.output || ''
      if (pre.textContent !== text) {
        const view = pre.textContent && captureCodeView(pre, true)
        showCode(pre, text, outputMode(v.detail), view)
        if (copy.hasAttribute('data-copied')) {
          copy.removeAttribute('data-copied')
          copy.innerHTML = i('Copy')
        }
        $('.copy-result', el).textContent = ''
      }
      pre.hidden = copy.disabled = !text
      $('.log-heading small', el).hidden = !v.middle_omitted
      notify(hint, text ? '' : active(v) ? tr('等待输出…') : tr('没有输出'))
    } catch (err) {
      if (!current()) return
      notify(hint, tr('输出读取失败。'))
      hint.insertAdjacentHTML('beforeend', action('output', tr('重新读取')))
      $('button', hint).onclick = () => readOutput(k)
    } finally {
      if (current()) {
        reading = null
        if (active(item) && !active(list[k])) readOutput(k)
      }
    }
  }
  rows.forEach((el, k) => {
    $('.batch-state', el).textContent = tr('提交中')
    $('button', el).onclick = () => {
      reading = null
      expanded = expanded === k ? -1 : k
      for (const index of slots) {
        const row = rows[index]
        $('button', row).setAttribute('aria-expanded', index === expanded)
        $('.log-panel', row).hidden = index !== expanded
      }
      if (expanded === k) {
        readOutput(k)
        el.scrollIntoView({ block: 'nearest' })
      }
    }
  })

  work.addEventListener('pruned', ({ detail }) => {
    if (!list || !slots.some((k) => detail.has(list[k].id))) return
    slots = slots.filter((k) => {
      if (!detail.has(list[k].id)) return true
      expired.add(list[k].id)
      if (expanded === k) {
        expanded = -1
        reading = null
      }
      if (rows[k].contains(document.activeElement)) $('[data-act=close]', footer).focus()
      rows[k].replaceChildren()
      rows[k].remove()
      list[k] = null
      return false
    })
    // A shortened receipt may have arrived before the cleanup notice. Once
    // the missing IDs are confirmed, resume reading the original batch only.
    if (!summary() && $('[data-batch=lookup]:enabled', footer)) refresh()
  })
  function render(receipt) {
    const next = Array.isArray(receipt) && receipt.filter((v) => !expired.has(v?.id))
    if (!next || next.length !== slots.length || next.some((v, j) =>
      !v || !Number.isSafeInteger(v.id) || v.id < 1 || v.target !== selected[slots[j]].binding.target ||
      !Object.hasOwn(states, v.state) || v.state === 'pending' || (list && list[slots[j]].id !== v.id)) ||
      new Set(next.map((v) => v.id)).size !== slots.length) throw Error(tr('回执与本次目标不符。'))
    const previous = list
    list = Array(n).fill(null)
    for (const [j, v] of next.entries()) {
      const k = slots[j]
      list[k] = v
      const el = rows[k]
      el.dataset.taskId = v.id
      $('button', el).disabled = false
      $('.batch-state', el).innerHTML = status(v.state)
      $('.batch-meta', el).textContent = '#' + v.id + (active(v) ? '' : ' · ' + seconds(Math.max(0, v.updated - v.at)))
      notify($('.batch-info', el), [v.code ? tr('退出码 ') + v.code : '', serviceText(v.message)].filter(Boolean).join(' · '))
      if (expanded === k && previous && active(previous[k])) readOutput(k)
    }
    if (!summary()) timer = setTimeout(refresh, 1500)
  }
  function summary() {
    const visible = list.filter(Boolean)
    const done = visible.filter((v) => !active(v)).length
    const counts = ['success', 'failed', 'timeout', 'interrupted', 'canceled', 'rejected'].flatMap((key) => {
      const count = visible.filter((v) => v.state === key).length
      return count ? [states[key] + ' ' + count] : []
    })
    if (expired.size) counts.push(tr('已清理 {0} 条', expired.size))
    progress.textContent = visible.length ? [tr('已完成 {0} / {1}', done, visible.length), ...counts].join(' · ')
      : tr('本批任务记录已超过保留期限，相关输出已清理。')
    if (!visible.length) {
      $('.batch-results', work).hidden = true
      $('.body > .batch-note', work).hidden = true
    }
    if (done < visible.length) return false
    clearTimeout(timer)
    $('[data-batch=lookup]', footer)?.remove()
    error.hidden = true
    // Never retry a timeout, cancellation or lost receipt. Even a nonzero
    // exit can have side effects. A retry is a new, separately reviewed draft.
    const failed = selected.filter((_, k) => list[k]?.state === 'failed')
    const retry = $('[data-batch=retry]', footer)
    if (failed.length) {
      if (!retry) footer.insertAdjacentHTML('afterbegin', action('retry', tr('仅重试失败主机'), 'RotateCcw', 'btn push'))
      $('[data-batch=retry]', footer).onclick = () => openBatch(command, { rows: failed, timeout })
    } else if (retry) {
      if (document.activeElement === retry) $('[data-act=close]', footer).focus()
      retry.remove()
    }
    return true
  }
  async function refresh() {
    const button = $('[data-batch=lookup]', footer)
    if (button) button.disabled = true
    try {
      const next = await api('batches/' + request, null, 'GET', signal)
      if (signal.aborted || !slots.length) return
      render(next)
      error.hidden = true
      button?.remove()
    } catch (err) {
      if (signal.aborted || !slots.length) return
      notify(error, err.message + tr(' 请核对原任务，避免重复执行。'))
      if (button) button.disabled = false
      else lookup()
    }
  }
  function lookup() {
    footer.insertAdjacentHTML('afterbegin', action('lookup', tr('核对原任务'), 'RefreshCw', 'btn push'))
    $('[data-batch=lookup]', footer).onclick = refresh
  }
  async function submit() {
    try {
      const next = await api('batches', {
        request_id: request, command, timeout, targets: selected.map((r) => r.binding),
      })
      if (!signal.aborted) render(next)
    } catch (err) {
      if (signal.aborted) return
      const refused = [400, 403, 409, 429].includes(err.status)
      progress.textContent = refused ? tr('本批未提交') : tr('尚未确认提交结果')
      rows.forEach((el) => { $('.batch-state', el).textContent = refused ? tr('未提交') : tr('待核对') })
      if (refused) {
        notify(error, err.message)
        footer.insertAdjacentHTML('afterbegin', action('edit', tr('重新选择'), 'ArrowLeft', 'btn push'))
        $('[data-batch=edit]', footer).onclick = () => edit({ ...draft, selected: [] })
      } else {
        notify(error, tr('未能读取提交回执，请核对原任务，切勿重新提交。'))
        lookup()
        refresh()
      }
    }
  }
  submit()
}
