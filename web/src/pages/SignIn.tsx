import { useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { APIError, api, type PasskeyChallenge, type SignInOptions, type User } from '../api'
import { BrandMark, nameTab, useName } from '../brand'
import { Button, ErrorNote, Icon } from '../ui'
import { cancelled, passkeysWork, usePasskey } from '../webauthn'

function Field({ label, hint, ...rest }: { label: string; hint?: ReactNode } & React.InputHTMLAttributes<HTMLInputElement>) {
  return (
    <label className="block space-y-1.5">
      <span className="text-sm text-zinc-300">{label}</span>
      <input
        className="h-10 w-full rounded-lg border border-line-strong/70 bg-canvas px-3 text-sm text-zinc-100 transition-colors placeholder:text-zinc-600 hover:border-line-strong focus:border-accent focus:outline-none focus:ring-2 focus:ring-accent/20"
        {...rest}
      />
      {hint && <span className="block text-xs text-zinc-500">{hint}</span>}
    </label>
  )
}

export function Frame({ title, subtitle, children }: { title: string; subtitle: ReactNode; children: ReactNode }) {
  useEffect(() => {
    nameTab(title)
    return () => nameTab('')
  }, [title])
  const name = useName()
  return (
    <main className="flex min-h-screen items-center justify-center dot-grid p-6 text-zinc-100">
      <div className="w-full max-w-sm space-y-6 rounded-2xl border border-line bg-panel p-6 shadow-2xl shadow-black/40 sm:p-8">
        <div className="space-y-1.5">
          <div className="mb-5 flex items-center gap-2.5 text-base font-semibold tracking-tight">
            <BrandMark /> {name}
          </div>
          <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
          <p className="text-sm text-zinc-400">{subtitle}</p>
        </div>
        {children}
      </div>
    </main>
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

// ssoError is the message a failed single sign-on came back with, taken
// out of the address once read.
function takeSSOError() {
  const q = new URLSearchParams(location.search)
  const msg = q.get('sso_error') ?? ''
  if (msg || location.pathname === '/login') history.replaceState(null, '', '/')
  return msg
}

// Second is the step after a right password: a code, a passkey, or either
// (ADR-022, ADR-045).
// at is the address the member's passkeys belong to, if it is another one.
type Second = { totp: boolean; passkey?: PasskeyChallenge; at?: string }

export function Login({ onSignedIn, options }: { onSignedIn: (u: User) => void; options?: SignInOptions }) {
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [second, setSecond] = useState<Second | null>(null)
  const [code, setCode] = useState('')
  const [ssoError] = useState(takeSSOError)
  const [passkeyError, setPasskeyError] = useState('')
  const [passkeyBusy, setPasskeyBusy] = useState(false)
  const { busy, error, submit } = useSubmit(async () => {
    try {
      onSignedIn((await api.login(email, password, second ? code : undefined)).user)
    } catch (err) {
      if (err instanceof APIError && err.status === 401 && (err.totpRequired || err.body.passkey_required) && !second) {
        setSecond({ totp: err.totpRequired, passkey: err.body.passkey as PasskeyChallenge | undefined, at: err.body.passkey_at as string | undefined })
        throw new CodeAsked()
      }
      throw err
    }
  })
  const withPasskey = async (run: () => Promise<User>) => {
    setPasskeyBusy(true)
    setPasskeyError('')
    try {
      onSignedIn(await run())
    } catch (e) {
      if (!cancelled(e)) setPasskeyError(e instanceof Error ? e.message : String(e))
      setPasskeyBusy(false)
    }
  }
  // A passkey alone: the browser offers the ones it has for this site.
  const passkeySignIn = () => withPasskey(async () => (await api.passkeyLoginFinish(await usePasskey(await api.passkeyLoginBegin()))).user)
  // A passkey in place of the code, after the password.
  const passkeySecond = (ch: PasskeyChallenge) => withPasskey(async () => (await api.login(email, password, undefined, await usePasskey(ch))).user)
  const next = encodeURIComponent(location.pathname === '/login' ? '/' : location.pathname + location.search)

  if (second) {
    const back = () => { setSecond(null); setCode(''); setPasskeyError('') }
    return (
      <Frame title="Two-factor sign-in"
        subtitle={second.totp ? 'Enter the 6-digit code from your authenticator app.' : 'Confirm it is you with your passkey.'}>
        {second.passkey && passkeysWork() && (
          <div className="space-y-2">
            <Button variant={second.totp ? 'secondary' : 'primary'} busy={passkeyBusy} className="h-10 w-full"
              onClick={() => passkeySecond(second.passkey!)} autoFocus={!second.totp}>
              <Icon name="key" /> Use your passkey
            </Button>
            {passkeyError && <ErrorNote>{passkeyError}</ErrorNote>}
          </div>
        )}
        {second.totp && (
          <form onSubmit={submit} className="space-y-4">
            <Field label="Code" required autoFocus inputMode="numeric" autoComplete="one-time-code" spellCheck={false} maxLength={64}
              placeholder="123456" value={code} onChange={(e) => setCode(e.target.value)}
              hint="Lost your phone? Enter one of your recovery codes instead." />
            {error && <ErrorNote>{error}</ErrorNote>}
            <Button type="submit" variant="primary" busy={busy} className="h-10 w-full">Verify</Button>
          </form>
        )}
        {!second.passkey && (second.totp ? second.at && (
          <p className="text-xs text-zinc-500">Your passkey belongs to <a className="break-all text-zinc-300 underline" href={second.at}>{second.at}</a> and works only there.</p>
        ) : (
          <div className="space-y-3">
            <p className="text-sm text-zinc-300">Your passkey belongs to {second.at ? <span className="break-all font-mono text-xs">{second.at}</span> : 'another address of this dashboard'} and works only there. Once signed in, you can add one for this address too, under Settings.</p>
            {(second.at ?? options?.dashboard_url) && <Button variant="primary" className="h-10 w-full" onClick={() => location.assign((second.at ?? options?.dashboard_url)!)}>Sign in there</Button>}
          </div>
        ))}
        <button type="button" className="text-xs text-zinc-500 hover:text-zinc-300" onClick={back}>
          Back to email and password
        </button>
      </Frame>
    )
  }
  const sso = options?.sso ?? []
  const passkeys = options?.passkeys && passkeysWork()
  return (
    <Frame title="Sign in" subtitle={`Use your ${useName()} account.`}>
      {ssoError && <ErrorNote>Single sign-on did not work: {ssoError}</ErrorNote>}
      {(sso.length > 0 || passkeys) && (
        <div className="space-y-2">
          {sso.map((p) => (
            <a key={p.id} href={`/api/v1/auth/sso/${p.id}/start?next=${next}`}
              className="flex w-full items-center justify-center gap-2 rounded-lg border border-line bg-panel px-3 py-2 text-sm font-medium text-zinc-100 hover:border-zinc-500">
              <ProviderMark id={p.id} /> Continue with {p.name}
            </a>
          ))}
          {passkeys && (
            <Button className="h-10 w-full" busy={passkeyBusy} onClick={passkeySignIn}><Icon name="key" /> Sign in with a passkey</Button>
          )}
          {passkeyError && <ErrorNote>{passkeyError}</ErrorNote>}
          <div className="flex items-center gap-3 pt-2 text-xs text-zinc-500">
            <span className="h-px flex-1 bg-line" /> or with your password <span className="h-px flex-1 bg-line" />
          </div>
        </div>
      )}
      <form onSubmit={submit} className="space-y-4">
        <Field label="Email" type="email" autoComplete="username webauthn" required autoFocus={sso.length === 0} value={email}
          onChange={(e) => setEmail(e.target.value)} />
        <Field label="Password" type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
        {error && <ErrorNote>{error}</ErrorNote>}
        <Button type="submit" variant="primary" busy={busy} className="h-10 w-full">Sign in</Button>
      </form>
      {options?.dashboard_url && (
        <p className="text-xs text-zinc-500">
          Single sign-on and passkeys work at <a className="text-zinc-300 underline" href={options.dashboard_url}>{options.dashboard_url}</a>.
        </p>
      )}
      <p className="text-xs text-zinc-500">
        Forgot it? On the server, run <code className="mt-1 block text-zinc-300 [overflow-wrap:anywhere]">slipd admin password --email you@example.com</code>
      </p>
    </Frame>
  )
}

// ProviderMark is a provider's small logo on its sign-in button.
function ProviderMark({ id }: { id: string }) {
  if (id === 'github') {
    return (
      <svg viewBox="0 0 16 16" className="size-4" aria-hidden fill="currentColor">
        <path d="M8 0a8 8 0 0 0-2.53 15.59c.4.07.55-.17.55-.38v-1.33c-2.23.48-2.7-1.07-2.7-1.07-.36-.92-.89-1.17-.89-1.17-.73-.5.06-.49.06-.49.8.06 1.23.83 1.23.83.71 1.22 1.87.87 2.33.66.07-.52.28-.87.5-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82a7.6 7.6 0 0 1 4 0c1.53-1.03 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.28.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48v2.2c0 .21.15.46.55.38A8 8 0 0 0 8 0Z" />
      </svg>
    )
  }
  if (id === 'google') {
    return (
      <svg viewBox="0 0 24 24" className="size-4" aria-hidden>
        <path fill="#4285F4" d="M23.5 12.3c0-.8-.1-1.6-.2-2.3H12v4.5h6.5a5.6 5.6 0 0 1-2.4 3.6v3h3.9c2.2-2.1 3.5-5.1 3.5-8.8Z" />
        <path fill="#34A853" d="M12 24c3.2 0 6-1.1 7.9-2.9l-3.9-3c-1.1.7-2.4 1.2-4 1.2-3.1 0-5.7-2.1-6.6-4.9H1.4v3.1A12 12 0 0 0 12 24Z" />
        <path fill="#FBBC05" d="M5.4 14.4a7.2 7.2 0 0 1 0-4.7V6.6h-4a12 12 0 0 0 0 10.8l4-3Z" />
        <path fill="#EA4335" d="M12 4.8c1.7 0 3.3.6 4.5 1.8l3.4-3.4A12 12 0 0 0 1.4 6.6l4 3.1C6.3 6.9 8.9 4.8 12 4.8Z" />
      </svg>
    )
  }
  return <Icon name="key" />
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
      subtitle="Make the owner account. The setup code proves this server is yours: the installer printed it when it finished."
    >
      <form onSubmit={submit} className="space-y-4">
        <Field label="Setup code" required autoFocus placeholder="K7QXM-3RTZP" autoComplete="off" spellCheck={false}
          value={code} onChange={(e) => setCode(e.target.value)}
          hint={<>Lost it? On the server, run <code className="text-zinc-300">sudo cat /var/lib/slipd/setup-code</code></>} />
        <Field label="Email" type="email" autoComplete="username" required value={email} onChange={(e) => setEmail(e.target.value)} />
        <Field label="Password" type="password" autoComplete="new-password" required minLength={12} value={password}
          onChange={(e) => setPassword(e.target.value)} hint="At least 12 characters." />
        <Field label="Password again" type="password" autoComplete="new-password" required value={again}
          onChange={(e) => setAgain(e.target.value)} aria-invalid={mismatch} hint={mismatch ? 'Does not match yet.' : undefined} />
        {error && <ErrorNote>{error}</ErrorNote>}
        <Button type="submit" variant="primary" busy={busy} className="h-10 w-full">Create account</Button>
      </form>
    </Frame>
  )
}
