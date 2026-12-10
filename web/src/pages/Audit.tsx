import { useState } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'
import { ScrollText } from 'lucide-react'
import { api } from '../api/client'
import { Badge, Empty, ErrorBox, PageHead, Skeleton } from '../components/ui'
import { formatDateTime, formatRelative } from '../lib/format'

const FILTERS = [
  { id: '', label: 'All actions' },
  { id: 'auth.', label: 'Logins' },
  { id: 'user.', label: 'Users' },
  { id: 'api_key.', label: 'API keys' },
  { id: 'deployment.', label: 'Deployments' },
  { id: 'node.', label: 'Nodes' },
  { id: 'settings.', label: 'Settings' },
]

function tone(action: string) {
  if (action.includes('failed') || action.endsWith('.delete') || action.endsWith('.revoke')) return 'error'
  if (action.endsWith('.create') || action.endsWith('enroll')) return 'ok'
  if (action.startsWith('auth.')) return 'neutral'
  return 'info'
}

export function Audit() {
  const [action, setAction] = useState('')
  const q = useInfiniteQuery({
    queryKey: ['audit', action],
    queryFn: ({ pageParam }) => api.audit({ action: action || undefined, before: pageParam }),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (last) => last.next_before ?? undefined,
  })
  const entries = q.data?.pages.flatMap((p) => p.entries) ?? []
  return (
    <div className="page">
      <PageHead title="Audit log" sub="Security-relevant events, newest first." />
      <div className="toolbar">
        <select aria-label="Filter by action" value={action} onChange={(e) => setAction(e.target.value)}>
          {FILTERS.map((f) => (
            <option key={f.id} value={f.id}>
              {f.label}
            </option>
          ))}
        </select>
      </div>
      {q.isPending ? (
        <Skeleton card lines={8} />
      ) : q.isError ? (
        <ErrorBox error={q.error} retry={() => q.refetch()} />
      ) : entries.length === 0 ? (
        <Empty icon={<ScrollText size={28} />} title="No entries" />
      ) : (
        <div className="card card-flush">
          <div className="table-wrap">
            <table className="table table-compact">
              <thead>
                <tr>
                  <th scope="col">Time</th>
                  <th scope="col">Action</th>
                  <th scope="col">Actor</th>
                  <th scope="col">Target</th>
                  <th scope="col">IP</th>
                  <th scope="col">Details</th>
                </tr>
              </thead>
              <tbody>
                {entries.map((e) => (
                  <tr key={e.id}>
                    <td className="nowrap small" title={formatDateTime(e.at)}>
                      {formatRelative(e.at)}
                    </td>
                    <td>
                      <Badge tone={tone(e.action)}>{e.action}</Badge>
                    </td>
                    <td className="small">{e.actor_email || <span className="muted">system</span>}</td>
                    <td className="small">
                      {e.target_type && <span className="muted">{e.target_type} </span>}
                      {e.target_id}
                    </td>
                    <td className="small mono">{e.ip ?? '–'}</td>
                    <td className="small mono detail-cell">{e.detail ? JSON.stringify(e.detail) : ''}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
      {q.hasNextPage && (
        <div className="center">
          <button className="btn" onClick={() => q.fetchNextPage()} disabled={q.isFetchingNextPage}>
            {q.isFetchingNextPage ? 'Loading…' : 'Load older entries'}
          </button>
        </div>
      )}
    </div>
  )
}
