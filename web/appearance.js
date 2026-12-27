// Run before the stylesheets so a saved choice also applies to the first paint.
;(() => {
  const root = document.documentElement
  const system = matchMedia('(prefers-color-scheme: dark)')
  const key = 'aissh-theme'
  const chrome = document.querySelector('meta[name="theme-color"]')

  function apply(mode) {
    if (mode !== 'light' && mode !== 'dark') mode = 'system'
    const theme = mode === 'system' ? (system.matches ? 'dark' : 'light') : mode
    root.dataset.mode = mode
    root.dataset.theme = theme
    chrome.content = theme === 'dark' ? '#161719' : '#ffffff'
    document.dispatchEvent(new Event('appearancechange'))
  }

  let saved
  try {
    saved = localStorage.getItem(key)
  } catch {
    // Storage may be blocked. The switch should still work in this document.
  }
  apply(saved)
  system.addEventListener('change', () => {
    if (root.dataset.mode === 'system') apply('system')
  })
  window.addEventListener('storage', (event) => {
    if (event.key === key || event.key === null) apply(event.newValue)
  })
  document.addEventListener('click', (event) => {
    const button = event.target.closest('[data-appearance]')
    if (!button) return
    const mode = button.dataset.appearance
    apply(mode)
    try {
      localStorage.setItem(key, mode)
    } catch {}
  })
})()
