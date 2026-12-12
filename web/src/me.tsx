import { createContext, useContext } from 'react'
import { can, type Role, type User } from './api'

// MeContext is the signed-in member, for pages that show only what their
// role allows (ADR-031). slipd checks every request anyway.
export const MeContext = createContext<User | null>(null)

export const useMe = () => useContext(MeContext)

// useCan reports whether the signed-in member's role is at least role.
export function useCan(role: Role) {
  const me = useMe()
  return me ? can(me, role) : false
}
