// The looks someone can choose (ADR-095). Each has a dark and a light side,
// given by a dozen colours; the rest are mixed from those, and text is moved
// away from its surface until it can be read. `node scripts/check-looks.mjs`
// checks every one of them.
//
// Nord, Catppuccin, Rosé Pine, Solarized and Everforest are other people's
// palettes, all under the MIT license: nordtheme.com, catppuccin.com,
// rosepinetheme.com, ethanschoonover.com/solarized, github.com/sainnhe/everforest.

export type Mode = 'dark' | 'light'

type Side = {
  canvas: string // behind everything
  panel: string // cards
  raised: string // what stands out on a card
  hover: string
  sunken: string // logs and code
  line: string
  strong: string // a line that has to be seen
  text: string
  muted: string // text beside the text
  accent: string
  chart: string
}

export type Look = { id: string; name: string; about: string; dark: Side; light: Side; sharp?: boolean }

export const looks: Look[] = [
  {
    id: 'dokforge', name: 'DokForge', about: 'Black and white',
    dark: { canvas: '#0a0a0b', panel: '#131315', raised: '#1c1c1f', hover: '#242428', sunken: '#060607', line: '#27272b', strong: '#3a3a40', text: '#ededef', muted: '#a8a8b1', accent: '#ededef', chart: '#c9c9d1' },
    light: { canvas: '#fafafa', panel: '#ffffff', raised: '#f3f3f4', hover: '#eaeaec', sunken: '#f7f7f8', line: '#e5e5e8', strong: '#cfcfd5', text: '#1b1b1e', muted: '#4e4e57', accent: '#1b1b1e', chart: '#3f3f46' },
  },
  {
    id: 'slate', name: 'Slate', about: 'Blue-gray and blue',
    dark: { canvas: '#0b0f16', panel: '#121822', raised: '#1a2230', hover: '#222c3d', sunken: '#080b11', line: '#232d3d', strong: '#364359', text: '#e8edf5', muted: '#a3aec0', accent: '#5b9bff', chart: '#4d8eea' },
    light: { canvas: '#f5f7fa', panel: '#ffffff', raised: '#eef1f6', hover: '#e4e9f1', sunken: '#f3f5f9', line: '#dfe5ee', strong: '#c6cfdd', text: '#141b27', muted: '#47536a', accent: '#2563eb', chart: '#2f72dc' },
  },
  {
    id: 'contrast', name: 'High contrast', about: 'Easiest to read', sharp: true,
    dark: { canvas: '#000000', panel: '#0a0a0a', raised: '#1a1a1a', hover: '#2e2e2e', sunken: '#000000', line: '#5a5a5a', strong: '#8c8c8c', text: '#ffffff', muted: '#dedede', accent: '#ffffff', chart: '#dedede' },
    light: { canvas: '#ffffff', panel: '#ffffff', raised: '#f2f2f2', hover: '#e2e2e2', sunken: '#f7f7f7', line: '#8a8a8a', strong: '#4a4a4a', text: '#000000', muted: '#262626', accent: '#000000', chart: '#333333' },
  },
  {
    id: 'nord', name: 'Nord', about: 'Cold blue',
    dark: { canvas: '#2e3440', panel: '#343b49', raised: '#3b4252', hover: '#434c5e', sunken: '#292e39', line: '#434c5e', strong: '#5a657a', text: '#eceff4', muted: '#c5cddb', accent: '#88c0d0', chart: '#81a1c1' },
    light: { canvas: '#eceff4', panel: '#f8f9fb', raised: '#e9edf3', hover: '#dfe4ec', sunken: '#eff2f6', line: '#d8dee9', strong: '#bfc9d8', text: '#2e3440', muted: '#4c566a', accent: '#4f719b', chart: '#5e81ac' },
  },
  {
    id: 'catppuccin', name: 'Catppuccin', about: 'Soft and blue',
    dark: { canvas: '#181825', panel: '#1e1e2e', raised: '#29293c', hover: '#313244', sunken: '#11111b', line: '#313244', strong: '#45475a', text: '#cdd6f4', muted: '#a6adc8', accent: '#89b4fa', chart: '#74a5f3' },
    light: { canvas: '#e6e9ef', panel: '#f4f5f8', raised: '#e9ecf1', hover: '#dce0e8', sunken: '#eff1f5', line: '#d5d9e2', strong: '#bcc0cc', text: '#3f425a', muted: '#5c5f77', accent: '#1e66f5', chart: '#3a78ee' },
  },
  {
    id: 'rose-pine', name: 'Rosé Pine', about: 'Dusk and dawn',
    dark: { canvas: '#191724', panel: '#1f1d2e', raised: '#2a273d', hover: '#35314c', sunken: '#14121e', line: '#302d46', strong: '#524f67', text: '#e0def4', muted: '#aaa6c3', accent: '#ebbcba', chart: '#4f9fc0' },
    light: { canvas: '#faf4ed', panel: '#fffaf3', raised: '#f4ece4', hover: '#ebe1d8', sunken: '#fbf5ee', line: '#eae0d8', strong: '#cfc7c4', text: '#3f3b5c', muted: '#5f5a7d', accent: '#286983', chart: '#3f86a3' },
  },
  {
    id: 'solarized', name: 'Solarized', about: 'Sea and sand',
    dark: { canvas: '#002b36', panel: '#073642', raised: '#0e4452', hover: '#155060', sunken: '#00242d', line: '#124a59', strong: '#2c6673', text: '#eee8d5', muted: '#a8b5b5', accent: '#2aa198', chart: '#3a97dc' },
    light: { canvas: '#eee8d5', panel: '#fdf6e3', raised: '#f3ecd8', hover: '#e8e1cc', sunken: '#f7f0dc', line: '#e3dcc6', strong: '#c8c1ab', text: '#073642', muted: '#48606a', accent: '#1c7f78', chart: '#268bd2' },
  },
  {
    id: 'everforest', name: 'Everforest', about: 'Warm and green',
    dark: { canvas: '#232a2e', panel: '#2d353b', raised: '#374145', hover: '#414b50', sunken: '#1e2326', line: '#3f494e', strong: '#58656b', text: '#e2d8bf', muted: '#b3baa9', accent: '#a7c080', chart: '#7fbbb3' },
    light: { canvas: '#efebd4', panel: '#fdf8e8', raised: '#f4eed9', hover: '#e8e2ca', sunken: '#f8f3e0', line: '#e4dec8', strong: '#c5c3ab', text: '#3a474e', muted: '#54636a', accent: '#5b7300', chart: '#35908a' },
  },
]

export const accents = ['#3b82f6', '#06b6d4', '#22c55e', '#eab308', '#f97316', '#ef4444', '#ec4899', '#a855f7']

type RGB = [number, number, number]
const rgb = (hex: string): RGB => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16)) as RGB
const hex = (c: number[]) => '#' + c.map((v) => Math.round(Math.min(255, Math.max(0, v))).toString(16).padStart(2, '0')).join('')
// mix is a, with a part t of b.
const mix = (a: string, b: string, t: number) => { const [x, y] = [rgb(a), rgb(b)]; return hex(x.map((v, i) => v + (y[i] - v) * t)) }
const light = (c: string) => {
  const [r, g, b] = rgb(c).map((v) => { const s = v / 255; return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4 })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}
/** contrast is WCAG's: 4.5 for text, 3 for marks. */
export const contrast = (a: string, b: string) => { const [x, y] = [light(a), light(b)]; return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05) }

// readable moves a colour towards an end until it stands out from every surface.
function readable(c: string, on: string[], least: number, end: string) {
  for (let t = 0; t <= 1; t += 0.02) {
    const v = mix(c, end, t)
    if (on.every((s) => contrast(v, s) >= least)) return v
  }
  return end
}

// The colours of states, as index.css has them, by the names pages use.
const states: Record<Mode, Record<string, string>> = {
  dark: { 'emerald-300': '#7bf1a8', 'sky-300': '#74d4ff', 'amber-300': '#ffd230', 'rose-300': '#ffa1ad', 'red-300': '#ffa2a2', 'red-400': '#ff6467' },
  light: { 'emerald-300': '#007b32', 'sky-300': '#0069a8', 'amber-300': '#b04800', 'rose-300': '#c70036', 'red-300': '#c10007', 'red-400': '#e7000b' },
}

// The colours of apps in logs, as index.css has them.
const apps: Record<Mode, string[]> = {
  dark: ['#1fa1bb', '#a59038', '#c7738e', '#207e27', '#0d6abb', '#9b4089'],
  light: ['#3a8ce0', '#9d882f', '#ba6c95', '#15761f', '#284ea7', '#8c2764'],
}

export const lookOf = (id?: string) => looks.find((l) => l.id === id) ?? looks[0]

/** varsOf are the CSS variables of a look; none for DokForge's own, which index.css has. */
export function varsOf(id: string | undefined, mode: Mode, accent?: string): Record<string, string> {
  const look = lookOf(id)
  const s = look[mode]
  const end = mode === 'dark' ? '#ffffff' : '#000000'
  const surfaces = [s.canvas, s.panel, s.raised]
  const v: Record<string, string> = {}
  const own = accent && /^#[0-9a-f]{6}$/i.test(accent) ? accent : undefined
  if (look !== looks[0] || own) {
    // An accent close to the page could not be seen as a button.
    const a = readable(own ?? s.accent, [s.panel], 3, end)
    const dark = mix(a, '#000000', 0.86)
    v['--color-accent'] = a
    v['--color-accent-strong'] = readable(mix(a, end, mode === 'dark' ? 0.35 : 0.12), [...surfaces, s.hover], 4.5, end)
    v['--color-accent-ink'] = contrast('#ffffff', a) >= 4.5 ? '#ffffff' : contrast(dark, a) >= 4.5 ? dark : '#000000'
    v['--selection'] = `color-mix(in srgb, ${a} 30%, transparent)`
  }
  if (look === looks[0]) return v
  const least = look.sharp ? 7 : 4.5
  const faint = readable(mix(s.muted, s.canvas, look.sharp ? 0.1 : 0.2), surfaces, least, s.text)
  Object.assign(v, {
    '--color-canvas': s.canvas, '--color-panel': s.panel, '--color-raised': s.raised, '--color-hover': s.hover, '--color-sunken': s.sunken,
    '--color-line': s.line, '--color-line-strong': s.strong,
    '--color-zinc-50': s.text, '--color-zinc-100': s.text, '--color-zinc-200': mix(s.text, s.muted, 0.35), '--color-zinc-300': mix(s.text, s.muted, 0.7),
    '--color-zinc-400': readable(s.muted, surfaces, least, s.text), '--color-zinc-500': faint,
    '--color-zinc-600': readable(mix(s.muted, s.canvas, 0.45), surfaces, look.sharp ? 4.5 : 3, s.text),
    '--color-zinc-700': s.strong, '--color-zinc-800': s.hover, '--color-zinc-900': s.raised, '--color-zinc-950': s.canvas,
    '--chart-1': readable(s.chart, [s.panel], 3, end),
    '--chart-2': readable(mode === 'dark' ? '#e76624' : '#c2570c', [s.panel], 3, end),
    '--chart-warn': readable('#c98500', [s.panel], 3, end),
    '--chart-bad': readable('#dc4146', [s.panel], 3, end),
    '--chart-calm': readable(mix(s.muted, s.canvas, 0.45), [s.panel], 3, s.text),
    '--chart-ink': mix(s.muted, s.canvas, 0.2),
  })
  apps[mode].forEach((c, i) => { v[`--app-${i + 1}`] = readable(c, [s.canvas], 3, end) })
  // A soft fill of the state's own colour is behind some of these.
  for (const [name, c] of Object.entries(states[mode])) v[`--color-${name}`] = readable(c, [...surfaces, mix(s.panel, c, 0.12)], least, end)
  return v
}
