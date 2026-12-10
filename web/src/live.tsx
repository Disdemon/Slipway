import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'

// Live updates (ADR-008): slipd's event stream says what changed, and every
// view fetches what it shows again. A missed event only means the next one,
// or the reconnect, brings the page up to date.

type Live = { version: number; connected: boolean }

const LiveContext = createContext<Live>({ version: 0, connected: false })

export function LiveProvider({ children }: { children: ReactNode }) {
  const [live, setLive] = useState<Live>({ version: 0, connected: false })
  useEffect(() => {
    let timer: number | undefined
    const bump = () => {
      // Changes come in bursts; refetch once a burst settles.
      window.clearTimeout(timer)
      timer = window.setTimeout(() => setLive((l) => ({ ...l, version: l.version + 1 })), 150)
    }
    const es = new EventSource('/api/v1/events')
    es.addEventListener('hello', () => {
      setLive((l) => ({ version: l.version + 1, connected: true }))
    })
    es.addEventListener('change', bump)
    es.onerror = () => setLive((l) => ({ ...l, connected: false }))
    return () => {
      window.clearTimeout(timer)
      es.close()
    }
  }, [])
  return <LiveContext.Provider value={live}>{children}</LiveContext.Provider>
}

export const useLive = () => useContext(LiveContext)

export type Resource<T> = { data?: T; error?: string; loading: boolean; reload: () => void }

// useResource fetches with load, again whenever deps change or slipd reports
// a change. The previous data stays on screen while it refetches.
export function useResource<T>(load: () => Promise<T>, deps: unknown[]): Resource<T> {
  const { version } = useLive()
  const [state, setState] = useState<{ data?: T; error?: string; loading: boolean }>({ loading: true })
  const [nonce, setNonce] = useState(0)
  const loadRef = useRef(load)
  loadRef.current = load
  useEffect(() => {
    let stale = false
    loadRef
      .current()
      .then((data) => !stale && setState({ data, loading: false }))
      .catch((e: unknown) => !stale && setState((s) => ({ ...s, error: e instanceof Error ? e.message : String(e), loading: false })))
    return () => {
      stale = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [version, nonce, ...deps])
  const reload = useCallback(() => setNonce((n) => n + 1), [])
  return { ...state, reload }
}
