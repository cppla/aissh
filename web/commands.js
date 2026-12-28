import { $, active, advancesRecord, api, btn, date, dismiss, h, hostOptions, findHost, i, modal, search, status, toast } from './app.js'
import { fit, pasteDestination, singleLine } from './term.js'

function reusable(v) {
  return (v.kind === 'command' || v.kind === 'task') && v.state !== 'pending' && v.state !== 'rejected' &&
    !!v.detail?.trim() && !v.detail.includes('••••••')
}

export function favoriteButton(v) {
  if (!reusable(v)) return ''
  const label = v.favorite ? '取消收藏' : '收藏命令'
  return `<button type="button" data-act="favorite" data-id="${h(v.id)}" class="ib command-star"
    aria-pressed="${!!v.favorite}" title="${label}" aria-label="${label} #${h(v.id)}">${i('Star', 16)}</button>`
}

export function paintFavorite(id, favorite) {
  for (const b of document.querySelectorAll(`[data-act=favorite][data-id="${id}"]`)) {
    b.setAttribute('aria-pressed', favorite)
    b.title = favorite ? '取消收藏' : '收藏命令'
    b.setAttribute('aria-label', b.title + ' #' + id)
  }
  $('#command-search')?.dispatchEvent(new CustomEvent('star', { detail: { id, favorite } }))
}

// Show the match even in the middle of a very long command. Only insert
// escaped text, never interpret a command, host label or query as HTML.
function snippet(text, query) {
  const index = query ? text.toLowerCase().indexOf(query.toLowerCase()) : -1
  const clip = (s) => h(s.slice(0, 130).replace(/[\r\n\t]+/g, ' ')) + (s.length > 130 ? '…' : '')
  if (index === -1) return clip(text)
  const end = index + query.length
  // Truncate the surrounding context independently at the available width.
  return '<span>' + clip(text.slice(0, index)) + '</span><mark>' + clip(text.slice(index, end)) +
    '</mark><span>' + clip(text.slice(end)) + '</span>'
}

function commandRow(v, q) {
  const label = v.label || v.target
  const split = label.lastIndexOf(' · ')
  const host = split === -1 ? label : label.slice(0, split)
  const stamp = date(v.at)
  return `<div class="command-row" data-event="${v.id}"${active(v) || v.state === 'pending' ? ' data-live' : ''}>
    <button type="button" class="command-summary" aria-expanded="false">
      <code dir="auto">${snippet(v.detail, q)}</code>
      <span class="command-meta"><bdi title="${h(label)}">${h(host)}${split < 0 ? '' : `<code>${h(label.slice(split + 3))}</code>`}</bdi>
        <span title="${h(v.actor + ' · ' + v.source)}">${h(v.actor)}</span><time title="${stamp}">${stamp.slice(5, 16)}</time>
      </span>
    </button>
    ${status(v.state)}${favoriteButton(v)}
  </div>`
}

function commandActions(v, destination) {
  const fill = destination && reusable(v) && singleLine(v.detail)
  const hint = !reusable(v) ? '此记录仅供查看' : !singleLine(v.detail) ? '仅支持填入单行命令'
    : !destination ? '选择已连接的终端后可填入' : '填入后需手动回车'
  const target = fill && destination.name
  return `<div class="command-actions">
      <button type="button" data-act="detail" data-id="${v.id}">详情 #${v.id}${i('ArrowUpRight', 14)}</button>
      <span class="command-hint">${hint}</span>
      ${reusable(v) ? btn('Copy', '复制', 'copycode', 'command-value') : ''}
      ${fill ? `<button type="button" class="btn primary" data-fill title="填入 ${h(target)}，不发送回车">${i('Terminal', 15)}<span>填入 ${h(target)}</span></button>` : ''}
    </div>`
}

export function commandBrowser(saved) {
  const destination = saved ? saved.destination : pasteDestination()
  modal('命令历史', `<div class="body">
    <div class="command-filters">
      ${search('command-search', '搜索命令或主机')}
      <select aria-label="筛选命令来源" id="command-target"></select>
    </div>
    <div id="command-results" aria-label="命令列表"></div>
    <div class="error" hidden role="alert"></div>
  </div>`, 'command-browser')
  $('#dialog-title').insertAdjacentHTML('afterend', `<div class="command-modes" role="group" aria-label="命令范围">
    <button type="button" aria-pressed="true" data-mode="history">${i('History', 16)}全局历史</button>
    <button type="button" aria-pressed="false" data-mode="favorites">${i('Star', 16)}命令收藏</button></div>`)
  const input = $('#command-search')
  input.setAttribute('aria-label', '搜索命令、主机、发起方或 #编号')
  const target = $('#command-target')
  const box = $('#command-results')
  const error = $('.command-browser .error')
  const modes = $('.command-modes')
  const events = saved?.events || new Map()
  let favorites = !!saved?.favorites, cursor = saved?.cursor, timer, controller, editing = false
  function targets(id) {
    target.innerHTML = '<option value="">全部主机</option>' + hostOptions(id)
    if (id && !findHost(id)) target.add(new Option('已移除的目标', id, true, true))
  }
  targets(saved?.target)
  input.addEventListener('targetschange', () => targets(target.value))
  // Only keep summaries while the nested detail is open. Never put a search,
  // a terminal reference or a command in the URL or browser storage.
  input.addEventListener('remember', ({ detail }) => {
    const row = $('.command-preview', box).parentElement
    Object.assign(detail, {
      query: input.value, target: target.value, favorites, cursor, events, destination,
      id: Number(row.dataset.event), top: box.scrollTop,
    })
  })

  function finish() {
    if (cursor) {
      box.insertAdjacentHTML('beforeend', `<div class="command-more">${btn('ChevronDown', '加载更多', 'commandmore')}</div>`)
    } else if (!events.size) {
      const filtered = input.value.trim() || target.value
      const title = filtered ? '没有匹配的命令' : favorites ? '还没有收藏的命令' : '暂无命令记录'
      const tip = filtered ? '试试其他关键词或主机。' : favorites ? '在全局历史或命令详情中，点星标即可收藏。' :
        '这里汇总各主机和 CloudShell 已记录的交互命令与后台任务。'
      box.innerHTML = `<div class="command-empty" role="status">${i(filtered ? 'Search' : favorites ? 'Star' : 'History', 25)}
        <strong>${title}</strong><p>${tip}</p>${filtered ? btn('RotateCcw', '清除筛选', 'commandreset') : ''}</div>`
    }
  }
  function cancel() {
    clearTimeout(timer)
    controller?.abort()
    box.removeAttribute('aria-busy')
  }
  input.addEventListener('dispose', cancel, { once: true })
  async function load(more = false) {
    cancel()
    if (!input.isConnected) return
    editing = false
    box.setAttribute('aria-busy', 'true')
    controller = new AbortController()
    const { signal } = controller
    const query = input.value.trim()
    const q = new URLSearchParams({ kind: 'commands', q: query, target: target.value })
    if (favorites) q.set('favorites', '1')
    const before = more && cursor
    if (before) q.set('before', before)
    else {
      events.clear()
      cursor = null
      box.innerHTML = '<div class="loading" role="status">' + i('LoaderCircle') + '正在读取命令…</div>'
      box.scrollTop = 0
    }
    const moreButton = $('.command-more button', box)
    if (moreButton) moreButton.setAttribute('aria-disabled', 'true')
    error.hidden = true
    try {
      const list = await api('events?' + q, null, 'GET', signal)
      if (signal.aborted || !box.isConnected) return
      const keyboard = moreButton && document.activeElement === moreButton
      if (before) moreButton?.parentElement.remove()
      else box.replaceChildren()
      cursor = list.length >= 50 ? list.at(-1).id : null
      for (const v of list) events.set(v.id, v)
      box.insertAdjacentHTML('beforeend', list.map((v) => commandRow(v, query)).join(''))
      finish()
      if (keyboard) {
        const first = list.length && $(`[data-event="${list[0].id}"] .command-summary`, box)
        ;(first || box.lastElementChild?.querySelector('button') || input).focus()
      }
    } catch (err) {
      if (signal.aborted || !box.isConnected) return
      if (!moreButton) box.innerHTML = `<div class="command-empty">${btn('RefreshCw', '重试', 'commandretry')}</div>`
      else moreButton.removeAttribute('aria-disabled')
      error.textContent = err.message
      error.hidden = false
    } finally {
      if (!signal.aborted) box.removeAttribute('aria-busy')
    }
  }
  function schedule(e) {
    cancel()
    editing = true
    // Do not offer a previous query's command while editing or composing.
    events.clear()
    box.replaceChildren()
    error.hidden = true
    if (!e.isComposing && e.type !== 'compositionstart') timer = setTimeout(() => load(), 200)
  }
  input.oninput = input.oncompositionstart = input.oncompositionend = schedule
  input.onkeydown = (e) => {
    if (e.isComposing || e.keyCode === 229) return
    if (e.key === 'Escape') {
      e.preventDefault()
      dismiss()
    } else if (e.key === 'ArrowDown') {
      e.preventDefault()
      $('.command-summary', box)?.focus()
    } else if (e.key === 'Enter') {
      e.preventDefault()
      load()
    }
  }
  target.onchange = () => load()
  modes.onclick = (e) => {
    const b = e.target.closest('button')
    if (!b || b.getAttribute('aria-pressed') === 'true') return
    favorites = b.dataset.mode === 'favorites'
    for (const item of modes.children) item.setAttribute('aria-pressed', item === b)
    load()
  }
  input.addEventListener('star', ({ detail: { id, favorite } }) => {
    const v = events.get(id)
    if (!v) {
      // A user can switch tabs before the save returns. Do not leave the
      // empty state from a read that started before the star was saved.
      if (!editing && (box.hasAttribute('aria-busy') || (favorites && favorite && !cursor))) load()
      return
    }
    v.favorite = favorite
    if (!favorites || favorite) return
    const row = $(`[data-event="${id}"]`, box)
    if (row.contains(document.activeElement)) {
      const next = row.nextElementSibling || row.previousElementSibling
      ;(next?.querySelector('button') || input).focus()
    }
    events.delete(id)
    row.remove()
    if (!events.size && !cursor) finish()
  })
  // Reuse the existing status poll. Keep scroll, text selection, focus and
  // pagination in place when a task completes while the library is open.
  box.addEventListener('recordchange', ({ detail }) => {
    for (const update of detail) {
      const v = events.get(update.id)
      if (!v || !advancesRecord(v, update)) continue
      const wasReusable = reusable(v)
      Object.assign(v, update)
      const row = $(`[data-event="${v.id}"]`, box)
      $('.status', row).outerHTML = status(v.state)
      if (!active(v) && v.state !== 'pending') row.removeAttribute('data-live')
      if (wasReusable || !reusable(v)) continue
      $('.status', row).insertAdjacentHTML('afterend', favoriteButton(v))
      const actions = $('.command-actions', row)
      if (actions) {
        const focused = actions.contains(document.activeElement)
        actions.outerHTML = commandActions(v, destination)
        if (focused) $('[data-act=detail]', row).focus({ preventScroll: true })
      }
    }
  })
  box.onkeydown = (e) => {
    if (!e.target.matches('.command-summary') || !['ArrowUp', 'ArrowDown'].includes(e.key)) return
    e.preventDefault()
    const row = e.target.parentElement
    const next = e.key === 'ArrowUp' ? row.previousElementSibling : row.nextElementSibling
    if (next) $('button', next)?.focus()
    else if (e.key === 'ArrowUp') input.focus()
  }
  box.onclick = (e) => {
    const button = e.target.closest('button')
    if (!button || button.getAttribute('aria-disabled') === 'true') return
    if (button.dataset.act === 'commandmore') return load(true)
    if (button.dataset.act === 'commandretry') return load()
    if (button.dataset.act === 'commandreset') {
      input.value = target.value = ''
      input.focus()
      return load()
    }
    const row = button.closest('.command-row')
    const v = events.get(Number(row?.dataset.event))
    if (!v) return
    if (button.matches('.command-summary')) {
      const previous = $('.command-preview', box)
      const expanded = previous?.parentElement === row
      if (previous) {
        $('.command-summary', previous.parentElement).setAttribute('aria-expanded', 'false')
        previous.remove()
      }
      error.hidden = true
      if (expanded) return
      button.setAttribute('aria-expanded', 'true')
      row.insertAdjacentHTML('beforeend', `<div class="command-preview"><pre id="command-value"></pre>${commandActions(v, destination)}</div>`)
      $('#command-value', row).textContent = v.detail
      row.scrollIntoView({ block: 'nearest' })
    } else if (button.matches('[data-fill]')) {
      if (e.detail > 1) return
      if (v.target !== destination.id && !button.dataset.confirm) {
        button.dataset.confirm = 'true'
        $('span', button).textContent = '确认填入 ' + destination.name
        const hint = $('.command-hint', row)
        hint.textContent = '来源与当前主机不同'
        hint.classList.add('different')
        return
      }
      try {
        destination.paste(v.detail)
        dismiss()
        fit(true)
        toast('已填入 ' + destination.name + '，未发送回车')
      } catch (err) {
        error.textContent = err.message
        error.hidden = false
      }
    }
  }
  if (!saved) return void load()
  input.value = saved.query
  for (const b of modes.children) b.setAttribute('aria-pressed', (b.dataset.mode === 'favorites') === favorites)
  if (favorites) for (const [id, v] of events) if (!v.favorite) events.delete(id)
  const query = input.value.trim()
  box.innerHTML = [...events.values()].map((v) => commandRow(v, query)).join('')
  finish()
  const remaining = [...events.keys()]
  const next = remaining.find((id) => id <= saved.id) ?? remaining.at(-1)
  const row = next && $(`[data-event="${next}"]`, box)
  // Rebuild the preview so a previous cross-host confirmation cannot carry over.
  if (next === saved.id) $('.command-summary', row).click()
  box.scrollTop = saved.top
  if (row) {
    // Removing a star can remove the original row. Focus its neighbor, but
    // never expand a different command in place of the one just inspected.
    const control = $('[data-act=detail]', row) || $('.command-summary', row)
    control.focus({ preventScroll: true })
    row.scrollIntoView({ block: 'nearest' })
  } else ($('button', box) || $('[aria-pressed=true]', modes)).focus({ preventScroll: true })
}
