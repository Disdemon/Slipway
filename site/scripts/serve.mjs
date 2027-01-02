// Serves a folder of the built site the way GitHub Pages does, for the scripts
// that look at the demo in a browser: a folder is its index, and 404.html is
// for everything that is not there.
import { createServer } from 'node:http'
import { readFile } from 'node:fs/promises'
import { extname, join } from 'node:path'

const types = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.json': 'application/json', '.png': 'image/png', '.webp': 'image/webp', '.woff2': 'font/woff2' }

export const base = (process.env.BASE ?? '/DokForge').replace(/\/$/, '')

// serve answers the site's address and how to stop it.
export async function serve(dir) {
  const read = async (p) => {
    const file = extname(p) ? p : `${p}/index.html`
    try {
      return [200, file, await readFile(join(dir, file))]
    } catch {
      return [404, '404.html', await readFile(join(dir, '404.html')).catch(() => '')]
    }
  }
  const server = createServer(async (q, r) => {
    const p = decodeURIComponent(new URL(q.url, 'http://x').pathname)
    const [status, file, body] = p.startsWith(base) ? await read(p.slice(base.length).replace(/\/$/, '')) : [404, 'x.html', '']
    r.writeHead(status, { 'Content-Type': types[extname(file)] ?? 'application/octet-stream' })
    r.end(body)
  }).listen(0, '127.0.0.1')
  await new Promise((done) => server.once('listening', done))
  return { origin: `http://127.0.0.1:${server.address().port}`, close: () => server.close() }
}
