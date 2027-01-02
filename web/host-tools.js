import { $, h, i, btn, hosts, findHost, targetDetail, formModal, dismiss, toast, savePreference } from './app.js'

export function hostTitle(x) {
  const tags = x.memo?.tags?.map((tag) => '#' + tag).join(' ')
  const note = x.memo?.note?.replace(/\s+/g, ' ').replace(/^(.{120}).+$/u, '$1…')
  return [[x.name, x.group, targetDetail(x)].filter(Boolean).join(' · '), tags, note].filter(Boolean).join('\n')
}

let menuOwner
export function closeHostMenu() {
  menuOwner?.abort()
}

export function hostMenu(id, trigger) {
  const x = findHost(id)
  const toggle = trigger.getAttribute('aria-expanded') === 'true'
  closeHostMenu()
  if (!x || x.workspace || id === 'cloud' || toggle) return
  const menu = document.createElement('div')
  menu.id = 'host-menu'
  menu.setAttribute('role', 'group')
  menu.setAttribute('aria-label', x.name + ' 的操作')
  menu.innerHTML = btn('NotebookPen', '主机备注', 'hostnote', id) +
    btn(x.pinned ? 'PinOff' : 'Pin', x.pinned ? '取消置顶' : '置顶主机', 'pinhost', id) +
    btn('Activity', '主机概览', 'inspect', id) +
    btn('Pencil', '编辑主机', 'edithost', id)
  $('#app').append(menu)
  function anchor(button) {
    trigger = button
    trigger.setAttribute('aria-expanded', 'true')
    trigger.setAttribute('aria-controls', menu.id)
  }
  anchor(trigger)
  function position() {
    const r = trigger.getBoundingClientRect()
    const side = $('#sidebar').getBoundingClientRect()
    const list = $('#hostlist').getBoundingClientRect()
    if (!r.width || r.bottom <= Math.max(side.top, list.top) || r.top >= Math.min(side.bottom, list.bottom))
      return closeHostMenu()
    const top = r.bottom + menu.offsetHeight + 12 <= innerHeight ? r.bottom + 4 : r.top - menu.offsetHeight - 4
    menu.style.top = Math.max(6, top) + 'px'
    menu.style.left = Math.max(6, Math.min(r.right - menu.offsetWidth, innerWidth - menu.offsetWidth - 6)) + 'px'
  }
  menuOwner = new AbortController()
  const { signal } = menuOwner
  signal.onabort = () => {
    trigger.removeAttribute('aria-expanded')
    trigger.removeAttribute('aria-controls')
    menu.remove()
    menuOwner = null
  }
  const outside = (e) => {
    if (!menu.contains(e.target) && !trigger.contains(e.target)) closeHostMenu()
  }
  document.addEventListener('pointerdown', outside, { signal, capture: true })
  document.addEventListener('focusin', outside, { signal })
  // A pending scroll from revealing the trigger can arrive after the click.
  // Terminal output should never dismiss a menu in the sidebar.
  $('#sidebar').addEventListener('scroll', position, { signal, capture: true })
  window.addEventListener('resize', position, { signal })
  // An unrelated change rebuilds the sidebar. Keep the actual menu and its
  // focused action, unless the action or its target would now be different.
  menu.addEventListener('targetschange', () => {
    const next = findHost(id)
    const button = hostTrigger(id)
    if (!button || next?.name !== x.name || !!next.pinned !== !!x.pinned || button.closest('details:not([open])')) {
      const focused = menu.contains(document.activeElement)
      closeHostMenu()
      if (focused) focusHost(id)
      return
    }
    anchor(button)
    trigger.scrollIntoView({ block: 'nearest' })
    position()
  })
  menu.onkeydown = (e) => {
    if (e.key === 'Escape') {
      e.preventDefault()
      closeHostMenu()
      trigger.focus({ preventScroll: true })
    } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const items = [...menu.children]
      items[(items.indexOf(e.target) + (e.key === 'ArrowUp' ? -1 : 1) + items.length) % items.length].focus()
    }
  }
  position()
  menu.firstElementChild.focus({ preventScroll: true })
}

function hostTrigger(id) {
  return [...document.querySelectorAll('#hostlist [data-act=hostmenu]')].find((b) => b.dataset.id === id)
}

export function focusSidebar(button) {
  if ($('#dialog').open) return
  const group = button?.closest('details:not([open])')
  const target = group ? $('summary', group) : button || $('.jump')
  target?.focus({ preventScroll: true })
  target?.scrollIntoView({ block: 'nearest' })
}

export function focusHost(id) {
  focusSidebar(hostTrigger(id))
}

export async function pinHost(id) {
  const x = findHost(id)
  if (!x) return
  const menu = $('#host-menu')
  try {
    await savePreference(id, 'pin', { pinned: !x.pinned })
  } catch (e) {
    if (e.name !== 'AbortError') toast(e.message)
    return
  }
  if (!findHost(id)) return
  if (menu?.isConnected) closeHostMenu()
  const group = x.pinned ? x.group || '未分组' : ''
  const section = [...document.querySelectorAll('#hostlist details')].find((el) => el.dataset.group === group)
  if (section) {
    section.open = true
    const row = [...section.querySelectorAll('.host')].find((el) => el.dataset.host === id)
    row?.scrollIntoView({ block: 'nearest' })
    if (document.activeElement === document.body) focusHost(id)
  }
  toast(x.pinned ? '已取消置顶' : '已置顶 ' + x.name)
}

export function hostNote(id) {
  const x = findHost(id)
  if (!x) return
  closeHostMenu()
  focusHost(id)
  const tags = [...(x.memo?.tags || [])]
  const pool = new Map()
  for (const host of hosts) {
    for (const tag of host.memo?.tags || []) pool.set(tag.toLowerCase(), tag)
  }
  formModal(
    '主机备注',
    `<div class="memo-host">${i('Server', 16)}<strong>${h(x.name)}</strong><code>${h(targetDetail(x))}</code></div>
     <label class="field"><span>备注<small id="memo-count"></small></span>
       <textarea name="note" rows="5" aria-describedby="memo-count" placeholder="记录用途、部署目录或维护提醒。请勿填写密码或密钥。"></textarea></label>
     <div class="field memo-tags">
       <label class="section-label" for="memo-tag">标签<small id="memo-tag-count"></small></label>
       <div class="input" id="memo-tags"><input id="memo-tag" autocomplete="off" enterkeyhint="done" spellcheck="false" aria-describedby="memo-tag-error"></div>
       <small id="memo-tag-error" role="status"></small>
       <div id="memo-suggestions"></div>
     </div>
     <label class="memo-share">${i('Bot', 18)}<span>允许已授权的 AI 读取<small>仅向获准在此主机提交命令的令牌共享。只读巡检令牌不可见。</small></span>
       <input type="checkbox" name="shareNote" ${x.shareNote ? 'checked' : ''}></label>`,
    '保存',
    async (data, form) => {
      if (!addTags(input.value)) return
      await savePreference(id, 'note', {
        note: data.note, tags, shareNote: !!data.shareNote, baseRevision: x.noteRevision || '',
      })
      if (!form.isConnected) return
      dismiss()
      focusHost(id)
      toast('主机备注已保存')
    },
    'host-note', '', 'NotebookPen',
  )
  const form = $('#form')
  form.dataset.wait = '正在保存…'
  const note = $('[name=note]', form)
  note.value = x.memo?.note || ''
  note.oninput = () => {
    // HTML maxlength counts UTF-16 units. The server counts Unicode code points.
    const length = [...note.value].length
    $('#memo-count', form).textContent = length + ' / 2000'
    note.setCustomValidity(length > 2000 ? '备注最多 2000 个字符，请精简后再保存。' : '')
  }
  note.oninput()

  const input = $('#memo-tag', form)
  const box = $('#memo-tags', form)
  const suggestions = $('#memo-suggestions', form)
  const tagError = $('#memo-tag-error', form)
  const has = (tag) => tags.some((t) => t.toLowerCase() === tag.toLowerCase())
  // Validate the entire edit before replacing it with chips. A partial paste
  // would make it hard to tell which of the tags still need to be fixed.
  function draftTags(value) {
    const additions = new Map()
    let error = ''
    for (const raw of value.split(/[,，]/)) {
      const tag = raw.trim().replace(/^#/, '').trim()
      if (!tag || has(tag)) continue
      const key = tag.toLowerCase()
      additions.set(key, pool.get(key) || tag)
      if ([...tag].length > 24) error = '每个标签最多 24 个字符'
      else if (/[#\p{Cc}]/u.test(tag)) error = '标签中不能包含 # 或控制字符'
      else if (tags.length + additions.size > 12) error = '每台主机最多 12 个标签，请减少标签数量'
      if (error) break
    }
    input.setCustomValidity(error)
    if (tagError.textContent !== error) tagError.textContent = error
    return error ? null : additions.values()
  }
  function suggest() {
    if (!draftTags(input.value) || tags.length >= 12) return suggestions.replaceChildren()
    const text = input.value.trim().replace(/^#/, '').toLowerCase()
    const choices = [...pool.values()].filter((tag) => !has(tag) && tag.toLowerCase().includes(text))
    suggestions.innerHTML = choices.slice(0, 6).map((tag) =>
      `<button type="button" data-tag="${h(tag)}" aria-label="添加标签 ${h(tag)}">${i('Plus', 12)}${h(tag)}</button>`,
    ).join('')
  }
  function render() {
    box.querySelectorAll('button').forEach((b) => b.remove())
    input.insertAdjacentHTML('beforebegin', tags.map((tag, n) =>
      `<button type="button" data-index="${n}" aria-label="移除标签 ${h(tag)}">${h(tag)}${i('X', 13)}</button>`,
    ).join(''))
    $('#memo-tag-count', form).textContent = tags.length + ' / 12'
    input.placeholder = tags.length >= 12 ? '已达上限' : tags.length ? '继续添加' : '输入标签，按回车或逗号添加'
    suggest()
  }
  function addTags(value) {
    const additions = draftTags(value)
    if (!additions) {
      suggestions.replaceChildren()
      return false
    }
    tags.push(...additions)
    input.value = ''
    render()
    return true
  }
  suggestions.onclick = (e) => {
    const b = e.target.closest('button')
    if (b) addTags(b.dataset.tag)
    input.focus()
  }
  box.onclick = (e) => {
    const b = e.target.closest('button')
    if (b) {
      tags.splice(Number(b.dataset.index), 1)
      render()
    }
    input.focus()
  }
  input.onkeydown = (e) => {
    if (e.isComposing || e.keyCode === 229) return
    if (e.key === 'Enter') {
      e.preventDefault()
      addTags(input.value)
    }
  }
  input.oninput = (e) => {
    if (e.isComposing) return
    if (/[,，]/.test(input.value)) addTags(input.value)
    else suggest()
  }
  input.onpaste = (e) => {
    // Single-line inputs strip line breaks before the input event.
    const text = e.clipboardData?.getData('text/plain')
    if (!text || !/[\r\n]/.test(text)) return
    e.preventDefault()
    input.setRangeText(text.replace(/\r\n?|\n/g, '，'), input.selectionStart, input.selectionEnd, 'end')
    addTags(input.value)
  }
  input.oncompositionend = input.oninput
  render()

  // Keep an unsaved draft in the editor only, including the unfinished tag.
  const snapshot = () => JSON.stringify([note.value, tags, input.value.trim(), form.elements.shareNote.checked])
  const initial = snapshot()
  const footer = $('footer', form)
  let editor = note
  form.addEventListener('focusin', ({ target }) => {
    if (target === note || target === input || target === form.elements.shareNote) editor = target
  })
  let question
  form.addEventListener('cancel', (event) => {
    if (snapshot() === initial) return
    event.preventDefault()
    if (question) {
      question.remove()
      question = null
      footer.hidden = form.inert = false
      editor.focus({ preventScroll: true })
      editor.scrollIntoView({ block: 'nearest' })
      return
    }
    footer.hidden = form.inert = true
    question = document.createElement('footer')
    question.className = 'memo-discard'
    question.innerHTML = `<span role="status">放弃当前草稿？</span>${btn('', '继续编辑', 'close')}
      <button type="button" class="btn danger">放弃修改</button>`
    form.after(question)
    $('.danger', question).onclick = () => {
      dismiss()
      focusHost(id)
    }
    $('button', question).focus({ preventScroll: true })
  })
}
