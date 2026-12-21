import type { UsageRow } from '../api/types'

export interface SeriesPoint {
  bucket: string
  requests: number
  errors: number
  tokens: number
}

/** Bucket starts (ISO) between from and to, aligned to local hours/days. */
export function bucketStarts(from: Date, to: Date, group: 'hour' | 'day'): string[] {
  const d = new Date(from)
  if (group === 'day') d.setHours(0, 0, 0, 0)
  else d.setMinutes(0, 0, 0)
  const out: string[] = []
  while (d < to && out.length < 1000) {
    out.push(d.toISOString())
    if (group === 'day') d.setDate(d.getDate() + 1)
    else d.setHours(d.getHours() + 1)
  }
  return out
}

/** Sums rows per bucket and fills gaps with zeros so the chart has a continuous axis. */
export function toSeries(rows: UsageRow[], buckets: string[]): SeriesPoint[] {
  const m = new Map<number, SeriesPoint>(buckets.map((b) => [Date.parse(b), { bucket: b, requests: 0, errors: 0, tokens: 0 }]))
  const keys = [...m.keys()]
  for (const r of rows) {
    if (!r.bucket) continue
    const t = Date.parse(r.bucket)
    // Align to the nearest bucket at or before t (server buckets may be UTC-aligned).
    let k = keys[0]
    for (const x of keys) if (x <= t) k = x
    const p = m.get(k)
    if (!p) continue
    p.requests += r.requests
    p.errors += r.errors
    p.tokens += r.prompt_tokens + r.completion_tokens
  }
  return [...m.values()]
}

/** Aggregates rows per model slug, sorted by requests. */
export function byModel(rows: UsageRow[]): (UsageRow & { slug: string })[] {
  const m = new Map<string, UsageRow & { slug: string }>()
  for (const r of rows) {
    const slug = r.slug ?? r.deployment_id ?? 'unknown'
    const a = m.get(slug) ?? { slug, requests: 0, errors: 0, prompt_tokens: 0, completion_tokens: 0, avg_latency_ms: 0 }
    const n = a.requests + r.requests
    a.avg_latency_ms = n ? ((a.avg_latency_ms ?? 0) * a.requests + (r.avg_latency_ms ?? 0) * r.requests) / n : 0
    a.requests = n
    a.errors += r.errors
    for (const [code, n] of Object.entries(r.error_codes ?? {})) {
      a.error_codes = { ...a.error_codes, [code]: (a.error_codes?.[code] ?? 0) + n }
    }
    a.prompt_tokens += r.prompt_tokens
    a.completion_tokens += r.completion_tokens
    m.set(slug, a)
  }
  return [...m.values()].sort((a, b) => b.requests - a.requests)
}

/** "upstream_timeout ×3, client_canceled ×1", most frequent first; "" when there is no breakdown. */
export function errorBreakdown(codes?: Record<string, number>): string {
  return Object.entries(codes ?? {})
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([code, n]) => `${code} ×${n}`)
    .join(', ')
}

/** A "nice" axis maximum ≥ v (1, 2, 5 × 10^n). */
export function niceMax(v: number): number {
  if (v <= 0) return 1
  const p = 10 ** Math.floor(Math.log10(v))
  for (const f of [1, 2, 5, 10]) if (f * p >= v) return f * p
  return 10 * p
}
