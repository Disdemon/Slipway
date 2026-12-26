import { useMemo, type CSSProperties, type ReactNode } from 'react'
import { api, type EnvLinks, type MetricsRange, type Service, type ServiceLink } from '../api'
import { bytes } from '../charts'
import { useResource } from '../live'
import { ServiceTile } from '../logos'
import { navigate, Link, servicePath } from '../router'
import { number, over } from './Traffic'

// What apps send each other over their private network, on the map and in an
// app's Metrics tab. See docs/adr/0102-traffic-between-apps.md.

// Flow is a link as it is now: bytes and new connections a minute.
export type Flow = { from: string; to: string; sent: number; received: number; opened: number }

// useFlows asks for an environment's links every half minute, over the last
// five minutes that have arrived.
export function useFlows(project: string, env: string, tick: number): Flow[] {
  const res = useResource<EnvLinks | undefined>(['env-links', project, env, '1h'], () => api.envLinks(project, env, '1h').catch(() => undefined), { again: tick })
  return useMemo(() => {
    const d = res.data
    if (!d) return []
    const late = Math.ceil(120 / d.step_seconds), span = Math.max(1, Math.round(300 / d.step_seconds))
    return d.links.flatMap((l) => {
      const now = l.counts.slice(-(late + span), -late).reduce((a, b) => a + b, 0) / ((span * d.step_seconds) / 60)
      if (now < 1) return []
      // The hour says which way it goes, these minutes how much.
      const all = l.sent + l.received
      return [{ from: l.from, to: l.to, sent: (now * l.sent) / all, received: (now * l.received) / all, opened: l.opened / 60 }]
    })
  }, [res.data])
}

export const perMinute = (n: number) => `${bytes(n)}/min`

// Flowing is a line of the map that has traffic: dashes that run from the app
// that calls to the one that answers, faster for more.
export function Flowing({ d, back, flow, lit }: { d: string; back: boolean; flow: Flow; lit: boolean }) {
  // From 3 seconds for a KiB a minute to half a second for a GiB.
  const seconds = Math.min(3, Math.max(0.5, 3 - 0.42 * Math.log10(Math.max(1, (flow.sent + flow.received) / 1024))))
  return (
    <path d={d} fill="none" strokeWidth={lit ? 2 : 1.5} strokeDasharray="4 4" className={`flow-in ${lit ? 'stroke-accent-strong' : 'stroke-accent'}`}
      style={{ '--flow': `${seconds}s`, animationDirection: back ? 'reverse' : undefined } as CSSProperties} />
  )
}

export const flowText = (f: Flow) =>
  `${f.from} sends ${f.to} ${perMinute(f.sent)} and gets ${perMinute(f.received)} back`

const Amount = ({ children }: { children: ReactNode }) => <td className="whitespace-nowrap px-3 py-2 text-right text-zinc-300">{children}</td>

// Between lists the apps one talks to and those that talk to it.
export function Between({ s, services, range, fresh }: { s: Service; services: Service[]; range: MetricsRange; fresh: unknown }) {
  const res = useResource(['env-links', s.project, s.environment, range], () => api.envLinks(s.project, s.environment, range), { again: fresh })
  const d = res.data
  const mine = useMemo(() => (d?.links ?? []).filter((l) => l.from === s.name || l.to === s.name), [d, s.name])
  const uncounted = d?.uncounted ?? []
  // Alone, with nothing to say.
  if (!d || (!mine.length && services.length < 2)) return null
  const most = Math.max(1, ...mine.map((l) => l.sent + l.received))
  const row = (l: ServiceLink) => {
    const calls = l.from === s.name
    const name = calls ? l.to : l.from
    const other = services.find((x) => x.name === name)
    const to = servicePath(s.project, s.environment, name, 'metrics')
    return (
      <tr key={`${l.from}>${l.to}`} className="cursor-pointer hover:bg-hover/60" onClick={() => navigate(to)}>
        <td className="relative px-4 py-2">
          <span className="absolute inset-y-1 left-1 rounded bg-(--chart-1)/10" style={{ width: `calc(${(100 * (l.sent + l.received)) / most}% - 8px)` }} />
          <Link to={to} className="relative flex min-w-0 items-center gap-2.5">
            {other && <ServiceTile service={other} size="sm" />}
            <span className="min-w-0"><span className="block truncate text-zinc-200">{name}</span><span className="block truncate text-xs text-zinc-500">{calls ? `${s.name} calls it` : `calls ${s.name}`}</span></span>
          </Link>
        </td>
        <Amount>{bytes(calls ? l.sent : l.received)}</Amount>
        <Amount>{bytes(calls ? l.received : l.sent)}</Amount>
        <td className="whitespace-nowrap px-4 py-2 text-right text-zinc-400 max-sm:hidden">{l.guessed ? <span title="No new connection was needed: they are kept open and used again.">kept open</span> : number(l.opened)}</td>
      </tr>
    )
  }
  return (
    <section className="overflow-hidden rounded-xl border border-line bg-panel">
      <h3 className="px-4 py-3 text-sm font-medium text-zinc-200">{s.name} and other apps, {over[range]}</h3>
      {mine.length === 0 ? <p className="border-t border-line px-4 py-6 text-center text-sm text-zinc-500">{uncounted.length ? 'Nothing was counted.' : `${s.name} and the other apps here sent each other nothing.`}</p> : (
        <table className="w-full table-fixed text-left text-sm">
          <thead className="border-t border-line text-xs text-zinc-500">
            <tr>
              <th scope="col" className="px-4 py-2 font-medium">App</th>
              <th scope="col" className="w-28 px-3 py-2 text-right font-medium max-sm:w-20">Sent</th>
              <th scope="col" className="w-28 px-3 py-2 text-right font-medium max-sm:w-24">Received</th>
              <th scope="col" className="w-32 px-4 py-2 text-right font-medium max-sm:hidden">Connections</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-line border-t border-line tabular-nums">{mine.map(row)}</tbody>
        </table>
      )}
      {uncounted.length > 0 && (
        <div className="space-y-1 border-t border-line px-4 py-2 text-xs text-zinc-500">
          {uncounted.map((u) => <p key={u.server}>What apps on {u.server} send is not counted: {u.error}.</p>)}
        </div>
      )}
    </section>
  )
}
