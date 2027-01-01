import { useState, type FormEvent } from 'react'
import { api, PRODUCTION, type Backup, type BackupSchedule, type DrillSchedule, type Engine, type LeftDatabase, type Service, type VolumeBackup } from '../api'
import { dayClock, exact } from '../clock'
import { Contents } from '../Contents'
import { isStorage, references, useCluster } from '../cluster'
import { EngineMark, ServiceTile } from '../logos'
import { useResource } from '../live'
import { useTyped } from '../typed'
import { copied, SecondCopySection } from './SecondCopy'
import { useCan } from '../me'
import { Link, navigate, servicePath } from '../router'
import { Button, Card, Code, Confirm, CopyButton, ErrorNote, Field, Icon, Input, Modal, Pill, Status, StatusDot, Time, duration, toast, type Tone, Loading, Switch, Section } from '../ui'
import { CopyDialog, CopyNote, useCopy } from './CopyData'
import { LoginsSection, PoolSection, VersionSection } from './DatabaseCare'

// Databases Slipway runs: see docs/adr/0012-databases.md.

export const engines: { id: Engine; label: string; blurb: string; version: string; name: string }[] = [
  { id: 'postgres', label: 'PostgreSQL', blurb: 'The default for most apps', version: '17', name: 'postgres' },
  { id: 'mysql', label: 'MySQL', blurb: 'For apps that expect MySQL', version: '8.4', name: 'mysql' },
  { id: 'mariadb', label: 'MariaDB', blurb: 'The open MySQL, for WordPress and PHP apps', version: '11.8', name: 'mariadb' },
  { id: 'mongodb', label: 'MongoDB', blurb: 'Documents; transactions work', version: '8.0', name: 'mongo' },
  { id: 'redis', label: 'Redis', blurb: 'Cache, queues and sessions', version: '7.4', name: 'redis' },
  { id: 'garage', label: 'File storage', blurb: 'Uploads and pictures, S3-compatible', version: '2.6.0', name: 'files' },
]

export const schedules: { id: BackupSchedule; label: string }[] = [
  { id: '', label: 'Only when asked' },
  { id: 'hourly', label: 'Every hour' },
  { id: 'daily', label: 'Every day' },
  { id: 'weekly', label: 'Every week' },
]

const nameRe = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

// urlVar is the variable other services connect with.
export const urlVar = (e?: Engine) => (e === 'redis' ? 'REDIS_URL' : e === 'mongodb' ? 'MONGO_URL' : e === 'garage' ? 'AWS_ENDPOINT_URL_S3' : 'DATABASE_URL')

// connectVars are all the variables other services connect with: a database's
// address has everything in it, and S3 libraries read these by themselves.
export const connectVars = (e?: Engine) => (e === 'garage' ? ['AWS_ENDPOINT_URL_S3', 'AWS_ACCESS_KEY_ID', 'AWS_SECRET_ACCESS_KEY', 'AWS_REGION', 'S3_BUCKET'] : [urlVar(e)])

// whatOf names an engine in a sentence.
export const whatOf = (e: Engine) => (e === 'garage' ? 'file storage' : `${engines.find((x) => x.id === e)?.label ?? e} database`)

export function Select<T extends string>({ value, onChange, options, label }: { label?: string; value: T; onChange: (v: T) => void; options: { id: T; label: string }[] }) {
  return (
    <select aria-label={label} value={value} onChange={(e) => onChange(e.target.value as T)}
      className="h-9 w-full rounded-lg border border-line bg-raised px-2.5 text-sm text-zinc-100 outline-none focus:border-accent">
      {options.map((o) => <option key={o.id} value={o.id}>{o.label}</option>)}
    </select>
  )
}

export function CreateDatabase({ initial = 'postgres', project, env, taken, onBack, onClose, onCreated }: {
  initial?: Engine
  project: string
  env: string
  taken: string[]
  onBack?: () => void
  onClose: () => void
  onCreated: (name: string) => void
}) {
  const [engine, setEngine] = useState<Engine>(initial)
  const [name, setName] = useState(engines.find((x) => x.id === initial)!.name)
  const [named, setNamed] = useState(false)
  const [version, setVersion] = useState('')
  const [backup, setBackup] = useState<BackupSchedule>(env === PRODUCTION ? 'daily' : '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const storage = useResource(['backup-storage'], api.backupStorage)
  const left = useResource(['left-databases', project, env], () => api.leftDatabases(project, env))
  const e = engines.find((x) => x.id === engine)!

  const pick = (id: Engine) => {
    setEngine(id)
    if (!named) setName(engines.find((x) => x.id === id)!.name)
  }
  const submit = async (ev: FormEvent) => {
    ev.preventDefault()
    setError('')
    if (!nameRe.test(name)) return setError('Give it a name: lowercase letters, digits and dashes.')
    if (taken.includes(name)) return setError(`${env} already has a service called ${name}.`)
    setBusy(true)
    try {
      await api.putService(project, env, name, { new: true, name, database: { engine, version: version.trim() || undefined, backup: backup || undefined } })
      onClose()
      onCreated(name)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  const noStorage = backup && storage.data && !storage.data.configured

  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name={engine === 'garage' ? 'folder' : 'database'} className="size-5 text-zinc-400" />{engine === 'garage' ? 'Create file storage' : 'Create a database'}</span>} onBack={onBack} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        {!!left.data?.length && <LeftDatabases list={left.data} project={project} env={env} taken={taken} onDone={(svc) => { onClose(); onCreated(svc) }} />}
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-3" role="radiogroup" aria-label="Engine">
          {engines.map((x) => (
            <button key={x.id} type="button" role="radio" aria-checked={engine === x.id} onClick={() => pick(x.id)}
              className={`rounded-xl border px-3.5 py-3 text-left transition ${engine === x.id ? 'border-accent bg-accent/10 ring-1 ring-accent/40' : 'border-line bg-raised hover:border-line-strong'}`}>
              <span className="flex items-center gap-2 text-sm font-medium"><EngineMark engine={x.id} className="size-5 shrink-0" />{x.label}</span>
              <span className="mt-1.5 block text-xs text-zinc-500">{x.blurb}</span>
            </button>
          ))}
        </div>
        <div className="grid gap-3 sm:grid-cols-[1fr_8rem]">
          <Field label="Name" hint={engine === 'garage' ? 'Connect an app to it in one click once it is there.' : <>Others in {env} connect with <span className="font-mono text-zinc-400">{'${{'}{name || 'name'}.{urlVar(engine)}{'}}'}</span>.</>}>
            <Input mono value={name} onChange={(ev) => { setNamed(true); setName(ev.target.value.toLowerCase()) }} />
          </Field>
          <Field label="Version"><Input mono value={version} onChange={(ev) => setVersion(ev.target.value)} placeholder={e.version} /></Field>
        </div>
        <Field label="Backups" hint={noStorage
          ? <>Backups need storage first: set an S3 bucket in <Link to="/settings#backups" className="text-zinc-300 underline">Settings</Link>.</>
          : `Backups go to ${storage.data?.bucket ?? 'your S3-compatible bucket'}, the bucket in Settings; the last 7 scheduled ones are kept.`}>
          <Select value={backup} onChange={setBackup} options={schedules} />
        </Field>
        <p className="text-xs leading-relaxed text-zinc-500">
          {engine === 'garage'
            ? 'For the files an app saves, with the S3 libraries it already uses. Slipway makes the first bucket and its keys. The files are on one server: the backups are the only other copy.'
            : 'Slipway makes its user and passwords, keeps its data on a volume of the server it runs on, and checks it is up before it takes connections.'}
          {env !== PRODUCTION && ` A copy of this environment gets its own, empty ${engine === 'garage' ? 'storage' : 'database'}.`}
        </p>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-2">
          <Button type="button" variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy}>Create {engine === 'garage' ? 'file storage' : e.label}</Button>
        </div>
      </form>
    </Modal>
  )
}

// LeftDatabases offers the deleted databases whose data is still on a server.
function LeftDatabases({ list, project, env, taken, onDone }: { list: LeftDatabase[]; project: string; env: string; taken: string[]; onDone: (name: string) => void }) {
  const cluster = useCluster()
  const nodes = cluster.data?.nodes ?? []
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const [on, setOn] = useState<Record<string, string>>({})
  const use = async (d: LeftDatabase) => {
    let name = d.name
    for (let i = 2; taken.includes(name); i++) name = `${d.name.slice(0, 29)}-${i}`
    setBusy(d.id)
    setError('')
    try {
      await api.useLeftDatabase(project, env, d.id, name, d.node_id ? '' : on[d.id])
      onDone(name)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy('')
    }
  }
  return (
    <div className="space-y-2.5 rounded-xl border border-line px-4 py-3 text-sm">
      <p className="text-xs text-zinc-400">{list.length === 1 ? <>You deleted {list[0].name}, but its data is still there.</> : 'You deleted these databases, but their data is still there.'} Bring it back with the same passwords, or make a new, empty one below.</p>
      {list.map((d) => (
        <div key={d.id} className="flex flex-wrap items-center gap-x-3 gap-y-2">
          <EngineMark engine={d.database.engine as Engine} className="size-5 shrink-0" />
          <span className="min-w-0 flex-1 basis-40"><span className="font-medium">{d.name}</span> <span className="text-xs text-zinc-500">{d.database.version}, deleted <Time iso={d.deleted_at} /></span></span>
          {!d.node_id && (
            <select aria-label={`The server with the data of ${d.name}`} value={on[d.id] ?? ''} onChange={(e) => setOn({ ...on, [d.id]: e.target.value })} className="h-8 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-100 outline-none focus:border-accent">
              <option value="">Which server has it?</option>
              {nodes.map((n) => <option key={n.id} value={n.id}>{n.hostname}</option>)}
            </select>
          )}
          <Button type="button" size="sm" busy={busy === d.id} disabled={!!busy || (!d.node_id && !on[d.id])} onClick={() => use(d)}>Bring it back</Button>
        </div>
      ))}
      {error && <ErrorNote>{error}</ErrorNote>}
    </div>
  )
}

// AppLink opens an app's variables, where it is connected to a database.
export function AppLink({ a, add, onConnect }: { a: Service; add?: boolean; onConnect?: () => void }) {
  const cls = 'flex items-center gap-2 rounded-lg border border-line-strong bg-raised py-1 pl-1.5 pr-2.5 text-xs font-medium text-zinc-100 hover:bg-hover'
  if (onConnect) return <button type="button" onClick={onConnect} className={cls}><Icon name="plus" className="mx-0.5 size-3.5 text-zinc-500" />{a.name}</button>
  return (
    <Link to={servicePath(a.project, a.environment, a.name, 'variables')} title={`Open the variables of ${a.name}`} className={cls}>
      {!add && <ServiceTile service={a} size="sm" className="scale-75" />}<span className={add ? 'pl-1' : ''}>{a.name}</span>
      {add && <Icon name="chevron" className="size-3 -rotate-90 text-zinc-500" />}
    </Link>
  )
}

export const statusTone: Record<Backup['status'], Tone> = { queued: 'busy', running: 'busy', succeeded: 'ok', failed: 'bad' }

export function formatSize(n?: number) {
  if (!n) return '—'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let i = 0
  let v = n
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${i === 0 ? v : v.toFixed(1)} ${units[i]}`
}

// DatabaseTab is a database's connection details and backups.
export function DatabaseTab({ s, siblings, onChanged }: { s: Service; siblings: Service[]; onChanged: () => void }) {
  const d = s.database!
  const { project, environment: env, name } = s
  const apps = siblings.filter((a) => !a.database)
  const users = apps.filter((a) => references(a).includes(name))
  const others = apps.filter((a) => !users.includes(a))
  const backups = useResource(['backups', project, env, name], () => api.backups(project, env, name))
  const storage = useResource(['backup-storage'], api.backupStorage)
  const copy = useCopy({ project, env, name })
  const [copying, setCopying] = useState(false)
  const [restore, setRestore] = useState<Backup | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const form = useTyped({ schedule: d.backup ?? '', keep: String(d.keep || 7) })
  const { schedule, keep } = form.now
  const changed = 'schedule' in form.change || (!!schedule && 'keep' in form.change)
  const vars = connectVars(d.engine).map((key) => ({ key, value: `\${{${name}.${key}}}` }))
  const files = isStorage(s)
  const deploy = useCan('developer')
  const admin = useCan('admin')
  const [connect, setConnect] = useState<Service | null>(null)
  // An app that has the variable already chooses another name on its own page.
  const taken = (a: Service) => vars.some(({ key }) => key in (a.spec.env ?? {}) || (a.secret_keys ?? []).includes(key))
  const all = backups.data ?? []
  const list = all.filter((b) => b.kind === 'backup' || b.kind === 'restore')
  const active = list.find((b) => b.status === 'queued' || b.status === 'running')
  const configured = storage.data?.configured

  const run = async (f: () => Promise<unknown>) => {
    setError('')
    setBusy(true)
    try {
      await f()
      backups.reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  const saveSchedule = () => run(async () => {
    await api.changeBackupSchedule(project, env, name, scheduleChange(form))
    onChanged()
  })
  const download = (b: Backup) => run(async () => {
    window.location.href = await api.backupDownload(project, env, name, b.number)
  })

  // A part of the page, which its contents list jumps to.
  const group = 'scroll-mt-14 space-y-6 empty:hidden @3xl:scroll-mt-6'
  const contents: [string, string][] = [['db-connect', 'Connect'], ...(deploy && s.node_id ? [['db-logins', 'Logins'] as [string, string]] : []), ['db-backups', 'Backups'],
    ...(deploy && s.node_id && !s.preview ? [['db-version', 'New version'] as [string, string]] : []), ...(d.engine === 'postgres' && !s.preview ? [['db-copy', 'Second copy'] as [string, string]] : []), ['db-move-in', 'Copy data']]

  return (
    <div className="p-4 pt-0 sm:px-6 @3xl:flex @3xl:gap-8 @3xl:pt-6">
      {!files && <Contents of="rows" label="Parts of this page" groups={contents} />}
      <div className="min-w-0 flex-1 space-y-6 @max-3xl:pt-5">
      {s.restored_from && <RestoredSection s={s} onChanged={onChanged} />}
      <div id="db-connect" className={group}>
      <Section title="Connect" hint={`${files ? 'Garage' : d.engine} ${d.version ?? ''}`}>
        <div className="space-y-3 rounded-xl border border-line p-4">
          {users.length > 0 && (
            <div className="flex flex-wrap items-center gap-2 text-sm">
              <span className="text-zinc-400">Used by</span>
              {users.map((a) => <AppLink key={a.id} a={a} />)}
            </div>
          )}
          {others.length > 0 && (
            <div className="flex flex-wrap items-center gap-2 text-sm">
              <span className="text-zinc-400">{users.length ? 'Connect another' : 'Connect a service'}</span>
              {others.map((a) => <AppLink key={a.id} a={a} onConnect={deploy && !taken(a) ? () => setConnect(a) : undefined} add />)}
            </div>
          )}
          <p className="text-sm text-zinc-400">
            {users.length === 0 ? 'A service you add later is connected on its Variables tab. ' : ''}
            {files ? 'It gets the address, bucket and keys as five variables that S3 libraries know. If they change, Slipway redeploys it.'
              : 'It gets the address and password as a variable. If they change, Slipway redeploys it.'}
          </p>
          <details className="text-xs text-zinc-500">
            <summary className="w-fit cursor-pointer hover:text-zinc-200">Set the {files ? 'variables' : 'variable'} by hand</summary>
            <div className="mt-2 space-y-1 rounded-lg bg-raised px-3 py-2 font-mono text-sm text-zinc-200">
              {vars.map((v) => <div key={v.key} className="[overflow-wrap:anywhere]">{v.key}=<wbr />{v.value}</div>)}
            </div>
            <div className="mt-1.5 flex flex-wrap items-center justify-between gap-2">
              <span>Add {files ? 'them' : 'it'} to the others in the Raw editor of the app’s Variables tab. Slipway puts the real {files ? 'values' : 'value'} in.</span>
              <CopyButton text={vars.map((v) => `${v.key}=${v.value}`).join('\n')} label={files ? 'Copy all' : 'Copy'} />
            </div>
          </details>
          {files ? (
            <p className="text-xs text-zinc-500">
              {s.domains.length === 0
                ? <>Only services in {env} can reach it. For links that a browser opens, <Link to={servicePath(project, env, name, 'domains')} className="text-zinc-300 underline">give it a domain</Link>.</>
                : <>Browsers reach it at <span className="font-mono text-zinc-400">{s.domains[0].host}</span>: make the links with that address, and with “path-style” turned on in the S3 library. Services in {env} reach it privately.</>}
            </p>
          ) : (
            <p className="text-xs text-zinc-500">
              {s.public ? 'Services in ' + env + ' connect privately, without TLS.' : `Only services in ${env} can reach it.`} Its passwords
              are secrets on the Variables tab. To change one, use Change password below: it changes it inside the database too.
            </p>
          )}
        </div>
      </Section>

      {!files && <PublicAccessSection s={s} onChanged={onChanged} />}
      {deploy && s.node_id && d.engine === 'postgres' && !s.preview && <PoolSection s={s} siblings={siblings} onChanged={onChanged} />}
      </div>

      {files ? <VolumeBackupsTab s={s} onChanged={onChanged} inside /> : <>

      <div id="db-logins" className={group}>
        {deploy && s.node_id && <LoginsSection s={s} onChanged={onChanged} />}
      </div>

      <div id="db-backups" className={group}>
        <Section title="Backups" hint={configured ? `to ${storage.data?.bucket}` : undefined} actions={deploy &&
          <Button size="sm" busy={busy && !restore} disabled={!configured || !!active || !s.node_id} onClick={() => run(() => api.backupNow(project, env, name))}>
            <Icon name="disk" className="size-3.5" /> Back up now
          </Button>
        }>
          {storage.data && !configured && (
            <div className="mb-3 rounded-xl border border-amber-500/25 bg-amber-400/5 px-4 py-3 text-sm text-amber-200">
              {d.backup ? 'This database is not backed up: its backups have nowhere to go.' : 'Backups need an S3-compatible bucket.'}{' '}
              {admin ? <Link to="/settings#backups" className="underline">Set a bucket in Settings</Link> : 'An admin can set a bucket in Settings'}{d.backup && <>, and it is backed up {schedules.find((x) => x.id === d.backup)?.label.toLowerCase()}</>}.
            </div>
          )}
          {error && <div className="mb-3"><ErrorNote>{error}</ErrorNote></div>}
          {deploy && (configured || !storage.data) && <div className="mb-3 flex flex-wrap items-end gap-3 rounded-xl border border-line px-4 py-3">
            <div className="w-44"><Field label="Schedule"><Select value={schedule} onChange={(schedule) => form.set({ schedule })} options={schedules} /></Field></div>
            {schedule && <div className="w-24"><Field label="Keep"><Input mono value={keep} onChange={(e) => form.set({ keep: e.target.value.replace(/\D/g, '') })} inputMode="numeric" /></Field></div>}
            <Button size="sm" variant="accent" disabled={!changed} busy={busy && changed} onClick={saveSchedule}>Save</Button>
            {d.backup && <span className="pb-2 text-xs text-zinc-500">Older scheduled backups are removed from the bucket.</span>}
          </div>}
          <BackupRows list={list} active={!!active} onDownload={admin ? download : undefined} onRestore={deploy ? setRestore : undefined} />
        </Section>

        <DrillSection s={s} list={all} configured={!!configured} onChanged={onChanged} reload={backups.reload} />

        {d.engine === 'postgres' && !s.preview && <PITRSection s={s} configured={!!configured} onChanged={onChanged} />}
      </div>

      <div id="db-version" className={group}>
        {deploy && s.node_id && !s.preview && <VersionSection s={s} onChanged={onChanged} />}
      </div>

      <div id="db-copy" className={group}>
        {d.engine === 'postgres' && !s.preview && <SecondCopySection s={s} onChanged={onChanged} />}
      </div>

      <div id="db-move-in" className={group}>
        <Section title="Copy from another server" actions={deploy &&
          <Button size="sm" disabled={!s.node_id || copy.data?.status === 'running'} onClick={() => setCopying(true)}><Icon name="download" className="size-3.5" /> Copy data</Button>}>
          {copy.data?.status ? <CopyNote copy={copy.data} />
            : <p className="text-sm text-zinc-400">Slipway reads a {engines.find((e) => e.id === d.engine)?.label} database that runs somewhere else, and puts its data in this one.</p>}
        </Section>
      </div>
      </>}

      {copying && <CopyDialog at={{ project, env, name }} engine={d.engine} onClose={() => setCopying(false)} onStarted={copy.reload} />}
      {connect && (
        <Confirm title={`Connect ${connect.name} to ${name}?`} confirm="Connect"
          body={<>Slipway adds {vars.map((v, i) => <span key={v.key}>{i > 0 && (i === vars.length - 1 ? ' and ' : ', ')}<Code>{v.key}</Code></span>)} to {connect.name}, with the {files ? 'address, bucket and keys' : 'address and password'} of {name}{connect.review_changes ? ', for you to review and deploy.' : ', and deploys it.'}</>}
          onConfirm={async () => {
            await api.setEnv(project, env, connect.name, { change_env: Object.fromEntries(vars.map((v) => [v.key, v.value])) })
            toast(connect.review_changes ? 'Saved, not deployed yet' : `${connect.name} is connected to ${name}`)
            onChanged()
          }}
          onClose={() => setConnect(null)} />
      )}
      {restore && (
        <Confirm title={`Restore backup #${restore.number}?`} danger confirm={`Replace ${name}'s data`}
          body={<>The data in <Code>{name}</Code> is replaced with backup #{restore.number}, made <Time iso={restore.created_at} />.
            {d.engine === 'redis' ? ' Redis restarts to load it.'
              : d.engine === 'mongodb' ? ' Collections in the backup are dropped and loaded again; others, and the users, are left alone.'
              : ' Tables in the backup are dropped and loaded again; others are left alone.'}
            {(restore.databases?.length ?? 0) > 1 && <> It holds {restore.databases!.length} databases, and all of them are restored: {restore.databases!.join(', ')}.</>} Back it up first if you may want today's data.</>}
          onConfirm={async () => {
            await api.restoreBackup(project, env, name, restore.number)
            backups.reload()
          }}
          onClose={() => setRestore(null)} />
      )}
      </div>
    </div>
  )
}

// drillNouns names what a drill counts in each engine.
export const drillNouns: Record<Engine, [string, string]> = {
  postgres: ['tables', 'rows'], mysql: ['tables', 'rows'], mariadb: ['tables', 'rows'],
  mongodb: ['collections', 'documents'], redis: ['databases', 'keys'], garage: ['buckets', 'files'],
}
const drillSchedules: { id: DrillSchedule; label: string }[] = [
  { id: 'daily', label: 'Daily' }, { id: 'weekly', label: 'Weekly' }, { id: 'off', label: 'Only when asked' },
]

// DrillSection restores a database's newest backup into a throwaway copy, on
// a schedule or when asked, and checks what it holds (ADR-042).
function DrillSection({ s, list, configured, onChanged, reload }: {
  s: Service; list: Backup[]; configured: boolean; onChanged: () => void; reload: () => void
}) {
  const { project, environment: env, name } = s
  const d = s.database!
  const deploy = useCan('developer')
  const form = useTyped<{ schedule: DrillSchedule; at: string; check: string }>({ schedule: s.drill?.schedule || 'daily', at: s.drill?.at || '04:00', check: s.drill?.check ?? '' })
  const { schedule, at, check } = form.now
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const drills = list.filter((b) => b.kind === 'drill').slice(0, 10)
  const running = drills.find((b) => b.status === 'queued' || b.status === 'running')
  const hasBackup = list.some((b) => b.kind === 'backup' && b.status === 'succeeded')
  const [objects, rows] = drillNouns[d.engine]
  const last = s.last_drill

  const run = async (what: string, f: () => Promise<unknown>) => {
    setError('')
    setBusy(what)
    try {
      await f()
      reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }
  const counted = (b: Backup) => b.counts ? `${b.counts.objects} ${objects} · ${b.counts.rows.toLocaleString()} ${rows} · ` : ''

  return (
    <Section title="Restore drills" hint="a backup is only as good as its last restore" actions={deploy &&
      <Button size="sm" busy={busy === 'now'} disabled={!configured || !hasBackup || !!running || !s.node_id}
        onClick={() => run('now', () => api.drillNow(project, env, name))}>
        <Icon name="check" className="size-3.5" /> Drill now
      </Button>
    }>
      <div className="mb-3 flex flex-wrap items-center gap-x-4 gap-y-1 rounded-xl border border-line px-4 py-3 text-sm">
        {last?.status === 'failed'
          ? <Status tone="bad">Last drill failed <Time iso={last.finished_at} /></Status>
          : last?.verified
            ? <Status tone="ok">Restore verified <Time iso={last.verified} /></Status>
            : <Status tone="idle">No restore verified yet</Status>}
        {last?.status === 'failed' && <span className="min-w-0 flex-1 text-xs text-rose-300">{last.message}</span>}
        {last?.status === 'failed' && last.verified && <span className="text-xs text-zinc-500">Last passed <Time iso={last.verified} /></span>}
      </div>
      {error && <div className="mb-3"><ErrorNote>{error}</ErrorNote></div>}
      {deploy && (
        <div className="mb-3 flex flex-wrap items-end gap-3 rounded-xl border border-line px-4 py-3">
          <div className="w-44"><Field label="Schedule"><Select value={schedule} onChange={(schedule) => form.set({ schedule })} options={drillSchedules} /></Field></div>
          {schedule !== 'off' && <div className="w-24"><Field label="From (UTC)"><Input mono value={at} onChange={(e) => form.set({ at: e.target.value })} placeholder="04:00" /></Field></div>}
          <div className="min-w-60 flex-1">
            <Field label="Check (optional)">
              <Input mono value={check} onChange={(e) => form.set({ check: e.target.value })}
                placeholder={d.engine === 'redis' ? 'EXISTS session:health' : d.engine === 'mongodb' ? 'db.users.countDocuments()' : 'SELECT count(*) FROM users'} />
            </Field>
          </div>
          <Button size="sm" variant="accent" disabled={Object.keys(form.change).length === 0} busy={busy === 'save'}
            onClick={() => run('save', async () => { await api.setDrill(project, env, name, { ...form.change, ...('check' in form.change && { check: check.trim() }) }); onChanged() })}>Save</Button>
        </div>
      )}
      <p className="mb-3 text-xs text-zinc-500">
        Each drill restores the newest backup into a throwaway {d.engine} container on the database's own server, with no network and
        capped CPU and memory, and checks that it has the {objects} the backup had and about as many {rows}. A check must return true or a
        number above 0. A failed drill sends the <span className="text-zinc-300">Restore drill failed</span> alert.
      </p>
      {drills.length === 0
        ? <div className="rounded-xl border border-dashed border-line px-4 py-6 text-center text-sm text-zinc-500">
            {hasBackup ? 'No drills yet.' : 'Drills start once the database has a backup.'}
          </div>
        : (
          <ul className="divide-y divide-line overflow-hidden rounded-xl border border-line">
            {drills.map((b) => (
              <li key={b.number} className="flex items-center gap-x-3 gap-y-1 px-4 py-2.5 text-sm max-sm:flex-wrap">
                <span className="w-9 font-mono text-xs text-zinc-500">#{b.number}</span>
                <Status tone={statusTone[b.status]}>Drill of #{b.restore_of}</Status>
                <span className="min-w-0 flex-1 truncate text-xs text-zinc-500 max-sm:order-1 max-sm:basis-full" title={b.message}>
                  {b.status === 'failed' ? <span className="text-rose-300">{b.message}</span>
                    : b.status === 'succeeded' ? `${counted(b)}${duration(b.created_at, b.finished_at)}`
                    : b.status}
                </span>
                {b.trigger === 'schedule' && <Pill className="max-sm:hidden">scheduled</Pill>}
                <span className="shrink-0 text-xs text-zinc-500 max-sm:ml-auto"><Time iso={b.created_at} /></span>
              </li>
            ))}
          </ul>
        )}
    </Section>
  )
}

// localInput formats an ISO time for a datetime-local input, in local time.
function localInput(iso?: string) {
  if (!iso) return ''
  const t = new Date(iso)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${t.getFullYear()}-${pad(t.getMonth() + 1)}-${pad(t.getDate())}T${pad(t.getHours())}:${pad(t.getMinutes())}`
}

// PITRSection ships a Postgres database's write-ahead log, and restores it
// to any time in the window into a new database beside it (ADR-042).
function PITRSection({ s, configured, onChanged }: { s: Service; configured: boolean; onChanged: () => void }) {
  const { project, environment: env, name } = s
  const deploy = useCan('developer')
  const view = useResource(['pitr', project, env, name], () => api.pitr(project, env, name), { again: !!s.pitr })
  const v = view.data
  const [keep, setKeep] = useState(String(s.pitr?.keep || 7))
  const [confirm, setConfirm] = useState<'on' | 'off' | ''>('')
  const [when, setWhen] = useState('')
  const [as, setAs] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const restore = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const time = when ? new Date(when).toISOString() : undefined
      const made = await api.restoreToTime(project, env, name, { time, name: as.trim() || undefined })
      navigate(servicePath(project, env, made.name, 'database'))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Section title="Point-in-time recovery" hint={s.pitr ? `keeping ${s.pitr.keep} days` : undefined} actions={deploy && s.pitr &&
      <Button size="sm" variant="ghost" onClick={() => setConfirm('off')}>Turn off</Button>}>
      {error && <div className="mb-3"><ErrorNote>{error}</ErrorNote></div>}
      {!s.pitr && (
        <div className="mb-3 space-y-3 rounded-xl border border-line px-4 py-3">
          <p className="text-sm text-zinc-400">
            Restore {name} to any minute of the last days, not just to its last backup. Slipway ships its write-ahead log to your bucket
            about every minute, with a base backup each night, and restores into a new database beside this one.
          </p>
          {deploy && (
            <div className="flex flex-wrap items-end gap-3">
              <div className="w-28"><Field label="Keep (days)"><Input mono value={keep} onChange={(e) => setKeep(e.target.value.replace(/\D/g, ''))} inputMode="numeric" /></Field></div>
              <Button size="sm" variant="accent" disabled={!configured || copied(s)} onClick={() => setConfirm('on')}>Turn on</Button>
              {copied(s) ? <span className="pb-2 text-xs text-zinc-500">It does not go together with a second copy yet.</span> : !configured && <span className="pb-2 text-xs text-zinc-500">It needs backup storage first.</span>}
            </div>
          )}
        </div>
      )}
      {v && (s.pitr || v.segments > 0) && (
        <div className="space-y-3">
          <div className="space-y-1.5 rounded-xl border border-line px-4 py-3 text-sm">
            {v.from && v.until
              ? <p className={`flex items-baseline gap-2 ${v.error ? 'text-amber-300' : 'text-emerald-300'}`}><StatusDot tone={v.error ? 'warn' : 'ok'} />
                  Can restore to any time from {dayClock(v.from)} to {dayClock(v.until)}
                </p>
              : <Status tone="busy">Waiting for the first base backup and log</Status>}
            {v.gaps?.map((g) => (
              <p key={g.from} className="text-xs text-amber-300">
                {g.until ? <>Not to a time between {dayClock(g.from)} and {dayClock(g.until)}: part of the log from then is missing.</>
                  : <>Part of the log after {dayClock(g.from)} is missing. The next base backup, which Slipway makes now, goes on from there.</>}
              </p>
            ))}
            <p className="text-xs text-zinc-500">
              {v.segments} segments shipped, {formatSize(v.bytes)}{v.last_shipped && <>; the newest <Time iso={v.last_shipped} /></>}.
              {v.pending > 0 && <> {v.pending} waiting{v.oldest_pending && <>, the oldest from <Time iso={v.oldest_pending} /></>}.</>}
              {v.last_base && <> Last base backup <Time iso={v.last_base.finished_at ?? v.last_base.created_at} />.</>}
              {!s.pitr && ' Off: what was shipped expires.'}
            </p>
            {v.error && <p className="text-xs text-rose-300">Shipping failed: {v.error}</p>}
          </div>
          {deploy && v.from && v.until && (
            <form onSubmit={restore} className="flex flex-wrap items-end gap-3 rounded-xl border border-line px-4 py-3">
              <div className="w-56">
                <Field label="Restore to">
                  <Input type="datetime-local" value={when} onChange={(e) => setWhen(e.target.value)}
                    min={localInput(v.from)} max={localInput(v.until)} />
                </Field>
              </div>
              <div className="w-48"><Field label="New database (optional)"><Input mono value={as} onChange={(e) => setAs(e.target.value)} placeholder={`${name}-restored`} /></Field></div>
              <Button type="submit" size="sm" variant="accent" busy={busy}>Restore into a new database</Button>
              <span className="basis-full text-xs text-zinc-500">
                Empty restores to the newest time. {name} keeps running untouched; switch its services over once the new one is ready.
              </span>
            </form>
          )}
        </div>
      )}
      {confirm === 'on' && (
        <Confirm title="Turn on point-in-time recovery?" confirm="Turn on and restart"
          body={<>{name} restarts once to start archiving its write-ahead log, then takes a base backup. The log is kept for {keep || 7} days in your bucket.</>}
          onConfirm={async () => { await api.setPITR(project, env, name, true, Number(keep) || undefined); onChanged() }}
          onClose={() => setConfirm('')} />
      )}
      {confirm === 'off' && (
        <Confirm title="Turn off point-in-time recovery?" danger confirm="Turn off and restart"
          body={<>{name} restarts without archiving. What was shipped stays until it expires, so you can still restore to those times for a while.</>}
          onConfirm={async () => { await api.setPITR(project, env, name, false); onChanged() }}
          onClose={() => setConfirm('')} />
      )}
    </Section>
  )
}

// RestoredSection is shown on a database a point-in-time restore made: how
// its restore went, and the switch that points services at it.
function RestoredSection({ s, onChanged }: { s: Service; onChanged: () => void }) {
  const r = s.restored_from!
  const { project, environment: env, name } = s
  const deploy = useCan('developer')
  const [confirm, setConfirm] = useState(false)
  const [switched, setSwitched] = useState<string[] | null>(null)
  const to = r.target ? `as of ${exact(r.target)}` : 'to the end of its shipped log'
  return (
    <Section title="Point-in-time restore" hint={`of ${r.service}`}>
      <div className="flex flex-wrap items-center gap-3 rounded-xl border border-line px-4 py-3 text-sm">
        {!r.ready
          ? <Status tone="busy">Restoring {r.service} {to}…</Status>
          : r.switched_at
            ? <Status tone="ok">In use since <Time iso={r.switched_at} /></Status>
            : <Status tone="ok">Restored {r.service} {to}</Status>}
        <span className="min-w-0 flex-1 text-xs text-zinc-500">
          {!r.ready ? `Its data is filled from base backup #${r.base} and the log after it; it starts once that is done.`
            : r.switched_at
              ? <>Services that used <Link to={servicePath(project, env, r.service, 'database')} className="underline">{r.service}</Link> now use {name}. Remove {r.service} when you no longer need it.</>
              : `Check it, then point the services that use ${r.service} at it. ${r.service} stays until you remove it.`}
        </span>
        {deploy && r.ready && !r.switched_at && <Button size="sm" variant="accent" onClick={() => setConfirm(true)}>Switch services to {name}</Button>}
      </div>
      {switched && <p className="mt-2 text-xs text-zinc-500">{switched.length ? `Redeploying ${switched.join(', ')}.` : `No service used ${r.service}.`}</p>}
      {confirm && (
        <Confirm title={`Switch to ${name}?`} confirm="Switch and redeploy"
          body={<>Every service in {env} whose variables refer to <Code>{r.service}</Code> is changed to refer to <Code>{name}</Code>, and
            redeployed. {r.service} keeps running until you remove it.</>}
          onConfirm={async () => { setSwitched(await api.switchDatabase(project, env, name)); onChanged() }}
          onClose={() => setConfirm(false)} />
      )}
    </Section>
  )
}

// scheduleChange is what a form of a backup schedule changes.
function scheduleChange({ now, change }: { now: { schedule: BackupSchedule; keep: string }; change: { schedule?: BackupSchedule; keep?: string } }) {
  const keep = Number(now.keep)
  if (now.schedule && (!Number.isInteger(keep) || keep < 1)) throw new Error('Keep at least one backup.')
  return { ...('schedule' in change && { schedule: now.schedule }), ...(now.schedule && 'keep' in change && { keep }) }
}

// backupLabel says what started a backup, or what a restore restores.
function backupLabel(b: Backup) {
  if (b.kind === 'restore') return `Restore of #${b.restore_of}`
  return b.trigger === 'schedule' ? 'Scheduled' : b.trigger === 'before-restore' ? 'Before restore' : 'Manual'
}

// BackupRows lists a service's backups and restores, newest first.
function BackupRows({ list, active, onDownload, onRestore }: {
  list: Backup[]; active: boolean; onDownload?: (b: Backup) => void; onRestore?: (b: Backup) => void
}) {
  if (list.length === 0) {
    return <div className="rounded-xl border border-dashed border-line px-4 py-6 text-center text-sm text-zinc-500">No backups yet.</div>
  }
  return (
    <ul className="divide-y divide-line overflow-hidden rounded-xl border border-line">
      {list.map((b) => (
        // On a phone the details and buttons go below the first line. A message always has a line of its own.
        <li key={b.number} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2.5 text-sm">
          <span className="w-9 font-mono text-xs text-zinc-500">#{b.number}</span>
          <span className="shrink-0"><Status tone={statusTone[b.status]}>{backupLabel(b)}</Status></span>
          <span className="min-w-0 truncate text-xs text-zinc-500 max-sm:order-1 max-sm:basis-full sm:flex-1" title={b.key}>
            {b.status === 'succeeded' ? [formatSize(b.size),
              b.kind === 'backup' && (b.databases?.length ?? 0) > 1 && `${b.databases!.length} databases: ${b.databases!.join(', ')}`,
              b.format === 'restic' && b.kind === 'backup' && (b.added ? `${formatSize(b.added)} added` : 'nothing new'),
              b.format === 'restic' && b.kind === 'backup' && 'encrypted', duration(b.created_at, b.finished_at)].filter(Boolean).join(' · ')
              : b.after && !b.finished_at ? `waits for #${b.after}` : b.status}
          </span>
          <span className="shrink-0 text-xs text-zinc-500 max-sm:ml-auto"><Time iso={b.created_at} /></span>
          {b.kind === 'backup' && b.status === 'succeeded' && (onDownload || onRestore) && (
            <span className="flex shrink-0 gap-1 max-sm:order-3 max-sm:-ml-2.5 max-sm:basis-full">
              {onDownload && <Button size="sm" variant="ghost" onClick={() => onDownload(b)}>Download</Button>}
              {onRestore && <Button size="sm" variant="ghost" disabled={active} onClick={() => onRestore(b)}>Restore</Button>}
            </span>
          )}
          {b.message && <p className={`order-2 basis-full text-xs wrap-anywhere ${b.status === 'failed' ? 'text-rose-300' : 'text-zinc-500'}`}>{b.message}</p>}
        </li>
      ))}
    </ul>
  )
}

// Repository shows what opens a service's encrypted backups without Slipway,
// and says so when that is the only thing that would.
function Repository({ id }: { id: string }) {
  const own = useResource(['control-plane-backup'], api.controlPlaneBackup).data
  const [found, setFound] = useState<{ address?: string; password: string } | null>(null)
  const [error, setError] = useState('')
  const show = async () => {
    try {
      const [all, password] = await Promise.all([api.backupRepositories(), api.repositoryPassword(id)])
      setFound({ address: all.find((r) => r.id === id)?.address, password })
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }
  return (
    <div className="mt-2 text-xs text-zinc-500">
      {own && !own.enabled && (
        <p className="mb-2 rounded-xl border border-amber-500/25 bg-amber-400/5 px-4 py-3 text-sm text-amber-200">
          Slipway itself is not backed up. If you lose this server, these backups open only with the password below: keep a copy,
          or <Link to="/settings#backups" className="underline">back up Slipway in Settings</Link>.
        </p>
      )}
      {!found ? <button type="button" className="underline hover:text-zinc-200" onClick={show}>Show the password, and how to open these with restic</button> : (
        <div className="space-y-2 rounded-lg border border-line px-3 py-2">
          <p>Keep the password somewhere safe: with your bucket's keys it opens every backup of this service, without Slipway.</p>
          {found.address && <div className="flex items-center justify-between gap-2"><span className="truncate font-mono">{found.address}</span><CopyButton text={found.address} /></div>}
          <div className="flex items-center justify-between gap-2"><span>Repository password</span><CopyButton text={found.password} label="Copy password" /></div>
        </div>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
    </div>
  )
}

// VolumeBackupsTab backs up the files in a service's volumes: on a
// schedule or when asked, optionally stopping it meanwhile. See
// docs/adr/0037-volume-backups.md.
// Inside another tab it has no edge of its own: file storage has its backups
// below how to connect to it, and always stops for them.
export function VolumeBackupsTab({ s, onChanged, inside }: { s: Service; onChanged: () => void; inside?: boolean }) {
  const { project, environment: env, name } = s
  const deploy = useCan('developer')
  const admin = useCan('admin')
  const backups = useResource(['backups', project, env, name], () => api.backups(project, env, name))
  const storage = useResource(['backup-storage'], api.backupStorage)
  const files = isStorage(s)
  const v: VolumeBackup = files ? { schedule: s.database!.backup, keep: s.database!.keep, stop: true } : s.volume_backup ?? {}
  const form = useTyped({ schedule: v.schedule ?? '', keep: String(v.keep || 7), stop: !!v.stop })
  const { schedule, keep, stop } = form.now
  const changed = 'schedule' in form.change || 'stop' in form.change || (!!schedule && 'keep' in form.change)
  const [restore, setRestore] = useState<Backup | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const list = backups.data ?? []
  const active = list.find((b) => b.status === 'queued' || b.status === 'running')
  const configured = storage.data?.configured
  const volumes = s.spec.volumes ?? []

  const run = async (f: () => Promise<unknown>) => {
    setError('')
    setBusy(true)
    try {
      await f()
      backups.reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  const save = () => run(async () => {
    await api.changeBackupSchedule(project, env, name, { ...scheduleChange(form), ...('stop' in form.change && { stop }) })
    onChanged()
  })
  const download = (b: Backup) => run(async () => {
    if (b.format !== 'restic') {
      window.location.href = await api.backupDownload(project, env, name, b.number)
      return
    }
    // A download that cannot start is then the browser's to report, and this page stays.
    const a = document.createElement('a')
    a.href = api.backupArchive(project, env, name, b.number)
    a.download = ''
    a.click()
  })
  return (
    <div className={inside ? 'space-y-6' : 'space-y-6 p-6'}>
      <Section title="Backups" hint={configured ? `${volumes.map((x) => x.name).join(', ')} to ${storage.data?.bucket}` : undefined} actions={deploy &&
        <Button size="sm" busy={busy && !restore} disabled={!configured || !!active || !s.node_id} onClick={() => run(() => api.backupNow(project, env, name))}>
          <Icon name="disk" className="size-3.5" /> Back up now
        </Button>
      }>
        {storage.data && !configured && (
          <div className="mb-3 rounded-xl border border-amber-500/25 bg-amber-400/5 px-4 py-3 text-sm text-amber-200">
            {files && schedule ? 'These files are not backed up: backups have nowhere to go.' : files ? 'Backups need an S3-compatible bucket somewhere else, as a copy here is lost with the server.' : 'Backups need an S3-compatible bucket.'}{' '}
            {admin ? <Link to="/settings#backups" className="underline">Set a bucket in Settings</Link> : 'An admin can set a bucket in Settings'}.
          </div>
        )}
        {error && <div className="mb-3"><ErrorNote>{error}</ErrorNote></div>}
        {deploy && (
          <div className="mb-3 space-y-3 rounded-xl border border-line px-4 py-3">
            <div className="flex flex-wrap items-end gap-3">
              <div className="w-44"><Field label="Schedule"><Select value={schedule} onChange={(schedule) => form.set({ schedule })} options={schedules} /></Field></div>
              {schedule && <div className="w-24"><Field label="Keep"><Input mono value={keep} onChange={(e) => form.set({ keep: e.target.value.replace(/\D/g, '') })} inputMode="numeric" /></Field></div>}
              <Button size="sm" variant="accent" disabled={!changed} busy={busy && changed} onClick={save}>Save</Button>
            </div>
            {files ? <p className="text-xs text-zinc-500">The files are copied while it runs; then it stops for a moment, so that the last changes are in the backup too.</p> : <label className="flex items-start gap-2 text-sm text-zinc-300">
              <Switch className="mt-0.5" checked={stop} onChange={(e) => form.set({ stop: e.target.checked })} />
              <span>Stop {name} while its volumes are copied
                <span className="block text-xs text-zinc-500">
                  For files that must not change mid-copy, such as SQLite databases. It starts again as soon as the copy is made. Otherwise
                  the files are copied while it runs.
                </span>
              </span>
            </label>}
          </div>
        )}
        <BackupRows list={list} active={!!active} onDownload={admin ? download : undefined} onRestore={deploy ? setRestore : undefined} />
        <p className="mt-2 text-xs text-zinc-500">
          Only what changed is sent, encrypted. {inside ? 'A download holds the storage’s own data, for a restore: to get at single files, use an S3 client.' : 'A download is a .tar.gz with a folder per volume.'} A
          server whose agent is older makes whole, unencrypted archives until it is upgraded.
        </p>
        {admin && list.some((b) => b.format === 'restic') && <Repository id={s.id} />}
      </Section>

      {restore && (
        <Confirm title={`Restore backup #${restore.number}?`} danger confirm={`Replace ${name}'s ${files ? 'files' : 'volumes'}`}
          body={<><Code>{name}</Code> is stopped and {files ? 'all its files are' : 'the files in its volumes are'} replaced with backup #{restore.number}, made{' '}
            <Time iso={restore.created_at} />. Then it starts again. Slipway backs up what is there first, so you can undo this by
            restoring that backup.</>}
          onConfirm={async () => {
            await api.restoreBackup(project, env, name, restore.number)
            backups.reload()
          }}
          onClose={() => setRestore(null)} />
      )}
    </div>
  )
}

// splitAllow reads an allowlist typed one per line or comma-separated.
const splitAllow = (text: string) => text.split(/[\s,]+/).map((a) => a.trim()).filter(Boolean)

// PublicAccessSection opens a database on a TCP port of its server, with TLS
// and an optional allowlist (ADR-036). Only Admins open or close it.
function PublicAccessSection({ s, onChanged }: { s: Service; onChanged: () => void }) {
  const admin = useCan('admin')
  const p = s.public
  const [editing, setEditing] = useState(false)
  const [allow, setAllow] = useState('')
  const [closing, setClosing] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const edit = () => {
    setAllow((p?.allow ?? []).join('\n'))
    setError('')
    setEditing(true)
  }
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      await api.setPublicAccess(s.project, s.environment, s.name, true, splitAllow(allow))
      setEditing(false)
      onChanged()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  const downloadCert = () => {
    const url = URL.createObjectURL(new Blob([p!.cert], { type: 'application/x-pem-file' }))
    const a = document.createElement('a')
    a.href = url
    a.download = `${s.name}-ca.crt`
    a.click()
    URL.revokeObjectURL(url)
  }
  const address = p ? `${p.host ?? '…'}:${p.port}` : ''

  return (
    <Section title="Public access" hint={p ? 'TCP with TLS' : 'off'} actions={admin && !editing && (p ? (
      <>
        <Button size="sm" variant="ghost" onClick={edit}>Edit allowlist</Button>
        <Button size="sm" variant="ghost" onClick={() => setClosing(true)}>Close port</Button>
      </>
    ) : (
      <Button size="sm" onClick={edit} disabled={copied(s)}><Icon name="globe" className="size-3.5" /> Open to the internet</Button>
    ))}>
      {editing ? (
        <form onSubmit={save} className="space-y-3 rounded-xl border border-line p-4">
          {!p && (
            <p className="text-sm text-zinc-400">
              Slipway picks a port from 20000–29999 on {s.name}'s server, keeps it while the port is open, and restarts the database with
              TLS on. Anyone who can reach the port can try its password.
            </p>
          )}
          <Field label="Allowed addresses" hint="IPv4 addresses or networks, one per line; empty lets any address connect">
            <textarea value={allow} onChange={(e) => setAllow(e.target.value)} rows={3} spellCheck={false}
              placeholder={'203.0.113.7\n198.51.100.0/24'}
              className="w-full rounded-lg border border-line bg-canvas px-2.5 py-1.5 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none" />
          </Field>
          {error && <ErrorNote>{error}</ErrorNote>}
          <div className="flex justify-end gap-2">
            <Button type="button" size="sm" variant="ghost" onClick={() => setEditing(false)}>Cancel</Button>
            <Button type="submit" size="sm" variant="accent" busy={busy}>{p ? 'Save allowlist' : 'Open port'}</Button>
          </div>
        </form>
      ) : !p ? (
        <div className="rounded-xl border border-dashed border-line px-4 py-4 text-sm text-zinc-500">
          No public port: only services in {s.environment} reach it.
          {copied(s) && ' A public port does not go together with a second copy yet.'}
          {!admin && ' An Admin can open it to the internet, for a database GUI or a service hosted elsewhere.'}
        </div>
      ) : (
        <div className="space-y-3 rounded-xl border border-line p-4">
          <div className="flex items-center justify-between gap-2 rounded-lg bg-raised px-3 py-2 font-mono text-sm">
            <span className="truncate">{address}</span>
            {p.host && <CopyButton text={address} />}
          </div>
          {p.url ? (
            <div className="space-y-1">
              <div className="flex items-center justify-between gap-2 rounded-lg bg-raised px-3 py-2 font-mono text-xs">
                <span className="truncate" title={p.url}>{p.url}</span>
                <CopyButton text={p.url} />
              </div>
              <p className="text-xs text-zinc-500">PASSWORD is the secret <Code>{p.password_secret}</Code> on the Variables tab.</p>
            </div>
          ) : (
            <p className="text-xs text-zinc-500">The address shows once {s.name}'s server has joined the mesh.</p>
          )}
          <div className="flex flex-wrap items-center gap-1.5 text-xs text-zinc-400">
            {p.allow?.length ? <>Only {p.allow.map((a) => <Pill key={a}>{a}</Pill>)} may connect.</>
              : <span className="text-amber-200">Any address may connect; its password protects it.</span>}
          </div>
          <div className="flex items-center justify-between gap-2 text-xs text-zinc-500">
            <span>TLS uses a certificate Slipway made for {s.name}; clients that check the server trust it as the CA.</span>
            <Button size="sm" variant="ghost" onClick={downloadCert}>Download certificate</Button>
          </div>
        </div>
      )}
      {closing && (
        <Confirm title={`Close ${s.name}'s public port?`} danger confirm="Close port"
          body={<>Connections from outside stop, and {s.name} restarts without TLS. Services in {s.environment} keep connecting as before.
            Opening it again may pick another port.</>}
          onConfirm={async () => {
            await api.setPublicAccess(s.project, s.environment, s.name, false)
            onChanged()
          }}
          onClose={() => setClosing(false)} />
      )}
    </Section>
  )
}

// BackupStorageCard sets the bucket database backups go to.
export function BackupStorageCard() {
  const res = useResource(['backup-storage'], api.backupStorage)
  const [editing, setEditing] = useState(false)
  const [remove, setRemove] = useState(false)
  const s = res.data
  return (
    <Card title="Backup storage" actions={s?.configured && !editing && (
      <>
        <Button size="sm" variant="ghost" onClick={() => setEditing(true)}>Change</Button>
        <Button size="sm" variant="ghost" onClick={() => setRemove(true)}>Remove</Button>
      </>
    )}>
      <div className="px-5 py-4">
      {!s ? <Loading rows={2} className="" /> : editing || !s.configured ? (
        <StorageForm current={s.configured ? s : undefined} onDone={() => { setEditing(false); res.reload() }} onCancel={s.configured ? () => setEditing(false) : undefined} />
      ) : (
        <dl className="grid grid-cols-[7rem_1fr] gap-x-4 gap-y-1.5 text-sm">
          <dt className="text-zinc-500">Bucket</dt><dd className="font-mono text-xs">{s.bucket}/{s.prefix}</dd>
          <dt className="text-zinc-500">Endpoint</dt><dd className="font-mono text-xs">{s.endpoint} <span className="text-zinc-500">({s.region})</span></dd>
          <dt className="text-zinc-500">Access key</dt><dd className="font-mono text-xs">{s.access_key}</dd>
        </dl>
      )}
      </div>
      {remove && (
        <Confirm title="Remove backup storage?" danger confirm="Remove"
          body="Scheduled backups stop until storage is set again. The backups already made stay in the bucket."
          onConfirm={async () => {
            await api.deleteBackupStorage()
            res.reload()
          }}
          onClose={() => setRemove(false)} />
      )}
    </Card>
  )
}

function StorageForm({ current, onDone, onCancel }: { current?: { endpoint?: string; region?: string; bucket?: string; prefix?: string; path_style?: boolean; access_key?: string }; onDone: () => void; onCancel?: () => void }) {
  const [endpoint, setEndpoint] = useState(current?.endpoint ?? '')
  const [region, setRegion] = useState(current?.region ?? '')
  const [bucket, setBucket] = useState(current?.bucket ?? '')
  const [prefix, setPrefix] = useState(current?.prefix ?? '')
  const [pathStyle, setPathStyle] = useState(current?.path_style ?? false)
  const [accessKey, setAccessKey] = useState(current?.access_key ?? '')
  const [secretKey, setSecretKey] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      await api.setBackupStorage({ endpoint: endpoint.trim(), region: region.trim() || undefined, bucket: bucket.trim(), prefix: prefix.trim() || undefined,
        path_style: pathStyle, access_key: accessKey.trim(), secret_key: secretKey || undefined })
      onDone()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} className="space-y-3">
      <p className="text-sm text-zinc-400">Database backups go to an S3-compatible bucket: AWS S3, Cloudflare R2, Backblaze B2, MinIO and others. Slipway writes a small file and removes it, to check, before saving.</p>
      <div className="grid gap-3 sm:grid-cols-[1fr_9rem]">
        <Field label="Endpoint"><Input mono value={endpoint} onChange={(e) => setEndpoint(e.target.value)} placeholder="https://s3.us-east-1.amazonaws.com" /></Field>
        <Field label="Region"><Input mono value={region} onChange={(e) => setRegion(e.target.value)} placeholder="us-east-1" /></Field>
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label="Bucket"><Input mono value={bucket} onChange={(e) => setBucket(e.target.value)} placeholder="my-backups" /></Field>
        <Field label="Folder (optional)"><Input mono value={prefix} onChange={(e) => setPrefix(e.target.value)} placeholder="slipway/" /></Field>
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label="Access key ID"><Input mono value={accessKey} onChange={(e) => setAccessKey(e.target.value)} autoComplete="off" /></Field>
        <Field label="Secret access key"><Input mono type="password" value={secretKey} onChange={(e) => setSecretKey(e.target.value)} autoComplete="new-password"
          placeholder={current ? 'unchanged' : ''} /></Field>
      </div>
      <label className="flex items-center gap-2 text-sm text-zinc-400">
        <Switch checked={pathStyle} onChange={(e) => setPathStyle(e.target.checked)} /> Bucket in the path (MinIO and some others)
      </label>
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex justify-end gap-2">
        {onCancel && <Button type="button" variant="ghost" onClick={onCancel}>Cancel</Button>}
        <Button type="submit" variant="accent" busy={busy}>Check and save</Button>
      </div>
    </form>
  )
}
