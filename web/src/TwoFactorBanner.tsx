import { useState } from 'react'
import type { User } from './api'
import { navigate } from './router'
import { Button, Icon } from './ui'

const nudgeKey = 'dokforge.twoFactorNudgeHiddenUntil'

// TwoFactorBanner asks the member to turn two-factor sign-in on, until they
// do or hide it for a fortnight.
export function TwoFactorBanner({ user }: { user: User }) {
  const [hidden, setHidden] = useState(() => Number(localStorage.getItem(nudgeKey) ?? 0) > Date.now())
  if (user.totp || (user.passkeys ?? 0) > 0 || (user.sso?.length ?? 0) > 0 || hidden) return null
  return (
    <div className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-2 border-b border-amber-500/25 bg-amber-500/10 px-4 py-2 text-sm">
      <Icon name="lock" className="size-4 shrink-0 text-amber-300" />
      <span className="min-w-0 flex-1 text-amber-100">
        Protect your account: turn on two-factor sign-in, so a password alone is not enough to get in.
      </span>
      <Button size="sm" variant="primary" onClick={() => navigate('/settings#two-factor')}>Set up</Button>
      <Button size="sm" variant="ghost" onClick={() => {
        localStorage.setItem(nudgeKey, String(Date.now() + 14 * 24 * 3600 * 1000))
        setHidden(true)
      }}>Not now</Button>
    </div>
  )
}
