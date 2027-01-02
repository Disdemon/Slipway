// Puts the chosen look on the page before the first paint, so nobody sees a
// flash of another one. A file, not inline, because the dashboard's
// Content-Security-Policy allows only its own scripts. src/theme.ts writes
// what is read here, and keeps the page up to date afterwards.
;(function () {
  var root = document.documentElement
  var paint = {}
  try {
    paint = JSON.parse(localStorage.getItem('dokforge.paint')) || { mode: localStorage.getItem('dokforge.theme') }
  } catch (e) {}
  var mode = paint.mode === 'light' || paint.mode === 'dark' ? paint.mode : matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'
  root.dataset.theme = mode
  var vars = Object.assign({}, paint[mode], paint.sizes)
  for (var name in vars) root.style.setProperty(name, vars[name])
})()
