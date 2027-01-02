import { $, api, i, options } from './app.js'

// The period, revision and cutoff must all come from the same server snapshot.
// The administrator's browser may be in a different time zone.
export function mountRetention(root) {
  root.innerHTML = `<label class="field"><span>历史记录保留期限</span>
    <select id="retention" aria-describedby="retention-help retention-status" disabled><option>读取中…</option></select></label>
    <div id="retention-help">全站自动清理过期命令、收藏、任务输出、回放和审计归档。</div>
    <div id="retention-status" role="status" aria-live="polite"></div>
    <div class="retention-actions" hidden>
      <button type="button" class="btn" id="retention-cancel">取消</button>
      <button type="button" class="btn" id="retention-apply" aria-describedby="retention-status"></button>
    </div>`
  const select = $('select', root)
  const status = $('#retention-status', root)
  const actions = $('.retention-actions', root)
  const cancel = $('#retention-cancel', root)
  const apply = $('#retention-apply', root)
  const path = 'settings/history'
  let saved

  function message(text, level = '') {
    status.className = level
    status.replaceChildren()
    if (level) status.innerHTML = i(level === 'saved' ? 'Check' : 'TriangleAlert', 15)
    status.append(text)
  }
  function show(data, text = '', level = '') {
    if (!data.revision || !data.choices.some((item) => item.value === data.period)) throw Error()
    saved = data
    select.innerHTML = options(Object.fromEntries(data.choices.map(({ value, label }) => [value, label])), data.period)
    select.disabled = false
    actions.hidden = true
    message(text, level)
  }
  async function read(reason = '') {
    select.disabled = apply.disabled = true
    try {
      const data = await api(path)
      if (root.isConnected) show(data, reason, reason ? 'warning' : '')
    } catch {
      if (!root.isConnected) return
      saved = null
      select.innerHTML = '<option>未读取</option>'
      message('暂时无法确认保留期限，请重新读取。', 'warning')
      actions.hidden = apply.disabled = false
      cancel.hidden = true
      apply.className = 'btn'
      apply.textContent = '重新读取'
    }
  }
  const choice = (value) => saved.choices.find((item) => item.value === value)
  const shorter = () => choice(select.value).before > choice(saved.period).before
  select.onchange = () => {
    message('')
    actions.hidden = select.value === saved.period
    if (actions.hidden) return
    const deleting = shorter()
    const day = choice(select.value).before
    if (deleting) message(`将永久删除 ${day} 之前已结束的操作记录及同期审计归档。未完成的任务不受影响。`, 'warning')
    else message('延长保留期限不会恢复已清理的记录。')
    apply.className = deleting ? 'btn danger' : 'btn primary'
    apply.textContent = deleting ? '确认缩短' : '保存'
    cancel.hidden = cancel.disabled = apply.disabled = false
    root.scrollIntoView({ block: 'nearest' })
  }
  cancel.onclick = () => {
    show(saved)
    select.focus()
  }
  apply.onclick = async () => {
    if (!saved) return read()
    const body = { period: select.value, revision: saved.revision }
    if (shorter()) body.confirm_before = choice(select.value).before
    select.disabled = apply.disabled = cancel.disabled = true
    apply.textContent = '保存中…'
    try {
      const data = await api(path, body, 'PUT')
      if (root.isConnected) show(data, '保留期限已更新。', 'saved')
    } catch (error) {
      // A lost reply can follow a successful write. Only reread, never replay.
      if (root.isConnected) await read(error.status === 409
        ? '保留期限或清理日期已变化，请重新选择。'
        : '未收到保存确认，已重新读取当前设置。')
    }
  }
  read()
}
