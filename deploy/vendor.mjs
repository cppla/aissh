import { readFile, writeFile, mkdir } from 'node:fs/promises'
import { createRequire } from 'node:module'
const require = createRequire(import.meta.url)
const lucide = require('lucide')
const dest = 'web/vendor'
// Validate every input before replacing any of the embedded assets.
const files = new Map()
for (const [source, name] of [
  ['@xterm/xterm/lib/xterm.js', 'xterm.js'],
  ['@xterm/xterm/css/xterm.css', 'xterm.css'],
  ['@xterm/addon-fit/lib/addon-fit.js', 'fit.js'],
  ['@xterm/xterm/LICENSE', 'xterm.LICENSE'],
  ['@xterm/addon-fit/LICENSE', 'fit.LICENSE'],
  ['lucide/LICENSE', 'lucide.LICENSE'],
])
  files.set(name, await readFile('node_modules/' + source))

const names =
  'Terminal SquareTerminal Cloud CloudCog Server Plus Search X Trash2 FileClock ShieldCheck Cable PanelLeft Play CircleCheck CircleX KeyRound ArrowRight Copy Check Eye EyeOff LockKeyhole User LogOut Settings Key SquareArrowOutUpRight History Ellipsis RefreshCw CircleStop ChevronDown ChevronRight Cpu Pencil Maximize Minimize Laptop Command FolderOpen Clock3 ArrowLeft Moon Sun Zap Activity FileText TriangleAlert ClipboardList CircleHelp ListFilter Menu SquareDashedMousePointer Bell RotateCcw Shield AlertCircle Unplug ArrowUpRight Download Clock Pause ListChecks Fingerprint Layers Braces Sparkles Radio Power PowerOff ShieldAlert MousePointer2 BookOpen ListRestart BadgeCheck SlidersHorizontal ExternalLink ChevronUp ChevronsRight Monitor Smartphone Globe Lock ScrollText ChevronsUpDown HardDrive Keyboard Bot MoreVertical Rocket Filter CirclePlus CheckCheck AlignLeft Eraser PanelLeftClose PanelLeftOpen LoaderCircle'.split(
    ' ',
  )
names.push('Pin', 'PinOff', 'NotebookPen', 'Star', 'ChevronsDown')
const icons = {}
for (const name of names) {
  const icon = lucide[name]
  if (!icon) throw new Error('Missing ' + name)
  icons[name] = icon
    .map(
      ([shape, attrs]) =>
        '<' +
        shape +
        ' ' +
        Object.entries(attrs)
          .map(([k, v]) => k + '="' + v + '"')
          .join(' ') +
        '/>',
    )
    .join('')
}
files.set('icons.js', 'export default ' + JSON.stringify(icons) + '\n')
await mkdir(dest, { recursive: true })
for (const [name, contents] of files) await writeFile(dest + '/' + name, contents)
