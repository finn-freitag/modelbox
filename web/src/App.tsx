import { useEffect, useMemo } from 'react'
import type { ReactNode } from 'react'
import { Navigate, Route, Routes, useLocation, useNavigate } from 'react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ShieldOff } from 'lucide-react'
import { api, ApiError, onUnauthorized } from './api/client'
import { qk } from './api/hooks'
import { useLiveEvents } from './api/events'
import type { Permission } from './api/types'
import { AuthCtx, makeAuth, useAuth } from './auth'
import { Layout } from './components/Layout'
import { Empty, ErrorBox, Spinner } from './components/ui'
import { Login } from './pages/Login'
import { Models } from './pages/Models'
import { ModelDetailPage } from './pages/ModelDetail'
import { Catalog } from './pages/Catalog'
import { TemplatePage } from './pages/TemplatePage'
import { Deployments } from './pages/Deployments'
import { Nodes } from './pages/Nodes'
import { ApiKeys } from './pages/ApiKeys'
import { Users } from './pages/Users'
import { SettingsPage } from './pages/Settings'
import { Audit } from './pages/Audit'
import { UsagePage } from './pages/Usage'
import { Account, ChangePasswordForm } from './pages/Account'
import { Logo } from './components/Logo'

export function App() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const loc = useLocation()
  const me = useQuery({
    queryKey: qk.me,
    queryFn: async () => {
      try {
        return await api.me()
      } catch (e) {
        if (e instanceof ApiError && e.status === 401) return null
        throw e
      }
    },
    staleTime: 60_000,
  })

  useEffect(() => {
    onUnauthorized(() => {
      qc.setQueryData(qk.me, null)
    })
  }, [qc])

  const auth = useMemo(() => (me.data ? makeAuth(me.data) : null), [me.data])
  // Until a forced password change is done the server refuses everything but
  // auth/me, auth/logout and auth/change-password (including /events).
  const mustChange = !!auth?.me.must_change_password
  useLiveEvents(!!auth && !mustChange)

  if (me.isPending) {
    return (
      <div className="splash" aria-busy="true">
        <Spinner size={24} />
      </div>
    )
  }
  if (me.isError) {
    return (
      <div className="splash">
        <ErrorBox error={me.error} retry={() => me.refetch()} />
      </div>
    )
  }
  if (!auth) {
    if (loc.pathname !== '/login') {
      const next = loc.pathname + loc.search
      return <Navigate to={`/login${next !== '/' ? `?next=${encodeURIComponent(next)}` : ''}`} replace />
    }
    return (
      <Login
        onLoggedIn={(m) => {
          qc.setQueryData(qk.me, m)
          const next = new URLSearchParams(loc.search).get('next')
          navigate(next && next.startsWith('/') && !next.startsWith('//') ? next : '/', { replace: true })
        }}
      />
    )
  }

  if (mustChange) {
    return (
      <AuthCtx.Provider value={auth}>
        <ForcedPasswordChange
          email={auth.me.user.email}
          onChanged={() => qc.invalidateQueries({ queryKey: qk.me })}
          onLogout={async () => {
            await api.logout().catch(() => {})
            qc.setQueryData(qk.me, null)
          }}
        />
      </AuthCtx.Provider>
    )
  }

  return (
    <AuthCtx.Provider value={auth}>
      <Routes>
        <Route path="/login" element={<Navigate to="/" replace />} />
        <Route element={<Layout />}>
          <Route index element={<Navigate to="/models" replace />} />
          <Route path="models" element={<Models />} />
          <Route path="models/:slug" element={<ModelDetailPage />} />
          <Route path="catalog" element={<Guard perm="catalog.read"><Catalog /></Guard>} />
          <Route path="catalog/:id" element={<Guard perm="catalog.read"><TemplatePage /></Guard>} />
          <Route path="deployments" element={<Guard perm="deployments.create"><Deployments /></Guard>} />
          <Route path="nodes" element={<Guard perm="nodes.read"><Nodes /></Guard>} />
          <Route path="keys" element={<ApiKeys />} />
          <Route path="usage" element={<UsagePage />} />
          <Route path="users" element={<Guard perm="users.manage"><Users /></Guard>} />
          <Route path="settings" element={<Guard perm="settings.manage"><SettingsPage /></Guard>} />
          <Route path="audit" element={<Guard perm="audit.read"><Audit /></Guard>} />
          <Route path="account" element={<Account />} />
          <Route path="*" element={<Empty title="Page not found">This page does not exist.</Empty>} />
        </Route>
      </Routes>
    </AuthCtx.Provider>
  )
}

function Guard({ perm, children }: { perm: Permission; children: ReactNode }) {
  const { can } = useAuth()
  if (!can(perm))
    return (
      <Empty icon={<ShieldOff size={28} />} title="Not available for your role">
        Ask an administrator if you need access.
      </Empty>
    )
  return <>{children}</>
}

/** Shown instead of the app while the account must set a new password. */
function ForcedPasswordChange({ email, onChanged, onLogout }: { email: string; onChanged: () => void; onLogout: () => void }) {
  return (
    <div className="login-wrap">
      <div className="login-card card">
        <div className="login-brand">
          <Logo size={40} />
          <div>
            <h1>Set a new password</h1>
            <p className="muted">{email} must choose a new password before continuing.</p>
          </div>
        </div>
        <ChangePasswordForm onChanged={onChanged} autoFocus />
        <button type="button" className="btn btn-ghost btn-block" onClick={onLogout}>
          Log out
        </button>
      </div>
    </div>
  )
}
