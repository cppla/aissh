// The status bar is rebuilt on resize and tab changes. Compute a warning
// only when a new sample arrives, never when repainting an old reading.
function usage(value, previous, detail) {
  if (!Number.isInteger(value) || value < 0 || value > 100) return null
  const consecutive = Math.min(value, previous?.value ?? 0)
  const level = consecutive > 95 ? 'high' : consecutive > 80 ? 'medium' : ''
  return { value, level, detail }
}

export function hostUsage(msg, previous) {
  const cpu = usage(msg.cpu, previous?.cpu, '相邻两次采样之间的平均使用率，不含 I/O 等待')
  const total = msg.total_kib, available = msg.available_kib
  let memory = null
  if (Number.isSafeInteger(total) && total > 0 && Number.isSafeInteger(available) && available >= 0 && available <= total) {
    const used = total - available
    const [scale, unit] = total >= 2 ** 30 ? [2 ** 30, 'TiB'] : total >= 2 ** 20 ? [2 ** 20, 'GiB'] : [1024, 'MiB']
    const size = n => Number((n / scale).toFixed(2)) + ' ' + unit
    memory = usage(Math.round(100 * used / total), previous?.memory, `已用 ${size(used)} / ${size(total)}，按总量减去可用量计算`)
  }
  return { cpu, memory }
}

export const metricsBar = `<span class="ssh-metrics">
  <span><span aria-hidden="true">延迟</span> <span class="latency" role="status" aria-live="off"></span></span>
  <span><span aria-hidden="true">CPU</span> <span class="cpu-usage" role="status" aria-live="off"></span></span>
  <span><span aria-hidden="true">内存</span> <span class="memory-usage" role="status" aria-live="off"></span></span>
</span>`

function paint(el, text, level, title) {
  if (el.textContent !== text) el.textContent = text
  if (el.dataset.level !== level) el.dataset.level = level
  if (el.title !== title) {
    el.parentElement.title = el.title = title
    el.setAttribute('aria-label', title)
  }
}

export function renderMetrics(bar, ms, stats) {
  const detail = ms === undefined ? '正在等待首次测量'
    : ms === null ? '暂时无法测量，不代表连接已断开'
    : ms === 0 ? '小于 1 毫秒' : ms + ' 毫秒'
  paint(bar.querySelector('.latency'), ms == null ? '—' : (ms === 0 ? '<1' : ms) + ' ms',
    ms == null ? '' : ms >= 250 ? 'high' : ms >= 100 ? 'medium' : 'low',
    'AiSSH 服务端到当前主机的 SSH 心跳往返时间，' + detail)
  for (const [key, name] of [['cpu', 'CPU'], ['memory', '内存']]) {
    const item = stats?.[key]
    const text = item ? item.value + '%' : '—'
    const info = item ? text + '，' + item.detail
      : stats === undefined ? '正在等待首次采样' : '暂时无法读取，需主机支持 Linux /proc 和额外的 SSH 通道'
    const warning = item?.level === 'high' ? '，持续超过 95%' : item?.level === 'medium' ? '，持续超过 80%' : ''
    paint(bar.querySelector('.' + key + '-usage'), text, item?.level || '', name + ' ' + info + warning)
  }
}
