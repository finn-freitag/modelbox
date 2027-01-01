import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { qk, useAction, useSettings } from '../api/hooks'
import type { Settings } from '../api/types'
import { useAuth } from '../auth'
import { Card, ErrorBox, Field, PageHead, Skeleton, Switch } from '../components/ui'
import { formatBytes, parseBytes } from '../lib/format'

export function SettingsPage() {
  const s = useSettings()
  return (
    <div className="page page-narrow">
      <PageHead title="Settings" sub="Instance-wide settings. Changes apply immediately and are recorded in the audit log." />
      {s.isPending ? <Skeleton card lines={6} /> : s.isError ? <ErrorBox error={s.error} retry={() => s.refetch()} /> : <SettingsForm initial={s.data} />}
      <CatalogCard />
    </div>
  )
}

function SettingsForm({ initial }: { initial: Settings }) {
  const qc = useQueryClient()
  const [v, setV] = useState(initial)
  const [maxIn, setMaxIn] = useState(formatBytes(initial.max_binary_input_bytes).replace(' ', '').replace('iB', ''))
  const [rate, setRate] = useState(String(initial.default_rate_limit_per_minute))
  const [conc, setConc] = useState(String(initial.default_concurrency_per_key ?? 0))
  const [userConc, setUserConc] = useState(String(initial.max_concurrency_per_user ?? 0))
  const [maxKeys, setMaxKeys] = useState(String(initial.max_api_keys_per_user ?? 0))
  const [overcommit, setOvercommit] = useState(String(initial.default_ram_overcommit ?? 1))
  const [maxQueue, setMaxQueue] = useState(String(initial.max_queue_per_model ?? 0))
  const [queueTimeout, setQueueTimeout] = useState(String(initial.queue_timeout_seconds ?? 0))
  const maxBytes = parseBytes(maxIn)
  const maxErr = maxBytes === null || maxBytes < 1024 || maxBytes > 268435456 ? 'Between 1K and 256M' : undefined
  const rateErr = !/^\d+$/.test(rate) ? 'Whole number, 0 = unlimited' : undefined
  const concErr = !/^\d+$/.test(conc) || Number(conc) > 1000 ? '0–1000, 0 = unlimited' : undefined
  const userConcErr = !/^\d+$/.test(userConc) || Number(userConc) > 10000 ? '0–10000, 0 = unlimited' : undefined
  const maxKeysErr = !/^\d+$/.test(maxKeys) || Number(maxKeys) > 10000 ? '0–10000, 0 = unlimited' : undefined
  const overcommitErr = !/^\d+(\.\d+)?$/.test(overcommit) || Number(overcommit) < 1 || Number(overcommit) > 4 ? '1–4, 1 = no overcommit' : undefined
  const maxQueueErr = !/^\d+$/.test(maxQueue) || Number(maxQueue) > 100000 ? '0–100000, 0 = unlimited' : undefined
  const queueTimeoutErr = !/^\d+$/.test(queueTimeout) || Number(queueTimeout) > 86400 ? '0–86400 seconds' : undefined
  const save = useAction((s: Settings) => api.updateSettings(s), {
    invalidate: [qk.settings, qk.me],
    success: 'Settings saved',
    onSuccess: (r) => qc.setQueryData(qk.settings, r),
  })
  const dirty =
    v.allow_custom_models !== initial.allow_custom_models ||
    v.allow_url_fetch !== initial.allow_url_fetch ||
    maxBytes !== initial.max_binary_input_bytes ||
    Number(rate) !== initial.default_rate_limit_per_minute ||
    Number(conc) !== initial.default_concurrency_per_key ||
    Number(userConc) !== initial.max_concurrency_per_user ||
    Number(maxKeys) !== initial.max_api_keys_per_user ||
    Number(overcommit) !== initial.default_ram_overcommit ||
    Number(maxQueue) !== initial.max_queue_per_model ||
    Number(queueTimeout) !== initial.queue_timeout_seconds
  const invalid = !!maxErr || !!rateErr || !!concErr || !!userConcErr || !!maxKeysErr || !!overcommitErr || !!maxQueueErr || !!queueTimeoutErr
  return (
    <form
      className="stack"
      noValidate
      onSubmit={(e) => {
        e.preventDefault()
        if (!invalid)
          save.mutate({
            ...v,
            max_binary_input_bytes: maxBytes!,
            default_rate_limit_per_minute: Number(rate),
            default_concurrency_per_key: Number(conc),
            max_concurrency_per_user: Number(userConc),
            max_api_keys_per_user: Number(maxKeys),
            default_ram_overcommit: Number(overcommit),
            max_queue_per_model: Number(maxQueue),
            queue_timeout_seconds: Number(queueTimeout),
          })
      }}
    >
      <Card title="Models">
        <div className="setting">
          <div>
            <strong>Allow custom models</strong>
            <p className="muted small">Installers may deploy models that are not in the verified catalog (Ollama registry, Hugging Face GGUF, whisper files with SHA-256).</p>
          </div>
          <Switch checked={v.allow_custom_models} onChange={(x) => setV({ ...v, allow_custom_models: x })} label="Allow custom models" />
        </div>
      </Card>
      <Card title="Inputs and limits">
        <div className="setting">
          <div>
            <strong>Allow URL inputs for MCP tools</strong>
            <p className="muted small">
              MCP tools may fetch images/audio from https URLs. This makes the dashboard fetch user-supplied URLs (SSRF risk); private addresses are always blocked. Keep
              off unless needed.
            </p>
          </div>
          <Switch checked={v.allow_url_fetch} onChange={(x) => setV({ ...v, allow_url_fetch: x })} label="Allow URL inputs for MCP tools" />
        </div>
        <div className="grid-2">
          <Field label="Max. binary input size" hint={maxErr ? undefined : `Base64 images/audio in MCP and JSON requests (${formatBytes(maxBytes)}).`} error={maxErr}>
            <input value={maxIn} onChange={(e) => setMaxIn(e.target.value)} />
          </Field>
          <Field label="Default rate limit per key (req/min)" hint="Applies to keys without their own limit and to web sessions (per user). 0 = unlimited." error={rateErr}>
            <input value={rate} inputMode="numeric" onChange={(e) => setRate(e.target.value)} />
          </Field>
          <Field label="Concurrent requests per key" hint="Parallel inference requests per API key (web sessions: per user). 0 = unlimited." error={concErr}>
            <input value={conc} inputMode="numeric" onChange={(e) => setConc(e.target.value)} />
          </Field>
          <Field label="Concurrent requests per user" hint="All keys and sessions of one user together. 0 = unlimited." error={userConcErr}>
            <input value={userConc} inputMode="numeric" onChange={(e) => setUserConc(e.target.value)} />
          </Field>
          <Field label="API keys per user" hint="Maximum keys a non-admin user may own. Non-admins can only set key rate limits up to the default. 0 = unlimited." error={maxKeysErr}>
            <input value={maxKeys} inputMode="numeric" onChange={(e) => setMaxKeys(e.target.value)} />
          </Field>
        </div>
      </Card>
      <Card title="Scheduling and queueing">
        <p className="muted small">
          Requests beyond what a model's node processes in parallel (its <code>num_parallel</code> + 1) wait here on the dashboard and are served round robin
          between API keys, so one busy client cannot starve the others.
        </p>
        <div className="grid-2">
          <Field
            label="RAM overcommit ratio"
            hint="Deployments on a node may reserve up to this multiple of its RAM; idle models are unloaded by the driver. Each model must still fit alone. Models on several nodes fall back to the next priority while other models occupy the memory. Nodes can override it. 1 = no overcommit."
            error={overcommitErr}
          >
            <input value={overcommit} inputMode="decimal" onChange={(e) => setOvercommit(e.target.value)} />
          </Field>
          <Field label="Max. queued requests per model" hint="Further requests get 429 (busy). 0 = unlimited." error={maxQueueErr}>
            <input value={maxQueue} inputMode="numeric" onChange={(e) => setMaxQueue(e.target.value)} />
          </Field>
          <Field label="Max. queue wait (seconds)" hint="Waiting longer for a free slot answers 429. 0 = only the inference timeout." error={queueTimeoutErr}>
            <input value={queueTimeout} inputMode="numeric" onChange={(e) => setQueueTimeout(e.target.value)} />
          </Field>
        </div>
      </Card>
      <div>
        <button className="btn btn-primary" disabled={!dirty || invalid || save.isPending}>
          Save settings
        </button>
      </div>
    </form>
  )
}

function CatalogCard() {
  const { can } = useAuth()
  const reload = useAction(() => api.reloadCatalog(), { invalidate: [qk.catalog], success: (r) => `Catalog reloaded: ${r.templates.length} templates` })
  if (!can('catalog.reload')) return null
  return (
    <Card title="Catalog sources">
      <p className="muted small">
        The verified catalog is embedded in the dashboard. Extra sources come from <code>MODELBOX_CATALOG_URLS</code>; failing sources keep their last good copy.
      </p>
      {reload.data && (
        <ul className="list small">
          {reload.data.sources.map((s) => (
            <li key={s.url}>
              <code>{s.url}</code> — {s.ok ? `${s.template_count ?? '?'} templates` : <span className="text-error">{s.last_error ?? 'failed'}</span>}
            </li>
          ))}
        </ul>
      )}
      <div>
        <button className="btn" onClick={() => reload.mutate(undefined)} disabled={reload.isPending}>
          Reload catalog now
        </button>
      </div>
    </Card>
  )
}
