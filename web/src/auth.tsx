import { createContext, useContext } from 'react'
import type { Me, Permission } from './api/types'

export interface Auth {
  me: Me
  /** UI hint only: the server enforces authorization independently. */
  can: (p: Permission) => boolean
}

export const AuthCtx = createContext<Auth | null>(null)

export function useAuth(): Auth {
  const a = useContext(AuthCtx)
  if (!a) throw new Error('useAuth outside of AuthCtx')
  return a
}

export function makeAuth(me: Me): Auth {
  const set = new Set(me.permissions)
  return { me, can: (p) => set.has(p) }
}
