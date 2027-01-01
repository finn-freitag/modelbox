import { useState } from 'react'
import { Link, useParams } from 'react-router'
import { ArrowLeft, ExternalLink, Rocket } from 'lucide-react'
import { useTemplate } from '../api/hooks'
import { DeployDialog } from '../components/DeployDialog'
import { Badge, Card, CapBadges, Dl, driverLabel, ErrorBox, PageHead, Skeleton } from '../components/ui'
import { formatBytes } from '../lib/format'
import { formatValue } from '../lib/schemaForm'

export function TemplatePage() {
  const { id = '' } = useParams()
  const t = useTemplate(id)
  const [deploy, setDeploy] = useState(false)
  const back = (
    <Link to="/catalog" className="back">
      <ArrowLeft size={14} /> Catalog
    </Link>
  )
  if (t.isPending)
    return (
      <div className="page">
        {back}
        <Skeleton card lines={6} />
      </div>
    )
  if (t.isError)
    return (
      <div className="page">
        {back}
        <ErrorBox error={t.error} retry={() => t.refetch()} />
      </div>
    )
  const d = t.data
  const ref = d.model_ref
  return (
    <div className="page">
      <PageHead
        back={back}
        title={d.name}
        sub={d.vendor}
        actions={
          <button className="btn btn-primary" onClick={() => setDeploy(true)}>
            <Rocket size={14} /> Deploy
          </button>
        }
      />
      <div className="detail-grid">
        <div className="stack">
          <Card title="About">
            <p>{d.description}</p>
            <div className="row gap-sm wrap">
              <CapBadges caps={d.capabilities} />
              {(d.tags ?? []).map((tag) => (
                <span key={tag} className="tag">
                  {tag}
                </span>
              ))}
            </div>
          </Card>
          <Card title="Defaults and limits">
            {Object.keys(d.defaults ?? {}).length === 0 && Object.keys(d.limits ?? {}).length === 0 ? (
              <p className="muted">Uses the backend defaults; no template limits.</p>
            ) : (
              <div className="table-wrap">
                <table className="table table-compact">
                  <thead>
                    <tr>
                      <th scope="col">Option</th>
                      <th scope="col">Default</th>
                      <th scope="col">Limit</th>
                    </tr>
                  </thead>
                  <tbody>
                    {[...new Set([...Object.keys(d.defaults ?? {}), ...Object.keys(d.limits ?? {})])].sort().map((k) => {
                      const l = d.limits?.[k]
                      return (
                        <tr key={k}>
                          <td>
                            <code>{k}</code>
                          </td>
                          <td>
                            <code>{d.defaults?.[k] !== undefined ? formatValue(d.defaults[k]) : '–'}</code>
                          </td>
                          <td className="small">
                            {l ? [l.min !== undefined && `≥ ${l.min}`, l.max !== undefined && `≤ ${l.max}`, l.fixed && 'fixed'].filter(Boolean).join(', ') : '–'}
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            )}
            <p className="muted small">You can override defaults and add stricter limits when deploying.</p>
          </Card>
          {d.system_prompt && (
            <Card title="Fixed prompt">
              <pre className="result-text">{d.system_prompt}</pre>
            </Card>
          )}
        </div>
        <div className="stack">
          <Card title="Requirements">
            <Dl
              items={[
                ['RAM', formatBytes(d.requirements.ram_bytes)],
                ['Disk', formatBytes(d.requirements.disk_bytes)],
                ['VRAM', d.requirements.vram_bytes ? formatBytes(d.requirements.vram_bytes) : 'optional'],
                ['GPU', d.requirements.prefers_gpu ? <Badge tone="info">preferred</Badge> : 'not needed'],
              ]}
            />
          </Card>
          <Card title="Source">
            <Dl
              items={[
                ['Driver', driverLabel(d.driver)],
                ...(ref.name ? ([['Model', <code key="n">{ref.name}</code>]] as [string, React.ReactNode][]) : []),
                ...(ref.digest ? ([['Digest', <code key="d" className="break">{ref.digest}</code>]] as [string, React.ReactNode][]) : []),
                ...(ref.url ? ([['File', <code key="u" className="break">{ref.filename}</code>]] as [string, React.ReactNode][]) : []),
                ...(ref.recipe ? ([['Recipe', <code key="r">{ref.recipe}</code>]] as [string, React.ReactNode][]) : []),
                ...(ref.files ?? []).map((f): [string, React.ReactNode] => [f.role, <code key={f.role} className="break" title={`SHA-256 ${f.sha256}`}>{f.filename}</code>]),
                ...(ref.sha256 ? ([['SHA-256', <code key="s" className="break">{ref.sha256}</code>]] as [string, React.ReactNode][]) : []),
                [
                  'License',
                  d.license_url ? (
                    <a href={d.license_url} target="_blank" rel="noreferrer noopener">
                      {d.license} <ExternalLink size={12} aria-hidden />
                    </a>
                  ) : (
                    d.license
                  ),
                ],
                ['Catalog', d.source ?? 'embedded'],
              ]}
            />
          </Card>
        </div>
      </div>
      {deploy && <DeployDialog template={d} onClose={() => setDeploy(false)} />}
    </div>
  )
}
