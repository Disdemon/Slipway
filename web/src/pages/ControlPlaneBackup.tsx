import { useEffect, useState } from 'react'
import { api } from '../api'
import { useResource } from '../live'
import { Button, Card, Code, Confirm, CopyButton, ErrorNote, Modal, Pill, Time, Loading } from '../ui'

const size = (n: number) =>
  n >= 1 << 30 ? `${(n / (1 << 30)).toFixed(1)} GB` : n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(n / 1024))} kB`

// RecoveryKey shows a new recovery key, this once.
function RecoveryKey({ value, onDone }: { value: string; onDone: () => void }) {
  const [saved, setSaved] = useState(false)
  return (
    <Modal keep wide title="Save this recovery key" onClose={onDone}>
      <div className="space-y-4 text-sm">
        <p className="text-amber-200">It is not shown again.</p>
        <p className="text-zinc-400">
          Backups are encrypted to it, and slipd keeps only the half that encrypts. Without it, no one can restore them, not even with
          the bucket. Keep it in a password manager, away from this server.
        </p>
        <div className="flex gap-2">
          <input readOnly value={value} onFocus={(e) => e.currentTarget.select()} aria-label="Recovery key"
            className="min-w-0 flex-1 rounded-md border border-line bg-canvas px-2 py-1.5 font-mono text-xs" />
          <CopyButton text={value} size="md" variant="secondary" />
        </div>
        <label className="flex items-center gap-2 text-zinc-300">
          <input type="checkbox" checked={saved} onChange={(e) => setSaved(e.target.checked)} />
          I have saved the recovery key
        </label>
        <div className="flex justify-end"><Button variant="accent" disabled={!saved} onClick={onDone}>Done</Button></div>
      </div>
    </Modal>
  )
}

// ControlPlaneBackupCard is the backups of slipd itself, in Settings.
export function ControlPlaneBackupCard() {
  const res = useResource(['control-plane-backup'], api.controlPlaneBackup)
  const [key, setKey] = useState('')
  const [confirm, setConfirm] = useState<'new-key' | 'off' | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const b = res.data

  const { reload } = res
  useEffect(() => {
    if (!b?.running) return
    const id = window.setInterval(reload, 3000)
    return () => window.clearInterval(id)
  }, [b?.running, reload])

  const turnOn = async () => {
    setError('')
    setBusy(true)
    try {
      const r = await api.newRecoveryKey()
      setKey(r.recovery_key)
      reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  const backUpNow = async () => {
    setError('')
    try {
      await api.runControlPlaneBackup()
      reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  const last = b?.last_run
  return (
    <Card title="Backup of Slipway itself" actions={b?.enabled && (
      <>
        <Button size="sm" variant="ghost" busy={!!b.running} disabled={!!b.running} onClick={backUpNow}>
          {b.running ? 'Backing up…' : 'Back up now'}
        </Button>
        <Button size="sm" variant="ghost" onClick={() => setConfirm('new-key')}>New key</Button>
        <Button size="sm" variant="ghost" onClick={() => setConfirm('off')}>Turn off</Button>
      </>
    )}>
      <div className="space-y-3 px-5 py-4 text-sm">
        {key && <RecoveryKey value={key} onDone={() => setKey('')} />}
        {!b ? <Loading rows={2} className="" /> : !b.available ? (
          <p className="text-zinc-400">{b.blocked}</p>
        ) : !b.enabled ? (
          <>
            <p className="text-zinc-400">
              Back up Slipway every night: its settings, projects and keys, encrypted with a recovery key that only you
              keep. If this server is lost, install Slipway on a new one with <Code>install.sh --restore</Code> and everything comes back.
            </p>
            {b.storage_configured ? (
              <Button variant="primary" busy={busy} onClick={turnOn}>Turn on</Button>
            ) : (
              <p className="text-zinc-500">First fill in the backup storage above. These backups go to the same place.</p>
            )}
          </>
        ) : (
          <>
            <dl className="grid grid-cols-[8rem_1fr] gap-x-4 gap-y-1.5">
              <dt className="text-zinc-500">Last backup</dt>
              <dd>
                {b.running ? <Pill tone="busy">running</Pill> : last ? (
                  <span className="flex flex-wrap items-center gap-2">
                    <Pill tone={last.ok ? 'ok' : 'bad'}>{last.ok ? 'ok' : 'failed'}</Pill>
                    <Time iso={last.finished_at} />
                    <span className="text-zinc-500">({last.trigger}{last.size ? `, ${size(last.size)}` : ''})</span>
                  </span>
                ) : 'none yet'}
              </dd>
              {last && !last.ok && !b.running && (
                <><dt /><dd className="text-amber-200">{last.error}</dd></>
              )}
              {last && !last.ok && b.last_success_at && (
                <><dt className="text-zinc-500">Last good one</dt><dd><Time iso={b.last_success_at} /></dd></>
              )}
              {b.next_at && <><dt className="text-zinc-500">Next</dt><dd><Time iso={b.next_at} /></dd></>}
              <dt className="text-zinc-500">Where</dt><dd className="font-mono text-xs">{b.folder}</dd>
              <dt className="text-zinc-500">Recovery key</dt>
              <dd className="text-xs text-zinc-400">
                id <span className="font-mono">{b.key_id}</span>, made <Time iso={b.key_set_at} />{b.key_set_by && <> by {b.key_set_by}</>}
              </dd>
              <dt className="text-zinc-500">Kept</dt><dd className="text-zinc-400">the newest of each of the last 7 days and 4 weeks</dd>
            </dl>
            {b.list_error && <ErrorNote>Could not list the bucket: {b.list_error}</ErrorNote>}
            {b.backups.length > 0 && (
              <ul className="divide-y divide-line rounded-md border border-line">
                {b.backups.map((x) => (
                  <li key={x.name} className="flex items-center gap-3 px-3 py-1.5 text-xs">
                    <span className="min-w-0 flex-1 truncate font-mono text-zinc-300">{x.name}</span>
                    <span className="text-zinc-500">{size(x.size)}</span>
                    <span className="w-28 text-right text-zinc-500"><Time iso={x.time} /></span>
                  </li>
                ))}
              </ul>
            )}
            <p className="text-xs text-zinc-500">
              To restore onto a new server: <Code>curl -fsSL …/install.sh | sudo sh -s -- --domain NAME --restore</Code>. It asks for
              the storage and the recovery key.
            </p>
          </>
        )}
        {error && <ErrorNote>{error}</ErrorNote>}
      </div>
      {confirm === 'new-key' && (
        <Confirm title="Make a new recovery key?" confirm="Make a new key"
          body="Backups from now on are encrypted to the new key. The backups already made still need the old one, so keep it until they are pruned (4 weeks)."
          onConfirm={turnOn} onClose={() => setConfirm(null)} />
      )}
      {confirm === 'off' && (
        <Confirm title="Turn backups of Slipway off?" danger confirm="Turn off"
          body="Nightly backups stop, and upgrades no longer back up first. The backups already made stay in the bucket, and the recovery key still opens them."
          onConfirm={async () => {
            await api.disableControlPlaneBackup()
            reload()
          }}
          onClose={() => setConfirm(null)} />
      )}
    </Card>
  )
}
