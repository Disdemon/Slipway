import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { hashKey, QueryClient, useQuery, type Query, type QueryKey } from '@tanstack/react-query'
import { APIError } from './api'
import { untilBack } from './back'

// What was fetched is kept, so that going back to a page shows it at once and
// then refreshes. A failure is shown at once, and focusing the window asks
// nothing (ADR-091).
export const queries = new QueryClient({
  defaultOptions: {
    queries: { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false, networkMode: 'always', structuralSharing: false },
  },
})

// Live updates (ADR-008): slipd's event stream says what changed, and every
// view fetches what it shows again. A missed event only means the next one,
// or the reconnect, brings the page up to date.

type Live = {
  version: number
  connected: boolean
  // away is since when slipd does not answer, and retry asks it at once.
  away?: number
  retry: () => void
}

const LiveContext = createContext<Live>({ version: 0, connected: false, retry: () => {} })

// refresh fetches again what is shown, and marks the rest as old. A first
// fetch that is under way may have missed the change, so it starts again.
function refresh() {
  void queries.cancelQueries({ predicate: (q: Query) => q.state.data === undefined && !q.isStatic() })
  void queries.invalidateQueries()
}

// LiveProvider keeps the stream open. When it ends, because slipd restarts or
// the network is gone, it opens another once check says that slipd answers and
// the member is still signed in. The browser's own retry gives up for good on
// the first answer that is not a stream, such as the proxy's 502.
export function LiveProvider({ check, children }: { check: () => Promise<boolean>; children: ReactNode }) {
  const wait = useRef<ReturnType<typeof untilBack>>(undefined)
  const [live, setLive] = useState<Live>({ version: 0, connected: false, retry: () => wait.current?.now() })
  useEffect(() => {
    let timer: number | undefined
    let es: EventSource | undefined
    let gone = false
    const changed = () => {
      refresh()
      setLive((l) => ({ ...l, version: l.version + 1 }))
    }
    const bump = () => {
      // Changes come in bursts; refetch once a burst settles.
      window.clearTimeout(timer)
      timer = window.setTimeout(changed, 150)
    }
    const lost = () => {
      if (gone) return
      setLive((l) => ({ ...l, connected: false, away: l.away ?? Date.now() }))
      wait.current?.stop()
      wait.current = untilBack(async () => (await check()) && !gone && open())
    }
    // open says whether the stream began.
    const open = () => new Promise<boolean>((done) => {
      const stream = new EventSource('/api/v1/events')
      es = stream
      let began = false
      const ended = () => {
        window.clearTimeout(slow)
        stream.close()
        done(false)
        if (began) lost()
      }
      const slow = window.setTimeout(ended, 15_000)
      stream.addEventListener('hello', () => {
        window.clearTimeout(slow)
        began = true
        refresh()
        setLive((l) => ({ ...l, version: l.version + 1, connected: true, away: undefined }))
        done(true)
      })
      stream.addEventListener('change', bump)
      stream.onerror = ended
    })
    void open().then((ok) => { if (!ok) lost() })
    return () => {
      gone = true
      window.clearTimeout(timer)
      wait.current?.stop()
      es?.close()
    }
  }, [check])
  return <LiveContext.Provider value={live}>{children}</LiveContext.Provider>
}

export const useLive = () => useContext(LiveContext)

// old says the data is from an earlier visit, and not confirmed yet.
export type Resource<T> = { data?: T; error?: string; loading: boolean; old: boolean; reload: () => void }

type Options = {
  // keep says how many parts of the key say whose the data is: while those
  // stay, the data of the key before stays until the new one is there.
  // Without it, another key starts empty.
  keep?: number
  // again refetches when it changes.
  again?: unknown
  // once is for what holds a secret, or what asking for changes: it is not
  // kept, and only reload asks again.
  once?: boolean
}

type Box<T> = { value: T }

// useResource fetches with load, again whenever slipd reports a change. key
// is a name and what load is called with: the same key must always mean the
// same shape of data.
export function useResource<T>(key: QueryKey, load: () => Promise<T>, { keep, again, once }: Options = {}): Resource<T> {
  const whose = (k: QueryKey) => hashKey(k.slice(0, keep))
  const q = useQuery({
    queryKey: key,
    // Boxed, because a query may not answer undefined.
    queryFn: async (): Promise<Box<T>> => ({ value: await load() }),
    placeholderData: keep === undefined ? undefined : (before: Box<T> | undefined, query) => (query && whose(query.queryKey) === whose(key) ? before : undefined),
    ...(once && { staleTime: 'static' as const, gcTime: 0 }),
  }, queries)
  const { refetch } = q
  const reload = useCallback(() => void refetch(), [refetch])
  const last = useRef(again)
  useEffect(() => {
    if (last.current === again) return
    last.current = again
    reload()
  }, [again, reload])
  // A refetch with nothing to show forgets its error: it stays until an answer.
  const failed = useRef<{ key: string; error: string }>(undefined)
  const hash = hashKey(key)
  if (q.error) failed.current = { key: hash, error: q.error.message }
  else if (q.isSuccess) failed.current = undefined
  const error = failed.current?.key === hash ? failed.current.error : undefined
  // What slipd says is not there is not shown from before.
  const gone = q.error instanceof APIError && q.error.status === 404
  return { data: gone ? undefined : q.data?.value, error, loading: q.isPending && !error, old: q.data !== undefined && !q.isFetchedAfterMount, reload }
}

// useRenewed counts up when the first fresh answer is not what an earlier
// visit left, so that forms filled from the old one can be made again.
export function useRenewed<T>(res: Resource<T>, of: (data: T) => unknown): number {
  const shown = useRef<string>(undefined)
  const renewed = useRef(0)
  if (res.data === undefined) shown.current = undefined
  else if (res.old) shown.current = JSON.stringify(of(res.data))
  else if (shown.current !== undefined) {
    if (JSON.stringify(of(res.data)) !== shown.current) renewed.current++
    shown.current = undefined
  }
  return renewed.current
}
