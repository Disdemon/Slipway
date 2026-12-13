// The dashboard's theme: the system's setting unless the member picks light
// or dark, remembered in this browser. public/theme.js applies it before the
// first paint; this keeps it current.
export type ThemeChoice = 'system' | 'light' | 'dark'

const KEY = 'slipway.theme'
const media = window.matchMedia('(prefers-color-scheme: light)')

export function themeChoice(): ThemeChoice {
  try {
    const v = localStorage.getItem(KEY)
    return v === 'light' || v === 'dark' ? v : 'system'
  } catch {
    return 'system'
  }
}

function apply(choice: ThemeChoice) {
  const light = choice === 'light' || (choice === 'system' && media.matches)
  document.documentElement.dataset.theme = light ? 'light' : 'dark'
}

export function setTheme(choice: ThemeChoice) {
  try {
    if (choice === 'system') localStorage.removeItem(KEY)
    else localStorage.setItem(KEY, choice)
  } catch {
    // Storage is off: the choice lasts until the page reloads.
  }
  apply(choice)
}

media.addEventListener('change', () => {
  if (themeChoice() === 'system') apply('system')
})
apply(themeChoice())
