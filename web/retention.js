import { $, api, h, i, options } from './app.js'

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
  let saved, awaitingCleanup = false, lastNotice

  function message(text, level = '', title = '') {
    if (!title && status.className === level && status.textContent === text) return
    status.className = level
    const icon = level ? i(level === 'saved' ? 'Check' : 'TriangleAlert', 15) : ''
    status.innerHTML = icon + (title ? `<div><strong>${h(title)}</strong>${h(text)}</div>` : h(text))
  }
  function progress(result) {
    if (!result || result.revision !== saved.revision || !actions.hidden) return
    const records = result.records || 0, archives = result.archives || 0
    const removed = [records && `${records} 条记录`, archives && `${archives} 份审计归档`].filter(Boolean).join('和 ')
    if (result.failed) {
      const partial = removed ? `，本次已清理 ${removed}` : ''
      message(`自动清理未完成${partial}。系统将在 1 分钟后重试。`, 'warning')
      awaitingCleanup = true
    } else if (awaitingCleanup) {
      const retry = saved.cleanup?.failed
      if (removed) message(`${retry ? '自动重试完成，本次' : ''}已清理 ${removed}。`, 'saved')
      else message(retry ? '自动重试完成，已无过期记录。' : '保留期限已生效，暂无过期记录。', 'saved')
      awaitingCleanup = false
    }
    saved.cleanup = result
  }
  function show(data, text = '', level = '') {
    if (!data.revision || !data.choices.some((item) => item.value === data.period) ||
        !data.choices.every((item) => item.label && /^\d{4}-\d{2}-\d{2}$/.test(item.before))) throw Error()
    saved = data
    select.innerHTML = options(Object.fromEntries(data.choices.map(({ value, label }) => [value, label])), data.period)
    select.disabled = false
    actions.hidden = true
    message(text, level)
    progress(data.cleanup)
  }
  async function read(reason = '', requested) {
    select.disabled = apply.disabled = cancel.disabled = true
    awaitingCleanup = false
    try {
      const data = await api(path)
      if (!root.isConnected) return
      if (requested && data.period === requested.period && data.revision !== requested.revision) {
        show(data, '已重新读取当前设置，保留期限与选择一致。', 'saved')
      } else show(data, reason, reason ? 'warning' : '')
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
  root.addEventListener('cleanup', ({ detail }) => {
    if (!saved || select.disabled) return
    if (detail.revision === saved.revision) return progress(detail)
    // A delayed poll can describe the previous revision right after a save.
    // Invalidate a stale confirmation, then use only a fresh settings read.
    if (lastNotice === detail.revision) return
    lastNotice = detail.revision
    actions.hidden = true
    read('保留期限已变更，已重新读取当前设置。')
  })
  const choice = (value) => saved.choices.find((item) => item.value === value)
  const shorter = () => choice(select.value).before > choice(saved.period).before
  select.onchange = () => {
    message('')
    actions.hidden = select.value === saved.period
    if (actions.hidden) return progress(saved.cleanup)
    const deleting = shorter()
    const day = choice(select.value).before
    if (deleting) message(`将永久删除 ${day} 之前已结束的记录及同期审计归档。未完成的任务不受影响。`,
      'warning', `从 ${choice(saved.period).label} 缩短至 ${choice(select.value).label}`)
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
      if (root.isConnected) {
        lastNotice = saved.revision
        awaitingCleanup = true
        show(data, '保留期限已更新。', 'saved')
      }
    } catch (error) {
      // A lost reply can follow a successful write. Only reread, never replay.
      if (!root.isConnected) return
      if (error.status === 409) await read('保留期限或清理日期已变化，请重新选择。')
      else await read('未收到保存确认，已重新读取当前设置。', body)
    }
  }
  read()
}
