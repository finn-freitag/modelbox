import { useState } from 'react'
import { Info as InfoIcon, Loader2 } from 'lucide-react'
import { api, ApiError, MOCK } from '../api/client'
import { useInfo } from '../api/hooks'
import type { Me } from '../api/types'
import { Field } from '../components/ui'
import { Logo } from '../components/Logo'
import { errorMessage } from '../lib/format'

export function Login({ onLoggedIn }: { onLoggedIn: (m: Me) => void }) {
  const [email, setEmail] = useState(MOCK ? 'admin@example.com' : '')
  const [password, setPassword] = useState(MOCK ? 'mock-password' : '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const info = useInfo()

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      onLoggedIn(await api.login(email.trim(), password))
    } catch (err) {
      if (err instanceof ApiError && err.code === 'rate_limited') setError('Too many attempts. Please wait a moment and try again.')
      else if (err instanceof ApiError && err.status === 401) setError('Invalid e-mail or password.')
      else setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="login-wrap">
      <form className="login-card card" onSubmit={submit} noValidate>
        <div className="login-brand">
          <Logo size={40} />
          <div>
            <h1>modelbox</h1>
            <p className="muted">Local AI models for your office tools</p>
          </div>
        </div>
        {error && (
          <div className="alert alert-error" role="alert">
            {error}
          </div>
        )}
        <Field label="E-mail">
          <input type="email" autoComplete="username" value={email} onChange={(e) => setEmail(e.target.value)} required autoFocus />
        </Field>
        <Field label="Password">
          <input type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} required />
        </Field>
        <button className="btn btn-primary btn-block" disabled={busy || !email || !password}>
          {busy && <Loader2 size={16} className="spin" />} Log in
        </button>
        <details className="first-run">
          <summary>
            <InfoIcon size={14} aria-hidden /> First start?
          </summary>
          <p className="muted small">
            The first administrator is created from <code>MODELBOX_ADMIN_EMAIL</code> and <code>MODELBOX_ADMIN_PASSWORD</code>. If no password was
            set, a random one-time password is printed to the dashboard log (<code>docker compose logs dashboard</code>). Change it after logging in.
          </p>
          {MOCK && <p className="muted small">Mock mode: any password works; use admin@, installer@ or user@example.com to pick a role.</p>}
        </details>
        {info.data && <p className="muted small center">v{info.data.version}</p>}
      </form>
    </div>
  )
}
