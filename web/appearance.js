// Run before the stylesheets so a saved choice also applies to the first paint.
;(() => {
  const root = document.documentElement
  const system = matchMedia('(prefers-color-scheme: dark)')
  const systemTheme = () => (system.matches ? 'dark' : 'light')
  const key = 'aissh-theme'
  const chrome = document.querySelector('meta[name="theme-color"]')

  function apply(mode) {
    if (mode !== 'light' && mode !== 'dark') mode = 'system'
    const theme = mode === 'system' ? systemTheme() : mode
    if (root.dataset.mode === mode && root.dataset.theme === theme) return
    root.dataset.mode = mode
    root.dataset.theme = theme
    chrome.content = theme === 'dark' ? '#161719' : '#ffffff'
    document.dispatchEvent(new Event('appearancechange'))
  }

  function restore() {
    // Keep the in-memory choice when storage is unavailable.
    let mode = root.dataset.mode
    try {
      mode = localStorage.getItem(key)
    } catch {}
    apply(mode)
  }

  restore()
  system.addEventListener('change', () => {
    if (root.dataset.mode === 'system') apply('system')
  })
  window.addEventListener('storage', (event) => {
    // Another tab may have saved a newer choice while this event was queued.
    if (event.key === key || event.key === null) restore()
  })
  document.addEventListener('click', (event) => {
    if (!event.target.closest?.('[data-appearance]')) return
    // Flip the displayed color even if the OS changed after a manual choice.
    const next = root.dataset.theme === 'dark' ? 'light' : 'dark'
    const mode = next === systemTheme() ? 'system' : next
    apply(mode)
    try {
      localStorage.setItem(key, mode)
    } catch {}
  })
})()
