import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Loader2 } from 'lucide-react'
import { api, ApiError } from '../api/client'
import { qk, useDeployments, useUsers } from '../api/hooks'
import { CAPABILITIES } from '../api/types'
import type { Capability, CustomModel, Deployment, DeploymentCreate, Driver, PlanCandidate, Replica, TemplateDetail } from '../api/types'
import { useAuth } from '../auth'
import { errorMessage, formatBytes, parseBytes, slugify } from '../lib/format'
import { placementChoices, placementError, placementOf, samePlacement, togglePlacement, toReplicas } from '../lib/replicas'
import type { Placement } from '../lib/replicas'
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

// ------------------------------------------------------------------ nodes

/** Checkbox list of nodes with a priority for each selected one. */
function NodePicker({ choices, current = [], value, onChange }: { choices: PlanCandidate[]; current?: Replica[]; value: Placement[]; onChange: (v: Placement[]) => void }) {
  return (
    <div className="stack-sm">
      <ul className="node-picker" aria-label="Nodes">
        {choices.map((c) => {
          const sel = value.find((p) => p.node_id === c.node_id)
          // Nodes that run the model already stay selectable: they need no new capacity.
          const installed = current.some((r) => r.node_id === c.node_id)
          return (
            <li key={c.node_id} className={sel ? 'on' : ''}>
              <label className="check">
                <input type="checkbox" checked={!!sel} disabled={!sel && !c.fits && !installed} onChange={() => onChange(togglePlacement(value, c.node_id))} />
                <span>
                  <strong>{c.node_name}</strong>
                  {c.gpu && <span className="tag">GPU</span>}
                  {installed && <span className="tag">installed</span>}
                  <span className="muted small node-info">
                    {c.fits ? `${formatBytes(c.free?.ram_bytes)} RAM, ${formatBytes(c.free?.disk_bytes)} disk free` : `${installed ? '' : 'Does not fit: '}${c.reasons.join('; ')}`}
                  </span>
                </span>
              </label>
              {sel && (
                <label className="priority">
                  <span className="small">Priority</span>
                  <input
                    inputMode="numeric"
                    aria-label={`Priority of ${c.node_name}`}
                    value={sel.priority}
                    onChange={(e) => onChange(value.map((p) => (p === sel ? { ...p, priority: e.target.value } : p)))}
                  />
                </label>
              )}
            </li>
          )
        })}
      </ul>
      <p className="muted small">
        Priority 1 is used first. The next number takes over while the nodes before it are busy or offline or, with RAM overcommit, while other models occupy their
        memory. Nodes with the same priority share the load.
      </p>
    </div>
  )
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
  const [auto, setAuto] = useState(true)
  const [placement, setPlacement] = useState<Placement[]>([])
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
    replicas: auto ? undefined : toReplicas(placement),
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
  const problem = slugError || (!auto && placementError(placement)) || defaults.error || limErr || (!template && custom.error) || (!all && grants.length === 0 ? 'Select at least one user or allow all users' : undefined)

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
      const count = d.replicas?.length ?? 1
      toast(`Deploying ${d.slug} on ${count > 1 ? `${count} nodes` : (d.node_name ?? 'a node')} — download started`)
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
            <div className="field">
              <span className="field-label">Nodes</span>
              <Segmented
                label="Nodes"
                value={auto ? 'auto' : 'choose'}
                onChange={(v) => {
                  setAuto(v === 'auto')
                  if (v === 'choose' && placement.length === 0 && selected) setPlacement(togglePlacement([], selected.node_id))
                }}
                options={[
                  { id: 'auto', label: 'Automatic' },
                  { id: 'choose', label: 'Choose nodes' },
                ]}
              />
              {plan.isError ? (
                <span className="field-error">{errorMessage(plan.error)}</span>
              ) : plan.isFetching && candidates.length === 0 ? (
                <span className="field-hint">Checking nodes…</span>
              ) : (
                auto &&
                plan.data && (
                  <span className={selected ? 'field-hint' : 'field-error'}>
                    {selected
                      ? `The scheduler picks the best node with enough free budget: currently ${selected.node_name}.`
                      : candidates.length > 0
                        ? 'No node fits this model. Choose nodes to see why.'
                        : 'There are no nodes yet.'}
                  </span>
                )
              )}
            </div>
            {!auto && candidates.length > 0 && <NodePicker choices={candidates} value={placement} onChange={setPlacement} />}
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
const ONNX_URL_RE = /^https:\/\/huggingface\.co\/[^?#\s]+\.onnx$/
const SHA_RE = /^[0-9a-f]{64}$/
const PART_URL_RE = /^https:\/\/huggingface\.co\/[^?#\s]+\.(safetensors|gguf|json)$/
const RECIPE_RE = /^[a-z0-9][a-z0-9._-]*$/
/** Slots of stable-diffusion.cpp recipes (internal/catalog SDCPPRoles). */
const PART_ROLES = ['diffusion_model', 'llm', 'llm_vision', 'vae', 'model', 'clip_l', 'clip_g', 't5xxl', 'clip_vision', 'high_noise_diffusion_model', 'uncond_diffusion_model', 'tae', 'tokenizer', 'upscaler']
/** Recipes of modelbox with a fixed task; all others generate or edit (internal/catalog recipeCaps). */
const RECIPE_CAPS: Record<string, Capability[]> = {
  'upscale-esrgan': ['image-upscale'],
  'upscale-kandinsky-flash': ['image-upscale'],
  'qwen-image-layered': ['image-layers'],
}
const IMAGE_CAPS: Capability[] = ['image-gen', 'image-edit']
/** Model architectures of rembg (internal/catalog RembgModels). */
const REMBG_MODELS = ['isnet-general-use', 'birefnet-general', 'birefnet-general-lite', 'birefnet-portrait', 'silueta', 'u2net', 'u2netp']
type Part = { role: string; url: string; sha: string }
const partName = (url: string) => url.trim().split('/').pop() ?? ''

function useCustomModelState() {
  const [driver, setDriver] = useState<Driver>('ollama')
  const [name, setName] = useState('')
  const [url, setUrl] = useState('')
  const [sha, setSha] = useState('')
  const [caps, setCaps] = useState<Capability[]>(['chat'])
  const [recipe, setRecipe] = useState('')
  const [parts, setParts] = useState<Part[]>([
    { role: 'diffusion_model', url: '', sha: '' },
    { role: 'llm', url: '', sha: '' },
    { role: 'vae', url: '', sha: '' },
  ])
  const [selectedCaps, setImageCaps] = useState<Capability[]>(['image-gen'])
  const fixedCaps = RECIPE_CAPS[recipe.trim()]
  const imageCaps = fixedCaps ?? selectedCaps
  const [rembgModel, setRembgModel] = useState(REMBG_MODELS[0])
  const [ram, setRam] = useState('4G')
  const [disk, setDisk] = useState('4G')
  const [vram, setVram] = useState('')
  const [gpu, setGpu] = useState(false)
  const [prompt, setPrompt] = useState('')
  const filename = driver === 'rembg' ? `${rembgModel}.onnx` : (url.split('/').pop() ?? '')
  const error =
    driver === 'ollama'
      ? !OLLAMA_NAME_RE.test(name.trim())
        ? 'Enter an Ollama model name such as qwen3:4b or hf.co/user/repo:Q4_K_M'
        : undefined
      : driver === 'sdcpp'
        ? !RECIPE_RE.test(recipe.trim())
          ? 'Enter the name of a stable-diffusion.cpp recipe such as z-image-turbo'
          : new Set(parts.map((p) => p.role)).size !== parts.length
            ? 'Every role can only be used once'
            : parts.some((p) => !PART_URL_RE.test(p.url.trim()) || !SHA_RE.test(p.sha.trim().toLowerCase()))
              ? 'Every file needs a https://huggingface.co/… URL of a .safetensors or .gguf file and its SHA-256 checksum'
              : imageCaps.length === 0
                ? 'Select at least one capability'
                : undefined
      : !(driver === 'rembg' ? ONNX_URL_RE : HF_URL_RE).test(url.trim())
        ? `Enter a https://huggingface.co/… URL of ${driver === 'rembg' ? 'an .onnx' : 'a .bin or .gguf'} file`
        : !SHA_RE.test(sha.trim().toLowerCase())
          ? 'The SHA-256 checksum (64 hex characters) is required'
          : undefined
  const sizeErr = parseBytes(ram) === null || parseBytes(disk) === null || (vram !== '' && parseBytes(vram) === null) ? 'Sizes must look like 4G, 512M or 1.5GiB' : undefined
  const value: CustomModel = {
    driver,
    name: driver === 'ollama' ? name.trim() : driver === 'sdcpp' ? recipe.trim() : filename,
    model_ref:
      driver === 'ollama'
        ? { name: name.trim() }
        : driver === 'sdcpp'
          ? { recipe: recipe.trim(), files: parts.map((p) => ({ role: p.role, url: p.url.trim(), sha256: p.sha.trim().toLowerCase(), filename: partName(p.url) })) }
          : { url: url.trim(), sha256: sha.trim().toLowerCase(), filename },
    capabilities: driver === 'whispercpp' ? ['stt'] : driver === 'rembg' ? ['image-cutout'] : driver === 'sdcpp' ? imageCaps : caps,
    requirements: { ram: parseBytes(ram) ?? 0, disk: parseBytes(disk) ?? 0, ...(vram ? { vram: parseBytes(vram) ?? 0 } : {}), prefers_gpu: gpu },
    ...(driver === 'ollama' && prompt.trim() ? { system_prompt: prompt.trim() } : {}),
  }
  return {
    recipe, setRecipe, parts, setParts, imageCaps, setImageCaps, fixedCaps, rembgModel, setRembgModel,
    driver, setDriver, name, setName, url, setUrl, sha, setSha, caps, setCaps, ram, setRam, disk, setDisk, vram, setVram, gpu, setGpu, prompt, setPrompt,
    value,
    displayName: (driver === 'ollama' ? name.split('/').pop()?.replace(':', '-') : driver === 'sdcpp' ? recipe.trim() : filename.replace(/\.(bin|gguf|onnx)$/, '')) ?? '',
    error: error ?? (caps.length === 0 && driver === 'ollama' ? 'Select at least one capability' : sizeErr),
  }
}

function ImageModelFields({ st }: { st: ReturnType<typeof useCustomModelState> }) {
  const set = (i: number, p: Partial<Part>) => st.setParts((l) => l.map((x, k) => (k === i ? { ...x, ...p } : x)))
  return (
    <>
      <Field label="Recipe" hint="Name of a built-in recipe of stable-diffusion.cpp, or upscale-esrgan / upscale-kandinsky-flash. It says which files the model consists of.">
        <input className="mono" value={st.recipe} spellCheck={false} onChange={(e) => st.setRecipe(e.target.value)} placeholder="z-image-turbo" />
      </Field>
      {st.fixedCaps ? (
        <p className="muted small">This recipe is for: {st.fixedCaps.map(capabilityLabel).join(', ')}.</p>
      ) : (
        <Field label="Capabilities">
          <ChipSelect label="Capabilities" options={IMAGE_CAPS} value={st.imageCaps} onChange={st.setImageCaps} render={capabilityLabel} />
        </Field>
      )}
      {st.parts.map((p, i) => (
        <fieldset key={i} className="stack model-part">
          <legend className="sr-only">File {i + 1}</legend>
          <div className="row gap-xs">
            <select aria-label="Role of the file" value={p.role} onChange={(e) => set(i, { role: e.target.value })}>
              {PART_ROLES.map((r) => (
                <option key={r}>{r}</option>
              ))}
            </select>
            {st.parts.length > 1 && (
              <button type="button" className="btn btn-sm btn-ghost" onClick={() => st.setParts((l) => l.filter((_, k) => k !== i))}>
                Remove
              </button>
            )}
          </div>
          <input className="mono" aria-label="File URL" spellCheck={false} value={p.url} onChange={(e) => set(i, { url: e.target.value })} placeholder="https://huggingface.co/<user>/<repo>/resolve/<commit>/<file>.gguf" />
          <input className="mono" aria-label="SHA-256" spellCheck={false} value={p.sha} onChange={(e) => set(i, { sha: e.target.value })} placeholder="SHA-256 (64 hex characters)" />
        </fieldset>
      ))}
      {st.parts.length < 8 && (
        <div>
          <button type="button" className="btn btn-sm" onClick={() => st.setParts((l) => [...l, { role: PART_ROLES.find((r) => !l.some((p) => p.role === r)) ?? 'vae', url: '', sha: '' }])}>
            Add file
          </button>
        </div>
      )}
    </>
  )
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
          { id: 'sdcpp', label: 'Image model (stable-diffusion.cpp)' },
          { id: 'rembg', label: 'Background removal (rembg)' },
        ]}
      />
      {st.driver === 'ollama' ? (
        <>
          <Field label="Model" hint="From registry.ollama.ai (e.g. qwen3:4b) or Hugging Face GGUF (hf.co/<user>/<repo>[:quant]).">
            <input className="mono" value={st.name} spellCheck={false} onChange={(e) => st.setName(e.target.value)} placeholder="hf.co/bartowski/Llama-3.2-3B-Instruct-GGUF:Q4_K_M" />
          </Field>
          <Field label="Capabilities">
            <ChipSelect label="Capabilities" options={CAPABILITIES.filter((c) => c !== 'stt' && !c.startsWith('image-'))} value={st.caps} onChange={st.setCaps} render={capabilityLabel} />
          </Field>
          {st.caps.includes('ocr') && (
            <Field label="Fixed OCR prompt (optional)">
              <textarea rows={2} value={st.prompt} onChange={(e) => st.setPrompt(e.target.value)} />
            </Field>
          )}
        </>
      ) : st.driver === 'sdcpp' ? (
        <ImageModelFields st={st} />
      ) : (
        <>
          {st.driver === 'rembg' && (
            <Field label="Model type" hint="rembg prepares the image depending on it.">
              <select value={st.rembgModel} onChange={(e) => st.setRembgModel(e.target.value)}>
                {REMBG_MODELS.map((m) => (
                  <option key={m}>{m}</option>
                ))}
              </select>
            </Field>
          )}
          <Field label="Model file URL" hint={`https://huggingface.co/… pointing to ${st.driver === 'rembg' ? 'an .onnx' : 'a ggml .bin or .gguf'} file (pin a commit instead of main).`}>
            <input
              className="mono"
              value={st.url}
              spellCheck={false}
              onChange={(e) => st.setUrl(e.target.value)}
              placeholder={st.driver === 'rembg' ? 'https://huggingface.co/<user>/<repo>/resolve/<commit>/onnx/model.onnx' : 'https://huggingface.co/ggerganov/whisper.cpp/resolve/<commit>/ggml-base.bin'}
            />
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

type EditTab = 'general' | 'nodes' | 'defaults' | 'limits' | 'access'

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
  const [initialPlacement] = useState(() => placementOf(d))
  const [placement, setPlacement] = useState(initialPlacement)
  const moved = !samePlacement(placement, initialPlacement)
  const removed = (d.replicas ?? []).filter((r) => initialPlacement.some((p) => p.node_id === r.node_id) && !placement.some((p) => p.node_id === r.node_id))
  const plan = useQuery({ queryKey: ['plan', 'deployment', d.id], queryFn: () => api.planDeployment({ deployment_id: d.id }), enabled: tab === 'nodes', staleTime: 15_000, retry: false })
  const [busy, setBusy] = useState(false)

  const slugError = !DEPLOY_SLUG_RE.test(slug) ? 'Invalid slug' : undefined
  const problem = slugError || (moved && placementError(placement)) || defaults.error || limitsError(defaults.fields, limits) || (!all && grants.length === 0 ? 'Select at least one user or allow all users' : undefined)

  const submit = async () => {
    if (problem) return toast(problem, 'error')
    setBusy(true)
    try {
      await api.updateDeployment(d.id, {
        name: name.trim() || undefined,
        slug: slug !== d.slug ? slug : undefined,
        replicas: moved ? toReplicas(placement) : undefined,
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
          { id: 'nodes', label: `Nodes (${placement.length})` },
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
            <p className="muted small">Changing load-time defaults (num_ctx, num_gpu, …) pushes a new revision to the nodes and reloads the model.</p>
          </div>
        )}
        {tab === 'nodes' && (
          <div className="stack">
            {plan.isError && <span className="field-error">{errorMessage(plan.error)}</span>}
            {plan.isPending && <p className="muted small">Checking nodes…</p>}
            {!plan.isPending && <NodePicker choices={placementChoices(plan.data?.candidates ?? [], d.replicas)} current={d.replicas} value={placement} onChange={setPlacement} />}
            {removed.length > 0 && placement.length > 0 && (
              <div className="alert alert-warn">
                The model files are deleted from {removed.map((r) => r.node_name).join(', ')} unless another deployment uses them.
              </div>
            )}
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
