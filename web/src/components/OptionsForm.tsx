import { useId, useMemo, useState } from 'react'
import { ChevronDown, ChevronRight, RotateCcw } from 'lucide-react'
import type { Bound, Limits, OptionField, RawValue } from '../lib/schemaForm'
import { boundsText, formatValue, GROUP_LABELS, groupFields, parseValue, validateBound } from '../lib/schemaForm'
import { Badge, Switch } from './ui'

/** One input for an option field. Empty = use the default (shown as placeholder). */
export function OptionInput({ f, value, onChange, id }: { f: OptionField; value: RawValue; onChange: (v: RawValue) => void; id: string }) {
  const placeholder = f.hasDefault ? formatValue(f.default) : 'default'
  switch (f.kind) {
    case 'fixed':
      return <input id={id} value={formatValue(f.default)} disabled readOnly />
    case 'boolean': {
      const eff = value === undefined ? Boolean(f.default) : Boolean(value)
      return (
        <div className="row gap-xs">
          <Switch checked={eff} onChange={(v) => onChange(v)} label={f.name} />
          {value !== undefined && (
            <button type="button" className="icon-btn" aria-label={`Reset ${f.name} to default`} title="Reset to default" onClick={() => onChange(undefined)}>
              <RotateCcw size={13} />
            </button>
          )}
        </div>
      )
    }
    case 'enum':
    case 'bool_or_enum': {
      const opts = f.kind === 'bool_or_enum' ? ['true', 'false', ...(f.enum ?? [])] : (f.enum ?? [])
      return (
        <select id={id} value={value === undefined ? '' : String(value)} onChange={(e) => onChange(e.target.value === '' ? undefined : e.target.value)}>
          <option value="">{f.hasDefault ? `Default (${formatValue(f.default)})` : 'Default'}</option>
          {opts.map((o) => (
            <option key={o} value={o}>
              {o}
            </option>
          ))}
        </select>
      )
    }
    case 'string_list':
    case 'json':
      return (
        <textarea
          id={id}
          rows={f.kind === 'json' ? 3 : 2}
          className="mono"
          placeholder={f.kind === 'string_list' ? 'One entry per line' : '"json" or a JSON Schema'}
          value={value === undefined ? '' : String(value)}
          onChange={(e) => onChange(e.target.value === '' ? undefined : e.target.value)}
        />
      )
    case 'integer':
    case 'number':
      return (
        <input
          id={id}
          type="number"
          inputMode={f.kind === 'integer' ? 'numeric' : 'decimal'}
          step={f.kind === 'integer' ? 1 : 'any'}
          min={f.min}
          max={f.max}
          placeholder={placeholder}
          value={value === undefined ? '' : String(value)}
          onChange={(e) => onChange(e.target.value === '' ? undefined : e.target.value)}
        />
      )
    default:
      return (
        <input
          id={id}
          placeholder={f.kind === 'duration' ? `${placeholder} (e.g. 30m)` : placeholder}
          maxLength={f.maxLength}
          value={value === undefined ? '' : String(value)}
          onChange={(e) => onChange(e.target.value === '' ? undefined : e.target.value)}
        />
      )
  }
}

/**
 * Grouped option editor driven by the option JSON Schema. Groups other than
 * the first `openGroups` start collapsed.
 */
export function OptionsForm({
  fields,
  values,
  onChange,
  compact,
  openGroups = 1,
}: {
  fields: OptionField[]
  values: Record<string, RawValue>
  onChange: (v: Record<string, RawValue>) => void
  compact?: boolean
  openGroups?: number
}) {
  const groups = useMemo(() => groupFields(fields), [fields])
  const base = useId()
  const [open, setOpen] = useState<Record<string, boolean>>(() => Object.fromEntries(groups.map(([g], i) => [g, i < openGroups])))
  if (fields.length === 0) return <p className="muted">This model has no adjustable options.</p>
  return (
    <div className={`options-form ${compact ? 'options-compact' : ''}`}>
      {groups.map(([g, list]) => {
        const isOpen = open[g] ?? false
        const setCount = list.filter((f) => values[f.name] !== undefined).length
        return (
          <fieldset key={g} className="opt-group">
            <legend>
              <button type="button" className="opt-group-toggle" aria-expanded={isOpen} onClick={() => setOpen({ ...open, [g]: !isOpen })}>
                {isOpen ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                {GROUP_LABELS[g]}
                <span className="muted small">
                  {list.length}
                  {setCount > 0 && ` · ${setCount} set`}
                </span>
              </button>
            </legend>
            {isOpen && (
              <div className="opt-fields">
                {list.map((f) => {
                  const id = `${base}-${f.name}`
                  const err = parseValue(f, values[f.name]).error
                  return (
                    <div key={f.name} className={`opt-field ${err ? 'field-invalid' : ''}`}>
                      <label htmlFor={id} className="opt-label">
                        <code>{f.name}</code>
                        {f.loadTime && (
                          <Badge tone="warn" title="Changing this option reloads the model">
                            reload
                          </Badge>
                        )}
                        {f.kind === 'fixed' && <Badge>{f.deploymentLevel && !f.adjustable ? 'per deployment' : 'fixed'}</Badge>}
                        {boundsText(f) && <span className="muted small">{boundsText(f)}</span>}
                      </label>
                      <OptionInput f={f} id={id} value={values[f.name]} onChange={(v) => onChange({ ...values, [f.name]: v })} />
                      {err ? <span className="field-error">{err}</span> : !compact && f.description && <span className="field-hint">{f.description}</span>}
                    </div>
                  )
                })}
              </div>
            )}
          </fieldset>
        )
      })}
    </div>
  )
}

/**
 * Editor for per-option bounds (deployment limits): min/max for numeric
 * options, "fixed" for all, "per request" (adjustable) for deployment-level
 * options, which callers otherwise cannot change.
 */
export function LimitsEditor({ fields, limits, onChange }: { fields: OptionField[]; limits: Limits; onChange: (l: Limits) => void }) {
  const [adding, setAdding] = useState('')
  const used = Object.keys(limits)
  const byName = new Map(fields.map((f) => [f.name, f]))
  const set = (name: string, b: Bound) => onChange({ ...limits, [name]: b })
  const num = (s: string) => (s === '' ? undefined : Number(s))
  return (
    <div className="stack-sm">
      <p className="muted small">
        Callers may change sampling and output options within the limits below. Deployment-level options (marked <em>deployment</em>: context size, GPU/CPU and
        batch settings, memory mapping, keep-alive) are set by the deployment defaults; enable <em>Per request</em> to let callers change them within min/max.
        Requests can never keep a model loaded forever.
      </p>
      {used.length === 0 && <p className="muted small">No limits: callers may use the full range allowed by the model schema for request options.</p>}
      {used.length > 0 && (
        <div className="table-wrap">
          <table className="table table-compact">
            <thead>
              <tr>
                <th scope="col">Option</th>
                <th scope="col">Min</th>
                <th scope="col">Max</th>
                <th scope="col">Fixed</th>
                <th scope="col">Per request</th>
                <th scope="col">
                  <span className="sr-only">Remove</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {used.map((name) => {
                const f = byName.get(name)
                const b = limits[name]
                const numeric = f && ['integer', 'number', 'duration'].includes(f.kind)
                const err = f ? validateBound(f, b) : 'Unknown option'
                return (
                  <tr key={name}>
                    <td>
                      <code>{name}</code> {f?.deploymentLevel && <Badge tone="warn">deployment</Badge>}
                      {f && boundsText(f) && <div className="muted small">schema: {boundsText(f)}</div>}
                      {err && <div className="field-error">{err}</div>}
                    </td>
                    <td>
                      <input type="number" step="any" aria-label={`${name} minimum`} disabled={!numeric} value={b.min ?? ''} onChange={(e) => set(name, { ...b, min: num(e.target.value) })} />
                    </td>
                    <td>
                      <input type="number" step="any" aria-label={`${name} maximum`} disabled={!numeric} value={b.max ?? ''} onChange={(e) => set(name, { ...b, max: num(e.target.value) })} />
                    </td>
                    <td>
                      <Switch checked={!!b.fixed} onChange={(v) => set(name, { ...b, fixed: v, adjustable: v ? false : b.adjustable })} label={`${name} fixed`} />
                    </td>
                    <td>
                      {f?.deploymentLevel ? (
                        <Switch checked={!!b.adjustable} onChange={(v) => set(name, { ...b, adjustable: v, fixed: v ? false : b.fixed })} label={`${name} adjustable per request`} />
                      ) : (
                        <span className="muted small" title="Request options are adjustable unless fixed">always</span>
                      )}
                    </td>
                    <td>
                      <button
                        type="button"
                        className="btn btn-sm btn-ghost"
                        onClick={() => {
                          const next = { ...limits }
                          delete next[name]
                          onChange(next)
                        }}
                      >
                        Remove
                      </button>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      <div className="row gap-xs">
        <select aria-label="Option to limit" value={adding} onChange={(e) => setAdding(e.target.value)}>
          <option value="">Add a limit…</option>
          {fields
            .filter((f) => !used.includes(f.name) && f.kind !== 'fixed')
            .map((f) => (
              <option key={f.name} value={f.name}>
                {f.name}
                {f.deploymentLevel ? ' (deployment)' : ''}
              </option>
            ))}
        </select>
        <button
          type="button"
          className="btn btn-sm"
          disabled={!adding}
          onClick={() => {
            set(adding, {})
            setAdding('')
          }}
        >
          Add
        </button>
      </div>
    </div>
  )
}
