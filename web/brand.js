export const logo = `<div class="logo" role="img" aria-label="AiSSH">
  <img src="/mark.svg" width="36" height="36" alt="">
  <svg class="wordmark" viewBox="0 0 109 28" fill="currentColor" aria-hidden="true">
    <path fill-rule="evenodd" d="M0 27 9.7 1h7.1l9.7 26h-6.4l-1.8-5.6H8.1L6.2 27Zm9.7-10.5h7L13.2 6.1Z"/>
    <path d="M28.5 7.6h5.8V27h-5.8z"/><circle cx="31.4" cy="3" r="3"/>
    <path id="letter-s" d="M42.9 18.4c.3 2.8 2.5 4.3 6.2 4.3 3 0 4.9-1.2 4.9-3.2 0-1.7-1.2-2.5-4.8-3.2l-3.6-.8c-5.3-1.1-7.8-3.5-7.8-7.3C37.8 3.3 42 .1 48.5.1c6.6 0 10.7 3.1 10.9 8.3h-5.8c-.3-2.4-2.2-3.7-5.2-3.7-2.8 0-4.7 1.2-4.7 3 0 1.6 1.1 2.4 4.6 3.1l3.5.7c5.7 1.2 8.2 3.4 8.2 7.4 0 5.3-4.4 8.7-11.3 8.7-7.1 0-11.4-3.4-11.7-9.2Z"/>
    <use href="#letter-s" x="24.2"/>
    <path d="M87 1h6v10.1h10V1h6v26h-6V16.5H93V27h-6Z"/>
  </svg></div>`

// Load a second finish only on demand. Retain both in the SVG until it
// leaves the page so switching back doesn't trigger a new network request.
document.addEventListener('appearancechange', () => {
  const other = document.querySelector('#chassis .alternate')
  if (!other || other.hasAttribute('href')) return
  const finish = document.documentElement.dataset.theme
  if (!other.classList.contains(finish)) return
  other.onload = () => other.classList.add('ready')
  other.onerror = () => other.removeAttribute('href')
  other.setAttribute('href', '/relay-' + finish + '.webp')
})

// Tile a horizontal section of the braided cord beyond the image boundary.
// The two finishes use the same 1254 × 1254 coordinate system.
export function device() {
  const finish = document.documentElement.dataset.theme
  return `<div class="device" aria-hidden="true">
    <svg viewBox="0 0 1254 1254">
      <defs>
        <pattern id="braid" width="64" height="40" patternUnits="userSpaceOnUse" viewBox="343 1168 64 40">
          <use href="#chassis"/>
        </pattern>
      </defs>
      <rect width="1000" height="40" fill="url(#braid)" transform="translate(1246 1200) rotate(25) translate(0 -20)"/>
      <g id="chassis">
        <image width="1254" height="1254" href="/relay-${finish}.webp"/>
        <image class="alternate ${finish === 'light' ? 'dark' : 'light'}" width="1254" height="1254"/>
      </g>
      <g class="lamps" fill="white">
        <circle cx="277" cy="883" r="5"/><circle cx="308" cy="888" r="5"/>
        <circle cx="340" cy="893" r="5"/><circle cx="372" cy="897" r="5"/><circle cx="404" cy="902" r="5"/>
      </g>
    </svg></div>`
}
