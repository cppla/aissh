import { tr } from './i18n.js'
import { actorName } from './server-text.js'
import { $, active, advancesRecord, api, btn, date, dismiss, h, hostOptions, findHost, i, modal, search, searchRange, status, toast } from './app.js'
import { fit, pasteDestination, singleLine } from './term.js'
import { showCode } from './highlight.js'
import { openBatch } from './batch.js'

export function reusable(v) {
  return (v.kind === 'command' || v.kind === 'task') && v.state !== 'pending' && v.state !== 'rejected' &&
    !!v.detail?.trim() && !v.detail.includes('••••••')
}

export function favoriteButton(v) {
  if (!reusable(v)) return ''
  const label = v.favorite ? tr('取消收藏') : tr('收藏命令')
  return `<button type="button" data-act="favorite" data-id="${h(v.id)}" class="ib command-star"
    aria-pressed="${!!v.favorite}" title="${label}" aria-label="${label} #${h(v.id)}">${i('Star', 16)}</button>`
}

export function paintFavorite(id, favorite) {
  for (const b of document.querySelectorAll(`[data-act=favorite][data-id="${id}"]`)) {
    b.setAttribute('aria-pressed', favorite)
    b.title = favorite ? tr('取消收藏') : tr('收藏命令')
    b.setAttribute('aria-label', b.title + ' #' + id)
  }
  $('#command-search')?.dispatchEvent(new CustomEvent('star', { detail: { id, favorite } }))
}

// A notification carries no command text. Match just this summary on the
// server, and discard the response on a later unstar or a change of view.
export async function matchingFavorite(checks, id, filters) {
  const q = new URLSearchParams(filters)
  q.set('id', id)
  const request = api('events?' + q)
  checks.set(id, request)
  try {
    const [row] = await request
    if (checks.get(id) === request && row?.id === id && row.favorite) return row
  } catch (e) {
    if (checks.get(id) !== request || e.name === 'AbortError') return
    const error = $('.command-browser .error')
    if (!error) return toast(tr('未能同步收藏，请刷新列表'))
    error.textContent = tr('未能同步收藏，请在搜索框按回车刷新。')
    error.hidden = false
  } finally {
    if (checks.get(id) === request) checks.delete(id)
  }
}

// Show the match even in the middle of a very long command. Only insert
// escaped text, never interpret a command, host label or query as HTML.
function snippet(text, query) {
  const clip = (s) => h(s.replace(/^(.{130}).+$/su, '$1…').replace(/[\r\n\t]+/g, ' '))
  const match = searchRange(text, query)
  if (!match) return clip(text)
  const [index, end] = match
  // Truncate the surrounding context independently at the available width.
  return '<span>' + clip(text.slice(0, index)) + '</span><mark>' + clip(text.slice(index, end)) +
    '</mark><span>' + clip(text.slice(end)) + '</span>'
}

function commandSource(v) {
  const label = v.label || v.target
  const split = label.lastIndexOf(' · ')
  return split === -1 ? { name: label, endpoint: '' } : { name: label.slice(0, split), endpoint: label.slice(split + 3) }
}

function commandRow(v, q) {
  const { name, endpoint } = commandSource(v)
  const stamp = date(v.at)
  return `<div class="command-row" data-event="${v.id}"${active(v) || v.state === 'pending' ? ' data-live' : ''}>
    <button type="button" class="command-summary" aria-expanded="false">
      <code dir="auto">${snippet(v.detail, q)}</code>
      <span class="command-meta"><bdi title="${h(v.label || v.target)}">${h(name)}${endpoint ? `<code>${h(endpoint)}</code>` : ''}</bdi>
        <span title="${h(actorName(v) + ' · ' + v.source)}">${h(actorName(v))}</span><time title="${stamp}">${stamp.slice(5, 16)}</time>
      </span>
    </button>
    ${status(v.state)}${favoriteButton(v)}
  </div>`
}

function pasteReview(v, destination) {
  // Show the recorded source even after the host was renamed or removed.
  const source = commandSource(v)
  const showIDs = source.name === destination.name && source.endpoint === destination.endpoint
  const identity = ({ name, endpoint }, id) =>
    `<dd><bdi>${h(name)}</bdi>${endpoint ? `<code>${h(endpoint)}</code>` : ''}${showIDs ? `<code>${h(id)}</code>` : ''}</dd>`
  return `<dl id="paste-review">
    <dt>${tr('来源')}</dt>${identity(source, v.target)}
    <dt>${tr('目标')}</dt>${identity(destination, destination.id)}
  </dl>`
}

function commandActions(v, destination, confirm = false, picker = null) {
  const copy = reusable(v)
  if (picker) return `<div class="command-actions"><span class="command-hint push">${copy ? tr('仅带回草稿，核对后再执行') : tr('此记录仅供查看')}</span>
    ${copy ? `<button type="button" class="btn primary" data-use>${tr('使用此命令')}</button>` : ''}</div>`
  const oneLine = copy && singleLine(v.detail)
  const fill = oneLine && destination?.available()
  const cross = fill && v.target !== destination.id
  const hint = !copy ? tr('此记录仅供查看') : !oneLine ? tr('仅支持填入单行命令')
    : !destination ? tr('选择已连接的终端后可填入') : !fill ? tr('当前终端暂不可填入')
    : cross && !confirm ? tr('跨主机需再次确认') : tr('填入后需手动回车')
  const target = fill && h(destination.name)
  const review = confirm ? `data-confirm aria-describedby="paste-review" aria-label="${tr('确认填入 {0}', target)}"` : ''
  return `<div class="command-actions">
      ${confirm ? pasteReview(v, destination) : ''}
      <div class="command-links">
        <button type="button" data-act="detail" data-id="${v.id}">${tr('详情 #{0}', v.id)}${i('ArrowUpRight', 14)}</button>
        <span class="copy-result" role="status"></span>
        <span class="command-hint${cross ? ' different' : ''}">${hint}</span>
      </div>
      ${confirm ? `<button type="button" class="btn" data-cancel-fill>${tr('取消')}</button>`
        : copy ? btn('Copy', tr('复制'), 'copycode', 'command-value') : ''}
      ${copy && !confirm ? `<button type="button" class="btn" data-use>${i('Layers', 15)}${tr('批量执行')}</button>` : ''}
      ${fill ? `<button type="button" class="btn primary" data-fill ${review}
        title="${tr('填入 {0}，不发送回车', target)}">${i('Terminal', 15)}<span>${confirm ? tr('确认填入') : tr('填入 ') + target}</span></button>` : ''}
    </div>`
}

export function commandBrowser(saved, picker) {
  const destination = picker ? null : saved ? saved.destination : pasteDestination()
  modal(tr('命令历史'), `<div class="body">
    <div class="command-filters">
      ${search('command-search', tr('搜索命令或主机'))}
      <select aria-label="${tr('筛选命令来源')}" id="command-target"></select>
    </div>
    <div id="command-results" aria-label="${tr('命令列表')}"></div>
    <div class="error" hidden role="alert"></div>
  </div>${picker ? `<footer><button type="button" class="btn" data-act="close">${tr('返回批量执行')}</button></footer>` : ''}`, picker ? 'command-browser batch-picker' : 'command-browser')
  $('#dialog-title').insertAdjacentHTML('afterend', `<div class="command-modes" role="group" aria-label="${tr('命令范围')}">
    <button type="button" aria-pressed="true" data-mode="history">${i('History', 16)}${tr('全局历史')}</button>
    <button type="button" aria-pressed="false" data-mode="favorites">${i('Star', 16)}${tr('命令收藏')}</button></div>`)
  const input = $('#command-search')
  input.setAttribute('aria-label', tr('搜索命令、主机、发起方或 #编号'))
  const target = $('#command-target')
  const box = $('#command-results')
  const error = $('.command-browser .error')
  const modes = $('.command-modes')
  const events = saved?.events || new Map()
  const checks = new Map()
  let favorites = !!(saved || picker)?.favorites, cursor = saved?.cursor, timer, controller, editing = false
  if (picker) input.addEventListener('cancel', (e) => {
    e.preventDefault()
    picker.choose()
  })
  if (favorites) for (const b of modes.children) b.setAttribute('aria-pressed', b.dataset.mode === 'favorites')
  function targets(id) {
    target.innerHTML = `<option value="">${tr('全部主机')}</option>` + hostOptions(id)
    if (id && !findHost(id)) target.add(new Option(tr('已移除的目标'), id, true, true))
  }
  targets(saved?.target)
  // A disconnect, a rename or an editor taking over the terminal retires
  // an open confirmation. Never bind it to a different socket on refresh.
  function refreshDestination() {
    const preview = $('.command-preview', box)
    if (!preview || !destination) return
    const v = events.get(Number(preview.parentElement.dataset.event))
    if (!v || !reusable(v) || !singleLine(v.detail)) return
    if (!!$('[data-fill]', preview) === !!destination.available()) return
    const actions = $('.command-actions', preview)
    const focused = actions.contains(document.activeElement)
    actions.outerHTML = commandActions(v, destination, false, picker)
    if (focused) $('#command-value', preview).focus({ preventScroll: true })
  }
  box.addEventListener('terminalchange', refreshDestination)
  input.addEventListener('targetschange', () => {
    targets(target.value)
    refreshDestination()
  })
  // Only keep summaries while the nested detail is open. Never put a search,
  // a terminal reference or a command in the URL or browser storage.
  input.addEventListener('remember', ({ detail }) => {
    const row = $('.command-preview', box).parentElement
    Object.assign(detail, {
      query: input.value, target: target.value, favorites, cursor, events, destination,
      id: Number(row.dataset.event), top: box.scrollTop, missing: new Set(checks.keys()),
    })
  })

  function finish() {
    if (cursor) {
      box.insertAdjacentHTML('beforeend', `<div class="command-more">${btn('ChevronDown', tr('加载更多'), 'commandmore')}</div>`)
    } else if (!events.size) {
      const filtered = input.value.trim() || target.value
      const title = filtered ? tr('没有匹配的命令') : favorites ? tr('还没有收藏的命令') : tr('暂无命令记录')
      const tip = filtered ? tr('试试其他关键词或主机。') : favorites ? tr('在全局历史或命令详情中，点星标即可收藏。') :
        tr('这里汇总各主机和 CloudShell 已记录的交互命令与后台任务。')
      box.innerHTML = `<div class="command-empty" role="status">${i(filtered ? 'Search' : favorites ? 'Star' : 'History', 25)}
        <strong>${title}</strong><p>${tip}</p>${filtered ? btn('RotateCcw', tr('清除筛选'), 'commandreset') : ''}</div>`
    }
  }
  function cancel() {
    clearTimeout(timer)
    controller?.abort()
    box.removeAttribute('aria-busy')
  }
  input.addEventListener('dispose', () => {
    cancel()
    checks.clear()
  }, { once: true })
  function filters() {
    const q = new URLSearchParams({ kind: 'commands', q: input.value.trim(), target: target.value })
    if (favorites) q.set('favorites', '1')
    return q
  }
  async function load(more = false) {
    cancel()
    if (!input.isConnected) return
    editing = false
    box.setAttribute('aria-busy', 'true')
    controller = new AbortController()
    const { signal } = controller
    const query = input.value.trim()
    const q = filters()
    const before = more && cursor
    if (before) q.set('before', before)
    else {
      checks.clear()
      events.clear()
      cursor = null
      box.innerHTML = '<div class="loading" role="status">' + i('LoaderCircle') + `${tr('正在读取命令…')}</div>`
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
      if (!moreButton) box.innerHTML = `<div class="command-empty">${btn('RefreshCw', tr('重试'), 'commandretry')}</div>`
      else moreButton.removeAttribute('aria-disabled')
      error.textContent = err.message
      error.hidden = false
    } finally {
      if (!signal.aborted) box.removeAttribute('aria-busy')
    }
  }
  function schedule(e) {
    cancel()
    checks.clear()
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
      if (picker) picker.choose()
      else dismiss()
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
  async function addFavorite(id) {
    // Older IDs will be read by the next page in their normal order.
    if (cursor && id < cursor) return
    // A failed first page needs a full retry, not a single-row replacement.
    if ($('[data-act=commandretry]', box)) return load()
    const v = await matchingFavorite(checks, id, filters())
    if (!v || !box.isConnected || events.has(id)) return
    const rows = [...box.querySelectorAll('.command-row')]
    const next = rows.find((row) => Number(row.dataset.event) < id) || $('.command-more', box)
    const edge = box.getBoundingClientRect().top
    const anchor = box.scrollTop && rows.find((row) => row.getBoundingClientRect().bottom > edge)
    const top = anchor && anchor.getBoundingClientRect().top
    events.set(id, v)
    $('.command-empty', box)?.remove()
    ;(next || box).insertAdjacentHTML(next ? 'beforebegin' : 'beforeend', commandRow(v, input.value.trim()))
    if (anchor) box.scrollTop += anchor.getBoundingClientRect().top - top
  }
  input.addEventListener('star', ({ detail: { id, favorite } }) => {
    checks.delete(id)
    const v = events.get(id)
    if (!v) {
      if (editing) return
      // Only restart the page that may contain a stale read. Keep earlier
      // pages and the open preview intact while loading more.
      if (box.hasAttribute('aria-busy') && (!cursor || id < cursor)) return load(!!cursor)
      if (favorites && favorite) addFavorite(id)
      return
    }
    v.favorite = favorite
    if (favorites && !favorite) removeCommand(id, $(`[data-event="${id}"]`, box))
  })
  function removeCommand(id, row) {
    if (row.contains(document.activeElement)) {
      const next = row.nextElementSibling || row.previousElementSibling
      ;(next?.querySelector('button') || input).focus()
    }
    events.delete(id)
    row.remove()
    if (!events.size && !cursor) finish()
  }
  box.addEventListener('prunecheck', () => {
    checks.clear()
    if (!editing && box.hasAttribute('aria-busy')) load(!!cursor)
  })
  box.addEventListener('pruned', ({ detail }) => {
    for (const row of box.querySelectorAll('.command-row')) {
      const id = Number(row.dataset.event)
      if (detail.has(id)) removeCommand(id, row)
    }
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
      if (wasReusable === reusable(v)) continue
      if (wasReusable) {
        // A queued task can be rejected before dispatch. Retire the old
        // paste confirmation and favorite even in an expanded preview.
        v.favorite = false
        if (favorites) {
          removeCommand(v.id, row)
          continue
        }
        const star = $('.command-star', row)
        if (star === document.activeElement) $('.command-summary', row).focus({ preventScroll: true })
        star?.remove()
      } else $('.status', row).insertAdjacentHTML('afterend', favoriteButton(v))
      const actions = $('.command-actions', row)
      if (actions) {
        const focused = actions.contains(document.activeElement)
        actions.outerHTML = commandActions(v, destination, false, picker)
        if (focused) ($('[data-act=detail]', row) || $('.command-summary', row)).focus({ preventScroll: true })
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
  function expand(row, v, view) {
    $('.command-summary', row).setAttribute('aria-expanded', 'true')
    row.insertAdjacentHTML('beforeend', `<div class="command-preview"><pre id="command-value" role="region" tabindex="0" aria-label="${tr('命令内容')}"></pre>${commandActions(v, destination, false, picker)}</div>`)
    showCode($('#command-value', row), v.detail, 'command', view)
  }
  // Chromium clears an excerpt on mouse down, before the detail request.
  box.onmousedown = (e) => {
    if (e.button !== 0 || !e.target.closest('[data-act=detail]')) return
    const selection = getSelection()
    if (!selection.isCollapsed && $('#command-value', box)?.contains(selection.anchorNode)) e.preventDefault()
  }
  // On desktop, right-clicking a favorite reveals its actions without
  // sending anything or taking over the native menu on the selected code.
  box.oncontextmenu = (e) => {
    const summary = e.target.closest('.command-summary')
    if (!summary || picker || !favorites) return
    e.preventDefault()
    if (summary.getAttribute('aria-expanded') !== 'true') summary.click()
    const use = $('[data-use]', summary.parentNode)
    use?.focus({ preventScroll: true })
    use?.scrollIntoView({ block: 'nearest' })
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
    if (button.hasAttribute('data-use') && reusable(v)) {
      if (e.detail > 1) return
      if (picker) picker.choose(v.detail)
      else openBatch(v.detail)
      return
    }
    if (button.matches('.command-summary')) {
      const previous = $('.command-preview', box)
      const expanded = previous?.parentElement === row
      if (previous) {
        $('.command-summary', previous.parentElement).setAttribute('aria-expanded', 'false')
        previous.remove()
      }
      error.hidden = true
      if (expanded) return
      expand(row, v)
      row.scrollIntoView({ block: 'nearest' })
    } else if (button.matches('[data-fill], [data-cancel-fill]') && reusable(v)) {
      if (e.detail > 1) return
      const cancel = button.hasAttribute('data-cancel-fill')
      if (cancel || (v.target !== destination.id && !button.hasAttribute('data-confirm'))) {
        $('.command-actions', row).outerHTML = commandActions(v, destination, !cancel)
        error.hidden = true
        $('[data-fill]', row).focus({ preventScroll: true })
        $('.command-actions', row).scrollIntoView({ block: 'nearest' })
        return
      }
      try {
        destination.paste(v.detail)
        dismiss()
        fit(true)
        toast(tr('已填入 ') + destination.name + tr('，未发送回车'))
      } catch (err) {
        error.textContent = err.message
        error.hidden = false
      }
    }
  }
  if (!saved) return void load()
  input.value = saved.query
  for (const b of modes.children) b.setAttribute('aria-pressed', (b.dataset.mode === 'favorites') === favorites)
  if (favorites) for (const [id, v] of events) if (!v.favorite || !reusable(v)) events.delete(id)
  const query = input.value.trim()
  const remaining = [...events.keys()].sort((a, b) => b - a)
  box.innerHTML = remaining.map((id) => commandRow(events.get(id), query)).join('')
  finish()
  for (const id of saved.missing) addFavorite(id)
  const next = remaining.find((id) => id <= saved.id) ?? remaining.at(-1)
  const row = next && $(`[data-event="${next}"]`, box)
  // Rebuild the preview so a previous cross-host confirmation cannot carry over.
  if (next === saved.id) expand(row, events.get(next), saved.view)
  box.scrollTop = saved.top
  if (row) {
    // Removing a star can remove the original row. Focus its neighbor, but
    // never expand a different command in place of the one just inspected.
    const control = $('[data-act=detail]', row) || $('.command-summary', row)
    control.focus({ preventScroll: true })
    row.scrollIntoView({ block: 'nearest' })
  } else ($('button', box) || $('[aria-pressed=true]', modes)).focus({ preventScroll: true })
}
