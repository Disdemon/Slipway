// Shows the notifications dokd sends to this device, and opens what one is
// about (docs/adr/0115-on-your-phone.md). It keeps no copy of the dashboard and
// answers none of its requests.
self.addEventListener('install', () => self.skipWaiting())
self.addEventListener('activate', (event) => event.waitUntil(self.clients.claim()))

self.addEventListener('push', (event) => {
  let m = {}
  try {
    m = event.data.json()
  } catch {
    // A browser takes back the permission of who shows nothing.
  }
  event.waitUntil(Promise.all([
    self.registration.showNotification(m.title || 'DokForge', {
      body: m.body || '',
      // A later message about the same thing takes the place of the first.
      tag: m.item || 'dokforge',
      renotify: !m.quiet,
      silent: !!m.quiet,
      icon: '/icon-192.png',
      badge: '/badge.png',
      data: { path: m.path || '/', item: m.item || '' },
    }),
    countUnread(),
  ]))
})

self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const { path, item } = event.notification.data || {}
  event.waitUntil(Promise.all([open(path || '/'), markRead(item || '')]))
})

async function open(path) {
  const to = new URL(path, self.location.origin)
  if (to.origin !== self.location.origin) return
  const windows = await self.clients.matchAll({ type: 'window' })
  const one = windows.find((c) => c.focused) || windows.find((c) => c.visibilityState === 'visible') || windows[0]
  if (!one) return self.clients.openWindow(to.href)
  // The open dashboard goes there itself, without starting over.
  one.postMessage({ dokforge: 'open', path: to.pathname + to.search + to.hash })
  return one.focus().catch(() => {})
}

async function markRead(item) {
  if (!/^(alert|plan):\d+$/.test(item)) return
  await fetch('/api/v1/inbox/read', {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', 'X-Dokforge-Request': '1' },
    body: JSON.stringify({ items: [item] }),
  }).catch(() => {})
  await countUnread()
}

// countUnread puts the inbox's count on the installed app's icon.
async function countUnread() {
  if (!self.navigator.setAppBadge) return
  try {
    const res = await fetch('/api/v1/inbox', { credentials: 'same-origin' })
    if (res.ok) await self.navigator.setAppBadge((await res.json()).unread)
  } catch {
    // The number stays as it was.
  }
}
