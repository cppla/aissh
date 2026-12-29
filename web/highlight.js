import { contextHint, scanLine } from './syntax.js'

// Never parse output as HTML. Use inline children, not spans (the xterm
// renderer sizes every span as an inline-block). Offsets include the text
// of any intervening styled cells, even when a token crosses that boundary.
function paint(el, text, ranges, base = 0, first = 0) {
  let offset = 0
  const fragment = document.createDocumentFragment()
  for (let i = first; i < ranges.length; i++) {
    const [from, to, kind] = ranges[i]
    if (from >= base + text.length) break
    const start = Math.max(0, from - base), end = Math.min(text.length, to - base)
    if (start > offset) fragment.append(text.slice(offset, start))
    const part = document.createElement('b')
    part.dataset.hl = kind
    part.textContent = text.slice(start, end)
    fragment.append(part)
    offset = end
  }
  if (offset < text.length) fragment.append(text.slice(offset))
  el.replaceChildren(fragment)
}

// Save text offsets, not DOM nodes. A poll or a return from a nested
// detail can replace the whole dialog and change token boundaries.
function textOffset(el, range) {
  const prefix = range.cloneRange()
  prefix.setStart(el, 0)
  prefix.setEnd(range.startContainer, range.startOffset)
  return prefix.toString().length
}
function textPoint(el, offset, end = false) {
  const nodes = document.createTreeWalker(el, NodeFilter.SHOW_TEXT)
  for (let node; (node = nodes.nextNode()); offset -= node.length)
    if (offset < node.length || (end && offset === node.length)) return [node, offset]
}
export function captureCodeView(el, follow = false) {
  if (!el) return
  const view = { top: el.scrollTop, left: el.scrollLeft }
  if (!follow && view.top && readers.has(el)) {
    // The phone can rotate while the command preview is closed.
    rememberLine(el)
    const { point, ...reading } = readers.get(el)
    if (point) reading.index = textOffset(el, point)
    view.reading = reading
  }
  const selection = window.getSelection()
  const range = selection?.rangeCount && !selection.isCollapsed && selection.getRangeAt(0)
  if (range && el.contains(range.commonAncestorContainer)) {
    view.start = textOffset(el, range)
    view.excerpt = range.toString()
    view.backwards = selection.anchorNode === range.endContainer && selection.anchorOffset === range.endOffset
    // WebKit can leave a partial selection after the old nodes are removed.
    selection.removeAllRanges()
  } else if (follow && el.scrollHeight - el.scrollTop - el.clientHeight < 4) view.top = null
  return view
}

function restoreCodeView(el, text, view) {
  const { start, excerpt, backwards, reading } = view
  if (excerpt && text.startsWith(excerpt, start)) {
    const first = textPoint(el, start)
    const last = textPoint(el, start + excerpt.length, true)
    const [anchor, focus] = backwards ? [last, first] : [first, last]
    window.getSelection().setBaseAndExtent(...anchor, ...focus)
  }
  el.scrollLeft = view.left || 0
  if (reading && (el.clientWidth !== reading.width || el.clientHeight !== reading.height)) {
    const spot = reading.index != null && textPoint(el, reading.index)
    if (spot) {
      reading.point = document.createRange()
      reading.point.setStart(...spot)
    }
    alignLine(el, reading)
  } else el.scrollTop = view.top ?? el.scrollHeight
}

// Wrapped logs can gain thousands of pixels on rotation. Track a visible
// character instead of estimating its position from the old scrollTop.
const readers = new WeakMap()
const contentHeight = (el) => el.scrollHeight - 2 * parseFloat(getComputedStyle(el).paddingTop)
function rememberLine(el) {
  const view = readers.get(el)
  // A scroll event caused by the layout itself can precede ResizeObserver.
  if (!view || view.width !== el.clientWidth || view.height !== el.clientHeight) return
  view.top = el.scrollTop
  view.tail = view.top > 0 && el.scrollHeight - el.clientHeight - view.top < 2
  view.point = null
  view.fraction = 0
  const box = el.getBoundingClientRect()
  const selection = getSelection()
  if (selection && !selection.isCollapsed && el.contains(selection.anchorNode) && el.contains(selection.focusNode)) {
    const range = selection.getRangeAt(0).cloneRange()
    // Selecting a whole colored word can put the boundary on its wrapper.
    const child = range.startContainer.childNodes[range.startOffset]
    if (child) range.setStart(child.firstChild || child, 0)
    range.collapse(true)
    const rect = range.getBoundingClientRect()
    if (rect.height && rect.top >= box.top && rect.bottom <= box.bottom) {
      view.point = range
      view.selected = true
      view.offset = rect.top - box.top
      return
    }
  }
  if (!view.top || view.tail) return
  // If the dialog itself hides the first line, fall back to the progress
  // through the text, independent of the viewport height and padding.
  view.fraction = view.top / contentHeight(el)
  const style = getComputedStyle(el)
  const x = box.left + parseFloat(style.paddingLeft) + 2
  const y = box.top + parseFloat(style.lineHeight) / 2
  const caret = document.caretPositionFromPoint?.(x, y)
  const range = caret ? document.createRange() : document.caretRangeFromPoint?.(x, y)
  if (caret) range.setStart(caret.offsetNode, caret.offset)
  if (!range || !el.contains(range.startContainer)) return
  const rect = range.getBoundingClientRect()
  if (rect.height) {
    view.point = range
    view.selected = false
    view.offset = rect.top - box.top - parseFloat(style.paddingTop)
  }
}
function alignLine(el, view) {
  if (view.point) {
    const offset = view.point.getBoundingClientRect().top - el.getBoundingClientRect().top
    const inset = view.selected ? 0 : parseFloat(getComputedStyle(el).paddingTop)
    el.scrollTop += offset - Math.min(view.offset + inset, el.clientHeight - 24)
  } else if (view.tail) el.scrollTop = el.scrollHeight
  else el.scrollTop = view.fraction ? view.fraction * contentHeight(el) : 0
}
document.addEventListener('selectionchange', () => {
  const node = getSelection()?.anchorNode
  const el = (node?.parentElement || node)?.closest?.('pre')
  if (el && readers.has(el)) rememberLine(el)
})
const reflow = new ResizeObserver((entries) => {
  for (const { target: el } of entries) {
    if (!el.isConnected) {
      reflow.unobserve(el)
      continue
    }
    const view = readers.get(el)
    if (view.width === el.clientWidth && view.height === el.clientHeight) continue
    view.width = el.clientWidth
    view.height = el.clientHeight
    alignLine(el, view)
    view.top = el.scrollTop
  }
})

// Keep large task results cheap to refresh. Always preserve the entire
// text, including blank lines and any unstyled middle, for review and copy.
export function showCode(el, text = '', mode = 'command', view) {
  const ranges = []
  function section(start, end) {
    while (start < end) {
      const newline = text.indexOf('\n', start)
      const stop = newline < 0 ? text.length : newline
      if (stop > start && stop - start <= 4096) {
        const line = scanLine(text.slice(start, stop), mode)
        for (const [a, b, kind] of line.ranges) ranges.push([start + a, start + b, kind])
        mode = line.mode
      }
      start = stop + 1
    }
  }
  if (text.length <= 65536) section(0, text.length)
  else {
    section(0, 32768)
    const last = text.indexOf('\n', text.length - 32768 - 1)
    if (last >= 0) section(last + 1, text.length)
  }
  // Dense logs can exhaust the node budget in just a few hundred lines.
  // Reserve the same space for the last diagnostic as for the first.
  if (ranges.length > 2048) ranges.splice(1024, ranges.length - 2048)
  paint(el, text, ranges)
  if (view) restoreCodeView(el, text, view)
  if (el.matches('pre')) {
    if (!readers.has(el)) {
      el.addEventListener('scroll', () => {
        if (readers.get(el).top !== el.scrollTop) rememberLine(el)
      })
      reflow.observe(el)
    }
    readers.set(el, { width: el.clientWidth, height: el.clientHeight })
    rememberLine(el)
  }
}

// A single write can scroll the entire prompt out of view. Bound the
// lookback independently of the 10,000-row scrollback and keep no text.
function previousMode(buffer, start) {
  const limit = Math.max(0, start - 192)
  for (let y = start - 1; y >= limit;) {
    let row = buffer.getLine(y--)
    let text = row.translateToString(true)
    while (row.isWrapped && y >= limit && text.length <= 4096) {
      row = buffer.getLine(y--)
      text = row.translateToString(false) + text
    }
    if (row.isWrapped || text.length > 4096) continue
    const mode = contextHint(text)
    if (mode !== undefined) return mode
  }
  return ''
}

// Repeated flags, filenames or fields of the same color can share a single
// inline box. This also avoids accumulating subpixel rounding at each word.
function screenRanges(text, ranges, height, styled) {
  const result = []
  let index = 0
  for (const range of ranges) {
    // Leave the whole word alone if the program styled even part of it.
    while (index < styled.length && styled[index][1] <= range[0]) index++
    if (styled[index]?.[0] < range[1]) continue
    const last = result.at(-1)
    if (last?.[2] === range[2] && !text.slice(last[1], range[0]).trim()) last[1] = range[1]
    else result.push(range)
  }
  // Dense generated data should never create a DOM node per character.
  return result.length <= 64 * height ? result : []
}

// xterm's DOM renderer replaces the children of visible rows, including
// during selection, focus and scrolling (not all of which fire onRender).
// Only decorate those plain text runs. The buffer, input path, escape
// sequences, native colors and cursor all stay under xterm's control.
export class TerminalHighlight {
  activate(term) {
    const rows = term.element.querySelector('.xterm-rows')
    if (!rows) return
    const contexts = new WeakMap()
    this.observer = new MutationObserver((changes) => {
      const buffer = term.buffer.active
      const modes = term.modes
      // Some curses programs draw directly on the main screen.
      if (buffer.type !== 'normal' || modes.mouseTrackingMode !== 'none' ||
          (modes.applicationKeypadMode && !modes.bracketedPasteMode)) return
      const dirty = new Set(changes.map((change) => change.target))
      let mode = ''
      for (let y = 0; y < rows.childElementCount;) {
        const first = rows.children[y]
        const previous = contexts.get(first)
        const start = y
        let changed = false
        do {
          if (dirty.has(rows.children[y])) changed = true
          y++
        } while (y < rows.childElementCount && buffer.getLine(buffer.viewportY + y)?.isWrapped)
        if (!changed && previous?.height === y - start && (!start || previous.mode === mode)) {
          mode = previous.next
          continue
        }
        let text = ''
        if (start === 0) {
          // A wrapped line may start above the viewport. Read the missing
          // prefix for parsing only, and paint just the visible runs.
          let top = buffer.viewportY
          while (top > 0 && buffer.getLine(top).isWrapped && text.length <= 4096)
            text = buffer.getLine(--top).translateToString(false) + text
          mode = previousMode(buffer, top)
        }
        const plain = [], styled = []
        for (let i = start; i < y; i++) {
          for (const run of rows.children[i].children) {
            const offset = text.length
            text += run.textContent
            const colored = run.style.color || run.style.backgroundColor
            if (!colored && !run.className) plain.push([run, offset, text.length])
            // The cursor owns its cell, not the word being edited.
            else if (colored || [...run.classList].some((name) => !name.startsWith('xterm-cursor')))
              styled.push([offset, text.length])
          }
        }
        const line = scanLine(text, mode)
        contexts.set(first, { mode, next: line.mode, height: y - start })
        mode = line.mode
        const ranges = screenRanges(text, line.ranges, y - start, styled)
        let index = 0
        for (const [run, offset, end] of plain) {
          while (index < ranges.length && ranges[index][1] <= offset) index++
          if (ranges[index]?.[0] < end) paint(run, text.slice(offset, end), ranges, offset, index)
          else if (run.childElementCount) run.textContent = text.slice(offset, end)
        }
      }
      this.observer.takeRecords() // Ignore only the inline nodes inserted above.
    })
    this.observer.observe(rows, { childList: true, subtree: true })
  }
  dispose() {
    this.observer?.disconnect()
  }
}
