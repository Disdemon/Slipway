import { useEffect, useRef, useState } from 'react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { PRODUCTION, type Service } from '../api'
import { Button, ErrorNote, Icon } from '../ui'

// The engines' own clients, as the console button names them.
const consoles: Record<string, string> = {
  postgres: 'psql', mysql: 'mysql', mariadb: 'mariadb', mongodb: 'mongosh', redis: 'redis-cli',
}

type Message = { session?: string; command?: string[]; o?: string; exit?: number; error?: string }
type State =
  | { phase: 'idle' }
  | { phase: 'connecting' }
  | { phase: 'open'; session: string }
  | { phase: 'ended'; exit?: number; error?: string }

function decode(b64: string): Uint8Array {
  const bin = atob(b64)
  const out = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i)
  return out
}

// ShellTab is a terminal into the service's running container, or its
// database's own client. See docs/adr/0032-container-shell.md.
export function ShellTab({ s }: { s: Service }) {
  const [state, setState] = useState<State>({ phase: 'idle' })
  const [console_, setConsole] = useState(false)
  const [run, setRun] = useState(0)
  const box = useRef<HTMLDivElement>(null)
  const client = s.database ? consoles[s.database.engine] : undefined
  // The flags slip needs to find this service.
  const scope = (s.project !== 'default' ? ` --project ${s.project}` : '') + (s.environment !== PRODUCTION ? ` --environment ${s.environment}` : '')

  useEffect(() => {
    if (run === 0 || !box.current) return
    const term = new Terminal({
      cursorBlink: true,
      fontFamily: '"JetBrains Mono Variable", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
      fontSize: 13,
      // The terminal stays dark in both themes.
      theme: { background: '#060607', foreground: '#ededef', cursor: '#2dd4bf', selectionBackground: '#3a3a40' },
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    term.open(box.current)
    fit.fit()
    term.focus()

    const q = new URLSearchParams({ rows: String(term.rows), cols: String(term.cols) })
    if (s.environment !== PRODUCTION) q.set('environment', s.environment)
    if (console_) q.set('console', '1')
    const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
    const ws = new WebSocket(`${scheme}://${location.host}/api/v1/projects/${encodeURIComponent(s.project)}/services/${encodeURIComponent(s.name)}/shell?${q}`)
    let ended = false
    setState({ phase: 'connecting' })
    const send = (m: object) => { if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(m)) }

    ws.onmessage = (e) => {
      const m: Message = JSON.parse(e.data)
      if (m.session) setState({ phase: 'open', session: m.session })
      if (m.o) term.write(decode(m.o))
      if (m.exit !== undefined || (m.error && !m.session)) {
        ended = true
        setState({ phase: 'ended', exit: m.exit, error: m.error })
      }
    }
    ws.onclose = () => {
      if (!ended) setState({ phase: 'ended', error: 'The connection closed.' })
    }
    const typed = term.onData((d) => send({ i: d }))
    const resized = term.onResize(({ rows, cols }) => send({ resize: [rows, cols] }))
    const observer = new ResizeObserver(() => { try { fit.fit() } catch { /* hidden */ } })
    observer.observe(box.current)

    return () => {
      observer.disconnect()
      typed.dispose()
      resized.dispose()
      ws.close()
      term.dispose()
    }
  }, [run, console_, s.project, s.environment, s.name])

  const start = (asConsole: boolean) => {
    setConsole(asConsole)
    setRun((n) => n + 1)
  }

  if (run === 0) {
    return (
      <div className="p-6">
        <div className="rounded-xl border border-line bg-panel p-6 text-sm">
          <div className="flex items-center gap-2 font-medium"><Icon name="terminal" /> Shell</div>
          <p className="mt-1 text-zinc-400">
            A terminal into {s.name}'s running container, as its own user. What you type is kept in the audit log, with
            values that look like secrets left out; what it prints is not.
          </p>
          <div className="mt-4 flex flex-wrap gap-2">
            <Button variant="accent" onClick={() => start(false)}><Icon name="terminal" /> Open a shell</Button>
            {client && <Button onClick={() => start(true)}><Icon name="database" /> Open {client}</Button>}
          </div>
          <p className="mt-4 text-xs text-zinc-500">
            From your own terminal: <code className="font-mono text-zinc-300">slip shell{scope} {s.name}</code>
            {client && <> or <code className="font-mono text-zinc-300">slip shell{scope} --console {s.name}</code></>}
          </p>
        </div>
      </div>
    )
  }

  return (
    <div className="flex h-full min-h-[420px] flex-col">
      <div className="flex h-9 shrink-0 items-center gap-3 border-b border-line px-4 text-xs text-zinc-400">
        <Icon name={console_ ? 'database' : 'terminal'} className="size-3.5" />
        <span>{console_ ? client : 'Shell'} into {s.name}</span>
        {state.phase === 'connecting' && <span>Connecting…</span>}
        {state.phase === 'open' && <span className="text-emerald-400">Connected</span>}
        {state.phase === 'ended' && state.exit !== undefined && !state.error && <span>Exited with code {state.exit}</span>}
        <span className="ml-auto flex gap-2">
          {state.phase === 'ended'
            ? <Button size="sm" onClick={() => setRun((n) => n + 1)}>Reconnect</Button>
            : <Button size="sm" variant="ghost" onClick={() => { setRun(0); setState({ phase: 'idle' }) }}>Disconnect</Button>}
        </span>
      </div>
      {state.phase === 'ended' && state.error && <div className="px-4 pt-3"><ErrorNote>{state.error}</ErrorNote></div>}
      <div ref={box} className="min-h-0 flex-1 bg-[#060607] p-2" aria-label="Terminal" />
    </div>
  )
}
