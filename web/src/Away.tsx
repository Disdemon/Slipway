import { Component, useEffect, useState, type ReactNode } from 'react'
import { untilBack } from './back'
import { BrandMark } from './brand'
import { useLive } from './live'
import { Button, Modal, StatusDot } from './ui'

// What is shown when dokd does not answer, and when something in the
// dashboard itself goes wrong.

const Middle = ({ children }: { children: ReactNode }) => (
  <main className="flex min-h-dvh items-center justify-center bg-canvas p-6 text-zinc-100">
    <div className="max-w-sm space-y-4 text-center">
      <div className="flex justify-center"><BrandMark /></div>
      {children}
    </div>
  </main>
)

// NoAnswer is there when the page was opened while dokd is away. It goes by
// itself: check shows the dashboard once dokd answers.
export function NoAnswer({ check }: { check: () => Promise<boolean> }) {
  const [now, setNow] = useState<() => void>()
  useEffect(() => {
    const wait = untilBack(check)
    setNow(() => wait.now)
    return wait.stop
  }, [check])
  return (
    <Middle>
      <div role="status">
        <h1 className="text-lg font-semibold">DokForge does not answer yet</h1>
        <p className="mt-1.5 text-sm text-zinc-400">It may be starting, or being updated. Your apps keep running. This page opens by itself as soon as DokForge is back.</p>
      </div>
      <Button onClick={now}>Try now</Button>
    </Middle>
  )
}

// AwayBanner says that what is on the page may be old. A moment without the
// stream, as when a laptop wakes up, is not worth a word.
export function AwayBanner() {
  const { away, retry } = useLive()
  const [late, setLate] = useState(false)
  useEffect(() => {
    if (!away) return setLate(false)
    const t = window.setTimeout(() => setLate(true), 3000)
    return () => window.clearTimeout(t)
  }, [away])
  return (
    <div role="status" className="shrink-0">
      {late && (
        <div className="flex items-center gap-3 border-b border-line bg-raised px-4 py-1.5 text-sm">
          <StatusDot tone="warn" />
          <span className="min-w-0 flex-1 text-zinc-300">DokForge does not answer right now. Your apps keep running, but what you see here may be old. It comes back by itself.</span>
          <Button size="sm" variant="ghost" onClick={retry}>Try now</Button>
        </div>
      )}
    </div>
  )
}

// Broken catches an error while drawing, so that it takes one page and not
// the whole window. Another page, as at says, is a new chance.
export class Broken extends Component<{ at?: string; children: ReactNode }, { failed: boolean; at?: string }> {
  state: { failed: boolean; at?: string } = { failed: false, at: this.props.at }
  static getDerivedStateFromError() {
    return { failed: true }
  }
  static getDerivedStateFromProps(props: { at?: string }, state: { failed: boolean; at?: string }) {
    return props.at === state.at ? null : { failed: false, at: props.at }
  }
  render() {
    if (!this.state.failed) return this.props.children
    const what = (
      <div role="alert" className="space-y-4">
        <div>
          <h1 className="text-lg font-semibold text-zinc-100">This page could not be shown</h1>
          <p className="mt-1.5 text-sm text-zinc-400">Something in the dashboard went wrong, or DokForge was updated while this page was open. Your apps are not affected.</p>
        </div>
        <Button variant="accent" onClick={() => window.location.reload()}>Reload</Button>
      </div>
    )
    return this.props.at === undefined ? <Middle>{what}</Middle> : <div className="max-w-xl p-10">{what}</div>
  }
}

type Leave = { lost: string[]; go: () => void }

// Leaving asks before a page is left with something typed and not saved.
export function Leaving() {
  const [ask, setAsk] = useState<Leave>()
  useEffect(() => {
    const on = (e: Event) => setAsk((e as CustomEvent<Leave>).detail)
    window.addEventListener('dokforge:leaving', on)
    return () => window.removeEventListener('dokforge:leaving', on)
  }, [])
  if (!ask) return null
  const stay = () => setAsk(undefined)
  return (
    <Modal title="Leave without saving?" onClose={stay}>
      <p className="text-sm leading-relaxed text-zinc-400">You will lose {ask.lost.join(', and ')}.</p>
      <div className="mt-6 flex justify-end gap-2">
        <Button variant="danger" onClick={() => { stay(); ask.go() }}>Leave</Button>
        <Button variant="accent" onClick={stay} data-autofocus>Stay</Button>
      </div>
    </Modal>
  )
}
