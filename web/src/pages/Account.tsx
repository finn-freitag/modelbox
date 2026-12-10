import { useState } from 'react'
import { Loader2 } from 'lucide-react'
import { api, ApiError } from '../api/client'
import { useAuth } from '../auth'
import { Card, Dl, Field, PageHead } from '../components/ui'
import { useToast } from '../components/toast'
import { errorMessage, formatDateTime } from '../lib/format'

/** Password change form, used on the account page and for the forced change after login. */
export function ChangePasswordForm({ onChanged, autoFocus }: { onChanged?: () => void; autoFocus?: boolean }) {
  const toast = useToast()
  const [cur, setCur] = useState('')
  const [next, setNext] = useState('')
  const [rep, setRep] = useState('')
  const [busy, setBusy] = useState(false)
  const [errors, setErrors] = useState<Record<string, string>>({})

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    const errs: Record<string, string> = {}
    if (next.length < 12) errs.new_password = 'At least 12 characters'
    if (next !== rep) errs.repeat = 'Passwords do not match'
    setErrors(errs)
    if (Object.keys(errs).length) return
    setBusy(true)
    try {
      await api.changePassword(cur, next)
      toast('Password changed. Other sessions were signed out.')
      setCur('')
      setNext('')
      setRep('')
      onChanged?.()
    } catch (err) {
      if (err instanceof ApiError && err.details?.fields) setErrors(err.details.fields)
      toast(errorMessage(err), 'error')
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="stack" onSubmit={submit} noValidate>
      <Field label="Current password" error={errors.current_password}>
        <input type="password" autoComplete="current-password" value={cur} onChange={(e) => setCur(e.target.value)} required autoFocus={autoFocus} />
      </Field>
      <Field label="New password" hint="At least 12 characters. A passphrase is easiest to remember." error={errors.new_password}>
        <input type="password" autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} minLength={12} required />
      </Field>
      <Field label="Repeat new password" error={errors.repeat}>
        <input type="password" autoComplete="new-password" value={rep} onChange={(e) => setRep(e.target.value)} required />
      </Field>
      <div>
        <button className="btn btn-primary" disabled={busy || !cur || !next}>
          {busy && <Loader2 size={14} className="spin" />} Change password
        </button>
      </div>
    </form>
  )
}

export function Account() {
  const { me } = useAuth()
  return (
    <div className="page page-narrow">
      <PageHead title="Account" />
      <Card title="Profile">
        <Dl
          items={[
            ['Name', me.user.name || '–'],
            ['E-mail', me.user.email],
            ['Role', me.user.role],
            ['Member since', formatDateTime(me.user.created_at)],
          ]}
        />
      </Card>
      <Card title="Change password">
        <ChangePasswordForm />
      </Card>
    </div>
  )
}
