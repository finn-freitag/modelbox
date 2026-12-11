import { useMemo, useState } from 'react'
import { Boxes, Pencil, Plus, Search, Trash2, Users as UsersIcon } from 'lucide-react'
import { useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { qk, useAction, useDeployments, useUsers } from '../api/hooks'
import { ROLES } from '../api/types'
import type { Role, User } from '../api/types'
import { useAuth } from '../auth'
import { Badge, Confirm, Empty, ErrorBox, Field, Modal, PageHead, Skeleton, Switch } from '../components/ui'
import { useToast } from '../components/toast'
import { errorMessage, formatRelative } from '../lib/format'

const ROLE_HINT: Record<Role, string> = {
  user: 'Uses granted models, manages own API keys.',
  installer: 'Also deploys models from the catalog and manages own deployments.',
  admin: 'Full access: users, nodes, settings, audit log.',
}

export function Users() {
  const { me } = useAuth()
  const users = useUsers()
  const [q, setQ] = useState('')
  const [edit, setEdit] = useState<User | 'new' | null>(null)
  const [grants, setGrants] = useState<User | null>(null)
  const [del, setDel] = useState<User | null>(null)
  const remove = useAction((u: User) => api.deleteUser(u.id), { invalidate: [qk.users], success: 'User deleted', onSuccess: () => setDel(null) })
  const list = (users.data ?? []).filter((u) => !q || `${u.name} ${u.email}`.toLowerCase().includes(q.toLowerCase()))

  return (
    <div className="page">
      <PageHead
        title="Users"
        actions={
          <button className="btn btn-primary" onClick={() => setEdit('new')}>
            <Plus size={14} /> New user
          </button>
        }
      />
      <div className="toolbar">
        <label className="search">
          <Search size={16} aria-hidden />
          <input type="search" placeholder="Search users" aria-label="Search users" value={q} onChange={(e) => setQ(e.target.value)} />
        </label>
      </div>
      {users.isPending ? (
        <Skeleton card lines={6} />
      ) : users.isError ? (
        <ErrorBox error={users.error} retry={() => users.refetch()} />
      ) : list.length === 0 ? (
        <Empty icon={<UsersIcon size={28} />} title="No users found" />
      ) : (
        <div className="card card-flush">
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">User</th>
                  <th scope="col">Role</th>
                  <th scope="col">Status</th>
                  <th scope="col">Last login</th>
                  <th scope="col">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {list.map((u) => (
                  <tr key={u.id} className={u.disabled ? 'row-dim' : ''}>
                    <td>
                      <strong>{u.name || u.email}</strong>
                      {u.id === me.user.id && <span className="muted small"> (you)</span>}
                      {u.name && <div className="muted small">{u.email}</div>}
                    </td>
                    <td>
                      <Badge tone={u.role === 'admin' ? 'warn' : u.role === 'installer' ? 'info' : 'neutral'}>{u.role}</Badge>
                    </td>
                    <td>{u.disabled ? <Badge tone="error">disabled</Badge> : <Badge tone="ok">active</Badge>}</td>
                    <td className="small">{formatRelative(u.last_login_at)}</td>
                    <td className="actions">
                      <button className="icon-btn" aria-label={`Model access of ${u.email}`} title="Model access" onClick={() => setGrants(u)}>
                        <Boxes size={16} />
                      </button>
                      <button className="icon-btn" aria-label={`Edit ${u.email}`} title="Edit" onClick={() => setEdit(u)}>
                        <Pencil size={16} />
                      </button>
                      <button className="icon-btn icon-danger" aria-label={`Delete ${u.email}`} title="Delete" onClick={() => setDel(u)} disabled={u.id === me.user.id}>
                        <Trash2 size={16} />
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
      {edit && <UserDialog user={edit === 'new' ? null : edit} onClose={() => setEdit(null)} />}
      {grants && <GrantsDialog user={grants} onClose={() => setGrants(null)} />}
      {del && (
        <Confirm
          title={`Delete ${del.email}?`}
          danger
          confirmLabel="Delete user"
          requireText={del.email}
          busy={remove.isPending}
          onClose={() => setDel(null)}
          onConfirm={() => remove.mutate(del)}
          text="Their API keys and sessions are deleted. Deployments they created remain. Consider disabling the account instead."
        />
      )}
    </div>
  )
}

function UserDialog({ user, onClose }: { user: User | null; onClose: () => void }) {
  const toast = useToast()
  const qc = useQueryClient()
  const [email, setEmail] = useState(user?.email ?? '')
  const [name, setName] = useState(user?.name ?? '')
  const [role, setRole] = useState<Role>(user?.role ?? 'user')
  const [disabled, setDisabled] = useState(user?.disabled ?? false)
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const pwErr = password && password.length < 12 ? 'At least 12 characters' : undefined
  const problem = !user && !/^[^@\s]+@[^@\s]+$/.test(email) ? 'Enter a valid e-mail' : !user && !password ? 'Set an initial password' : pwErr

  const submit = async () => {
    if (problem) return toast(problem, 'error')
    setBusy(true)
    try {
      if (user) {
        await api.updateUser(user.id, {
          name: name !== user.name ? name : undefined,
          role: role !== user.role ? role : undefined,
          disabled: disabled !== user.disabled ? disabled : undefined,
          password: password || undefined,
        })
        toast('User saved')
      } else {
        await api.createUser({ email: email.trim(), name: name.trim() || undefined, role, password })
        toast(`User ${email} created`)
      }
      qc.invalidateQueries({ queryKey: qk.users })
      onClose()
    } catch (e) {
      toast(errorMessage(e), 'error')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      title={user ? `Edit ${user.email}` : 'New user'}
      onClose={onClose}
      onSubmit={submit}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {user ? 'Save' : 'Create user'}
          </button>
        </>
      }
    >
      <div className="stack">
        {!user && (
          <Field label="E-mail">
            <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} autoComplete="off" autoFocus />
          </Field>
        )}
        <Field label="Name">
          <input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} />
        </Field>
        <fieldset className="fieldset">
          <legend className="field-label">Role</legend>
          {ROLES.map((r) => (
            <label key={r} className="check">
              <input type="radio" name="role" checked={role === r} onChange={() => setRole(r)} />
              <span>
                <strong>{r}</strong> <span className="muted small">{ROLE_HINT[r]}</span>
              </span>
            </label>
          ))}
        </fieldset>
        <Field
          label={user ? 'Reset password (optional)' : 'Initial password'}
          hint={user ? 'Setting a password signs the user out everywhere, revokes all of their API keys and makes them choose a new password at the next login.' : 'At least 12 characters. Share it securely; the user can change it under Account.'}
          error={pwErr}
        >
          <input type="password" value={password} autoComplete="new-password" onChange={(e) => setPassword(e.target.value)} />
        </Field>
        {user && <Switch checked={disabled} onChange={setDisabled} label="Account disabled (cannot log in, API keys stop working)" showLabel />}
      </div>
    </Modal>
  )
}

/** Model grants are stored on deployments; this edits them from the user's perspective. */
function GrantsDialog({ user, onClose }: { user: User; onClose: () => void }) {
  const deps = useDeployments()
  const toast = useToast()
  const qc = useQueryClient()
  const initial = useMemo(() => new Set((deps.data ?? []).filter((d) => d.grants.includes(user.id)).map((d) => d.id)), [deps.data, user.id])
  const [sel, setSel] = useState<Set<string> | null>(null)
  const cur = sel ?? initial
  const [busy, setBusy] = useState(false)
  const save = async () => {
    setBusy(true)
    try {
      for (const d of deps.data ?? []) {
        const want = cur.has(d.id)
        if (want === d.grants.includes(user.id)) continue
        await api.updateDeployment(d.id, { grants: want ? [...d.grants, user.id] : d.grants.filter((g) => g !== user.id) })
      }
      qc.invalidateQueries({ queryKey: qk.deployments })
      toast('Model access saved')
      onClose()
    } catch (e) {
      toast(errorMessage(e), 'error')
    } finally {
      setBusy(false)
    }
  }
  return (
    <Modal
      title={`Model access: ${user.name || user.email}`}
      onClose={onClose}
      onSubmit={save}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy || !sel}>
            Save
          </button>
        </>
      }
    >
      {user.role === 'admin' && <div className="alert alert-info">Admins can use every model regardless of grants.</div>}
      {deps.isPending ? (
        <Skeleton lines={4} />
      ) : deps.isError ? (
        <ErrorBox error={deps.error} />
      ) : (
        <ul className="check-list check-list-tall">
          {deps.data.map((d) => (
            <li key={d.id}>
              <label className="check">
                <input
                  type="checkbox"
                  checked={d.available_to_all || cur.has(d.id)}
                  disabled={d.available_to_all}
                  onChange={() => {
                    const n = new Set(cur)
                    if (n.has(d.id)) n.delete(d.id)
                    else n.add(d.id)
                    setSel(n)
                  }}
                />
                <span>
                  {d.name} <code className="muted small">{d.slug}</code>
                  {d.available_to_all && <span className="muted small"> · available to all users</span>}
                </span>
              </label>
            </li>
          ))}
        </ul>
      )}
    </Modal>
  )
}
