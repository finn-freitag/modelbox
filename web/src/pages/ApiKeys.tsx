import { useMemo, useState } from 'react'
import { useSearchParams } from 'react-router'
import { KeyRound, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { api } from '../api/client'
import { qk, useAction, useApiKeys, useModels } from '../api/hooks'
import type { ApiKey, ApiKeyCreated, ApiKeyScope, ApiKeyUpdate } from '../api/types'
import { useAuth } from '../auth'
import { Badge, Confirm, Empty, ErrorBox, Field, Modal, OneTimeSecret, PageHead, Segmented, Skeleton } from '../components/ui'
import { formatDateTime, formatRelative } from '../lib/format'

const SCOPES: { id: ApiKeyScope; label: string; hint: string }[] = [
  { id: 'inference', label: 'Inference', hint: 'OpenAI-compatible /v1 and native /api/v1/models APIs' },
  { id: 'mcp', label: 'MCP', hint: 'Model Context Protocol servers /mcp and /mcp/{slug}' },
  { id: 'manage', label: 'Manage', hint: 'Management API (automation); acts with your role' },
]

const EXPIRY: { days: number; label: string }[] = [
  { days: 7, label: '7 days' },
  { days: 30, label: '30 days' },
  { days: 90, label: '90 days' },
  { days: 365, label: '1 year' },
  { days: 0, label: 'Never' },
]

export function ApiKeys() {
  const { can } = useAuth()
  const [params, setParams] = useSearchParams()
  const isAdmin = can('api_keys.manage_all')
  const [scope, setScope] = useState<'mine' | 'all'>('mine')
  const keys = useApiKeys(scope === 'all')
  const models = useModels()
  const [creating, setCreating] = useState(params.get('new') === '1')
  const [del, setDel] = useState<ApiKey | null>(null)
  const [edit, setEdit] = useState<ApiKey | null>(null)
  const [rotate, setRotate] = useState<ApiKey | null>(null)
  const [rotated, setRotated] = useState<ApiKeyCreated | null>(null)
  const doRotate = useAction((k: ApiKey) => api.rotateApiKey(k.id), {
    invalidate: [qk.apiKeys(false), qk.apiKeys(true)],
    onSuccess: (r) => {
      setRotate(null)
      setRotated(r)
    },
  })
  const remove = useAction((k: ApiKey) => api.deleteApiKey(k.id), {
    invalidate: [qk.apiKeys(false), qk.apiKeys(true)],
    success: 'API key revoked',
    onSuccess: () => setDel(null),
  })
  const slugOf = useMemo(() => new Map((models.data ?? []).map((m) => [m.id ?? '', m.slug])), [models.data])

  const closeCreate = () => {
    setCreating(false)
    if (params.has('new')) setParams({}, { replace: true })
  }

  return (
    <div className="page">
      <PageHead
        title="API keys"
        sub="Keys let apps and AI assistants use your models. A key can never do more than its owner."
        actions={
          <button className="btn btn-primary" onClick={() => setCreating(true)}>
            <Plus size={14} /> New key
          </button>
        }
      />
      {isAdmin && (
        <Segmented
          label="Show keys"
          value={scope}
          onChange={setScope}
          options={[
            { id: 'mine', label: 'My keys' },
            { id: 'all', label: 'All users' },
          ]}
        />
      )}
      {keys.isPending ? (
        <Skeleton card lines={5} />
      ) : keys.isError ? (
        <ErrorBox error={keys.error} retry={() => keys.refetch()} />
      ) : keys.data.length === 0 ? (
        <Empty
          icon={<KeyRound size={28} />}
          title="No API keys"
          action={
            <button className="btn btn-primary" onClick={() => setCreating(true)}>
              <Plus size={14} /> Create your first key
            </button>
          }
        >
          Create a key for each app or device so you can revoke them individually.
        </Empty>
      ) : (
        <div className="card card-flush">
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  {scope === 'all' && <th scope="col">Owner</th>}
                  <th scope="col">Scopes</th>
                  <th scope="col">Models</th>
                  <th scope="col">Rate limit</th>
                  <th scope="col">Expires</th>
                  <th scope="col">Last used</th>
                  <th scope="col">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {keys.data.map((k) => {
                  const expired = !!k.expires_at && Date.parse(k.expires_at) < Date.now()
                  return (
                    <tr key={k.id} className={expired ? 'row-dim' : ''}>
                      <td>
                        <strong>{k.name}</strong>
                        <div>
                          <code className="muted small">{k.prefix}…</code>
                        </div>
                      </td>
                      {scope === 'all' && <td className="small">{k.user_email ?? k.user_id}</td>}
                      <td>
                        <span className="row gap-xs wrap">
                          {k.scopes.map((s) => (
                            <Badge key={s} tone={s === 'manage' ? 'warn' : 'accent'}>
                              {s}
                            </Badge>
                          ))}
                        </span>
                      </td>
                      <td className="small">
                        {k.all_models ? (
                          'All my models'
                        ) : k.deployment_ids.length === 0 ? (
                          <span className="muted">none</span>
                        ) : (
                          <span title={k.deployment_ids.map((id) => slugOf.get(id) ?? id).join(', ')}>
                            {k.deployment_ids
                              .slice(0, 2)
                              .map((id) => slugOf.get(id) ?? 'unavailable')
                              .join(', ')}
                            {k.deployment_ids.length > 2 && ` +${k.deployment_ids.length - 2}`}
                          </span>
                        )}
                      </td>
                      <td className="small">
                        {k.rate_limit_per_minute ? `${k.rate_limit_per_minute}/min` : <span className="muted">default</span>}
                        <ModelLimits limits={k.model_rate_limits ?? {}} slugOf={slugOf} />
                      </td>
                      <td className="small">
                        {!k.expires_at ? <span className="muted">never</span> : expired ? <Badge tone="error">expired</Badge> : <span title={formatDateTime(k.expires_at)}>{formatRelative(k.expires_at)}</span>}
                      </td>
                      <td className="small">{formatRelative(k.last_used_at)}</td>
                      <td className="actions">
                        <button className="icon-btn" aria-label={`Edit ${k.name}`} title="Edit" onClick={() => setEdit(k)}>
                          <Pencil size={16} />
                        </button>
                        <button className="icon-btn" aria-label={`Rotate secret of ${k.name}`} title="Rotate secret" onClick={() => setRotate(k)}>
                          <RefreshCw size={16} />
                        </button>
                        <button className="icon-btn icon-danger" aria-label={`Revoke ${k.name}`} title="Revoke" onClick={() => setDel(k)}>
                          <Trash2 size={16} />
                        </button>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}
      {creating && <KeyDialog onClose={closeCreate} />}
      {edit && <KeyDialog key={edit.id} existing={edit} onClose={() => setEdit(null)} />}
      {rotate && (
        <Confirm
          title={`Rotate the secret of "${rotate.name}"?`}
          confirmLabel="Rotate secret"
          busy={doRotate.isPending}
          onClose={() => setRotate(null)}
          onConfirm={() => doRotate.mutate(rotate)}
          text="A new secret is generated and shown once. The current secret stops working immediately; scopes, models and limits stay the same."
        />
      )}
      {rotated && (
        <Modal
          title="New secret"
          onClose={() => setRotated(null)}
          footer={
            <button className="btn btn-primary" onClick={() => setRotated(null)}>
              Done
            </button>
          }
        >
          <div className="stack">
            <OneTimeSecret value={rotated.secret} what="API key" />
            <p className="muted small">Replace the old secret in every app that uses “{rotated.api_key.name}”.</p>
          </div>
        </Modal>
      )}
      {del && (
        <Confirm
          title={`Revoke "${del.name}"?`}
          danger
          confirmLabel="Revoke key"
          busy={remove.isPending}
          onClose={() => setDel(null)}
          onConfirm={() => remove.mutate(del)}
          text="Apps using this key stop working immediately. This cannot be undone."
        />
      )}
    </div>
  )
}

/** Summary of a key's per-model rate limits; the tooltip lists all of them. */
function ModelLimits({ limits, slugOf }: { limits: Record<string, number>; slugOf: Map<string, string> }) {
  const entries = Object.entries(limits)
  if (entries.length === 0) return null
  return (
    <div className="muted" title={entries.map(([id, n]) => `${slugOf.get(id) ?? 'unavailable'}: ${n}/min`).join('\n')}>
      {entries.length === 1 ? `${slugOf.get(entries[0][0]) ?? 'unavailable'}: ${entries[0][1]}/min` : `${entries.length} models with own limit`}
    </div>
  )
}

const validRate = (s: string) => /^\d+$/.test(s) && Number(s) >= 1 && Number(s) <= 100000

/** Expiry choice: days from now, 0 = never, -1 = keep the current expiry (edit only). */
const KEEP = -1

/** Create a key, or edit an existing one (existing set; the secret is unchanged). */
function KeyDialog({ existing, onClose }: { existing?: ApiKey; onClose: () => void }) {
  const { can, me } = useAuth()
  const models = useModels()
  const [name, setName] = useState(existing?.name ?? '')
  const [scopes, setScopes] = useState<ApiKeyScope[]>(existing?.scopes ?? ['inference', 'mcp'])
  const [allModels, setAllModels] = useState(existing?.all_models ?? true)
  const [ids, setIds] = useState<string[]>(existing?.deployment_ids ?? [])
  const [days, setDays] = useState(existing ? KEEP : 90)
  const [rate, setRate] = useState(existing?.rate_limit_per_minute ? String(existing.rate_limit_per_minute) : '')
  const [modelRates, setModelRates] = useState<Record<string, string>>(() =>
    Object.fromEntries(Object.entries(existing?.model_rate_limits ?? {}).map(([id, n]) => [id, String(n)])),
  )
  const [created, setCreated] = useState<ApiKeyCreated | null>(null)
  // Only limits of models the key can use are shown and saved.
  const usable = (id: string) => allModels || ids.includes(id)
  const limitModels = (models.data ?? []).filter((m) => !!m.id && usable(m.id))
  const setRates = Object.entries(modelRates).filter(([id, v]) => v && usable(id))
  const modelLimits = () => Object.fromEntries(setRates.map(([id, v]) => [id, Number(v)]))
  const expiresAt = days > 0 ? new Date(Date.now() + days * 86400000).toISOString() : null
  const create = useAction(
    () =>
      api.createApiKey({
        name: name.trim(),
        scopes,
        all_models: allModels,
        deployment_ids: allModels ? [] : ids,
        expires_at: expiresAt,
        rate_limit_per_minute: rate ? Number(rate) : null,
        model_rate_limits: modelLimits(),
      }),
    { invalidate: [qk.apiKeys(false), qk.apiKeys(true)], onSuccess: setCreated },
  )
  const update = useAction(
    () => {
      const req: ApiKeyUpdate = {
        name: name.trim(),
        scopes,
        all_models: allModels,
        deployment_ids: allModels ? [] : ids,
        rate_limit_per_minute: rate ? Number(rate) : null,
        model_rate_limits: modelLimits(),
      }
      if (days !== KEEP) req.expires_at = expiresAt
      return api.updateApiKey(existing!.id, req)
    },
    { invalidate: [qk.apiKeys(false), qk.apiKeys(true)], success: 'API key updated', onSuccess: onClose },
  )
  const save = existing ? update : create
  const rateErr = rate && !validRate(rate) ? 'Enter 1–100000 or leave empty' : undefined
  const modelRateErr = setRates.some(([, v]) => !validRate(v)) ? 'Model rate limits must be 1–100000 or empty' : undefined
  const problem = !name.trim() ? 'Enter a name' : scopes.length === 0 ? 'Select at least one scope' : !allModels && ids.length === 0 ? 'Select at least one model' : (rateErr ?? modelRateErr)
  // Editing another user's key (admins): show every scope, the server checks the owner's role.
  const foreign = !!existing && existing.user_id !== me.user.id
  const allowedScopes = SCOPES.filter((s) => s.id !== 'manage' || can('deployments.create') || foreign || scopes.includes('manage'))
  const expiry = existing
    ? [
        {
          days: KEEP,
          label: existing.expires_at ? `Keep (${Date.parse(existing.expires_at) < Date.now() ? 'expired' : formatRelative(existing.expires_at)})` : 'Keep (never)',
        },
        ...EXPIRY.map((x) => ({ ...x, label: x.days ? `${x.label} from now` : x.label })),
      ]
    : EXPIRY

  if (created)
    return (
      <Modal
        title="API key created"
        onClose={onClose}
        footer={
          <button className="btn btn-primary" onClick={onClose}>
            Done
          </button>
        }
      >
        <div className="stack">
          <OneTimeSecret value={created.secret} what="API key" />
          <p className="muted small">
            Use it as <code>Authorization: Bearer {created.api_key.prefix}…</code> (or the <code>x-api-key</code> header). Never put it into URLs.
          </p>
        </div>
      </Modal>
    )

  return (
    <Modal
      title={existing ? `Edit “${existing.name}”` : 'New API key'}
      onClose={onClose}
      onSubmit={() => !problem && save.mutate(undefined)}
      footer={
        <>
          {problem && name && <span className="field-error footer-problem">{problem}</span>}
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn btn-primary" disabled={!!problem || save.isPending}>
            {existing ? 'Save changes' : 'Create key'}
          </button>
        </>
      }
    >
      <div className="stack">
        {existing && (
          <p className="muted small">
            The secret (<code>{existing.prefix}…</code>) stays the same. Apps using the key pick up the changes with their next request.
          </p>
        )}
        <Field label="Name" hint="Where the key is used, e.g. “Nextcloud” or “Laptop – Claude Desktop”.">
          <input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} autoFocus />
        </Field>
        <fieldset className="fieldset">
          <legend className="field-label">Scopes</legend>
          {allowedScopes.map((s) => (
            <label key={s.id} className="check">
              <input type="checkbox" checked={scopes.includes(s.id)} onChange={() => setScopes(scopes.includes(s.id) ? scopes.filter((x) => x !== s.id) : [...scopes, s.id])} />
              <span>
                <strong>{s.label}</strong> <span className="muted small">{s.hint}</span>
              </span>
            </label>
          ))}
        </fieldset>
        <fieldset className="fieldset">
          <legend className="field-label">Models</legend>
          <Segmented
            label="Model access"
            value={allModels ? 'all' : 'some'}
            onChange={(v) => setAllModels(v === 'all')}
            options={[
              { id: 'all', label: 'All my models' },
              { id: 'some', label: 'Selected models' },
            ]}
          />
          {allModels ? (
            <p className="muted small">Includes models you get access to later. Access always follows your current grants{me.user.role === 'admin' ? '' : ' and role'}.</p>
          ) : (
            <ul className="check-list">
              {(models.data ?? []).map((m) => (
                <li key={m.slug}>
                  <label className="check">
                    <input type="checkbox" checked={!!m.id && ids.includes(m.id)} onChange={() => m.id && setIds(ids.includes(m.id) ? ids.filter((x) => x !== m.id) : [...ids, m.id])} />
                    <span>
                      {m.name} <code className="muted small">{m.slug}</code>
                    </span>
                  </label>
                </li>
              ))}
              {models.data?.length === 0 && <li className="muted small">You cannot use any model yet.</li>}
            </ul>
          )}
        </fieldset>
        <div className="grid-2">
          <Field label="Expires after">
            <select value={days} onChange={(e) => setDays(Number(e.target.value))}>
              {expiry.map((x) => (
                <option key={x.days} value={x.days}>
                  {x.label}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Rate limit (requests/min)" hint="Empty = instance default." error={rateErr}>
            <input value={rate} inputMode="numeric" placeholder="default" onChange={(e) => setRate(e.target.value)} />
          </Field>
        </div>
        {limitModels.length > 0 && (
          <fieldset className="fieldset">
            <legend className="field-label">Rate limits per model (requests/min)</legend>
            <p className="muted small">A model with its own limit is counted separately. Models left empty share the key&apos;s rate limit above.</p>
            <ul className="check-list">
              {limitModels.map((m) => (
                <li key={m.slug}>
                  <label className="model-rate">
                    <span>
                      {m.name} <code className="muted small">{m.slug}</code>
                    </span>
                    <input
                      value={modelRates[m.id!] ?? ''}
                      inputMode="numeric"
                      placeholder="shared"
                      aria-invalid={!!modelRates[m.id!] && !validRate(modelRates[m.id!])}
                      onChange={(e) => setModelRates({ ...modelRates, [m.id!]: e.target.value.trim() })}
                    />
                  </label>
                </li>
              ))}
            </ul>
          </fieldset>
        )}
      </div>
    </Modal>
  )
}
