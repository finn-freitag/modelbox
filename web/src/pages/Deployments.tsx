import { useMemo, useState } from 'react'
import { Link } from 'react-router'
import { Pencil, Rocket, Search, Trash2 } from 'lucide-react'
import { api } from '../api/client'
import { qk, useAction, useDeployments } from '../api/hooks'
import type { Deployment } from '../api/types'
import { useAuth } from '../auth'
import { EditDeploymentDialog } from '../components/DeploymentForms'
import { CapBadges, Confirm, Empty, ErrorBox, PageHead, PhaseBadge, ProgressBar, Segmented, Skeleton, Switch } from '../components/ui'
import { formatBytes, formatRelative, percent } from '../lib/format'

export function Deployments() {
  const { me, can } = useAuth()
  const deps = useDeployments(true, 10_000)
  const [q, setQ] = useState('')
  const [scope, setScope] = useState<'all' | 'mine'>('all')
  const [edit, setEdit] = useState<Deployment | null>(null)
  const [del, setDel] = useState<Deployment | null>(null)
  const [force, setForce] = useState(false)
  const remove = useAction((d: Deployment) => api.deleteDeployment(d.id, force), {
    invalidate: [qk.deployments, qk.models],
    success: 'Undeploy started',
    onSuccess: () => setDel(null),
  })

  const list = useMemo(() => {
    const s = q.trim().toLowerCase()
    return (deps.data ?? [])
      .filter((d) => scope === 'all' || d.created_by === me.user.id)
      .filter((d) => !s || d.slug.includes(s) || d.name.toLowerCase().includes(s) || (d.node_name ?? '').toLowerCase().includes(s))
      .sort((a, b) => a.slug.localeCompare(b.slug))
  }, [deps.data, q, scope, me.user.id])

  return (
    <div className="page">
      <PageHead
        title="Deployments"
        sub="Models installed on your nodes. Progress updates live."
        actions={
          <Link to="/catalog" className="btn btn-primary">
            <Rocket size={14} /> Deploy
          </Link>
        }
      />
      <div className="toolbar">
        <label className="search">
          <Search size={16} aria-hidden />
          <input type="search" placeholder="Search slug, name or node" aria-label="Search deployments" value={q} onChange={(e) => setQ(e.target.value)} />
        </label>
        <Segmented
          label="Show"
          value={scope}
          onChange={setScope}
          options={[
            { id: 'all', label: 'All' },
            { id: 'mine', label: 'Created by me' },
          ]}
        />
      </div>
      {deps.isPending ? (
        <Skeleton card lines={6} />
      ) : deps.isError ? (
        <ErrorBox error={deps.error} retry={() => deps.refetch()} />
      ) : list.length === 0 ? (
        <Empty
          icon={<Rocket size={28} />}
          title={deps.data.length ? 'No matching deployments' : 'Nothing deployed yet'}
          action={
            <Link to="/catalog" className="btn btn-primary">
              Browse the catalog
            </Link>
          }
        >
          {deps.data.length ? 'Try another search.' : 'Pick a model from the catalog; it is downloaded to a node automatically.'}
        </Empty>
      ) : (
        <div className="card card-flush">
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">Model</th>
                  <th scope="col">Status</th>
                  <th scope="col">Node</th>
                  <th scope="col">Access</th>
                  <th scope="col">Created</th>
                  <th scope="col">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {list.map((d) => (
                  <tr key={d.id}>
                    <td>
                      <Link to={`/models/${d.slug}`} className="strong">
                        {d.name}
                      </Link>
                      <div className="row gap-xs wrap">
                        <code className="slug">{d.slug}</code>
                        {d.custom && <span className="tag">custom</span>}
                      </div>
                      <CapBadges caps={d.capabilities} />
                    </td>
                    <td className="status-cell">
                      <PhaseBadge phase={d.status.phase} />
                      {d.status.phase === 'pulling' && (d.status.total_bytes ?? 0) > 0 && (
                        <div className="pull">
                          <ProgressBar value={d.status.progress_bytes ?? 0} total={d.status.total_bytes ?? 0} label={`Download progress of ${d.slug}`} />
                          <span className="muted small">
                            {formatBytes(d.status.progress_bytes)} / {formatBytes(d.status.total_bytes)} · {Math.round(percent(d.status.progress_bytes ?? 0, d.status.total_bytes ?? 0))}%
                          </span>
                        </div>
                      )}
                      {d.status.message && d.status.phase !== 'ready' && <div className="muted small status-msg">{d.status.message}</div>}
                      {d.load && (d.load.in_flight > 0 || d.load.queued > 0) && (
                        <div className="muted small" title="Requests running on the backend / waiting on the dashboard for a free slot">
                          {d.load.in_flight} running{d.load.queued > 0 && ` · ${d.load.queued} queued`}
                        </div>
                      )}
                    </td>
                    <td>
                      <span className={`node-dot ${d.node_online === false ? 'off' : 'on'}`} aria-hidden />
                      {d.node_name ?? '–'}
                      {d.node_online === false && <span className="sr-only"> (offline)</span>}
                    </td>
                    <td className="small">{d.available_to_all ? 'All users' : `${d.grants.length} user${d.grants.length === 1 ? '' : 's'}`}</td>
                    <td className="small">
                      <span title={d.created_at}>{formatRelative(d.created_at)}</span>
                      {d.created_by_email && <div className="muted truncate">{d.created_by_email}</div>}
                    </td>
                    <td className="actions">
                      {d.can_edit && (
                        <>
                          <button className="icon-btn" aria-label={`Edit ${d.slug}`} title="Edit" onClick={() => setEdit(d)} disabled={d.status.phase === 'removing'}>
                            <Pencil size={16} />
                          </button>
                          <button
                            className="icon-btn icon-danger"
                            aria-label={`Undeploy ${d.slug}`}
                            title="Undeploy"
                            onClick={() => {
                              setForce(false)
                              setDel(d)
                            }}
                            disabled={d.status.phase === 'removing' && !can('deployments.manage_all')}
                          >
                            <Trash2 size={16} />
                          </button>
                        </>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
      {edit && <EditDeploymentDialog d={edit} onClose={() => setEdit(null)} />}
      {del && (
        <Confirm
          title={`Undeploy ${del.slug}?`}
          danger
          confirmLabel="Undeploy"
          requireText={del.slug}
          busy={remove.isPending}
          onClose={() => setDel(null)}
          onConfirm={() => remove.mutate(del)}
          text={
            <div className="stack-sm">
              <p>
                Clients using <code>{del.slug}</code> will stop working immediately. The model files are deleted from <strong>{del.node_name}</strong> unless another
                deployment uses them.
              </p>
              {can('deployments.manage_all') && (
                <Switch checked={force} onChange={setForce} label="Force: drop the deployment now even if the node is offline" showLabel />
              )}
            </div>
          }
        />
      )}
    </div>
  )
}
