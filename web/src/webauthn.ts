// Passkeys in the browser (ADR-045). slipd sends WebAuthn options and
// takes credentials as JSON, with binary fields in URL-safe base64; the
// browser's API wants and gives ArrayBuffers.
import type { PasskeyAnswer, PasskeyChallenge } from './api'

const fromB64 = (s: string) => {
  const b = atob(s.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(s.length / 4) * 4, '='))
  return Uint8Array.from(b, (c) => c.charCodeAt(0)).buffer
}

const toB64 = (buf: ArrayBuffer | null | undefined) => {
  if (!buf) return undefined
  let s = ''
  for (const b of new Uint8Array(buf)) s += String.fromCharCode(b)
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

type Descriptor = { id: string; type: string; transports?: string[] }

const descriptors = (list?: Descriptor[]) => list?.map((d) => ({ ...d, id: fromB64(d.id) })) as PublicKeyCredentialDescriptor[] | undefined

// passkeysWork reports whether this browser can use passkeys at all.
export const passkeysWork = () => typeof window !== 'undefined' && !!window.PublicKeyCredential && !!navigator.credentials

// cancelled tells a person closing the browser's passkey prompt from a
// real failure, which is worth showing.
export const cancelled = (e: unknown) => e instanceof DOMException && (e.name === 'NotAllowedError' || e.name === 'AbortError')

// usePasskey answers a sign-in challenge with a passkey on this device.
export async function usePasskey(ch: PasskeyChallenge): Promise<PasskeyAnswer> {
  const o = ch.options.publicKey as Record<string, unknown> & { challenge: string; allowCredentials?: Descriptor[] }
  const cred = (await navigator.credentials.get({
    publicKey: { ...o, challenge: fromB64(o.challenge), allowCredentials: descriptors(o.allowCredentials) } as PublicKeyCredentialRequestOptions,
  })) as PublicKeyCredential | null
  if (!cred) throw new DOMException('no passkey chosen', 'NotAllowedError')
  const r = cred.response as AuthenticatorAssertionResponse
  return {
    challenge: ch.challenge,
    credential: {
      id: cred.id, rawId: toB64(cred.rawId), type: cred.type,
      response: {
        clientDataJSON: toB64(r.clientDataJSON), authenticatorData: toB64(r.authenticatorData),
        signature: toB64(r.signature), userHandle: toB64(r.userHandle),
      },
    },
  }
}

// makePasskey answers a registration challenge with a new passkey.
export async function makePasskey(ch: PasskeyChallenge): Promise<PasskeyAnswer> {
  const o = ch.options.publicKey as Record<string, unknown> & {
    challenge: string
    user: { id: string; name: string; displayName: string }
    excludeCredentials?: Descriptor[]
  }
  const cred = (await navigator.credentials.create({
    publicKey: {
      ...o, challenge: fromB64(o.challenge), user: { ...o.user, id: fromB64(o.user.id) },
      excludeCredentials: descriptors(o.excludeCredentials),
    } as PublicKeyCredentialCreationOptions,
  })) as PublicKeyCredential | null
  if (!cred) throw new DOMException('no passkey made', 'NotAllowedError')
  const r = cred.response as AuthenticatorAttestationResponse
  return {
    challenge: ch.challenge,
    credential: {
      id: cred.id, rawId: toB64(cred.rawId), type: cred.type,
      response: {
        clientDataJSON: toB64(r.clientDataJSON), attestationObject: toB64(r.attestationObject),
        transports: typeof r.getTransports === 'function' ? r.getTransports() : undefined,
      },
    },
  }
}
