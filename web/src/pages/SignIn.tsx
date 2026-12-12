import { useState, type FormEvent, type ReactNode } from 'react'
import { APIError, api, type User } from '../api'
import { Button, ErrorNote } from '../ui'

function Field({ label, hint, ...rest }: { label: string; hint?: ReactNode } & React.InputHTMLAttributes<HTMLInputElement>) {
  return (
    <label className="block space-y-1.5">
      <span className="text-sm text-zinc-300">{label}</span>
      <input
        className="w-full rounded-lg border border-line bg-panel px-3 py-2 text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none"
        {...rest}
      />
      {hint && <span className="block text-xs text-zinc-500">{hint}</span>}
    </label>
  )
}

function Frame({ title, subtitle, children }: { title: string; subtitle: ReactNode; children: ReactNode }) {
  return (
    <main className="flex min-h-screen items-center justify-center dot-grid p-6 text-zinc-100">
      <div className="w-full max-w-sm space-y-6">
        <div className="space-y-2">
          <div className="flex items-center gap-2 text-sm font-semibold tracking-wide text-zinc-400">
            <Mark /> Slipway
          </div>
          <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
          <p className="text-sm text-zinc-400">{subtitle}</p>
        </div>
        {children}
      </div>
    </main>
  )
}

export function Mark() {
  return (
    <span className="grid size-7 place-items-center rounded-lg bg-gradient-to-br from-accent-strong to-violet-700 shadow-[0_0_16px] shadow-accent/30" aria-hidden>
      <svg viewBox="0 0 24 24" className="size-4 text-white">
        <path d="M3 17h18M5 13l7-8 7 8M8 21h8" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" />
      </svg>
    </span>
  )
}

// CodeAsked ends a sign-in that moved on to the code step: not an error.
class CodeAsked extends Error {}

function useSubmit(run: () => Promise<void>) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await run()
    } catch (err) {
      if (!(err instanceof CodeAsked)) setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return { busy, error, submit }
}

export function Login({ onSignedIn }: { onSignedIn: (u: User) => void }) {
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  // needCode: the password was right, and the account has two-factor
  // sign-in on (ADR-022).
  const [needCode, setNeedCode] = useState(false)
  const [code, setCode] = useState('')
  const { busy, error, submit } = useSubmit(async () => {
    try {
      onSignedIn((await api.login(email, password, needCode ? code : undefined)).user)
    } catch (err) {
      if (err instanceof APIError && err.totpRequired && !needCode) {
        setNeedCode(true)
        throw new CodeAsked()
      }
      throw err
    }
  })
  if (needCode) {
    return (
      <Frame title="Two-factor sign-in" subtitle="Enter the 6-digit code from your authenticator app.">
        <form onSubmit={submit} className="space-y-4">
          <Field label="Code" required autoFocus inputMode="numeric" autoComplete="one-time-code" spellCheck={false} maxLength={64}
            placeholder="123456" value={code} onChange={(e) => setCode(e.target.value)}
            hint="Lost your phone? Enter one of your recovery codes instead." />
          {error && <ErrorNote>{error}</ErrorNote>}
          <Button type="submit" variant="primary" busy={busy} className="w-full py-2">Verify</Button>
        </form>
        <button type="button" className="text-xs text-zinc-500 hover:text-zinc-300" onClick={() => { setNeedCode(false); setCode('') }}>
          Back to email and password
        </button>
      </Frame>
    )
  }
  return (
    <Frame title="Sign in" subtitle="to the Control Center for this server.">
      <form onSubmit={submit} className="space-y-4">
        <Field label="Email" type="email" autoComplete="username" required autoFocus value={email} onChange={(e) => setEmail(e.target.value)} />
        <Field label="Password" type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
        {error && <ErrorNote>{error}</ErrorNote>}
        <Button type="submit" variant="primary" busy={busy} className="w-full py-2">Sign in</Button>
      </form>
      <p className="text-xs text-zinc-500">
        Forgot it? On the server, run <code className="text-zinc-300">slipd admin password --email you@example.com</code>
      </p>
    </Frame>
  )
}

export function Setup({ onSignedIn }: { onSignedIn: (u: User) => void }) {
  const [code, setCode] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [again, setAgain] = useState('')
  const mismatch = again !== '' && again !== password
  const { busy, error, submit } = useSubmit(async () => {
    if (password !== again) throw new Error('The passwords do not match.')
    onSignedIn((await api.setup(code, email, password)).user)
  })
  return (
    <Frame
      title="Set up Slipway"
      subtitle="Make the owner account. The setup code proves you run this server: slipd printed it to its log when it started."
    >
      <form onSubmit={submit} className="space-y-4">
        <Field label="Setup code" required autoFocus placeholder="K7QXM-3RTZP" autoComplete="off" spellCheck={false}
          value={code} onChange={(e) => setCode(e.target.value)}
          hint={<>Look for <code className="text-zinc-300">setup_code=</code> in slipd's output.</>} />
        <Field label="Email" type="email" autoComplete="username" required value={email} onChange={(e) => setEmail(e.target.value)} />
        <Field label="Password" type="password" autoComplete="new-password" required minLength={12} value={password}
          onChange={(e) => setPassword(e.target.value)} hint="At least 12 characters." />
        <Field label="Password again" type="password" autoComplete="new-password" required value={again}
          onChange={(e) => setAgain(e.target.value)} aria-invalid={mismatch} hint={mismatch ? 'Does not match yet.' : undefined} />
        {error && <ErrorNote>{error}</ErrorNote>}
        <Button type="submit" variant="primary" busy={busy} className="w-full py-2">Create account</Button>
      </form>
    </Frame>
  )
}
