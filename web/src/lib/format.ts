// Formatting and parsing helpers (pure, unit tested).

const UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']

/** Formats a byte count with binary units: 1536 → "1.5 KiB". */
export function formatBytes(n: number | null | undefined, digits = 1): string {
  if (n == null || !Number.isFinite(n)) return '–'
  if (n < 0) return '-' + formatBytes(-n, digits)
  let i = 0
  let v = n
  while (v >= 1024 && i < UNITS.length - 1) {
    v /= 1024
    i++
  }
  if (i === 0) return `${v} B`
  const s = v >= 100 ? v.toFixed(0) : v.toFixed(digits)
  return `${s.replace(/\.0+$/, '')} ${UNITS[i]}`
}

const SIZE_RE = /^\s*(\d+(?:\.\d+)?)\s*([kmgtp]?)(i?b?)\s*$/i

/**
 * Parses a human size ("16G", "1.5 GiB", "512M", "1024") into bytes. Units are
 * binary (as in node.yaml and templates). Returns null for invalid input.
 */
export function parseBytes(s: string): number | null {
  const m = SIZE_RE.exec(s)
  if (!m) return null
  const pow = ' kmgtp'.indexOf((m[2] || ' ').toLowerCase())
  const v = parseFloat(m[1]) * 1024 ** Math.max(0, pow)
  return Number.isFinite(v) ? Math.round(v) : null
}

/** Compact number: 1234 → "1.2k", 2500000 → "2.5M". */
export function formatCount(n: number | null | undefined): string {
  if (n == null || !Number.isFinite(n)) return '–'
  const abs = Math.abs(n)
  if (abs < 1000) return String(Math.round(n))
  if (abs < 1e6) return `${trim(n / 1e3)}k`
  if (abs < 1e9) return `${trim(n / 1e6)}M`
  return `${trim(n / 1e9)}B`
}

function trim(v: number): string {
  return (Math.abs(v) >= 100 ? v.toFixed(0) : v.toFixed(1)).replace(/\.0$/, '')
}

/** "3 minutes ago" / "in 2 days" relative to now. */
export function formatRelative(iso: string | null | undefined, now: number = Date.now()): string {
  if (!iso) return 'never'
  const t = Date.parse(iso)
  if (Number.isNaN(t)) return '–'
  const diff = (t - now) / 1000
  const abs = Math.abs(diff)
  const steps: [number, Intl.RelativeTimeFormatUnit][] = [
    [60, 'second'],
    [3600, 'minute'],
    [86400, 'hour'],
    [86400 * 30, 'day'],
    [86400 * 365, 'month'],
    [Infinity, 'year'],
  ]
  const div: Record<string, number> = { second: 1, minute: 60, hour: 3600, day: 86400, month: 86400 * 30, year: 86400 * 365 }
  if (abs < 10) return 'just now'
  for (const [limit, unit] of steps) {
    if (abs < limit) {
      return new Intl.RelativeTimeFormat('en', { numeric: 'auto' }).format(Math.round(diff / div[unit]), unit)
    }
  }
  return '–'
}

/** Absolute local date/time, e.g. "Dec 10, 2026, 14:30". */
export function formatDateTime(iso: string | null | undefined): string {
  if (!iso) return '–'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '–'
  return d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
}

/** Percent 0–100 of used/total, clamped; 0 when total is unknown. */
export function percent(used: number, total: number): number {
  if (!(total > 0)) return 0
  return Math.max(0, Math.min(100, (used / total) * 100))
}

/** Formats a duration in seconds: 90 → "1m 30s", 7200 → "2h". */
export function formatSeconds(sec: number): string {
  if (sec < 0) return 'forever'
  if (sec < 60) return `${sec}s`
  const parts: string[] = []
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = Math.floor(sec % 60)
  if (h) parts.push(`${h}h`)
  if (m) parts.push(`${m}m`)
  if (s) parts.push(`${s}s`)
  return parts.join(' ')
}

/** Lower-case, URL-safe slug as accepted by the dashboard (a-z0-9 and dashes). */
export function slugify(s: string): string {
  return s
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 63)
}

export const SLUG_RE = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/

export function errorMessage(e: unknown): string {
  if (e instanceof Error) return e.message
  return String(e)
}
