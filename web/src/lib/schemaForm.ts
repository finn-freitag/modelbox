// Turns the option JSON Schema served by the dashboard (GET .../schema, built by
// internal/catalog/options.JSONSchema) into form field descriptors, and form
// input back into a typed `options` object. Pure and unit tested.

export type JSONSchema = {
  $schema?: string
  title?: string
  type?: string | string[]
  description?: string
  default?: unknown
  const?: unknown
  enum?: unknown[]
  minimum?: number
  maximum?: number
  maxLength?: number
  minLength?: number
  maxItems?: number
  pattern?: string
  items?: JSONSchema
  anyOf?: JSONSchema[]
  properties?: Record<string, JSONSchema>
  additionalProperties?: boolean | JSONSchema
  required?: string[]
  /** Deployment-level option (load-time options, keep_alive): not changeable per request unless adjustable. */
  'x-modelbox-deployment-level'?: boolean
  /** The deployment lets callers change this deployment-level option per request. */
  'x-modelbox-adjustable'?: boolean
}

export type FieldKind =
  | 'integer'
  | 'number'
  | 'boolean'
  | 'enum'
  | 'string'
  | 'string_list'
  | 'duration'
  | 'bool_or_enum'
  | 'json'
  | 'fixed'

export interface OptionField {
  name: string
  kind: FieldKind
  description: string
  default?: unknown
  hasDefault: boolean
  min?: number
  max?: number
  enum?: string[]
  maxLength?: number
  maxItems?: number
  pattern?: string
  /** Changing the option reloads the model (slow). */
  loadTime: boolean
  /** Affects all users of a deployment; callers may only change it where the deployment marks it adjustable. */
  deploymentLevel: boolean
  /** Deployment-level option that this deployment lets callers change per request. */
  adjustable: boolean
  group: OptionGroup
}

export type OptionGroup = 'sampling' | 'output' | 'context' | 'runtime' | 'audio' | 'image' | 'advanced'

export const GROUP_LABELS: Record<OptionGroup, string> = {
  sampling: 'Sampling',
  output: 'Output',
  context: 'Context & memory',
  runtime: 'Runtime & hardware',
  audio: 'Transcription',
  image: 'Image',
  advanced: 'Advanced',
}

const GROUP_OF: Record<string, OptionGroup> = {
  temperature: 'sampling',
  top_k: 'sampling',
  top_p: 'sampling',
  min_p: 'sampling',
  typical_p: 'sampling',
  seed: 'sampling',
  repeat_penalty: 'sampling',
  repeat_last_n: 'sampling',
  presence_penalty: 'sampling',
  frequency_penalty: 'sampling',
  mirostat: 'advanced',
  mirostat_tau: 'advanced',
  mirostat_eta: 'advanced',
  num_predict: 'output',
  stop: 'output',
  think: 'output',
  format: 'output',
  raw: 'advanced',
  logprobs: 'advanced',
  top_logprobs: 'advanced',
  dimensions: 'output',
  truncate: 'output',
  num_ctx: 'context',
  num_keep: 'context',
  keep_alive: 'context',
  num_batch: 'runtime',
  num_gpu: 'runtime',
  main_gpu: 'runtime',
  num_thread: 'runtime',
  use_mmap: 'runtime',
  width: 'image',
  height: 'image',
  n: 'image',
  steps: 'image',
  cfg_scale: 'image',
  distilled_guidance: 'image',
  negative_prompt: 'image',
  strength: 'image',
  sampler: 'image',
  scheduler: 'image',
  flow_shift: 'image',
  scale: 'image',
  creativity: 'image',
  layers: 'image',
  mask_only: 'image',
  clean_edges: 'image',
  max_megapixels: 'runtime',
  vae_tiling: 'runtime',
  output_format: 'output',
  output_compression: 'output',
}

const ORDER = [
  'scale',
  'creativity',
  'layers',
  'mask_only',
  'clean_edges',
  'width',
  'height',
  'n',
  'steps',
  'cfg_scale',
  'negative_prompt',
  'strength',
  'temperature',
  'num_ctx',
  'num_predict',
  'top_p',
  'top_k',
  'min_p',
  'seed',
  'stop',
  'think',
  'keep_alive',
  'language',
  'translate',
  'response_format',
]

/** Extracts form fields from an options JSON Schema (an object schema). */
export function describeSchema(schema: JSONSchema | null | undefined): OptionField[] {
  const props = schema?.properties ?? {}
  const fields = Object.entries(props).map(([name, p]) => describeProperty(name, p))
  const rank = (n: string) => {
    const i = ORDER.indexOf(n)
    return i === -1 ? ORDER.length : i
  }
  return fields.sort((a, b) => rank(a.name) - rank(b.name) || a.name.localeCompare(b.name))
}

export function describeProperty(name: string, p: JSONSchema): OptionField {
  const description = (p.description ?? '').trim()
  const f: OptionField = {
    name,
    kind: 'json',
    description,
    default: p.default,
    hasDefault: p.default !== undefined,
    loadTime: /reloads the model/i.test(description),
    deploymentLevel: p['x-modelbox-deployment-level'] === true,
    adjustable: p['x-modelbox-adjustable'] === true,
    group: GROUP_OF[name] ?? 'advanced',
  }
  if (p.const !== undefined) {
    f.kind = 'fixed'
    f.default = p.const
    f.hasDefault = true
  } else if (p.type === 'integer' || p.type === 'number') {
    f.kind = p.type
    f.min = p.minimum
    f.max = p.maximum
  } else if (p.type === 'boolean') {
    f.kind = 'boolean'
  } else if (p.type === 'string' && Array.isArray(p.enum)) {
    f.kind = 'enum'
    f.enum = p.enum.map(String)
  } else if (p.type === 'string') {
    f.kind = 'string'
    f.maxLength = p.maxLength
    f.pattern = p.pattern
  } else if (Array.isArray(p.anyOf)) {
    const arr = p.anyOf.find((a) => a.type === 'array')
    const en = p.anyOf.find((a) => a.type === 'string' && Array.isArray(a.enum))
    const hasBool = p.anyOf.some((a) => a.type === 'boolean')
    const hasInt = p.anyOf.some((a) => a.type === 'integer')
    if (arr) {
      f.kind = 'string_list'
      f.maxItems = arr.maxItems
      f.maxLength = arr.items?.maxLength
    } else if (hasBool && en) {
      f.kind = 'bool_or_enum'
      f.enum = (en.enum ?? []).map(String)
    } else if (hasInt) {
      f.kind = 'duration'
    }
  }
  if (name === 'language' || name === 'translate' || name === 'response_format' || name === 'prompt') f.group = 'audio'
  if (f.group === 'advanced' && /whisper|transcri|audio|decod/i.test(description)) f.group = 'audio'
  return f
}

/** Raw form input for one field: text inputs are strings, switches booleans. */
export type RawValue = string | boolean | undefined

/** Converts a value (default) into its editable raw representation. */
export function toRaw(f: OptionField, v: unknown): RawValue {
  if (v === undefined || v === null) return undefined
  switch (f.kind) {
    case 'boolean':
      return Boolean(v)
    case 'string_list':
      return Array.isArray(v) ? v.join('\n') : String(v)
    case 'json':
      return typeof v === 'string' ? v : JSON.stringify(v)
    case 'bool_or_enum':
      return typeof v === 'boolean' ? (v ? 'true' : 'false') : String(v)
    default:
      return String(v)
  }
}

export type ParseResult = { value?: unknown; error?: string }

const DURATION_RE = /^-?(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/

/**
 * Parses and validates one raw value. Empty input means "not set" (the
 * deployment/backend default applies) and yields {value: undefined}.
 */
export function parseValue(f: OptionField, raw: RawValue): ParseResult {
  if (raw === undefined || raw === '') return {}
  switch (f.kind) {
    case 'fixed':
      return {}
    case 'boolean':
      return { value: Boolean(raw) }
    case 'integer':
    case 'number': {
      const s = String(raw).trim()
      const n = Number(s)
      if (s === '' || !Number.isFinite(n)) return { error: 'Enter a number' }
      if (f.kind === 'integer' && !Number.isInteger(n)) return { error: 'Enter a whole number' }
      if (f.min !== undefined && n < f.min) return { error: `Minimum is ${f.min}` }
      if (f.max !== undefined && n > f.max) return { error: `Maximum is ${f.max}` }
      return { value: n }
    }
    case 'enum': {
      const s = String(raw)
      if (f.enum && !f.enum.includes(s)) return { error: `One of: ${f.enum.join(', ')}` }
      return { value: s }
    }
    case 'string': {
      const s = String(raw)
      if (f.maxLength !== undefined && s.length > f.maxLength) return { error: `At most ${f.maxLength} characters` }
      if (f.pattern) {
        try {
          if (!new RegExp(f.pattern).test(s)) return { error: `Must match ${f.pattern}` }
        } catch {
          /* pattern not valid in JS: let the server decide */
        }
      }
      return { value: s }
    }
    case 'string_list': {
      const items = String(raw)
        .split('\n')
        .map((x) => x.trim())
        .filter(Boolean)
      if (items.length === 0) return {}
      if (f.maxItems !== undefined && items.length > f.maxItems) return { error: `At most ${f.maxItems} entries` }
      if (f.maxLength !== undefined && items.some((x) => x.length > f.maxLength!)) return { error: `Entries are limited to ${f.maxLength} characters` }
      return { value: items }
    }
    case 'duration': {
      const s = String(raw).trim()
      if (/^-?\d+$/.test(s)) return { value: parseInt(s, 10) }
      if (!DURATION_RE.test(s)) return { error: 'Use a duration like 30s, 5m, 1h or seconds' }
      return { value: s }
    }
    case 'bool_or_enum': {
      const s = String(raw)
      if (s === 'true') return { value: true }
      if (s === 'false') return { value: false }
      if (f.enum && !f.enum.includes(s)) return { error: `true, false or one of: ${f.enum.join(', ')}` }
      return { value: s }
    }
    case 'json': {
      const s = String(raw).trim()
      if (s === 'json') return { value: 'json' }
      try {
        return { value: JSON.parse(s) }
      } catch {
        return { error: 'Enter valid JSON (or "json")' }
      }
    }
  }
}

/**
 * Builds the `options` object for a request from raw form values. Only set
 * fields are included; returns per-field errors if any value is invalid.
 */
export function buildOptions(
  fields: OptionField[],
  raw: Record<string, RawValue>,
): { options: Record<string, unknown>; errors: Record<string, string> } {
  const options: Record<string, unknown> = {}
  const errors: Record<string, string> = {}
  for (const f of fields) {
    const r = parseValue(f, raw[f.name])
    if (r.error) errors[f.name] = r.error
    else if (r.value !== undefined) options[f.name] = r.value
  }
  return { options, errors }
}

/** Human description of a field's bounds, e.g. "0 – 2" or "≤ 32768". */
export function boundsText(f: Pick<OptionField, 'min' | 'max'>): string {
  if (f.min !== undefined && f.max !== undefined) return `${f.min} – ${f.max}`
  if (f.min !== undefined) return `≥ ${f.min}`
  if (f.max !== undefined) return `≤ ${f.max}`
  return ''
}

export function formatValue(v: unknown): string {
  if (v === undefined) return '–'
  if (typeof v === 'string') return v
  return JSON.stringify(v)
}

/** Groups fields in display order, skipping empty groups. */
export function groupFields(fields: OptionField[]): [OptionGroup, OptionField[]][] {
  const order: OptionGroup[] = ['image', 'sampling', 'output', 'context', 'audio', 'runtime', 'advanced']
  return order.map((g) => [g, fields.filter((f) => f.group === g)] as [OptionGroup, OptionField[]]).filter(([, l]) => l.length > 0)
}

/**
 * Limits editor helpers: bounds per option ({min,max,fixed,adjustable}).
 * `adjustable` only applies to deployment-level options and lets callers
 * change them per request within min/max.
 */
export type Bound = { min?: number; max?: number; fixed?: boolean; adjustable?: boolean }
export type Limits = Record<string, Bound>

/** Removes empty bounds so the payload only contains real limits. */
export function cleanLimits(l: Limits): Limits {
  const out: Limits = {}
  for (const [k, b] of Object.entries(l)) {
    const nb: Bound = {}
    if (b.min !== undefined && Number.isFinite(b.min)) nb.min = b.min
    if (b.max !== undefined && Number.isFinite(b.max)) nb.max = b.max
    if (b.fixed) nb.fixed = true
    if (b.adjustable) nb.adjustable = true
    if (Object.keys(nb).length) out[k] = nb
  }
  return out
}

/** Validates a bound against the schema's hard bounds. Returns an error message or null. */
export function validateBound(f: OptionField, b: Bound): string | null {
  if (b.min !== undefined && b.max !== undefined && b.min > b.max) return 'Minimum is above maximum'
  for (const v of [b.min, b.max]) {
    if (v === undefined) continue
    if (f.min !== undefined && v < f.min) return `Below the allowed minimum ${f.min}`
    if (f.max !== undefined && v > f.max) return `Above the allowed maximum ${f.max}`
  }
  if ((b.min !== undefined || b.max !== undefined) && !['integer', 'number', 'duration'].includes(f.kind))
    return 'Min/max only apply to numeric options'
  if (b.adjustable && !f.deploymentLevel) return 'Only deployment-level options can be made adjustable (others are adjustable unless fixed)'
  if (b.adjustable && b.fixed) return 'An option cannot be both fixed and adjustable per request'
  return null
}
