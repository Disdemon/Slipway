import { useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { api, type NewLogin, type Service, type Upgrade } from '../api'
import { useResource } from '../live'
import { Link, servicePath } from '../router'
import { Button, Code, Confirm, CopyButton, ErrorNote, Field, Icon, Input, Loading, Modal, Pill, Section, StatusDot, Time, duration, toast } from '../ui'
import { drillNouns, engines } from '../engines'
import { point, sentence, useRun } from './SecondCopy'

// Looking after a database: its passwords and logins, moving it to a newer
// version, and its connection pool (ADR-119).

type Props = { s: Service; onChanged: () => void }

const labelOf = (s: Service) => engines.find((e) => e.id === s.database!.engine)?.label ?? s.database!.engine
const and = (list: string[]) => list.length < 2 ? list.join('') : `${list.slice(0, -1).join(', ')} and ${list[list.length - 1]}`
const Row = ({ children }: { children: ReactNode }) => <li className="flex min-h-13 flex-wrap items-center gap-x-3 gap-y-1.5 px-4 py-2.5 text-sm">{children}</li>

/* Passwords and logins */

export function LoginsSection({ s, onChanged }: Props) {
  const { project, environment: env, name } = s
  const logins = useResource(['db-logins', project, env, name], () => api.dbLogins(project, env, name))
  const [dialog, setDialog] = useState<'password' | 'add' | ''>('')
  const [removing, setRemoving] = useState('')
  const user = ['POSTGRES_USER', 'MYSQL_USER', 'MARIADB_USER', 'MONGO_INITDB_ROOT_USERNAME'].map((k) => s.spec.env?.[k]).find(Boolean)
  const cannot = logins.data?.cannot
  return (
    <Section title="Logins" actions={!cannot && <Button size="sm" disabled={!logins.data} onClick={() => setDialog('add')}><Icon name="plus" className="size-3.5" /> Add a look-only login</Button>}>
      <ul className="divide-y divide-line rounded-xl border border-line">
        <Row>
          <Icon name="key" className="size-4 text-zinc-500" />
          <span className="min-w-0 flex-1">
            <span className="font-medium text-zinc-100">{user ? <span className="font-mono">{user}</span> : 'The password'}</span>
            <span className="block text-xs text-zinc-500">Your apps sign in with it. {s.password_changed_at ? <>Password changed <Time iso={s.password_changed_at} />.</> : 'Its password was never changed.'}</span>
          </span>
          <Button size="sm" onClick={() => setDialog('password')}>Change password</Button>
        </Row>
        {logins.data?.logins.map((l) => (
          <Row key={l.name}>
            <Icon name={l.look_only ? 'eye' : 'user'} className="size-4 text-zinc-500" />
            <span className="min-w-0 flex-1">
              <span className="break-all font-mono text-zinc-100">{l.name}</span>
              <span className="block text-xs text-zinc-500">{l.look_only ? 'Sees all the data, changes nothing.' : 'Not made by DokForge, which leaves it alone.'}</span>
            </span>
            {l.look_only && <Button size="sm" variant="ghost" aria-label={`Remove ${l.name}`} onClick={() => setRemoving(l.name)}>Remove</Button>}
          </Row>
        ))}
      </ul>
      {logins.error && !logins.data && <p className="mt-2 text-xs text-zinc-500">Other logins cannot be listed now: {sentence(logins.error)}</p>}
      {cannot ? <p className="mt-2 text-xs text-zinc-500">{cannot}</p>
        : logins.data && !logins.data.logins.length && <p className="mt-2 text-xs text-zinc-500">Give a colleague or a reporting tool a login of its own, so that nothing can be changed by mistake.</p>}
      {dialog === 'password' && <PasswordDialog s={s} onClose={() => setDialog('')} onChanged={onChanged} />}
      {dialog === 'add' && <AddLogin s={s} onClose={() => setDialog('')} onAdded={logins.reload} />}
      {removing && (
        <Confirm title={`Remove ${removing}?`} danger confirm="Remove the login" body={<>Whoever uses <Code>{removing}</Code> is signed out and cannot sign in again. The data stays as it is.</>}
          onConfirm={async () => { await api.removeDbLogin(project, env, name, removing); logins.reload() }} onClose={() => setRemoving('')} />
      )}
    </Section>
  )
}

function PasswordDialog({ s, onClose, onChanged }: Props & { onClose: () => void }) {
  const { project, environment: env, name } = s
  const use = useResource(['db-password', project, env, name], () => api.dbPasswordUse(project, env, name))
  const { busy, error, run } = useRun(() => api.changeDbPassword(project, env, name), () => { toast(`${name} has a new password`); onChanged(); onClose() })
  const { services = [], typed = [] } = use.data ?? {}
  return (
    <Modal title={`Change the password of ${name}?`} onClose={onClose}>
      <div className="space-y-4">
        <ul className="space-y-2 text-sm leading-relaxed text-zinc-400">
          {point('key', <>DokForge makes up a new one and sets it in the database and in its variables.</>)}
          {point('refresh', <><span className="text-zinc-200">{and([name, ...services])} start{services.length ? '' : 's'} again</span> with it. Apps cannot reach the database for a moment.</>)}
          {point('user', <>Anything outside DokForge that uses the old one, such as a tool on your computer, needs the new one. Find it on the Variables tab.{s.database!.engine !== 'redis' && ' Look-only logins keep theirs.'}</>)}
        </ul>
        {typed.length > 0 && (
          <div className="rounded-xl border border-amber-500/25 bg-amber-400/5 px-4 py-3 text-sm text-amber-200">
            <p className="font-medium">{and(typed)} {typed.length > 1 ? 'have' : 'has'} the password typed in, and will not get the new one.</p>
            <p className="mt-0.5 text-xs">Connect {typed.length > 1 ? 'them' : 'it'} with the variable under Connect first. Then the password follows by itself, this time and every time.</p>
          </div>
        )}
        {(error || use.error) && <ErrorNote>{sentence(error || use.error)}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" busy={busy} disabled={!use.data} onClick={run}>{typed.length ? 'Change it anyway' : 'Change password'}</Button>
        </div>
      </div>
    </Modal>
  )
}

function AddLogin({ s, onClose, onAdded }: { s: Service; onClose: () => void; onAdded: () => void }) {
  const [who, setWho] = useState('')
  const [made, setMade] = useState<NewLogin | null>(null)
  const { busy, error, run } = useRun(async () => setMade(await api.addDbLogin(s.project, s.environment, s.name, who.trim())), onAdded)
  if (made) {
    return (
      <Modal keep title={`${made.name} can sign in`} onClose={onClose}>
        <div className="space-y-4">
          <p className="text-sm text-zinc-400">Copy the address now. It has the password in it, and DokForge does not show it again. If it gets lost, remove the login and add it anew.</p>
          {([['From outside', made.public_url], [`From services in ${s.environment}`, made.url]] as const).map(([label, url]) => url && (
            <div key={label}>
              <div className="flex items-center justify-between gap-2 text-xs font-medium text-zinc-300">{label}<CopyButton text={url} /></div>
              <div className="mt-1 break-all rounded-lg bg-raised px-3 py-2 font-mono text-xs text-zinc-200">{url}</div>
            </div>
          ))}
          {!made.public_url && <p className="text-xs text-zinc-500">This address works only between services. For a tool on a computer, an Admin opens Public access on this tab: it shows an outside address, in which you put this name and password.</p>}
          <div className="flex justify-end"><Button variant="accent" onClick={onClose}>I saved it</Button></div>
        </div>
      </Modal>
    )
  }
  return (
    <Modal title={`Add a look-only login to ${s.name}`} onClose={onClose}>
      <form className="space-y-4" onSubmit={(e: FormEvent) => { e.preventDefault(); void run() }}>
        <Field label="Who or what is it for?" hint="Letters and digits, such as anna or metabase."><Input value={who} onChange={(e) => setWho(e.target.value)} autoComplete="off" spellCheck={false} required /></Field>
        <p className="text-sm text-zinc-400">It sees all the data in {s.name}, also what is added later, and can change nothing. Whoever has it sees personal data too.</p>
        {error && <ErrorNote>{sentence(error)}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy} disabled={!who.trim()}>Add the login</Button>
        </div>
      </form>
    </Modal>
  )
}

/* Moving to a newer version */

const active = (u?: Upgrade) => !!u && !['succeeded', 'failed', 'returned'].includes(u.status)
// pause is how long the database takes no writes during a move.
const pause = (u: Upgrade) => (u.copying_at && u.copied_at ? duration(u.copying_at, new Date(Math.max(Date.parse(u.copied_at), Date.parse(u.copying_at) + 1000)).toISOString()) : '')

export function VersionSection({ s, onChanged }: Props) {
  const { project, environment: env, name } = s
  const list = s.upgrades ?? []
  const last = list[list.length - 1]
  const moved = [...list].reverse().find((u) => !u.practice)
  const running = active(last)
  const deleting = moved?.cleanup === 'deleting'
  const current = s.database!.version ?? ''
  const choice = useResource(['db-upgrade', project, env, name, current, last?.number, last?.status, s.deploy?.status], () => api.dbUpgradeChoice(project, env, name), { keep: 4 })
  const [picked, setPicked] = useState('')
  const [dialog, setDialog] = useState<'practise' | 'move' | 'back' | 'clean' | 'cancel' | ''>('')
  // Its steps come without an event for the page.
  useEffect(() => {
    if (!running && !deleting) return
    const t = window.setInterval(() => { if (!document.hidden) onChanged() }, 2500)
    return () => window.clearInterval(t)
  }, [running, deleting]) // eslint-disable-line react-hooks/exhaustive-deps

  const label = labelOf(s)
  const { versions = [], practised = [], cannot } = choice.data ?? {}
  const to = versions.includes(picked) ? picked : versions.find((v) => practised.includes(v)) ?? versions[0] ?? ''
  const ready = practised.includes(to)
  const [objects, rows] = drillNouns[s.database!.engine]
  const practice = ready ? [...list].reverse().find((u) => u.practice && u.status === 'succeeded' && u.to === to) : undefined
  const kept = moved?.cleanup === 'kept' && !running ? moved : undefined
  const old = kept?.status === 'returned' ? kept.to : kept?.from
  const started = () => { setDialog(''); onChanged() }

  return (
    <Section title="New version" hint={`runs ${label} ${current}`} actions={running && (last!.status === 'starting' || last!.status === 'copying') && (
      <Button size="sm" variant="ghost" onClick={() => setDialog('cancel')}>Cancel {last!.practice ? 'the practice' : 'the move'}</Button>
    )}>
      <div className="space-y-3">
        {running && <Steps u={last!} label={label} />}
        {!running && last?.status === 'failed' && (
          <div role="status" className="rounded-xl border border-amber-500/25 bg-amber-500/10 px-4 py-3 text-sm text-amber-200 [overflow-wrap:anywhere]">
            <p className="font-medium">{last.practice ? `The practice with version ${last.to} did not work. Nothing changed.` : `The move to version ${last.to} did not work. ${name} runs version ${last.from}, as before.`}</p>
            <p className="mt-0.5 text-xs">{sentence(last.message)}</p>
          </div>
        )}
        {kept && (
          <div role="status" className="rounded-xl border border-emerald-500/25 bg-emerald-500/10 px-4 py-3 text-sm">
            <p className="flex items-baseline gap-2 font-medium text-emerald-300"><StatusDot tone="ok" />{name} runs version {current} since <Time iso={kept.finished_at} /></p>
            <p className="mt-0.5 pl-4 text-xs text-zinc-400">
              {kept.status === 'succeeded' && pause(kept) && `Saving was paused for ${pause(kept)}. `}
              The data of version {old} is still on the server{kept.status === 'succeeded' ? ', in case something is wrong. Delete it once all is well.' : ', with what was written while it ran.'}
            </p>
            {kept.away && kept.status === 'succeeded' && <p className="mt-1 pl-4 text-xs text-zinc-400">That data is on the server {name} ran on then. To go back to {kept.from}, move {name} there first.</p>}
            {kept.cleanup_error && <p className="mt-1 pl-4 text-xs text-amber-300">{sentence(kept.cleanup_error)}</p>}
            <div className="mt-2.5 flex flex-wrap gap-2 pl-4">
              {kept.status === 'succeeded' && !kept.away && <Button size="sm" onClick={() => setDialog('back')}><Icon name="undo" className="size-3.5" /> Go back to {kept.from}</Button>}
              <Button size="sm" variant="ghost" onClick={() => setDialog('clean')}>Delete the old data</Button>
            </div>
          </div>
        )}
        {deleting && <p className="text-xs text-zinc-500">The data of the other version is being deleted.</p>}
        {!running && (choice.error && !choice.data ? <ErrorNote>{sentence(choice.error)}</ErrorNote>
          : !choice.data ? <Loading />
            : cannot ? <p className="rounded-xl border border-line px-4 py-3 text-sm text-zinc-400">{sentence(cannot[0].toUpperCase() + cannot.slice(1))}</p>
              : !versions.length && kept ? null : !versions.length ? <p className="rounded-xl border border-line px-4 py-3 text-sm text-zinc-400">Docker Hub shows no newer version.</p>
                : (
                  <div className="rounded-xl border border-line px-4 py-3">
                    <div className="flex flex-wrap items-end gap-3">
                      <div className="w-44">
                        <Field label="Move to">
                          <select value={to} onChange={(e) => setPicked(e.target.value)} className="h-9 w-full rounded-lg border border-line bg-raised px-2.5 text-sm text-zinc-100 outline-none focus:border-accent">
                            {versions.map((v) => <option key={v} value={v}>{label} {v}</option>)}
                          </select>
                        </Field>
                      </div>
                      <Button variant={ready ? 'accent' : 'secondary'} onClick={() => setDialog(ready ? 'move' : 'practise')}>{ready ? `Move to ${to}` : 'Practise the move'}</Button>
                      {ready && <Button variant="ghost" onClick={() => setDialog('practise')}>Practise again</Button>}
                    </div>
                    {practice ? (
                      <p className="mt-3 flex items-baseline gap-2 text-sm text-zinc-300"><StatusDot tone="ok" /><span>The practice worked <Time iso={practice.finished_at} />. Copying {practice.objects?.toLocaleString() ?? 0} {objects} with {practice.rows?.toLocaleString() ?? 0} {rows} took {pause(practice)}, so expect about that long without saving.</span></p>
                    ) : <p className="mt-3 text-sm text-zinc-400">First comes a practice: the data is copied into the newer version and thrown away again, while {name} runs as always. It shows whether the move works, and how long it takes.</p>}
                  </div>
                ))}
      </div>
      {dialog === 'practise' && (
        <Confirm title={`Practise moving ${name} to version ${to}?`} confirm="Practise the move"
          body={<>Version {to} starts beside {name} and gets a copy of all the data. Then it goes away again. {name} runs as always, though a large one may be a little slower meanwhile.</>}
          onConfirm={async () => { await api.upgradeDb(project, env, name, to, true); started() }} onClose={() => setDialog('')} />
      )}
      {dialog === 'move' && (
        <MoveDialog s={s} to={to} wait={practice ? pause(practice) : ''} onClose={() => setDialog('')} onStarted={started} />
      )}
      {dialog === 'cancel' && last && (
        <Confirm title={`Cancel ${last.practice ? 'the practice' : 'the move'}?`} confirm={last.practice ? 'Cancel the practice' : 'Cancel the move'}
          body={<>{name} stays on version {last.from} with all its data{last.practice ? '' : ', and takes writes again'}. The copy so far is deleted.</>}
          onConfirm={async () => { await api.cancelDbUpgrade(project, env, name); started() }} onClose={() => setDialog('')} />
      )}
      {dialog === 'back' && kept && (
        <Confirm title={`Go back to version ${kept.from}?`} danger confirm={`Go back to ${kept.from}`}
          body={<><p><span className="text-zinc-200">What was written since <Time iso={kept.copying_at} /> is not in it.</span> The data of version {kept.from} is as it was when the move began.</p><p className="mt-2">{name} starts again, and the data of version {kept.to} stays on the server until you delete it.</p></>}
          onConfirm={async () => { await api.upgradeDbBack(project, env, name); started() }} onClose={() => setDialog('')} />
      )}
      {dialog === 'clean' && kept && (
        <Confirm title={`Delete the data of version ${old}?`} danger confirm="Delete the old data"
          body={<>{name} keeps running on version {current}. After this there is no way back to the data of version {old}, other than a backup.</>}
          onConfirm={async () => { await api.cleanDbUpgrade(project, env, name); started() }} onClose={() => setDialog('')} />
      )}
    </Section>
  )
}

function Steps({ u, label }: { u: Upgrade; label: string }) {
  const back = u.status === 'returning' || u.status === 'undoing'
  const steps: [string, string, string][] = u.status === 'returning' ? [['returning', `Going back to version ${u.from}`, 'Apps wait for a moment.']]
    : u.status === 'undoing' ? [['undoing', 'Undoing it', sentence(u.message)]]
      : [
        ['starting', `${label} ${u.to} starts beside it`, 'The database runs as always.'],
        ['copying', u.practice ? 'The data is copied and counted' : 'The data is copied and compared', u.practice ? 'The database runs as always.' : 'Apps can read, but not save.'],
        ...(u.practice ? [] : [['switching', `The database starts again on ${u.to}`, 'Apps wait for a moment.'] as [string, string, string]]),
      ]
  const at = steps.findIndex(([id]) => id === u.status)
  return (
    <div className="rounded-xl border border-sky-500/25 bg-sky-500/5 px-4 py-3 text-sm" role="status">
      {!back && <p className="mb-2.5 font-medium text-zinc-100">{u.practice ? `Practising the move from ${u.from} to ${u.to}` : `Moving from ${u.from} to ${u.to}`}</p>}
      <ol className="space-y-2.5">
        {steps.map(([id, title, about], i) => (
          <li key={id} className="flex gap-2.5" aria-current={i === at ? 'step' : undefined}>
            <span className="flex h-5 w-4 shrink-0 items-center justify-center">{i < at ? <Icon name="check" className="size-3.5 text-emerald-300" /> : <StatusDot tone={i === at ? 'busy' : 'idle'} />}</span>
            <span className="min-w-0">
              <span className={i === at ? 'text-zinc-100' : 'text-zinc-400'}>{title}</span>
              {i === at && <span className="block text-xs text-zinc-400 [overflow-wrap:anywhere]">{about}{id === 'copying' && u.copying_at && <> Since <Time iso={u.copying_at} />.</>}</span>}
            </span>
          </li>
        ))}
      </ol>
      <p className="mt-2.5 text-xs text-zinc-500">You can leave this page.</p>
    </div>
  )
}

function MoveDialog({ s, to, wait, onClose, onStarted }: { s: Service; to: string; wait: string; onClose: () => void; onStarted: () => void }) {
  const { busy, error, run } = useRun(() => api.upgradeDb(s.project, s.environment, s.name, to, false), onStarted)
  return (
    <Modal title={`Move ${s.name} to version ${to}?`} onClose={onClose}>
      <div className="space-y-4">
        <ul className="space-y-2 text-sm leading-relaxed text-zinc-400">
          {point('clock', <><span className="text-zinc-200">Apps can read but not save for about {wait || 'as long as the practice took'}.</span> Then the database starts again, and for a moment nothing loads. Pick a quiet time.</>)}
          {point('check', 'DokForge switches only once it has checked that all the data arrived. If anything is wrong, everything stays as it is.')}
          {point('undo', <>The data of version {s.database!.version} stays on the server until you delete it. You can go back to it, without what was saved since the move.</>)}
          {point('key', 'The address, passwords and look-only logins stay the same.')}
          {s.pitr && point('disk', 'Point-in-time recovery starts afresh. Moments before the move cannot be restored any more; backups can.')}
        </ul>
        {!s.database!.backup && <p className="text-xs text-amber-300">{s.name} has no backup schedule. Make a backup below first.</p>}
        {error && <ErrorNote>{sentence(error)}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" busy={busy} onClick={run}>Move to {to}</Button>
        </div>
      </div>
    </Modal>
  )
}

/* Connection pool */

export function PoolSection({ s, siblings, onChanged }: Props & { siblings: Service[] }) {
  const { project, environment: env, name } = s
  const pool = useResource(['db-pool', project, env, name], () => api.dbPool(project, env, name))
  const [dialog, setDialog] = useState<'on' | 'off' | ''>('')
  const [switching, setSwitching] = useState('')
  const [error, setError] = useState('')
  const d = pool.data
  const waits = (app: string) => !!siblings.find((x) => x.name === app)?.review_changes
  const done = () => { pool.reload(); onChanged() }
  const useIt = async (app: string) => {
    setSwitching(app)
    setError('')
    try {
      await api.setDbPool(project, env, name, [app])
      toast(waits(app) ? 'Saved, not deployed yet' : `${app} uses the pool`)
      done()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setSwitching('')
    }
  }
  return (
    <Section title="Connection pool" hint={d ? (d.on ? 'PgBouncer' : 'off') : undefined} actions={d?.on && <Button size="sm" variant="ghost" onClick={() => setDialog('off')}>Turn off the pool</Button>}>
      {pool.error && !d ? <ErrorNote>{sentence(pool.error)}</ErrorNote> : !d ? <Loading /> : !d.on ? (
        <div className="flex items-start justify-between gap-x-4 gap-y-3 rounded-xl border border-line px-4 py-3 text-sm max-sm:flex-col">
          <p className="min-w-0 text-zinc-400">Many apps and replicas share a few connections to {name}. Turn it on when you see “too many clients” in an app’s log, or before you run many replicas.</p>
          <Button size="sm" className="shrink-0" onClick={() => setDialog('on')}>Turn on the pool</Button>
        </div>
      ) : (
        <ul className="divide-y divide-line rounded-xl border border-line">
          <Row>
            <Icon name="layers" className="size-4 text-accent-strong" />
            <span className="min-w-0 flex-1"><Link to={servicePath(project, env, d.pool)} className="font-medium text-zinc-100 hover:underline">{d.pool}</Link>
              <span className="block text-xs text-zinc-500">Apps can open 1,000 connections, which share 20 to {name}.</span></span>
          </Row>
          {d.apps.map((a) => (
            <Row key={a.name}>
              <Icon name="box" className="size-4 text-zinc-500" />
              <span className="min-w-0 flex-1 text-zinc-200">{a.name}</span>
              {a.pooled ? <Pill tone="ok">Uses the pool</Pill> : a.waits ? <Pill tone="warn">Uses it once you deploy</Pill> : <Button size="sm" busy={switching === a.name} disabled={!!switching} aria-label={`Have ${a.name} use the pool`} onClick={() => useIt(a.name)}>Use the pool</Button>}
            </Row>
          ))}
        </ul>
      )}
      {error && <div className="mt-3"><ErrorNote>{sentence(error)}</ErrorNote></div>}
      {dialog === 'on' && d && <PoolDialog s={s} pool={d.pool} apps={d.apps.map((a) => a.name)} waits={waits} onClose={() => setDialog('')} onDone={done} />}
      {dialog === 'off' && d && (
        <Confirm title={`Turn off the pool of ${name}?`} confirm="Turn off the pool"
          body={d.apps.some((a) => a.pooled) ? <>{and(d.apps.filter((a) => a.pooled).map((a) => a.name))} connect to {name} itself again, and start again for that. Then {d.pool} is removed.</> : <>Nothing uses it. {d.pool} is removed.</>}
          onConfirm={async () => { await api.removeDbPool(project, env, name); done() }} onClose={() => setDialog('')} />
      )}
    </Section>
  )
}

function PoolDialog({ s, pool, apps, waits, onClose, onDone }: { s: Service; pool: string; apps: string[]; waits: (app: string) => boolean; onClose: () => void; onDone: () => void }) {
  const [chosen, setChosen] = useState(apps)
  const review = apps.some(waits) || s.review_changes
  const { busy, error, run } = useRun(() => api.setDbPool(s.project, s.environment, s.name, chosen), () => { toast(review ? 'Saved, not deployed yet' : `${pool} starts`); onDone(); onClose() })
  return (
    <Modal title={`Turn on a connection pool for ${s.name}`} onClose={onClose}>
      <div className="space-y-4">
        <p className="text-sm text-zinc-400">DokForge adds PgBouncer as the service <Code>{pool}</Code>. {s.name} itself does not start again.</p>
        {apps.length > 0 ? (
          <fieldset>
            <legend className="text-xs font-medium text-zinc-300">Use it for</legend>
            <div className="mt-2 space-y-2">
              {apps.map((a) => (
                <label key={a} className="flex cursor-pointer items-center gap-2.5 text-sm text-zinc-200">
                  <input type="checkbox" checked={chosen.includes(a)} onChange={(e) => setChosen(e.target.checked ? [...chosen, a] : chosen.filter((x) => x !== a))} />{a}
                </label>
              ))}
            </div>
            <p className="mt-2 text-xs text-zinc-500">{review ? 'Nothing changes for them until you review and deploy.' : 'They get the pool’s address and deploy again.'}</p>
          </fieldset>
        ) : <p className="text-sm text-zinc-400">No service uses {s.name} through its variable yet. Connect one first, then have it use the pool here.</p>}
        <p className="text-xs leading-relaxed text-zinc-500">Web apps that only read and save data can use it as they are. What keeps one connection for itself does not work through it: LISTEN and NOTIFY, session settings and locks, and some tools that change tables. Untick an app that needs these. Turning the pool off puts everything back.</p>
        {error && <ErrorNote>{sentence(error)}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" busy={busy} onClick={run}>Turn on the pool</Button>
        </div>
      </div>
    </Modal>
  )
}
