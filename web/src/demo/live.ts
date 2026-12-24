import type { Service } from '../api'
import { query } from './data'
import { list, treeOf } from './files'
import { find, onChange } from './sim'
import { hex } from './time'

// The two connections the dashboard keeps open, answered here in the browser:
// what changed, and the terminal.

export class Events extends EventTarget {
  onerror: ((e: Event) => void) | null = null
  private stop: () => void
  private hello: number
  constructor(readonly url: string) {
    super()
    this.hello = window.setTimeout(() => this.dispatchEvent(new Event('hello')), 0)
    this.stop = onChange(() => this.dispatchEvent(new Event('change')))
  }
  close() {
    window.clearTimeout(this.hello)
    this.stop()
  }
}

const green = (s: string) => `\x1b[32m${s}\x1b[0m`
const dim = (s: string) => `\x1b[2m${s}\x1b[0m`

export class Terminal {
  static readonly OPEN = 1
  readyState = 0
  onmessage: ((e: { data: string }) => void) | null = null
  onclose: (() => void) | null = null
  private line = ''
  private past: string[] = []
  private at = 0
  private dir: string
  private s: Service
  private console: boolean

  constructor(url: string) {
    const u = new URL(url)
    const [, project, name] = /\/projects\/([^/]+)\/services\/([^/]+)\/shell/.exec(u.pathname)!.map(decodeURIComponent)
    this.s = find(project, u.searchParams.get('environment') ?? '', name)
    this.console = u.searchParams.get('console') === '1'
    this.dir = this.s.git ? '/app' : '/'
    window.setTimeout(() => {
      if (this.readyState === 3) return
      this.readyState = 1
      this.say({ session: hex(12, name, Date.now()), command: [this.console ? 'psql' : 'sh'] })
      this.print(dim(`This terminal is part of the demo: it knows a few commands. Type help.`) + '\r\n')
      this.prompt()
    }, 350)
  }

  private say(m: object) { this.onmessage?.({ data: JSON.stringify(m) }) }
  private print(text: string) {
    const bytes = new TextEncoder().encode(text.replace(/\r?\n/g, '\r\n'))
    this.say({ o: btoa(String.fromCharCode(...bytes)) })
  }
  private prompt() { this.print(this.console ? (this.s.database?.engine === 'redis' ? '127.0.0.1:6379> ' : 'app=> ') : `${green(this.dir)} $ `) }

  send(data: string) {
    const m = JSON.parse(data) as { i?: string }
    if (!m.i) return
    if (m.i === '\x1b[A' || m.i === '\x1b[B') {
      const at = Math.max(0, Math.min(this.past.length, this.at + (m.i === '\x1b[A' ? -1 : 1)))
      this.print('\b \b'.repeat(this.line.length) + (this.past[at] ?? ''))
      this.line = this.past[at] ?? ''
      this.at = at
      return
    }
    if (m.i.startsWith('\x1b')) return
    for (const c of m.i) {
      if (this.readyState !== 1) return
      if (c === '\r' || c === '\n') this.enter()
      else if (c === '\x7f') { if (this.line) { this.line = this.line.slice(0, -1); this.print('\b \b') } }
      else if (c === '\x03') { this.line = ''; this.print('^C\n'); this.prompt() }
      else if (c === '\x04') { if (!this.line) this.end() }
      else if (c >= ' ') { this.line += c; this.print(c) }
    }
  }

  private enter() {
    const line = this.line.trim()
    this.line = ''
    this.print('\n')
    if (line) this.past.push(line)
    this.at = this.past.length
    if (['exit', 'quit', '\\q', 'logout'].includes(line)) return this.end()
    if (line) {
      const out = this.console ? this.ask(line) : this.run(line)
      if (out) this.print(out.endsWith('\n') ? out : out + '\n')
    }
    this.prompt()
  }

  private end() {
    this.say({ exit: 0 })
    this.close()
  }

  private ask(line: string): string {
    if (line === 'help') return 'Try: select * from orders limit 5;   \\dt   exit'
    if (this.s.database?.engine === 'redis') return line.toLowerCase() === 'ping' ? 'PONG' : '(error) ERR the demo knows only PING'
    if (/^(\\dt|show tables;?)$/i.test(line)) return ' customers\n orders\n products\n gift_cards\n'
    try {
      return query(this.s, line).map((r) => {
        const rows = [r.columns ?? [], ...(r.rows ?? []).slice(0, 30).map((x) => x.map((v) => v ?? ''))]
        const wide = rows[0].map((_, i) => Math.max(...rows.map((x) => x[i].length)))
        const text = rows.map((x) => ' ' + x.map((v, i) => v.padEnd(wide[i])).join(' | '))
        text.splice(1, 0, wide.map((w) => '-'.repeat(w + 2)).join('+'))
        return text.join('\n') + `\n(${rows.length - 1} row${rows.length === 2 ? '' : 's'})\n`
      }).join('\n')
    } catch (e) {
      return `ERROR:  ${e instanceof Error ? e.message : e}`
    }
  }

  private run(line: string): string {
    const [cmd, ...args] = line.split(/\s+/)
    const full = (p = '') => {
      const parts: string[] = []
      for (const x of (p.startsWith('/') ? p : `${this.dir}/${p}`).split('/')) {
        if (x === '..') parts.pop()
        else if (x && x !== '.') parts.push(x)
      }
      return '/' + parts.join('/')
    }
    const file = args.find((a) => !a.startsWith('-'))
    switch (cmd) {
      case 'help': return 'It knows: ls, cd, cat, pwd, env, ps, whoami, hostname, date, uptime, echo, exit'
      case 'pwd': return this.dir
      case 'whoami': return this.s.git ? 'node' : 'root'
      case 'hostname': return hex(12, this.s.id, 'c')
      case 'date': return new Date().toUTCString()
      case 'uptime': return ' up 3 hours,  0 users,  load average: 0.21, 0.18, 0.16'
      case 'echo': return args.join(' ')
      case 'clear': return '\x1b[2J\x1b[H'
      case 'ps': return `PID   USER     TIME  COMMAND\n    1 ${this.s.git ? 'node' : 'root'}      0:42 ${this.s.git ? 'node server.js' : this.s.name}\n   58 ${this.s.git ? 'node' : 'root'}      0:00 sh`
      case 'env': case 'printenv': return [...Object.entries(this.s.spec.env ?? {}).map(([k, v]) => `${k}=${v}`), ...(this.s.secret_keys ?? []).map((k) => `${k}=(a secret: the demo has none)`)].join('\n')
      case 'cd': {
        const to = file ? full(file) : '/'
        if (to !== '/' && treeOf(this.s).get(to)?.text !== null) return `sh: cd: can't cd to ${file}: No such file or directory`
        this.dir = to
        return ''
      }
      case 'ls': {
        try {
          const l = list(this.s, full(file)).entries
          return args.some((a) => a.includes('l')) ? l.map((e) => `${e.mode} ${(e.owner ?? '').padEnd(5)} ${String(e.size).padStart(7)} ${e.name}`).join('\n') : l.map((e) => (e.kind === 'folder' ? `\x1b[34m${e.name}\x1b[0m` : e.name)).join('  ')
        } catch { return `ls: ${file}: No such file or directory` }
      }
      case 'cat': {
        const f = treeOf(this.s).get(full(file))
        return f?.text ?? `cat: ${file ?? ''}: No such file or directory`
      }
    }
    return `sh: ${cmd}: not found ${dim('(the demo knows only a few commands: type help)')}`
  }

  close() {
    if (this.readyState === 3) return
    this.readyState = 3
    window.setTimeout(() => this.onclose?.(), 0)
  }
}
