import { periodLabel, tr } from './i18n.js'
import { $, api, h, i, options } from './app.js'

// The period, revision and cutoff must all come from the same server snapshot.
// The administrator's browser may be in a different time zone.
export function mountRetention(root) {
  const description = () => tr('全站自动清理过期命令、收藏、任务输出、回放和审计归档。')
  root.innerHTML = `<label class="field"><span>${tr('历史记录保留期限')}</span>
    <select id="retention" aria-describedby="retention-help retention-status" disabled><option>${tr('读取中…')}</option></select></label>
    <div id="retention-help">${description()}</div>
    <div id="retention-status" role="status" aria-live="polite"></div>
    <div class="retention-actions" hidden>
      <button type="button" class="btn" id="retention-cancel">${tr('取消')}</button>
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
  // Remember the reason, not just its current wording, while a completed
  // save or cleanup notice is visible in another language.
  let redrawNotice
  function notice(format, level) {
    redrawNotice = () => message(format(), level)
    redrawNotice()
  }
  function progress(result) {
    if (!result || result.revision !== saved.revision || !actions.hidden) return
    const records = result.records || 0, archives = result.archives || 0
    const removed = () => [
      records && (records === 1 ? tr('1 条记录') : tr('{0} 条记录', records)),
      archives && (archives === 1 ? tr('1 份审计归档') : tr('{0} 份审计归档', archives)),
    ].filter(Boolean).join(tr('和 '))
    if (result.failed) {
      notice(() => tr('自动清理未完成{0}。系统将在 1 分钟后重试。', records || archives ? tr('，本次已清理 {0}', removed()) : ''), 'warning')
      awaitingCleanup = true
    } else if (awaitingCleanup) {
      const retry = saved.cleanup?.failed
      if (records || archives) notice(() => tr('{0}已清理 {1}。', retry ? tr('自动重试完成，本次') : '', removed()), 'saved')
      else notice(() => retry ? tr('自动重试完成，已无过期记录。') : tr('保留期限已生效，暂无过期记录。'), 'saved')
      awaitingCleanup = false
    }
    saved.cleanup = result
  }
  function showChoices(data, selected) {
    select.innerHTML = options(Object.fromEntries(data.choices.map(item => [item.value, periodLabel(item)])), selected)
  }
  function show(data, format = () => '', level = '') {
    if (!data.revision || !data.choices.some((item) => item.value === data.period) ||
        !data.choices.every((item) => item.label && /^\d{4}-\d{2}-\d{2}$/.test(item.before))) throw Error()
    saved = data
    showChoices(data, data.period)
    select.disabled = false
    actions.hidden = true
    notice(format, level)
    progress(data.cleanup)
  }
  async function read(reason, requested) {
    select.disabled = apply.disabled = cancel.disabled = true
    awaitingCleanup = false
    try {
      const data = await api(path)
      if (!root.isConnected) return
      if (requested && data.period === requested.period && data.revision !== requested.revision) {
        show(data, () => tr('已重新读取当前设置，保留期限与选择一致。'), 'saved')
      } else show(data, reason, reason ? 'warning' : '')
    } catch {
      if (!root.isConnected) return
      saved = null
      select.innerHTML = `<option>${tr('未读取')}</option>`
      message(tr('暂时无法确认保留期限，请重新读取。'), 'warning')
      actions.hidden = apply.disabled = false
      cancel.hidden = true
      apply.className = 'btn'
      apply.textContent = tr('重新读取')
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
    read(() => tr('保留期限已变更，已重新读取当前设置。'))
  })
  const choice = (value) => saved.choices.find((item) => item.value === value)
  const shorter = () => choice(select.value).before > choice(saved.period).before
  function preview() {
    message('')
    actions.hidden = select.value === saved.period
    if (actions.hidden) return progress(saved.cleanup)
    const deleting = shorter()
    const day = choice(select.value).before
    if (deleting) message(tr('将永久删除 {0} 之前已结束的记录及同期审计归档。未完成的任务不受影响。', day),
      'warning', tr('从 {0} 缩短至 {1}', periodLabel(choice(saved.period)), periodLabel(choice(select.value))))
    else message(tr('延长保留期限不会恢复已清理的记录。'))
    apply.className = deleting ? 'btn danger' : 'btn primary'
    apply.textContent = deleting ? tr('确认缩短') : tr('保存')
  }
  select.onchange = () => {
    preview()
    cancel.hidden = cancel.disabled = apply.disabled = false
    if (!actions.hidden) root.scrollIntoView({ block: 'nearest' })
  }
  // Keep the revision, pending selection and confirmation controls. A language
  // change must never reread, submit or re-enable an in-flight policy change.
  root.addEventListener('languagechange', () => {
    $('label span', root).textContent = tr('历史记录保留期限')
    $('#retention-help', root).textContent = description()
    cancel.textContent = tr('取消')
    if (!saved) {
      select.options[0].text = actions.hidden ? tr('读取中…') : tr('未读取')
      if (!actions.hidden) {
        message(tr('暂时无法确认保留期限，请重新读取。'), 'warning')
        apply.textContent = apply.disabled ? tr('读取中…') : tr('重新读取')
      }
      return
    }
    showChoices(saved, select.value)
    if (actions.hidden) return redrawNotice()
    preview()
    if (select.disabled && !actions.hidden) apply.textContent = tr('保存中…')
  })
  cancel.onclick = () => {
    show(saved)
    select.focus()
  }
  apply.onclick = async () => {
    if (!saved) return read()
    const body = { period: select.value, revision: saved.revision }
    if (shorter()) body.confirm_before = choice(select.value).before
    select.disabled = apply.disabled = cancel.disabled = true
    apply.textContent = tr('保存中…')
    try {
      const data = await api(path, body, 'PUT')
      if (root.isConnected) {
        lastNotice = saved.revision
        awaitingCleanup = true
        show(data, () => tr('保留期限已更新。'), 'saved')
      }
    } catch (error) {
      // A lost reply can follow a successful write. Only reread, never replay.
      if (!root.isConnected) return
      if (error.status === 409) await read(() => tr('保留期限或清理日期已变化，请重新选择。'))
      else await read(() => tr('未收到保存确认，已重新读取当前设置。'), body)
    }
  }
  read()
}
