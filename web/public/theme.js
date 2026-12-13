// Sets the dashboard's theme before the first paint, so a light-mode reader
// never sees a dark flash. A file, not inline, because the dashboard's
// Content-Security-Policy allows only its own scripts. src/theme.ts keeps it
// up to date afterwards.
;(function () {
  var choice = null
  try { choice = localStorage.getItem('slipway.theme') } catch (e) {}
  var light = choice === 'light' || (choice !== 'dark' && matchMedia('(prefers-color-scheme: light)').matches)
  document.documentElement.dataset.theme = light ? 'light' : 'dark'
})()
