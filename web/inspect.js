import { $, api, date, dismiss, findHost, h, i, modal, serverNow, sshLabel, targetDetail, toast } from './app.js'
import { closeHostMenu, focusHost } from './host-tools.js'

const valid = (n) => Number.isFinite(n) && n >= 0
const rounded = (n) => Math.round(n * 10) / 10
// Values, severity badges and screen-reader text should agree at 85% and 95%.
const percent = (n) => n == null ? '—' : `${rounded(n)}%`
function bytes(n) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB', 'EiB']
  let unit = 0
  while (n >= 1024 && unit < units.length - 1) {
    n /= 1024
    unit++
  }
  return `${rounded(n)} ${units[unit]}`
}
function uptime(seconds) {
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor(seconds / 3600) % 24
  const minutes = Math.floor(seconds / 60) % 60
  if (days) return `${days} 天` + (hours ? ` ${hours} 小时` : '')
  if (hours) return `${hours} 小时` + (minutes ? ` ${minutes} 分钟` : '')
  return minutes ? `${minutes} 分钟` : '不足 1 分钟'
}
function meter(label, value) {
  return value == null ? '' : `<progress aria-label="${h(label)}使用率" aria-valuetext="${percent(value)}" value="${value}" max="100"></progress>`
}
function severity(value) {
  const shown = rounded(value)
  return shown >= 95 ? 'critical' : shown >= 85 ? 'warning' : ''
}
function alertLabel(level) {
  if (!level) return ''
  const critical = level === 'critical'
  return `<span class="inspect-alert">${i(critical ? 'AlertCircle' : 'TriangleAlert', 13)}${critical ? '严重' : '警告'}</span>`
}
function metric(icon, label, value, detail) {
  const level = severity(value)
  return `<div class="inspect-metric" data-level="${level}">
    <h3>${i(icon, 16)}${label}${alertLabel(level)}</h3>
    <div><strong>${percent(value)}</strong><small>${detail}</small></div>
    ${meter(label, value)}
  </div>`
}

function disks(items, truncated) {
  const rows = items.map(({ mount, total, used }) => {
    const value = 100 * used / total
    const level = severity(value)
    return `<div class="inspect-disk" data-level="${level}">
      <div class="inspect-mount"><code dir="auto">${h(mount)}</code>${alertLabel(level)}</div>
      <small>${bytes(used)} / ${bytes(total)}</small>
      <strong>${percent(value)}</strong>
      ${meter(mount, value)}
    </div>`
  }).join('')
  return `<section class="inspect-disks">
    <h3>${i('HardDrive', 16)}磁盘${rows ? '<small>已用 / 总量</small>' : ''}</h3>
    ${rows || '<small>暂无磁盘数据</small>'}
    ${truncated ? '<small>仅显示部分挂载点</small>' : ''}
  </section>`
}

// Used both for an on-demand read and an approved inspection result.
export function inspectionSummary(info) {
  if (!info) return ''
  const os = [info.os, info.arch].filter((v) => typeof v === 'string' && v.trim()).map(h).join(' · ')
  const up = valid(info.uptime_seconds) ? '已运行 ' + uptime(info.uptime_seconds) : ''
  const latency = valid(info.latency_ms) ? (info.latency_ms === 0 ? '&lt;1' : info.latency_ms) + ' ms' : ''
  const cpu = valid(info.cpu_percent) && info.cpu_percent <= 100 ? info.cpu_percent : null
  const cores = valid(info.cpu_cores) && info.cpu_cores > 0 ? `${info.cpu_cores} 核` : ''
  const total = valid(info.memory_total) ? info.memory_total : 0
  const free = info.memory_available
  const used = total && valid(free) && free <= total ? total - free : null
  const memory = used != null ? `${bytes(used)} / ${bytes(total)}` : total ? `共 ${bytes(total)}` : ''
  const load = Array.isArray(info.load) ? info.load.slice(0, 3) : []
  const mounts = Array.isArray(info.disks) ? info.disks.filter((d) =>
    typeof d?.mount === 'string' && d.mount && valid(d.total) && d.total > 0 && valid(d.used) && d.used <= d.total) : []
  if (!os && !up && !latency && cpu == null && !cores && !memory && !load.some(valid) && !mounts.length) return ''
  const loads = [1, 5, 15].map((min, n) =>
    `<div><dt>${min} 分钟</dt><dd>${valid(load[n]) ? load[n].toFixed(2) : '—'}</dd></div>`).join('')
  return `<div class="inspection-summary">
    <div class="inspect-system">
      ${os ? `<span>${i('Monitor', 15)}<bdi>${os}</bdi></span>` : ''}
      ${up ? `<span>${i('Clock3', 15)}${up}</span>` : ''}
      ${latency || up ? `<span>${i('Radio', 15)}SSH 延迟 ${latency || '<abbr title="未取得 SSH 心跳响应" aria-label="未测得">—</abbr>'}</span>` : ''}
    </div>
    <div class="inspect-metrics">
      ${metric('Cpu', 'CPU', cpu, cores)}
      ${metric('Layers', '内存', used == null ? null : 100 * used / total, memory)}
    </div>
    <section class="inspect-load"><h3>平均负载</h3><dl>${loads}</dl></section>
    ${disks(mounts, info.disks_truncated)}
  </div>`
}

function notice(icon, title, description = '') {
  return `<div class="inspect-notice${icon === 'TriangleAlert' ? ' warning' : ''}" role="status">${i(icon, 25)}<strong>${title}</strong>
    ${description ? `<span>${description}</span>` : ''}</div>`
}

// A task contains the snapshot collected for that approval. Opening it
// must never trigger a new SSH login or silently substitute newer data.
export function inspectionReceipt(v) {
  if (v.state === 'pending')
    return notice('Activity', '仅采集系统指标', '通过 SSH 读取系统版本、运行时间、CPU、内存、负载、本地磁盘和延迟。可能复用 15 秒内的结果。')
  if (v.state === 'running' || v.state === 'queued') return notice('Activity', '正在采集主机信息…')
  if (v.state !== 'success') return notice('CircleStop', '没有巡检结果')
  let row
  try { row = JSON.parse(v.output) } catch { /* Missing or damaged snapshot. */ }
  const report = row?.target === v.target && row.state === 'success' && inspectionSummary(row.info)
  if (!report) return notice('AlertCircle', '无法读取已保存的巡检结果')
  const at = row.collected_at
  const stamp = valid(at) && at > 0 && at <= 8.64e15 ? '采集于 ' + date(at) : '未提供采集时间'
  return `<div class="inspect-stamp">${stamp}${row.cached ? ' · 复用缓存' : ''}</div>${report}`
}

export function openInspection(id) {
  const host = findHost(id)
  if (!host || host.workspace || id === 'cloud') return
  closeHostMenu()
  focusHost(id)
  modal('主机概览', `<section id="inspection">
    <div class="body" tabindex="0" role="region" aria-label="主机资源">
      <div class="inspect-host"><strong><bdi>${h(host.name)}</bdi></strong><code>${h(targetDetail(host))}</code></div>
      <div class="inspect-content"></div>
    </div>
    <footer role="status"></footer>
  </section>`, 'inspect-dialog', 'Activity')
  const panel = $('#inspection')
  const content = $('.inspect-content', panel)
  const stamp = $('footer', panel)
  const refresh = document.createElement('button')
  refresh.type = 'button'
  refresh.className = 'btn inspect-refresh'
  const close = $('#dialog .modal-title [data-act=close]')
  close.before(refresh)
  const controller = new AbortController()
  const { signal } = controller
  let expiry
  signal.addEventListener('abort', () => clearTimeout(expiry), { once: true })
  panel.addEventListener('dispose', () => controller.abort(), { once: true })
  panel.addEventListener('targetschange', () => {
    const next = findHost(id)
    if (next && !next.workspace && next.revision === host.revision && next.name === host.name &&
        sshLabel(next) === sshLabel(host)) return
    controller.abort()
    dismiss()
    toast(next ? '主机配置已更改，请重新打开概览。' : '主机已移除。')
  }, { signal })

  // Never render arbitrary SSH errors. If the target or its identity needs
  // review, retire the refresh action until the operator reopens the host.
  function failure(reason) {
    stamp.textContent = ''
    if (['host_key_mismatch', 'host_changed', 'forbidden'].includes(reason)) {
      if (document.activeElement === refresh) close.focus()
      refresh.hidden = true
    }
    switch (reason) {
      case 'host_key_mismatch':
        return notice('TriangleAlert', 'SSH 主机指纹不匹配', '已停止连接。请先在服务器控制台核实主机身份。')
      case 'host_changed':
        return notice('AlertCircle', '主机配置已变化', '请关闭概览，重新核对主机后再打开。')
      case 'forbidden':
        return notice('AlertCircle', '没有巡检权限', '请确认当前账号有权查看这台主机。')
      case 'ssh_unreachable':
        return notice('Unplug', '无法连接 SSH', '请检查主机地址、端口和网络连接。')
      case 'ssh_login_failed':
        return notice('KeyRound', 'SSH 登录失败', '请检查 SSH 服务、登录账号和凭据。')
      case 'metrics_unavailable':
        return notice('Activity', '无法采集系统指标', '请确认主机运行 Linux，且该账号可以读取系统指标。')
      case 'timeout':
        return notice('Clock3', '巡检超时', '主机未及时响应，请稍后重试。')
      default:
        return notice('Unplug', '无法读取主机信息', '请检查网络连接，稍后重试。')
    }
  }

  async function read() {
    if (signal.aborted || refresh.hidden || refresh.getAttribute('aria-disabled') === 'true') return
    clearTimeout(expiry)
    refresh.setAttribute('aria-disabled', 'true')
    refresh.innerHTML = i('LoaderCircle', 15) + '刷新'
    content.setAttribute('aria-busy', 'true')
    if (!content.firstChild || $('.inspect-notice', content)) {
      content.innerHTML = notice('Server', '正在读取主机信息…')
      stamp.textContent = ''
    } else stamp.textContent = '正在刷新主机概览…'
    let retry = false
    try {
      // The server rechecks access and owns the 15-second cache, including manual refreshes.
      const { results } = await api('inspect', { targets: [id] }, 'POST', signal)
      if (signal.aborted || !panel.isConnected) return
      const result = Array.isArray(results) && results.length === 1 && results[0]
      if (!result || result.target !== id || result.state !== 'success') {
        const reason = result?.target === id && (result.state === 'timeout' ? 'timeout' : result.state === 'failed' && result.reason)
        content.innerHTML = failure(reason)
        retry = true
        return
      }
      const data = inspectionSummary(result.info)
      content.innerHTML = data || notice('Server', '暂无主机数据', '未获取到系统或资源信息，请稍后刷新。')
      const at = result.collected_at
      const collected = valid(at) && at > 0 && at <= 8.64e15 ? date(at) : ''
      const time = collected ? '采集于 <span class="year">' + collected.slice(0, 5) + '</span>' + collected.slice(5) : '未提供采集时间'
      stamp.innerHTML = `<span>${time}</span>`
      if (!collected) return
      // Expiry only changes the caption. A new SSH read always needs a click.
      const freshness = document.createElement('span')
      stamp.append(freshness)
      const remaining = Math.min(15000, at + 15000 - serverNow())
      const expired = () => {
        freshness.className = ''
        freshness.textContent = '可重新采集'
      }
      if (remaining > 0) {
        freshness.classList.toggle('reused', !!result.cached)
        freshness.textContent = result.cached ? '已复用 15 秒缓存' : '15 秒内复用'
        expiry = setTimeout(expired, remaining)
      } else expired()
    } catch (error) {
      if (signal.aborted || !panel.isConnected) return
      content.innerHTML = failure(error.status === 403 ? 'forbidden' : [404, 409].includes(error.status) ? 'host_changed' : '')
      retry = true
    } finally {
      if (!signal.aborted && panel.isConnected) {
        content.removeAttribute('aria-busy')
        refresh.removeAttribute('aria-disabled')
        refresh.innerHTML = i('RefreshCw', 15) + (retry ? '重试' : '刷新')
      }
    }
  }
  refresh.onclick = read
  read()
}
