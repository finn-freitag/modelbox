// Mock-only port of internal/catalog/options.JSONSchema: builds the option
// JSON Schema of a driver from the spec table (specs.json, generated from
// internal/catalog/options/specs.go), merged defaults and limits.
import specsJson from './specs.json'
import type { JSONSchema, Limits } from '../../lib/schemaForm'

type Spec = {
  name: string
  type: string
  description: string
  min?: number
  max?: number
  default?: unknown
  enum?: string[]
  maxLen?: number
  maxItemLen?: number
  pattern?: string
  unlimited?: number[]
  loadTime?: boolean
  deploymentLevel?: boolean
  /** Image drivers: the capabilities the option is for. */
  applies?: string | string[]
}

const specs = specsJson as Record<string, Spec[]>

/** request=true: the per-request schema (deployment-level options const unless adjustable), like options.RequestSchema. */
export function optionSchema(driver: string, defaults: Record<string, unknown> = {}, limits: Limits = {}, request = false, caps: string[] = []): JSONSchema {
  const props: Record<string, JSONSchema> = {}
  for (const s of specs[driver] ?? []) {
    if (Array.isArray(s.applies) && !s.applies.some((c) => caps.includes(c))) continue
    const lim = limits[s.name] ?? {}
    const lo = maxOf(s.min, lim.min)
    const hi = s.type === 'duration' ? undefined : minOf(s.max, lim.max)
    let def: unknown = defaults[s.name] ?? s.default
    if (typeof def === 'number') {
      let n: number = def
      if (lo !== undefined && n < lo) n = lo
      if (hi !== undefined && n > hi) n = hi
      def = n
    }
    let desc = s.description
    if (s.loadTime) desc += ' Changing it reloads the model.'
    const deploymentLevel = !!s.loadTime || !!s.deploymentLevel || s.name === 'keep_alive'
    const adjustable = deploymentLevel && !!lim.adjustable && !lim.fixed
    let fixed = !!lim.fixed
    if (deploymentLevel) {
      if (!request) desc += ' Deployment-level: callers cannot change it per request unless the deployment marks it adjustable.'
      else if (adjustable) desc += ' Adjustable per request for this deployment.'
      else {
        desc += ' Set by the deployment.'
        fixed = true
      }
    }
    const p: JSONSchema = {}
    switch (s.type) {
      case 'integer':
      case 'number': {
        p.type = s.type
        let min = lo
        if (s.unlimited && lim.max !== undefined) for (const u of s.unlimited) if (min !== undefined && u >= min && hi !== undefined && u < hi) min = u + 1
        if (min !== undefined) p.minimum = min
        if (hi !== undefined) p.maximum = hi
        break
      }
      case 'boolean':
        p.type = 'boolean'
        break
      case 'string':
        p.type = 'string'
        if (s.maxLen) p.maxLength = s.maxLen
        if (s.pattern) p.pattern = s.pattern
        break
      case 'enum':
        p.type = 'string'
        p.enum = s.enum
        break
      case 'string_list': {
        const item: JSONSchema = { type: 'string', minLength: 1, maxLength: s.maxItemLen }
        p.anyOf = [item, { type: 'array', items: item, maxItems: s.maxLen }]
        break
      }
      case 'duration':
        p.anyOf = [
          { type: 'string', description: 'Go duration, e.g. "30m", "1h", "-1s"' },
          { type: 'integer', description: 'seconds' },
        ]
        break
      case 'bool_or_enum':
        p.anyOf = [{ type: 'boolean' }, { type: 'string', enum: s.enum }]
        break
    }
    p.description = desc
    if (fixed) {
      if (def === undefined) continue
      props[s.name] = { description: desc + (lim.fixed ? ' Fixed by the deployment.' : ''), const: def }
      if (deploymentLevel) props[s.name]['x-modelbox-deployment-level'] = true
      continue
    }
    if (def !== undefined) p.default = def
    if (deploymentLevel) p['x-modelbox-deployment-level'] = true
    if (adjustable) p['x-modelbox-adjustable'] = true
    props[s.name] = p
  }
  return {
    $schema: 'https://json-schema.org/draft/2020-12/schema',
    title: `${driver} options`,
    type: 'object',
    additionalProperties: false,
    properties: props,
  }
}

function maxOf(a?: number, b?: number) {
  if (a === undefined) return b
  if (b === undefined) return a
  return Math.max(a, b)
}
function minOf(a?: number, b?: number) {
  if (a === undefined) return b
  if (b === undefined) return a
  return Math.min(a, b)
}
