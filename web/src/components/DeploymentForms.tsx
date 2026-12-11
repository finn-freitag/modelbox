import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Check, Loader2, X } from 'lucide-react'
import { api, ApiError } from '../api/client'
import { qk, useDeployments, useUsers } from '../api/hooks'
import { CAPABILITIES } from '../api/types'
import type { Capability, CustomModel, Deployment, DeploymentCreate, Driver, TemplateDetail } from '../api/types'
import { useAuth } from '../auth'
import { errorMessage, formatBytes, parseBytes, slugify } from '../lib/format'
import { buildOptions, cleanLimits, describeSchema, toRaw, validateBound } from '../lib/schemaForm'
import type { JSONSchema, Limits, OptionField, RawValue } from '../lib/schemaForm'
import { LimitsEditor, OptionsForm } from './OptionsForm'
import { useToast } from './toast'
import { capabilityLabel, ChipSelect, Field, Modal, Segmented, Switch, Tabs } from './ui'

export const DEPLOY_SLUG_RE = /^[a-z0-9][a-z0-9.-]{1,62}$/

// ------------------------------------------------------------------ access

export function AccessEditor({ all, grants, onChange }: { all: boolean; grants: string[]; onChange: (all: boolean, grants: string[]) => void }) {
  const users = useUsers()
  const [q, setQ] = useState('')
  const list = (users.data ?? []).filter((u) => !q || `${u.name} ${u.email}`.toLowerCase().includes(q.toLowerCase()))
  return (
    <div className="stack-sm">
      <Segmented
        label="Who may use this model"
        value={all ? 'all' : 'selected'}
        onChange={(v) => onChange(v === 'all', grants)}
        options={[
          { id: 'all', label: 'All users' },
          { id: 'selected', label: 'Selected users' },
        ]}
      />
      {all ? (
        <p className="muted small">Every user can use this model with their API keys. Admins can always use every model.</p>
      ) : (
        <div className="user-picker">
          <input type="search" placeholder="Filter users" aria-label="Filter users" value={q} onChange={(e) => setQ(e.target.value)} />
          {users.isPending && <p className="muted small">Loading users…</p>}
          {users.isError && <p className="field-error">{errorMessage(users.error)}</p>}
          <ul className="check-list" aria-label="Users with access">
            {list.map((u) => {
              const on = grants.includes(u.id)
              return (
                <li key={u.id}>
                  <label className="check">
                    <input type="checkbox" checked={on} onChange={() => onChange(false, on ? grants.filter((g) => g !== u.id) : [...grants, u.id])} />
                    <span>
                      {u.name || u.email} <span className="muted small">{u.name ? u.email : ''}</span>
                    </span>
                  </label>
                </li>
              )
            })}
          </ul>
          <p className="muted small">{grants.length} selected</p>
        </div>
      )}
    </div>
  )
}

// ------------------------------------------------------------------ defaults (schema form or JSON fallback)

function useDefaultsState(schema: JSONSchema | undefined, initial: Record<string, unknown>) {
  const fields = useMemo(() => describeSchema(schema), [schema])
  const [raw, setRaw] = useState<Record<string, RawValue>>(() => rawFrom(fields, initial))
  const [json, setJson] = useState(() => (Object.keys(initial).length ? JSON.stringify(initial, null, 2) : ''))
  // Re-seed when the schema arrives after the first render.
  const [seeded, setSeeded] = useState(fields.length > 0)
  if (!seeded && fields.length > 0) {
    setSeeded(true)
    setRaw(rawFrom(fields, initial))
  }
  const result = useMemo((): { values: Record<string, unknown>; error?: string } => {
    if (fields.length > 0) {
      const { options, errors } = buildOptions(fields, raw)
      const e = Object.entries(errors)[0]
      return { values: options, error: e ? `${e[0]}: ${e[1]}` : undefined }
    }
    if (!json.trim()) return { values: {} }
    try {
      const v = JSON.parse(json)
      if (typeof v !== 'object' || v === null || Array.isArray(v)) return { values: {}, error: 'Defaults must be a JSON object' }
      return { values: v }
    } catch {
      return { values: {}, error: 'Defaults are not valid JSON' }
    }
  }, [fields, raw, json])
  return { fields, raw, setRaw, json, setJson, ...result }
}

function rawFrom(fields: OptionField[], v: Record<string, unknown>): Record<string, RawValue> {
  const out: Record<string, RawValue> = {}
  for (const f of fields) if (v[f.name] !== undefined) out[f.name] = toRaw(f, v[f.name])
  return out
}

function DefaultsEditor({ st }: { st: ReturnType<typeof useDefaultsState> }) {
  if (st.fields.length === 0)
    return (
      <Field label="Defaults (JSON)" hint='Driver options, e.g. {"num_ctx": 8192, "temperature": 0.7}. Validated by the server.' error={st.error}>
        <textarea className="mono" rows={5} value={st.json} onChange={(e) => st.setJson(e.target.value)} />
      </Field>
    )
  return (
    <div className="stack-sm">
      <p className="muted small">
        Leave a field empty to keep the template default (placeholder). Callers can override sampling and output defaults per request within the limits;
        deployment-level options (<em>reload</em> badge, keep-alive) apply to everyone and can only be changed per request where the limits make them adjustable.
      </p>
      <OptionsForm fields={st.fields} values={st.raw} onChange={st.setRaw} openGroups={2} />
    </div>
  )
}

function limitsError(fields: OptionField[], l: Limits): string | undefined {
  const byName = new Map(fields.map((f) => [f.name, f]))
  for (const [k, b] of Object.entries(l)) {
    const f = byName.get(k)
    if (!f) continue
    const e = validateBound(f, b)
    if (e) return `${k}: ${e}`
  }
  return undefined
}

// ------------------------------------------------------------------ deploy

type DeployTab = 'basics' | 'defaults' | 'limits' | 'access'

/** Deploy a catalog template, or a custom model when `template` is undefined. */
export function DeployDialog({ template, onClose }: { template?: TemplateDetail; onClose: () => void }) {
  const { can } = useAuth()
  const toast = useToast()
  const qc = useQueryClient()
  const navigate = useNavigate()
  const deployments = useDeployments()
  const taken = useMemo(() => new Set((deployments.data ?? []).map((d) => d.slug)), [deployments.data])
  const [tab, setTab] = useState<DeployTab>('basics')

  const [name, setName] = useState(template?.name ?? '')
  const [slug, setSlug] = useState(template?.id ?? '')
  const [slugTouched, setSlugTouched] = useState(false)
  const [nodeId, setNodeId] = useState('')
  const [all, setAll] = useState(true)
  const [grants, setGrants] = useState<string[]>([])
  const [limits, setLimits] = useState<Limits>({})
  const defaults = useDefaultsState(template?.options_schema, {})
  const custom = useCustomModelState()
  const [busy, setBusy] = useState(false)
  const [serverErr, setServerErr] = useState<{ msg: string; reasons?: string[]; fields?: Record<string, string> } | null>(null)

  // Suggest a unique slug once deployments are known.
  useEffect(() => {
    if (slugTouched || !template) return
    let s = template.id
    for (let i = 2; taken.has(s); i++) s = `${template.id}-${i}`
    setSlug(s)
  }, [taken, template, slugTouched])
  useEffect(() => {
    if (!template && !slugTouched) setSlug(slugify(custom.displayName))
  }, [template, custom.displayName, slugTouched])

  const req = (): DeploymentCreate => ({
    ...(template ? { template_id: template.id } : { custom: custom.value }),
    slug,
    name: name.trim() || undefined,
    node_id: nodeId || undefined,
    defaults: defaults.values,
    limits: cleanLimits(limits),
    available_to_all: all,
    grants: all ? [] : grants,
  })

  const planKey = template ? template.id : JSON.stringify(custom.value)
  const plan = useQuery({
    queryKey: ['plan', planKey],
    queryFn: () => api.planDeployment(template ? { template_id: template.id } : { custom: custom.value }),
    enabled: !!template || !custom.error,
    staleTime: 15_000,
    retry: false,
  })

  const slugError = !DEPLOY_SLUG_RE.test(slug) ? '2–63 characters: a-z, 0-9, dots and dashes; must start with a letter or digit' : taken.has(slug) ? 'Already in use' : serverErr?.fields?.slug
  const limErr = limitsError(defaults.fields, limits)
  const problem = slugError || defaults.error || limErr || (!template && custom.error) || (!all && grants.length === 0 ? 'Select at least one user or allow all users' : undefined)

  const submit = async () => {
    if (problem) {
      toast(problem, 'error')
      return
    }
    setBusy(true)
    setServerErr(null)
    try {
      const d = await api.createDeployment(req())
      qc.invalidateQueries({ queryKey: qk.deployments })
      qc.invalidateQueries({ queryKey: qk.models })
      qc.invalidateQueries({ queryKey: qk.catalog })
      toast(`Deploying ${d.slug} on ${d.node_name ?? 'a node'} — download started`)
      onClose()
      navigate('/deployments')
    } catch (e) {
      const err = e instanceof ApiError ? e : null
      setServerErr({ msg: errorMessage(e), reasons: err?.details?.reasons, fields: err?.details?.fields })
      setTab('basics')
    } finally {
      setBusy(false)
    }
  }

  const candidates = plan.data?.candidates ?? []
  const selected = candidates.find((c) => c.node_id === plan.data?.selected_node_id)

  return (
    <Modal
      wide
      title={template ? `Deploy ${template.name}` : 'Deploy a custom model'}
      onClose={onClose}
      onSubmit={submit}
      footer={
        <>
          {problem && <span className="field-error footer-problem">{problem}</span>}
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy && <Loader2 size={14} className="spin" />} Deploy
          </button>
        </>
      }
    >
      <Tabs<DeployTab>
        label="Deployment settings"
        value={tab}
        onChange={setTab}
        tabs={[
          { id: 'basics', label: 'Basics' },
          { id: 'defaults', label: 'Defaults' },
          { id: 'limits', label: `Limits${Object.keys(limits).length ? ` (${Object.keys(limits).length})` : ''}` },
          { id: 'access', label: 'Access' },
        ]}
      />
      <div className="tab-body">
        {serverErr && (
          <div className="alert alert-error" role="alert">
            <div>
              <strong>{serverErr.msg}</strong>
              {serverErr.reasons && (
                <ul className="list small">
                  {serverErr.reasons.map((r) => (
                    <li key={r}>{r}</li>
                  ))}
                </ul>
              )}
            </div>
          </div>
        )}
        {tab === 'basics' && (
          <div className="stack">
            {!template && <CustomModelFields st={custom} allowed={can('custom_models.create')} />}
            <div className="grid-2">
              <Field label="Display name" hint="Shown in the model list.">
                <input value={name} placeholder={template?.name ?? custom.displayName} maxLength={100} onChange={(e) => setName(e.target.value)} />
              </Field>
              <Field label="Slug" hint="Used as model name in API calls and URLs." error={slugError}>
                <input
                  className="mono"
                  value={slug}
                  spellCheck={false}
                  onChange={(e) => {
                    setSlug(e.target.value.toLowerCase())
                    setSlugTouched(true)
                  }}
                />
              </Field>
            </div>
            <Field label="Node" hint={plan.isError ? errorMessage(plan.error) : 'Auto lets the scheduler pick the best node with enough free budget.'}>
              <select value={nodeId} onChange={(e) => setNodeId(e.target.value)}>
                <option value="">Auto{selected ? ` (${selected.node_name})` : plan.data && !plan.data.selected_node_id ? ' — no node fits' : ''}</option>
                {candidates.map((c) => (
                  <option key={c.node_id} value={c.node_id} disabled={!c.fits}>
                    {c.node_name}
                    {c.gpu ? ' · GPU' : ''}
                    {c.free?.ram_bytes !== undefined ? ` · ${formatBytes(c.free.ram_bytes)} RAM free` : ''}
                    {!c.fits ? ' — does not fit' : ''}
                  </option>
                ))}
              </select>
            </Field>
            {plan.isFetching && <p className="muted small">Checking nodes…</p>}
            {candidates.length > 0 && (
              <ul className="plan-list" aria-label="Placement check">
                {candidates.map((c) => (
                  <li key={c.node_id} className={c.fits ? 'fits' : 'nofit'}>
                    {c.fits ? <Check size={14} aria-label="fits" /> : <X size={14} aria-label="does not fit" />}
                    <strong>{c.node_name}</strong>
                    <span className="muted small">{c.fits ? `${formatBytes(c.free?.ram_bytes)} RAM, ${formatBytes(c.free?.disk_bytes)} disk free` : c.reasons.join('; ')}</span>
                  </li>
                ))}
              </ul>
            )}
            {template && (
              <p className="muted small">
                Needs {formatBytes(template.requirements.ram_bytes)} RAM and {formatBytes(template.requirements.disk_bytes)} disk
                {template.requirements.prefers_gpu ? '; runs best on a GPU node' : ''}.
              </p>
            )}
          </div>
        )}
        {tab === 'defaults' && <DefaultsEditor st={defaults} />}
        {tab === 'limits' && (
          <div className="stack-sm">
            <p className="muted small">Bounds callers cannot exceed (in addition to the template limits and node ceilings). "Fixed" forbids changing the default.</p>
            {defaults.fields.length > 0 ? <LimitsEditor fields={defaults.fields} limits={limits} onChange={setLimits} /> : <p className="muted">Limits for custom models can be added after deployment.</p>}
          </div>
        )}
        {tab === 'access' && (
          <AccessEditor
            all={all}
            grants={grants}
            onChange={(a, g) => {
              setAll(a)
              setGrants(g)
            }}
          />
        )}
      </div>
    </Modal>
  )
}

// ------------------------------------------------------------------ custom model

const OLLAMA_NAME_RE = /^(?:hf\.co\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+(?::[A-Za-z0-9_.-]+)?|[a-z0-9][a-z0-9._-]*(?:\/[a-z0-9][a-z0-9._-]*)?(?::[A-Za-z0-9._-]+)?)$/
const HF_URL_RE = /^https:\/\/huggingface\.co\/[^?#\s]+\.(bin|gguf)$/
const SHA_RE = /^[0-9a-f]{64}$/

function useCustomModelState() {
  const [driver, setDriver] = useState<Driver>('ollama')
  const [name, setName] = useState('')
  const [url, setUrl] = useState('')
  const [sha, setSha] = useState('')
  const [caps, setCaps] = useState<Capability[]>(['chat'])
  const [ram, setRam] = useState('4G')
  const [disk, setDisk] = useState('4G')
  const [vram, setVram] = useState('')
  const [gpu, setGpu] = useState(false)
  const [prompt, setPrompt] = useState('')
  const filename = url.split('/').pop() ?? ''
  const error =
    driver === 'ollama'
      ? !OLLAMA_NAME_RE.test(name.trim())
        ? 'Enter an Ollama model name such as qwen3:4b or hf.co/user/repo:Q4_K_M'
        : undefined
      : !HF_URL_RE.test(url.trim())
        ? 'Enter a https://huggingface.co/… URL of a .bin or .gguf file'
        : !SHA_RE.test(sha.trim().toLowerCase())
          ? 'The SHA-256 checksum (64 hex characters) is required'
          : undefined
  const sizeErr = parseBytes(ram) === null || parseBytes(disk) === null || (vram !== '' && parseBytes(vram) === null) ? 'Sizes must look like 4G, 512M or 1.5GiB' : undefined
  const value: CustomModel = {
    driver,
    name: driver === 'ollama' ? name.trim() : filename,
    model_ref: driver === 'ollama' ? { name: name.trim() } : { url: url.trim(), sha256: sha.trim().toLowerCase(), filename },
    capabilities: driver === 'whispercpp' ? ['stt'] : caps,
    requirements: { ram: parseBytes(ram) ?? 0, disk: parseBytes(disk) ?? 0, ...(vram ? { vram: parseBytes(vram) ?? 0 } : {}), prefers_gpu: gpu },
    ...(prompt.trim() ? { system_prompt: prompt.trim() } : {}),
  }
  return {
    driver, setDriver, name, setName, url, setUrl, sha, setSha, caps, setCaps, ram, setRam, disk, setDisk, vram, setVram, gpu, setGpu, prompt, setPrompt,
    value,
    displayName: (driver === 'ollama' ? name.split('/').pop()?.replace(':', '-') : filename.replace(/\.(bin|gguf)$/, '')) ?? '',
    error: error ?? (caps.length === 0 && driver === 'ollama' ? 'Select at least one capability' : sizeErr),
  }
}

function CustomModelFields({ st, allowed }: { st: ReturnType<typeof useCustomModelState>; allowed: boolean }) {
  if (!allowed) return <div className="alert alert-warn">Custom models are disabled by the administrator.</div>
  return (
    <div className="stack">
      <div className="alert alert-info">Custom models are not verified by the catalog. Only deploy models whose license and source you trust.</div>
      <Segmented<Driver>
        label="Driver"
        value={st.driver}
        onChange={st.setDriver}
        options={[
          { id: 'ollama', label: 'Ollama model' },
          { id: 'whispercpp', label: 'Whisper (whisper.cpp)' },
        ]}
      />
      {st.driver === 'ollama' ? (
        <>
          <Field label="Model" hint="From registry.ollama.ai (e.g. qwen3:4b) or Hugging Face GGUF (hf.co/<user>/<repo>[:quant]).">
            <input className="mono" value={st.name} spellCheck={false} onChange={(e) => st.setName(e.target.value)} placeholder="hf.co/bartowski/Llama-3.2-3B-Instruct-GGUF:Q4_K_M" />
          </Field>
          <Field label="Capabilities">
            <ChipSelect label="Capabilities" options={CAPABILITIES.filter((c) => c !== 'stt')} value={st.caps} onChange={st.setCaps} render={capabilityLabel} />
          </Field>
          {st.caps.includes('ocr') && (
            <Field label="Fixed OCR prompt (optional)">
              <textarea rows={2} value={st.prompt} onChange={(e) => st.setPrompt(e.target.value)} />
            </Field>
          )}
        </>
      ) : (
        <>
          <Field label="Model file URL" hint="https://huggingface.co/… pointing to a ggml .bin or .gguf file (pin a commit instead of main).">
            <input className="mono" value={st.url} spellCheck={false} onChange={(e) => st.setUrl(e.target.value)} placeholder="https://huggingface.co/ggerganov/whisper.cpp/resolve/<commit>/ggml-base.bin" />
          </Field>
          <Field label="SHA-256" hint="Mandatory; the node verifies the download.">
            <input className="mono" value={st.sha} spellCheck={false} onChange={(e) => st.setSha(e.target.value)} placeholder="64 hex characters" />
          </Field>
        </>
      )}
      <div className="grid-3">
        <Field label="RAM needed">
          <input value={st.ram} onChange={(e) => st.setRam(e.target.value)} />
        </Field>
        <Field label="Disk needed">
          <input value={st.disk} onChange={(e) => st.setDisk(e.target.value)} />
        </Field>
        <Field label="VRAM (optional)">
          <input value={st.vram} placeholder="0" onChange={(e) => st.setVram(e.target.value)} />
        </Field>
      </div>
      <Switch checked={st.gpu} onChange={st.setGpu} label="Prefer GPU nodes" showLabel />
    </div>
  )
}

// ------------------------------------------------------------------ edit

type EditTab = 'general' | 'defaults' | 'limits' | 'access'

export function EditDeploymentDialog({ d, onClose }: { d: Deployment; onClose: () => void }) {
  const toast = useToast()
  const qc = useQueryClient()
  // Option schema: the template's (hard bounds + template defaults); custom models fall back to JSON.
  const tpl = useQuery({ queryKey: qk.template(d.template_id ?? ''), queryFn: () => api.template(d.template_id!), enabled: !!d.template_id, staleTime: 300_000 })
  const [tab, setTab] = useState<EditTab>('general')
  const [name, setName] = useState(d.name)
  const [slug, setSlug] = useState(d.slug)
  const [all, setAll] = useState(d.available_to_all)
  const [grants, setGrants] = useState<string[]>(d.grants)
  const [limits, setLimits] = useState<Limits>(d.limits ?? {})
  const defaults = useDefaultsState(tpl.data?.options_schema, d.defaults ?? {})
  const [busy, setBusy] = useState(false)

  const slugError = !DEPLOY_SLUG_RE.test(slug) ? 'Invalid slug' : undefined
  const problem = slugError || defaults.error || limitsError(defaults.fields, limits) || (!all && grants.length === 0 ? 'Select at least one user or allow all users' : undefined)

  const submit = async () => {
    if (problem) return toast(problem, 'error')
    setBusy(true)
    try {
      await api.updateDeployment(d.id, {
        name: name.trim() || undefined,
        slug: slug !== d.slug ? slug : undefined,
        defaults: defaults.values,
        limits: cleanLimits(limits),
        available_to_all: all,
        grants: all ? [] : grants,
      })
      qc.invalidateQueries({ queryKey: qk.deployments })
      qc.invalidateQueries({ queryKey: qk.models })
      toast(`Saved ${slug}`)
      onClose()
    } catch (e) {
      toast(errorMessage(e), 'error')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      wide
      title={`Edit ${d.slug}`}
      onClose={onClose}
      onSubmit={submit}
      footer={
        <>
          {problem && <span className="field-error footer-problem">{problem}</span>}
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy && <Loader2 size={14} className="spin" />} Save
          </button>
        </>
      }
    >
      <Tabs<EditTab>
        label="Deployment settings"
        value={tab}
        onChange={setTab}
        tabs={[
          { id: 'general', label: 'General' },
          { id: 'defaults', label: 'Defaults' },
          { id: 'limits', label: 'Limits' },
          { id: 'access', label: 'Access' },
        ]}
      />
      <div className="tab-body">
        {tab === 'general' && (
          <div className="stack">
            <div className="grid-2">
              <Field label="Display name">
                <input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} />
              </Field>
              <Field label="Slug" error={slugError} hint={slug !== d.slug ? 'Changing the slug breaks clients that use the old model name.' : undefined}>
                <input className="mono" value={slug} onChange={(e) => setSlug(e.target.value.toLowerCase())} />
              </Field>
            </div>
            <p className="muted small">Changing load-time defaults (num_ctx, num_gpu, …) pushes a new revision to the node and reloads the model.</p>
          </div>
        )}
        {tab === 'defaults' && (tpl.isPending && d.template_id ? <p className="muted">Loading option schema…</p> : <DefaultsEditor st={defaults} />)}
        {tab === 'limits' &&
          (defaults.fields.length > 0 ? (
            <LimitsEditor fields={defaults.fields} limits={limits} onChange={setLimits} />
          ) : (
            <LimitsJson limits={limits} onChange={setLimits} />
          ))}
        {tab === 'access' && (
          <AccessEditor
            all={all}
            grants={grants}
            onChange={(a, g) => {
              setAll(a)
              setGrants(g)
            }}
          />
        )}
      </div>
    </Modal>
  )
}

function LimitsJson({ limits, onChange }: { limits: Limits; onChange: (l: Limits) => void }) {
  const [text, setText] = useState(JSON.stringify(limits, null, 2))
  const [err, setErr] = useState('')
  return (
    <Field label="Limits (JSON)" hint='e.g. {"num_ctx": {"max": 16384}, "temperature": {"fixed": true}}' error={err}>
      <textarea
        className="mono"
        rows={6}
        value={text}
        onChange={(e) => {
          setText(e.target.value)
          try {
            onChange(JSON.parse(e.target.value || '{}'))
            setErr('')
          } catch {
            setErr('Not valid JSON')
          }
        }}
      />
    </Field>
  )
}
