// Return non-overlapping UTF-16 ranges in the *displayed* text. This is a
// lexer for common, recognizable lines, not a shell parser or an evaluator.
const prompt = /^((?:\([^()\n]{1,48}\) )?\[?)([\p{L}\p{N}_.+-]+@[\p{L}\p{N}_.-]+|[\w.-]+(?=:[~/]))(?:[: ]([^\n$#%]{0,200}?))?\]? *[$#%](?: |$)/u
const simplePrompt = /^(?:-?(?:ba|z|da)?sh(?:-[\d.]+)?)?[$%#] /
const script = /^#!.*\b(?:ba|z|da)?sh\b/
// Match Chinese labels only at explicit boundaries, never inside prose.
const levels = /\b(?:error|failed|fail|fatal|panic|critical|warn(?:ing)?|success|ok)\b|(?:^|[\s[【])(错误|失败|致命|警告|成功)(?=$|[\s:：\]】])/gi
const timestamp = /^\s*\[?(?:\d{4}[-/]\d\d[-/]\d\d[T ]|(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\s+\d{1,2}\s+)?\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?\]?/
const listing = /^([bcdlps-][rwxstST-]{9})[.+@]?\s+(?:\S+\s+){4}(?:\d{4}-\d\d-\d\d\s+\S+(?:\s+[+-]\d{4})?|\S+\s+\d+\s+[\d:]+)\s+(.+)$/
const utility = /^(?:cat|ls|head|tail|more|less|grep|cp|mv|rm|mkdir|cd|ssh|sudo|-?(?:ba|z|da)?sh): /
const diagnostic = /\b(?:No such file or directory|Permission denied|Not a directory|Is a directory|Read-only file system|command not found|Connection refused)\b/i

function matchPrompt(text, inFile) {
  // A bare root prompt also looks like a comment in scripts and configs.
  // Only a recognizable command should end the current file in that case.
  if (inFile && text.startsWith('# ') && !/^# (?:cat|head|tail|more|less|ls|ll|la|cd|pwd|grep|sudo|journalctl|systemctl|df|ping6?)(?:\s|$)/.test(text))
    return null
  return text.match(prompt) || text.match(simplePrompt)
}

export function outputMode(command = '') {
  return command.length <= 4096 ? shell(command, 0) : ''
}

function programMode(command) {
  const cmd = command.trimEnd().replace(/^\/(?:usr\/)?bin\//, '')
  if (/^(?:ls|ll|la)(?:\s|$)/.test(cmd)) return 'list'
  if (/^systemctl(?:\s|$)/.test(cmd)) return 'service'
  if (/^ping6?\s/.test(cmd)) return 'ping'
  if (/^df(?:\s|$)/.test(cmd)) return 'disk'
  if (!/^(?:cat|head|tail|more|less)\s/.test(cmd)) return ''
  const file = cmd.replace(/["']$/, '')
  if (/\.(?:sh|bash|zsh|bashrc|zshrc|profile)$/.test(file)) return 'shell'
  if (/(?:\.(?:json|jsonl|ya?ml|toml|ini|conf|env|properties)|[ /]os-release)$/i.test(file)) return 'config'
  return ''
}

// Look for the start of an output block even when it has scrolled off the
// screen. An ordinary command resets the file type to plain output.
export function contextHint(text) {
  const prefix = matchPrompt(text, true)
  if (prefix) return outputMode(text.slice(prefix[0].length))
  if (script.test(text)) return 'shell'
}

// Use the same tokens for the command colors and the following output.
// In "sudo -u app cat file", app is the option's value, not the program.
function shell(text, start, add = () => {}) {
  let first = true, wrapper = '', argument = false, program
  const words = /"(?:\\.|[^"\\])*"?|'[^']*'?|[|&;()<>]+|(?:\\.|[^\s"'|&;()<>\\])+/g
  words.lastIndex = start
  for (let match; (match = words.exec(text));) {
    const word = match[0], at = match.index
    if (word.startsWith('#') && (at === start || /\s/.test(text[at - 1]))) {
      add(at, text.length, 'comment')
      break
    }
    if (/^[|&;()<>]/.test(word)) {
      add(at, words.lastIndex, 'operator')
      if (!/[<>]/.test(word)) {
        first = true
        wrapper = ''
        argument = false
      }
      continue
    }
    if (argument) {
      add(at, words.lastIndex, /^['"]/.test(word) ? 'string' : 'value')
      argument = false
      continue
    }
    const assignment = first && word.match(/^[A-Za-z_]\w*=/)
    if (assignment) {
      add(at, at + assignment[0].length - 1, 'key')
      continue
    }
    if (/^--?[\w-]/.test(word)) {
      if (wrapper === 'sudo') argument = /^(?:-[ughpCDRT]|--(?:user|group|host|prompt|chdir|chroot|command-timeout))$/.test(word)
      if (wrapper === 'env') argument = /^(?:-u|--unset|-C|--chdir)$/.test(word)
      if (wrapper === 'command' && /^-[vV]$/.test(word)) first = false
      const end = at + word.split('=', 1)[0].length
      add(at, end, 'flag')
      if (text[end] === '=' && text[end + 1] === '/') add(end + 1, words.lastIndex, 'path')
      continue
    }
    const kind = /^['"]/.test(word) ? 'string' : word.startsWith('$') ? 'value'
      : first ? 'command' : /^(?:~|\.{0,2}\/)/.test(word) ? 'path' : ''
    if (kind) add(at, words.lastIndex, kind)
    if (!first || text[at - 1] === '=') continue
    const name = word.replace(/^\/(?:usr\/)?bin\//, '')
    wrapper = /^(?:sudo|env|command|exec)$/.test(name) ? name : ''
    first = !!wrapper || /^(?:then|do|else|if)$/.test(name)
    if (!first) program ??= at
  }
  if (program == null || /[|;&<>\r\n]/.test(text.slice(start))) return ''
  return programMode(text.slice(program))
}

function level(word) {
  if (/^info$/i.test(word)) return 'key'
  if (/^(debug|trace)$/i.test(word)) return 'comment'
  if (/^warn/i.test(word) || word === '警告') return 'warn'
  if (/^(ok|success|成功)$/i.test(word)) return 'success'
  return 'error'
}

function config(text, add) {
  // Consume clocks and endpoints before interpreting a colon as a field separator.
  const tokens = /"(?:\\.|[^"\\])*"?|'[^']*'?|#[^\n]*|(?:\w+:\/\/|~?\/|[\p{L}\p{M}\p{N}_.-]+(?::\d+)?\/)[^\s,;"'{}\[\]]*|\d\d:\d\d:\d\d|(?:\d{1,3}\.){3}\d{1,3}:\d+|[\p{L}\p{M}\p{N}_.-]+/gu
  const media = /^(?:content-type|accept):/i.test(text)
  const directive = /^\s*[\w.-]+\s.*[;{]\s*$/.test(text) ? text.search(/\S/) : -1
  let severity = false
  for (const { 0: word, index } of text.matchAll(tokens)) {
    const end = index + word.length
    const quoted = /^['"]/.test(word)
    const value = quoted ? word.slice(1, -1) : word
    let kind = ''
    if (word[0] === '#') kind = 'comment'
    else if (!quoted && word.includes('/')) kind = media ? 'value' : 'path'
    else if (!quoted && word.includes(':')) kind = /^\d\d:/.test(word) ? 'time' : 'value'
    else if (index === directive || /^\s*[:=]/.test(text.slice(end))) kind = 'key'
    else if (severity && (value.match(levels)?.[0] === value || /^(?:info|debug|trace)$/i.test(value))) kind = level(value)
    else if (quoted) kind = 'string'
    else if (/^(?:true|false|null|-?\d+(?:\.\d+)?)$/.test(word)) kind = 'value'
    severity = kind === 'key' && /^(?:level|severity|status)$/i.test(value)
    if (kind) add(index, end, kind)
  }
}

// Recognize fields only for the command that produced them. An arbitrary
// percentage or a word like "active" in another program is just text.
function systemOutput(text, mode, add) {
  if (mode === 'service') {
    const field = text.match(/^(\s*)(Active):\s+(active|inactive|failed|activating|deactivating|reloading|maintenance)(?=\s|$)/)
    if (!field) return false
    const [prefix, indent, key, state] = field
    add(indent.length, indent.length + key.length, 'key')
    add(prefix.length - state.length, prefix.length, state === 'active' ? 'success' : state === 'failed' ? 'error' : 'value')
    const time = text.match(/\b\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\b/)
    if (time) add(time.index, time.index + time[0].length, 'time')
    return true
  }
  if (mode === 'disk') {
    // df -T includes a filesystem type before the three size columns.
    const row = text.match(/^\s*\S+(?:\s+\S+){3,4}\s+(\d+%)\s+(\/.*)$/)
    if (!row) return false
    const mount = text.length - row[2].length
    const usage = text.lastIndexOf(row[1], mount)
    add(usage, usage + row[1].length, 'value')
    add(mount, text.length, 'path')
    return true
  }
  if (mode === 'ping') {
    const time = /^\s*\d+ bytes from /.test(text) && text.match(/\btime[=<]\s*(\d+(?:[.,]\d+)?\s*ms)\b/)
    if (time) {
      const end = time.index + time[0].length
      add(end - time[1].length, end, 'value')
      return true
    }
    const summary = text.match(/^\s*(?:rtt|round-trip) min\/avg\/max(?:\/(?:mdev|stddev))?\s*=\s*(\d+(?:[.,]\d+)?(?:\/\d+(?:[.,]\d+)?){2,3})\s+ms\b/)
    if (summary) {
      const label = text.indexOf('avg'), start = text.indexOf('/', text.indexOf('=')) + 1
      add(label, label + 3, 'key')
      add(start, start + summary[1].split('/')[1].length, 'value')
      return true
    }
    if (/^Request timeout for icmp_seq \d+\b/.test(text)) {
      add(0, 'Request timeout'.length, 'warn')
      return true
    }
    const unreachable = text.match(/^From .+ icmp_seq=\d+ (Destination (?:Host|Net|Port) Unreachable)\s*$/)
    if (unreachable) {
      const start = text.lastIndexOf(unreachable[1])
      add(start, start + unreachable[1].length, 'error')
      return true
    }
    const loss = text.match(/\b(\d+(?:[.,]\d+)?)% packet loss\b/)
    if (!loss) return false
    const percent = Number(loss[1].replace(',', '.'))
    add(loss.index, loss.index + loss[0].length, percent === 0 ? 'success' : percent === 100 ? 'error' : 'warn')
    return true
  }
  return false
}

function output(text, mode, add) {
  const entry = text.match(listing)
  if (entry) {
    const [, bits, name] = entry
    const kind = bits[0] === 'd' ? 'path' : bits[0] === 'l' ? 'flag'
      : /[xst]/.test(bits) ? 'exec' : /\.\w+$/.test(name) ? 'flag' : ''
    if (kind) add(text.length - name.length, text.length, kind)
    return
  }
  if (mode === 'list') {
    // An unadorned filename tells us nothing about its permissions.
    for (const { 0: name, index } of text.matchAll(/\S+/g)) {
      const kind = name.endsWith('/') ? 'path' : name.endsWith('*') ? 'exec'
        : /\.\w+$/.test(name) ? 'flag' : ''
      if (kind) add(index, index + name.length, kind)
    }
    return
  }
  // An access log can contain arbitrary level names in its URL, referrer
  // or user agent. Only the response code describes this request.
  const http = text.match(/^\s*(?:< )?HTTP\/\d(?:\.\d)?\s+([1-5]\d\d)(?=\s|$)/)
  const access = !http && text.match(/\[\d{2}\/[A-Za-z]{3}\/\d{4}:\d\d:\d\d:\d\d [+-]\d{4}\] "[A-Z]+ [^"]+ HTTP\/\d(?:\.\d)?" ([1-5]\d\d)(?=\s|$)/)
  const response = http || access
  if (response) {
    const end = response.index + response[0].length
    const code = Number(response[1])
    if (access) add(access.index, text.indexOf(']', access.index) + 1, 'time')
    add(end - 3, end, code >= 500 ? 'error' : code >= 400 ? 'warn' : code >= 200 && code < 300 ? 'success' : 'key')
    return
  }
  const time = text.match(timestamp)
  const position = time?.[0].length || 0
  if (time) add(0, position, 'time')
  const label = text.slice(position).match(/^\s*\[?(INFO|DEBUG|TRACE)(?=[\s\]]|$)/)
  if (label) {
    const end = position + label[0].length
    add(end - label[1].length, end, level(label[1]))
  }
  for (const match of text.matchAll(levels)) {
    const word = match[1] || match[0]
    const end = match.index + match[0].length, index = end - word.length
    if (/[./_-]/.test(text[index - 1]) || /^(?:[/-]|\.\w)/.test(text.slice(end, end + 2))) continue
    if (/(?:^|[\s,，;；:：=(])(?:no|not|0(?:\.0+)?)\s+$/i.test(text.slice(Math.max(0, index - 12), index)) ||
        /^\s*[:=：]\s*(?:0(?:\.0+)?(?!\.\d)|false|null)\b/i.test(text.slice(end))) continue
    add(index, end, level(word))
  }
}

// Context lasts from a recognizable prompt to the next one. For plain
// output without a prompt, prefer explicit structure over guessing a file.
export function scanLine(text, mode = '') {
  const ranges = []
  const add = (start, end, kind) => ranges.push([start, end, kind])
  if (text.length > 4096) return { ranges, mode }
  const prefix = mode !== 'command' && matchPrompt(text, mode === 'shell' || mode === 'config')
  const failure = mode !== 'command' && (utility.test(text) ? text.match(diagnostic) : text.match(/^curl: \([1-9]\d*\)/))
  if (prefix) {
    const [full, intro, host, path] = prefix
    if (host) {
      const end = intro.length + host.length
      add(intro.length, end, 'host')
      if (path) add(end + 1, end + 1 + path.length, 'path')
    }
    mode = shell(text, full.length, add)
  } else if (failure) {
    add(failure.index, failure.index + failure[0].length, 'error')
  } else if (mode === 'command' || mode === 'shell' || script.test(text)) {
    shell(text, 0, add)
    if (!mode) mode = 'shell'
  } else if (systemOutput(text, mode, add)) {
    return { ranges, mode }
  } else if (mode === 'config' || /^\s*(?:[{[]\s*["{]|"[^"]+"\s*:)/.test(text) ||
      (/^\s*(?:- +)?[\p{L}\p{M}\p{N}_.-]+:\s/u.test(text) && text.search(levels) < 0)) {
    config(text, add)
  } else {
    output(text, mode, add)
  }
  return { ranges, mode }
}
