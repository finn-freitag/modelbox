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
  const maxBytes = parseBytes(maxIn)
  const maxErr = maxBytes === null || maxBytes < 1024 || maxBytes > 268435456 ? 'Between 1K and 256M' : undefined
  const rateErr = !/^\d+$/.test(rate) ? 'Whole number, 0 = unlimited' : undefined
  const save = useAction((s: Settings) => api.updateSettings(s), {
    invalidate: [qk.settings, qk.me],
    success: 'Settings saved',
    onSuccess: (r) => qc.setQueryData(qk.settings, r),
  })
  const dirty =
    v.allow_custom_models !== initial.allow_custom_models ||
    v.allow_url_fetch !== initial.allow_url_fetch ||
    maxBytes !== initial.max_binary_input_bytes ||
    Number(rate) !== initial.default_rate_limit_per_minute
  return (
    <form
      className="stack"
      noValidate
      onSubmit={(e) => {
        e.preventDefault()
        if (!maxErr && !rateErr) save.mutate({ ...v, max_binary_input_bytes: maxBytes!, default_rate_limit_per_minute: Number(rate) })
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
          <Field label="Default rate limit per key (req/min)" hint="Applies to keys without their own limit. 0 = unlimited." error={rateErr}>
            <input value={rate} inputMode="numeric" onChange={(e) => setRate(e.target.value)} />
          </Field>
        </div>
      </Card>
      <div>
        <button className="btn btn-primary" disabled={!dirty || !!maxErr || !!rateErr || save.isPending}>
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
