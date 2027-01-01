import { useEffect, useId, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { AlertTriangle, Check, Copy, Loader2, X } from 'lucide-react'
import type { Capability, Driver, Phase } from '../api/types'
import { errorMessage, formatBytes, percent } from '../lib/format'

// ------------------------------------------------------------------ layout

export function PageHead({ title, sub, actions, back }: { title: ReactNode; sub?: ReactNode; actions?: ReactNode; back?: ReactNode }) {
  return (
    <header className="page-head">
      <div className="page-head-text">
        {back}
        <h1>{title}</h1>
        {sub && <p className="muted">{sub}</p>}
      </div>
      {actions && <div className="page-actions">{actions}</div>}
    </header>
  )
}

export function Card({ title, actions, children, className = '' }: { title?: ReactNode; actions?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={`card ${className}`}>
      {(title || actions) && (
        <header className="card-head">
          {title && <h2>{title}</h2>}
          {actions && <div className="row gap-xs">{actions}</div>}
        </header>
      )}
      {children}
    </section>
  )
}

// ------------------------------------------------------------------ modal

export function Modal({
  title,
  onClose,
  children,
  footer,
  wide,
  onSubmit,
}: {
  title: string
  onClose: () => void
  children: ReactNode
  footer?: ReactNode
  wide?: boolean
  /** Renders the body as a form; Enter submits. */
  onSubmit?: () => void
}) {
  const ref = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  useEffect(() => {
    const d = ref.current
    if (d && !d.open) d.showModal()
  }, [])
  const inner = (
    <>
      <header className="modal-head">
        <h2 id={titleId}>{title}</h2>
        <button type="button" className="icon-btn" aria-label="Close dialog" onClick={onClose}>
          <X size={18} />
        </button>
      </header>
      <div className="modal-body">{children}</div>
      {footer && <footer className="modal-foot">{footer}</footer>}
    </>
  )
  return (
    <dialog
      ref={ref}
      className={`modal ${wide ? 'modal-wide' : ''}`}
      aria-labelledby={titleId}
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
      onMouseDown={(e) => {
        if (e.target === ref.current) onClose()
      }}
    >
      {onSubmit ? (
        <form
          className="modal-inner"
          noValidate
          onSubmit={(e) => {
            e.preventDefault()
            onSubmit()
          }}
        >
          {inner}
        </form>
      ) : (
        <div className="modal-inner">{inner}</div>
      )}
    </dialog>
  )
}

export function Confirm({
  title,
  text,
  confirmLabel = 'Confirm',
  danger,
  busy,
  onConfirm,
  onClose,
  requireText,
}: {
  title: string
  text: ReactNode
  confirmLabel?: string
  danger?: boolean
  busy?: boolean
  onConfirm: () => void
  onClose: () => void
  /** User must type this text to enable the button (dangerous actions). */
  requireText?: string
}) {
  const [typed, setTyped] = useState('')
  const ok = !requireText || typed === requireText
  return (
    <Modal
      title={title}
      onClose={onClose}
      onSubmit={() => ok && onConfirm()}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className={`btn ${danger ? 'btn-danger' : 'btn-primary'}`} disabled={busy || !ok}>
            {busy && <Loader2 size={14} className="spin" />} {confirmLabel}
          </button>
        </>
      }
    >
      <div className="stack">
        <div>{text}</div>
        {requireText && (
          <Field label={`Type "${requireText}" to confirm`}>
            <input value={typed} onChange={(e) => setTyped(e.target.value)} autoFocus autoComplete="off" spellCheck={false} />
          </Field>
        )}
      </div>
    </Modal>
  )
}

// ------------------------------------------------------------------ copy & code

export async function copyText(value: string) {
  try {
    await navigator.clipboard.writeText(value)
  } catch {
    const ta = document.createElement('textarea')
    ta.value = value
    ta.setAttribute('readonly', '')
    ta.className = 'sr-only'
    document.body.appendChild(ta)
    ta.select()
    document.execCommand('copy')
    ta.remove()
  }
}

export function CopyButton({ value, label = 'Copy', text }: { value: string; label?: string; text?: string }) {
  const [done, setDone] = useState(false)
  return (
    <button
      type="button"
      className={text ? 'btn btn-sm' : 'icon-btn'}
      title={label}
      aria-label={label}
      onClick={async () => {
        await copyText(value)
        setDone(true)
        setTimeout(() => setDone(false), 1400)
      }}
    >
      {done ? <Check size={14} /> : <Copy size={14} />}
      {text && <span>{done ? 'Copied' : text}</span>}
      <span className="sr-only" aria-live="polite">
        {done ? 'Copied to clipboard' : ''}
      </span>
    </button>
  )
}

export function CodeBlock({ code, label, lang }: { code: string; label?: string; lang?: string }) {
  return (
    <div className="codeblock">
      <div className="codeblock-head">
        <span className="muted small">{label ?? lang}</span>
        <CopyButton value={code} label={`Copy ${label ?? 'code'}`} />
      </div>
      <pre tabIndex={0}>
        <code>{code}</code>
      </pre>
    </div>
  )
}

/** Inline value with a copy button (URLs, slugs, tokens). */
export function CopyField({ value, label, mono = true }: { value: string; label: string; mono?: boolean }) {
  return (
    <div className="copy-field">
      <input readOnly value={value} aria-label={label} className={mono ? 'mono' : ''} onFocus={(e) => e.currentTarget.select()} />
      <CopyButton value={value} label={`Copy ${label}`} />
    </div>
  )
}

/** A secret shown exactly once (API key, enrollment token). */
export function OneTimeSecret({ value, what }: { value: string; what: string }) {
  return (
    <div className="one-time">
      <div className="alert alert-warn">
        <AlertTriangle size={16} aria-hidden />
        <span>Copy the {what} now. It is shown only once and cannot be recovered.</span>
      </div>
      <CopyField value={value} label={what} />
    </div>
  )
}

// ------------------------------------------------------------------ tabs

export function Tabs<T extends string>({
  tabs,
  value,
  onChange,
  label,
}: {
  tabs: { id: T; label: ReactNode }[]
  value: T
  onChange: (v: T) => void
  label: string
}) {
  const refs = useRef<(HTMLButtonElement | null)[]>([])
  return (
    <div className="tabs" role="tablist" aria-label={label}>
      {tabs.map((t, i) => (
        <button
          key={t.id}
          ref={(el) => {
            refs.current[i] = el
          }}
          type="button"
          role="tab"
          aria-selected={value === t.id}
          tabIndex={value === t.id ? 0 : -1}
          className={`tab ${value === t.id ? 'tab-on' : ''}`}
          onClick={() => onChange(t.id)}
          onKeyDown={(e) => {
            const d = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0
            if (!d) return
            e.preventDefault()
            const n = (i + d + tabs.length) % tabs.length
            onChange(tabs[n].id)
            refs.current[n]?.focus()
          }}
        >
          {t.label}
        </button>
      ))}
    </div>
  )
}

/** Segmented control (radio group look). */
export function Segmented<T extends string>({ options, value, onChange, label }: { options: { id: T; label: ReactNode }[]; value: T; onChange: (v: T) => void; label: string }) {
  return (
    <div className="seg" role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <button key={o.id} type="button" role="radio" aria-checked={value === o.id} className={value === o.id ? 'seg-on' : ''} onClick={() => onChange(o.id)}>
          {o.label}
        </button>
      ))}
    </div>
  )
}

// ------------------------------------------------------------------ small widgets

export function Switch({ checked, onChange, disabled, label, showLabel }: { checked: boolean; onChange: (v: boolean) => void; disabled?: boolean; label: string; showLabel?: boolean }) {
  const btn = (
    <button type="button" role="switch" aria-checked={checked} aria-label={showLabel ? undefined : label} disabled={disabled} className={`switch ${checked ? 'on' : ''}`} onClick={() => onChange(!checked)}>
      <span className="knob" />
    </button>
  )
  if (!showLabel) return btn
  return (
    <label className="switch-row">
      {btn}
      <span>{label}</span>
    </label>
  )
}

export function Badge({ tone = 'neutral', children, title }: { tone?: 'neutral' | 'ok' | 'warn' | 'error' | 'info' | 'accent'; children: ReactNode; title?: string }) {
  return (
    <span className={`badge badge-${tone}`} title={title}>
      {children}
    </span>
  )
}

const phaseTone: Record<Phase, 'neutral' | 'ok' | 'warn' | 'error' | 'info'> = {
  pending: 'neutral',
  pulling: 'info',
  ready: 'ok',
  failed: 'error',
  removing: 'warn',
}
export const phaseLabel: Record<Phase, string> = { pending: 'pending', pulling: 'downloading', ready: 'ready', failed: 'failed', removing: 'removing' }

export function PhaseBadge({ phase }: { phase: Phase }) {
  const busy = phase === 'pending' || phase === 'pulling' || phase === 'removing'
  return (
    <span className={`badge badge-${phaseTone[phase]}`}>
      {busy ? <Loader2 size={12} className="spin" aria-hidden /> : <span className="dot" aria-hidden />}
      {phaseLabel[phase]}
    </span>
  )
}

const capLabel: Record<Capability, string> = {
  chat: 'Chat',
  completion: 'Completion',
  vision: 'Vision',
  embeddings: 'Embeddings',
  ocr: 'OCR',
  stt: 'Speech-to-text',
  tools: 'Tools',
  'image-gen': 'Image generation',
  'image-edit': 'Image editing',
  'image-upscale': 'Upscaling',
  'image-cutout': 'Background removal',
  'image-layers': 'Image layers',
}
const drvLabel: Record<Driver, string> = { ollama: 'Ollama', whispercpp: 'whisper.cpp', sdcpp: 'stable-diffusion.cpp', rembg: 'rembg' }
export const driverLabel = (d: Driver) => drvLabel[d] ?? d

export const capabilityLabel = (c: Capability) => capLabel[c] ?? c

export function CapBadges({ caps }: { caps: Capability[] }) {
  return (
    <span className="caps">
      {caps.map((c) => (
        <span key={c} className={`cap cap-${c}`}>
          {capLabel[c] ?? c}
        </span>
      ))}
    </span>
  )
}

export function Meter({ label, used, total, fmt = formatBytes, reserved }: { label: string; used: number; total: number; fmt?: (n: number) => string; reserved?: number }) {
  const pct = percent(used, total)
  const resPct = reserved !== undefined ? percent(reserved, total) : 0
  const tone = pct > 90 ? 'error' : pct > 75 ? 'warn' : 'ok'
  return (
    <div className="meter">
      <div className="meter-head">
        <span>{label}</span>
        <span className="muted">
          {fmt(used)} / {total > 0 ? fmt(total) : '–'}
        </span>
      </div>
      <div className="meter-track" role="meter" aria-valuenow={Math.round(pct)} aria-valuemin={0} aria-valuemax={100} aria-label={`${label}: ${Math.round(pct)}% used`}>
        {reserved !== undefined && <div className="meter-reserved" style={{ width: `${resPct}%` }} />}
        <div className={`meter-fill tone-${tone}`} style={{ width: `${pct}%` }} />
      </div>
    </div>
  )
}

export function ProgressBar({ value, total, label }: { value: number; total: number; label: string }) {
  const pct = percent(value, total)
  return (
    <div className="progress" role="progressbar" aria-valuenow={Math.round(pct)} aria-valuemin={0} aria-valuemax={100} aria-label={label}>
      <div className="progress-fill" style={{ width: `${pct}%` }} />
    </div>
  )
}

export function Spinner({ size = 16 }: { size?: number }) {
  return <Loader2 size={size} className="spin" aria-hidden />
}

export function Skeleton({ lines = 3, card }: { lines?: number; card?: boolean }) {
  return (
    <div className={card ? 'card skeleton-card' : 'skeleton-wrap'} aria-busy="true" aria-label="Loading">
      {Array.from({ length: lines }, (_, i) => (
        <div key={i} className={`skeleton ${i === 0 ? 'skeleton-title' : ''}`} />
      ))}
    </div>
  )
}

export function SkeletonGrid({ count = 6 }: { count?: number }) {
  return (
    <div className="grid-cards" aria-busy="true" aria-label="Loading">
      {Array.from({ length: count }, (_, i) => (
        <Skeleton key={i} card lines={4} />
      ))}
    </div>
  )
}

export function ErrorBox({ error, retry }: { error: unknown; retry?: () => void }) {
  return (
    <div className="state-box state-error" role="alert">
      <AlertTriangle size={20} aria-hidden />
      <span>{errorMessage(error)}</span>
      {retry && (
        <button className="btn btn-sm" onClick={retry}>
          Retry
        </button>
      )}
    </div>
  )
}

export function Empty({ icon, title, children, action }: { icon?: ReactNode; title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      {icon && <div className="empty-icon">{icon}</div>}
      <h3>{title}</h3>
      {children && <p className="muted">{children}</p>}
      {action}
    </div>
  )
}

export function Field({ label, hint, children, error, className = '' }: { label: ReactNode; hint?: ReactNode; error?: string; children: ReactNode; className?: string }) {
  return (
    <label className={`field ${error ? 'field-invalid' : ''} ${className}`}>
      <span className="field-label">{label}</span>
      {children}
      {hint && !error && <span className="field-hint">{hint}</span>}
      {error && <span className="field-error">{error}</span>}
    </label>
  )
}

/** Multi-select as toggle chips. */
export function ChipSelect<T extends string>({ options, value, onChange, label, render }: { options: T[]; value: T[]; onChange: (v: T[]) => void; label: string; render?: (o: T) => ReactNode }) {
  return (
    <div className="chips" role="group" aria-label={label}>
      {options.map((o) => {
        const on = value.includes(o)
        return (
          <button key={o} type="button" className={`chip ${on ? 'chip-on' : ''}`} aria-pressed={on} onClick={() => onChange(on ? value.filter((x) => x !== o) : [...value, o])}>
            {render ? render(o) : o}
          </button>
        )
      })}
    </div>
  )
}

export function Dl({ items }: { items: [ReactNode, ReactNode][] }) {
  return (
    <dl className="dl">
      {items.map(([k, v], i) => (
        <div key={i}>
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  )
}

/** Status of a model for users: ready, or why not. */
export function ModelStatus({ ready, phase }: { ready: boolean; phase: Phase }) {
  if (ready) return <PhaseBadge phase="ready" />
  if (phase === 'ready')
    return (
      <span className="badge badge-error" title="The node running this model is offline">
        <span className="dot" aria-hidden />
        node offline
      </span>
    )
  return <PhaseBadge phase={phase} />
}

/** Renders `backtick` spans of a plain string as <code>. */
export function InlineCode({ text }: { text: string }) {
  return (
    <>
      {text.split('`').map((part, i) => (i % 2 === 1 ? <code key={i}>{part}</code> : <span key={i}>{part}</span>))}
    </>
  )
}
