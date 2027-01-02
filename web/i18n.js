import { english } from './en.js'

// Language is local to this browser. Never put interface preferences in a
// session, an SSH payload or a shared server configuration.
const key = 'aissh-language'
export let language = 'zh-CN'

if (typeof document !== 'undefined') {
  try {
    if (localStorage.getItem(key) === 'en') language = 'en'
  } catch {}
  document.documentElement.lang = language
}

export function setLanguage(value) {
  if (value !== 'en' && value !== 'zh-CN') return
  language = value
  if (typeof document === 'undefined') return
  document.documentElement.lang = value
  try {
    localStorage.setItem(key, value)
  } catch {
    // Private browsing may only allow the choice to last for this page.
  }
}

// Use only known interface strings as keys. Insert arguments once, after
// translation. Callers escape user data at the same HTML boundary as usual.
export function tr(source, ...args) {
  const text = language === 'en' && Object.hasOwn(english, source) ? english[source] : source
  return args.length ? text.replace(/\{(\d+)\}/g, (_, i) => String(args[i])) : text
}

// The policy's value and cutoff come from the server. Localize only its label.
export function periodLabel({ value, label }) {
  if (language !== 'en' || !/^\d+[dy]$/.test(value)) return label
  const n = Number(value.slice(0, -1))
  const unit = value.endsWith('d') ? 'day' : 'year'
  return n + ' ' + unit + (n === 1 ? '' : 's')
}
