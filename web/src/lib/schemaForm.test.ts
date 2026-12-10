import { describe, expect, it } from 'vitest'
import { optionSchema } from '../api/mock/schema'
import { buildOptions, cleanLimits, describeSchema, groupFields, parseValue, toRaw, validateBound } from './schemaForm'
import type { JSONSchema } from './schemaForm'

// A schema shaped exactly like internal/catalog/options.JSONSchema output.
const schema: JSONSchema = {
  type: 'object',
  additionalProperties: false,
  properties: {
    num_ctx: { type: 'integer', minimum: 128, maximum: 32768, default: 8192, description: 'Context window size in tokens. Changing it reloads the model.' },
    temperature: { type: 'number', minimum: 0, maximum: 5, default: 0.8, description: 'Sampling temperature.' },
    stop: { anyOf: [{ type: 'string', minLength: 1, maxLength: 256 }, { type: 'array', items: { type: 'string', maxLength: 256 }, maxItems: 16 }], description: 'Stop sequences.' },
    keep_alive: { anyOf: [{ type: 'string' }, { type: 'integer' }], default: '30m', description: 'How long the model stays loaded.' },
    think: { anyOf: [{ type: 'boolean' }, { type: 'string', enum: ['low', 'medium', 'high'] }], description: 'Thinking.' },
    response_format: { type: 'string', enum: ['json', 'text'], default: 'json', description: 'Output format.' },
    use_mmap: { type: 'boolean', description: 'mmap' },
    format: { description: 'Structured output.' },
    seed: { description: 'Random seed. Fixed by the deployment.', const: 42 },
    language: { type: 'string', pattern: '^(auto|[a-z]{2,3})$', default: 'en', description: 'Language.' },
  },
}

describe('describeSchema', () => {
  const fields = describeSchema(schema)
  const by = Object.fromEntries(fields.map((f) => [f.name, f]))
  it('maps every JSON Schema shape to a field kind', () => {
    expect(by.num_ctx).toMatchObject({ kind: 'integer', min: 128, max: 32768, default: 8192, loadTime: true, group: 'context' })
    expect(by.temperature).toMatchObject({ kind: 'number', min: 0, max: 5 })
    expect(by.stop).toMatchObject({ kind: 'string_list', maxItems: 16, maxLength: 256 })
    expect(by.keep_alive.kind).toBe('duration')
    expect(by.think).toMatchObject({ kind: 'bool_or_enum', enum: ['low', 'medium', 'high'] })
    expect(by.response_format).toMatchObject({ kind: 'enum', group: 'audio' })
    expect(by.use_mmap.kind).toBe('boolean')
    expect(by.format.kind).toBe('json')
    expect(by.seed).toMatchObject({ kind: 'fixed', default: 42 })
    expect(by.language.pattern).toBe('^(auto|[a-z]{2,3})$')
  })
  it('orders common options first', () => {
    expect(fields[0].name).toBe('temperature')
    expect(fields[1].name).toBe('num_ctx')
  })
  it('groups fields', () => {
    const groups = groupFields(fields).map(([g]) => g)
    expect(groups[0]).toBe('sampling')
  })
})

describe('parseValue / buildOptions', () => {
  const fields = describeSchema(schema)
  const by = Object.fromEntries(fields.map((f) => [f.name, f]))
  it('validates bounds and types', () => {
    expect(parseValue(by.num_ctx, '4096')).toEqual({ value: 4096 })
    expect(parseValue(by.num_ctx, '64').error).toMatch(/Minimum/)
    expect(parseValue(by.num_ctx, '1.5').error).toMatch(/whole/)
    expect(parseValue(by.temperature, '9').error).toMatch(/Maximum/)
    expect(parseValue(by.keep_alive, '1h30m')).toEqual({ value: '1h30m' })
    expect(parseValue(by.keep_alive, '-1')).toEqual({ value: -1 })
    expect(parseValue(by.keep_alive, 'soon').error).toBeDefined()
    expect(parseValue(by.think, 'true')).toEqual({ value: true })
    expect(parseValue(by.think, 'high')).toEqual({ value: 'high' })
    expect(parseValue(by.format, '{"type":"object"}')).toEqual({ value: { type: 'object' } })
    expect(parseValue(by.format, 'json')).toEqual({ value: 'json' })
    expect(parseValue(by.language, 'German').error).toBeDefined()
    expect(parseValue(by.seed, '7')).toEqual({})
  })
  it('only sends set options', () => {
    const { options, errors } = buildOptions(fields, { temperature: '0.2', stop: 'END\n\n###', num_ctx: '', use_mmap: false })
    expect(errors).toEqual({})
    expect(options).toEqual({ temperature: 0.2, stop: ['END', '###'], use_mmap: false })
  })
  it('reports errors per field', () => {
    expect(buildOptions(fields, { temperature: 'hot' }).errors).toEqual({ temperature: 'Enter a number' })
  })
  it('toRaw round-trips', () => {
    expect(parseValue(by.stop, toRaw(by.stop, ['a', 'b']))).toEqual({ value: ['a', 'b'] })
    expect(parseValue(by.think, toRaw(by.think, false))).toEqual({ value: false })
  })
})

describe('limits', () => {
  const fields = describeSchema(schema)
  const by = Object.fromEntries(fields.map((f) => [f.name, f]))
  it('validates bounds against the schema', () => {
    expect(validateBound(by.num_ctx, { max: 16384 })).toBeNull()
    expect(validateBound(by.num_ctx, { max: 999999 })).toMatch(/maximum/)
    expect(validateBound(by.num_ctx, { min: 9000, max: 100 })).toMatch(/above/)
    expect(validateBound(by.use_mmap, { max: 1 })).toMatch(/numeric/)
    expect(validateBound(by.use_mmap, { fixed: true })).toBeNull()
  })
  it('cleanLimits drops empty bounds', () => {
    expect(cleanLimits({ a: {}, b: { max: 3, min: undefined }, c: { fixed: false }, d: { fixed: true } })).toEqual({ b: { max: 3 }, d: { fixed: true } })
  })
})

describe('mock schema generator matches the form generator', () => {
  it('produces fields for every ollama option with clamped bounds', () => {
    const s = optionSchema('ollama', { num_ctx: 8192 }, { num_ctx: { max: 4096 }, temperature: { fixed: true } })
    const f = Object.fromEntries(describeSchema(s).map((x) => [x.name, x]))
    expect(f.num_ctx).toMatchObject({ kind: 'integer', max: 4096, default: 4096 })
    expect(f.temperature.kind).toBe('fixed')
    expect(f.keep_alive.kind).toBe('duration')
    expect(f.stop.kind).toBe('string_list')
  })
})
