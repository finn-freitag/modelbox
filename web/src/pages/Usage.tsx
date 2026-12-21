import { useMemo, useState } from 'react'
import { Activity } from 'lucide-react'
import { useUsage } from '../api/hooks'
import type { UsageGroupBy } from '../api/types'
import { useAuth } from '../auth'
import { Card, Empty, ErrorBox, PageHead, Segmented, Skeleton } from '../components/ui'
import { formatCount } from '../lib/format'
import { bucketStarts, byModel, errorBreakdown, niceMax, toSeries } from '../lib/usage'
import type { SeriesPoint } from '../lib/usage'

type Range = '24h' | '7d' | '30d'
const RANGES: Record<Range, { ms: number; group: Exclude<UsageGroupBy, 'total'>; label: string }> = {
  '24h': { ms: 86400000, group: 'hour', label: '24 hours' },
  '7d': { ms: 7 * 86400000, group: 'day', label: '7 days' },
  '30d': { ms: 30 * 86400000, group: 'day', label: '30 days' },
}

export function UsagePage() {
  const { can } = useAuth()
  const [range, setRange] = useState<Range>('7d')
  const [all, setAll] = useState(false)
  // Stable query window per range (rounded to the minute so the cache key does not change every render).
  const { from, to } = useMemo(() => {
    const t = new Date(Math.ceil(Date.now() / 60000) * 60000)
    const f = new Date(t.getTime() - RANGES[range].ms)
    if (RANGES[range].group === 'day') f.setHours(0, 0, 0, 0)
    return { from: f, to: t }
  }, [range])
  const usage = useUsage({ from: from.toISOString(), to: to.toISOString(), group_by: RANGES[range].group, all: all || undefined })
  const series = useMemo(() => toSeries(usage.data?.rows ?? [], bucketStarts(from, to, RANGES[range].group)), [usage.data, from, to, range])
  const models = useMemo(() => byModel(usage.data?.rows ?? []), [usage.data])
  const t = usage.data?.totals

  return (
    <div className="page">
      <PageHead title="Usage" sub={all ? 'Inference requests of all users.' : 'Inference requests made with your API keys.'} />
      <div className="toolbar">
        <Segmented<Range> label="Time range" value={range} onChange={setRange} options={(Object.keys(RANGES) as Range[]).map((r) => ({ id: r, label: RANGES[r].label }))} />
        {can('usage.read_all') && (
          <Segmented
            label="Whose usage"
            value={all ? 'all' : 'mine'}
            onChange={(v) => setAll(v === 'all')}
            options={[
              { id: 'mine', label: 'Mine' },
              { id: 'all', label: 'All users' },
            ]}
          />
        )}
      </div>
      {usage.isPending ? (
        <Skeleton card lines={8} />
      ) : usage.isError ? (
        <ErrorBox error={usage.error} retry={() => usage.refetch()} />
      ) : !t || t.requests === 0 ? (
        <Empty icon={<Activity size={28} />} title="No requests in this period">
          Usage appears here once apps call a model with an API key.
        </Empty>
      ) : (
        <>
          <div className="kpis">
            <Kpi label="Requests" value={formatCount(t.requests)} />
            <Kpi label="Tokens in" value={formatCount(t.prompt_tokens)} />
            <Kpi label="Tokens out" value={formatCount(t.completion_tokens)} />
            <Kpi label="Error rate" value={`${((t.errors / Math.max(1, t.requests)) * 100).toFixed(1)}%`} tone={t.errors / Math.max(1, t.requests) > 0.05 ? 'error' : undefined} />
          </div>
          <Card title="Requests over time">
            <BarChart data={series} group={RANGES[range].group} />
          </Card>
          <Card title="By model" className="card-flush-body">
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th scope="col">Model</th>
                    <th scope="col" className="num">
                      Requests
                    </th>
                    <th scope="col" className="num">
                      Tokens in
                    </th>
                    <th scope="col" className="num">
                      Tokens out
                    </th>
                    <th scope="col" className="num">
                      Errors
                    </th>
                    <th scope="col" className="num">
                      Avg. latency
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {models.map((m) => (
                    <tr key={m.slug}>
                      <td>
                        <code>{m.slug}</code>
                      </td>
                      <td className="num">{m.requests.toLocaleString()}</td>
                      <td className="num">{formatCount(m.prompt_tokens)}</td>
                      <td className="num">{formatCount(m.completion_tokens)}</td>
                      <td className="num" title={errorBreakdown(m.error_codes) || undefined}>
                        {m.errors}
                        {m.errors > 0 && errorBreakdown(m.error_codes) && <div className="muted small">{errorBreakdown(m.error_codes)}</div>}
                      </td>
                      <td className="num">{m.avg_latency_ms ? `${Math.round(m.avg_latency_ms)} ms` : '–'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </Card>
        </>
      )}
    </div>
  )
}

function Kpi({ label, value, tone }: { label: string; value: string; tone?: 'error' }) {
  return (
    <div className={`card kpi ${tone ? `kpi-${tone}` : ''}`}>
      <span className="muted small">{label}</span>
      <strong>{value}</strong>
    </div>
  )
}

/** Dependency-free SVG bar chart (requests per bucket, errors stacked on top). */
function BarChart({ data, group }: { data: SeriesPoint[]; group: 'hour' | 'day' }) {
  const [hover, setHover] = useState<number | null>(null)
  const W = 800
  const H = 220
  const pad = { l: 44, r: 8, t: 10, b: 26 }
  const max = niceMax(Math.max(...data.map((d) => d.requests), 1))
  const bw = (W - pad.l - pad.r) / Math.max(1, data.length)
  const y = (v: number) => pad.t + (H - pad.t - pad.b) * (1 - v / max)
  const label = (iso: string) => {
    const d = new Date(iso)
    return group === 'hour' ? d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' }) : d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })
  }
  const every = Math.ceil(data.length / 8)
  const h = hover !== null ? data[hover] : null
  return (
    <div className="chart">
      <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={`Requests per ${group}`} preserveAspectRatio="none" onMouseLeave={() => setHover(null)}>
        {[0, 0.5, 1].map((f) => (
          <g key={f}>
            <line className="chart-grid" x1={pad.l} x2={W - pad.r} y1={y(max * f)} y2={y(max * f)} />
            <text className="chart-axis" x={pad.l - 6} y={y(max * f) + 4} textAnchor="end">
              {formatCount(max * f)}
            </text>
          </g>
        ))}
        {data.map((d, i) => {
          const x = pad.l + i * bw + bw * 0.15
          const w = Math.max(1, bw * 0.7)
          const ok = d.requests - d.errors
          return (
            <g key={d.bucket} onMouseEnter={() => setHover(i)}>
              <rect className="chart-hit" x={pad.l + i * bw} y={pad.t} width={bw} height={H - pad.t - pad.b} />
              <rect className={`chart-bar ${hover === i ? 'chart-bar-hover' : ''}`} x={x} y={y(ok)} width={w} height={Math.max(0, y(0) - y(ok))} rx={2} />
              {d.errors > 0 && <rect className="chart-bar-err" x={x} y={y(d.requests)} width={w} height={Math.max(0, y(ok) - y(d.requests))} />}
              {i % every === 0 && (
                <text className="chart-axis" x={pad.l + i * bw + bw / 2} y={H - 8} textAnchor="middle">
                  {label(d.bucket)}
                </text>
              )}
            </g>
          )
        })}
      </svg>
      <div className="chart-legend small muted" aria-live="polite">
        {h ? (
          <span>
            <strong>{label(h.bucket)}</strong>: {h.requests.toLocaleString()} requests, {h.errors} errors, {formatCount(h.tokens)} tokens
          </span>
        ) : (
          <span>
            <span className="legend-swatch legend-ok" aria-hidden /> successful <span className="legend-swatch legend-err" aria-hidden /> errors · hover a bar for details
          </span>
        )}
      </div>
    </div>
  )
}
