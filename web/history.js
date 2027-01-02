import { language, tr } from './i18n.js'
import { actorName, recordDetail } from './server-text.js'
import { btn, date, h, i, ib, kindIcons, kinds, options, search, targetDetail, states, status } from './app.js'
import { favoriteButton } from './commands.js'

const initiators = {
  get human() { return [tr('人类'), 'User'] },
  get ai() { return [tr('AI 令牌'), 'Bot', tr('包含通过 MCP 和 API 使用令牌的操作')] },
  get system() { return [tr('系统'), 'Cpu'] },
}
const dates = Object.fromEntries(['zh-CN', 'en'].map(locale => [locale, {
  dayFormat: new Intl.DateTimeFormat(locale, { year: 'numeric', month: 'long', day: 'numeric' }),
  weekday: new Intl.DateTimeFormat(locale, { weekday: 'short' }),
}]))

function identityParts(host) {
  if (host.removed) {
    const name = host.name && host.name !== host.id ? tr('历史目标 · ') + host.name : tr('历史目标')
    return ['History', name, tr('当前主机列表中未找到该目标'), 'ID ' + host.id]
  }
  if (host.workspace) return ['Cloud', host.name, 'CloudShell', host.id]
  if (host.id === 'cloud') return ['Cloud', host.name, tr('默认空间'), host.user]
  return ['Server', host.name, host.group, targetDetail(host)]
}

export function historyIdentity(host) {
  const [icon, name, group, address] = identityParts(host)
  return `<span class="history-symbol">${i(icon, 24)}</span>
    <div><h1 title="${h(name)}" aria-label="${tr('{0}的操作历史', h(name))}">${h(name)}</h1>
      <p>${group ? `<span title="${h(group)}">${h(group)}</span>` : ''}
        ${address ? `<code title="${h(address)}">${h(address)}</code>` : ''}</p>
    </div>`
}

export function historyPage(host, backLabel) {
  const choices = Object.entries({ '': [tr('全部')], ...initiators })
    .map(([id, [label, icon, hint]]) => `<button type="button" data-act="pickInitiator" data-id="${id}" aria-pressed="${!id}"
      ${hint ? `title="${hint}"` : ''}>${icon ? i(icon, 15) : ''}${label}</button>`)
    .join('')
  const { login, ...types } = kinds // Workbench logins have no host.
  return `<section class="wrap host-history">
    <div class="history-bar">
      <button type="button" data-act="historyBack">${i('ArrowLeft', 16)}${h(backLabel)}</button>
      <span>${tr('操作历史')}</span>
      <div class="actions">${ib('RefreshCw', tr('刷新'), 'refresh')}${btn('Download', tr('导出记录'), 'exportLogs')}</div>
    </div>
    <div class="history-identity">${historyIdentity(host)}</div>
    <div class="filters">
      <div id="initiator" role="group" aria-label="${tr('发起方')}">${choices}</div>
      <div class="filter-search">${search('query', tr('搜索命令、发起方或 #编号'))}
        <button class="ib" data-act="resetfilters" title="${tr('重置全部筛选')}" aria-label="${tr('重置全部筛选')}" hidden>${i('RotateCcw')}</button>
      </div>
      <select id="kind" aria-label="${tr('类型')}"><option value="">${tr('全部类型')}</option>${options({ commands: tr('全部命令'), favorites: tr('命令收藏'), ...types })}</select>
      <select id="state" aria-label="${tr('状态')}"><option value="">${tr('全部状态')}</option>${options(states)}</select>
    </div>
    <div id="rows"></div>
    <div class="more" hidden>${btn('ChevronDown', tr('加载更多'), 'more')}</div>
  </section>`
}

export function historyEntry(v, previous) {
  const { dayFormat, weekday } = dates[language]
  const stamp = date(v.at)
  const day = !previous || date(previous.at).slice(0, 10) !== stamp.slice(0, 10)
  const by = v.owner === 'admin' ? 'human' : v.owner === 'system' ? 'system' : v.owner ? 'ai' : ''
  const [label, icon] = initiators[by] || [tr('未知'), 'CircleHelp']
  const actor = actorName(v) || label
  const source = [actor === label ? '' : label, v.source].filter(Boolean).join(' · ')
  const command = v.kind === 'command' || v.kind === 'task'
  const type = kinds[v.kind] || tr('操作')
  const detail = (recordDetail(v) || type).replace(/^(.{96}).+$/su, '$1…')
  return `<div class="history-entry">
    ${day ? `<h2>${dayFormat.format(v.at)} <span>${weekday.format(v.at)}</span></h2>` : ''}
    <button type="button" class="record" data-act="detail" data-id="${h(v.id)}">
      <span class="history-hint">${tr('查看')}</span>
      <span class="history-meta">${detail === type ? '' : h(type)}<code>#${h(v.id)}</code><span class="history-hint">${tr('详情')}</span>${v.code == null ? '' : `<code>exit ${h(v.code)}</code>`}</span>
      <time title="${stamp}"><span class="history-hint">${stamp.slice(0, 10)} </span>${stamp.slice(11)}</time>
      ${status(v.state)}
      <span class="history-node">${i(kindIcons[v.kind] || 'FileText', 16)}</span>
      <span class="history-actor ${by}" title="${h(actor)}">${i(icon, 15)}<bdi>${h(actor)}</bdi>
        ${source ? `<span class="history-source">${h(source)}</span>` : ''}
      </span>
      <span class="cmdline${command ? '' : ' history-text'}">${h(detail)}</span>
      ${i('ChevronRight', 15)}
    </button>
    ${favoriteButton(v)}
  </div>`
}
