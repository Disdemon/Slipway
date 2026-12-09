import { useEffect, useState } from 'react'

type VersionInfo = { version: string; commit: string; date: string }

type Status =
  | { kind: 'loading' }
  | { kind: 'ok'; info: VersionInfo }
  | { kind: 'error'; message: string }

export function App() {
  const [status, setStatus] = useState<Status>({ kind: 'loading' })

  useEffect(() => {
    const controller = new AbortController()
    fetch('/api/v1/version', { signal: controller.signal })
      .then((res) => {
        if (!res.ok) throw new Error(`HTTP ${res.status}`)
        return res.json() as Promise<VersionInfo>
      })
      .then((info) => setStatus({ kind: 'ok', info }))
      .catch((err: unknown) => {
        if (controller.signal.aborted) return
        setStatus({ kind: 'error', message: err instanceof Error ? err.message : String(err) })
      })
    return () => controller.abort()
  }, [])

  return (
    <main className="min-h-screen bg-zinc-950 text-zinc-100 flex items-center justify-center p-8">
      <div className="max-w-md w-full space-y-4">
        <h1 className="text-3xl font-semibold tracking-tight">Slipway</h1>
        <p className="text-zinc-400">Control Center is under construction.</p>
        <div className="rounded-lg border border-zinc-800 p-4 text-sm">
          <span className="text-zinc-400">Control plane: </span>
          {status.kind === 'loading' && <span>checking…</span>}
          {status.kind === 'ok' && (
            <span className="text-emerald-400">
              online, slipd {status.info.version}
            </span>
          )}
          {status.kind === 'error' && (
            <span className="text-amber-400">unreachable ({status.message})</span>
          )}
        </div>
      </div>
    </main>
  )
}
