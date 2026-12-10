import { useMemo, useState } from 'react'
import { Link } from 'react-router'
import { Boxes, Search } from 'lucide-react'
import { useModels } from '../api/hooks'
import { CAPABILITIES } from '../api/types'
import type { Capability, ModelInfo } from '../api/types'
import { useAuth } from '../auth'
import { CapBadges, capabilityLabel, ChipSelect, Empty, ErrorBox, ModelStatus, PageHead, SkeletonGrid } from '../components/ui'

export function Models() {
  const { can } = useAuth()
  const models = useModels()
  const [q, setQ] = useState('')
  const [caps, setCaps] = useState<Capability[]>([])

  const list = useMemo(() => {
    const s = q.trim().toLowerCase()
    return (models.data ?? [])
      .filter((m) => !s || m.slug.includes(s) || m.name.toLowerCase().includes(s) || (m.description ?? '').toLowerCase().includes(s))
      .filter((m) => caps.every((c) => m.capabilities.includes(c)))
      .sort((a, b) => Number(b.ready) - Number(a.ready) || a.name.localeCompare(b.name))
  }, [models.data, q, caps])

  const present = useMemo(() => CAPABILITIES.filter((c) => (models.data ?? []).some((m) => m.capabilities.includes(c))), [models.data])

  return (
    <div className="page">
      <PageHead
        title="Models"
        sub="Models you can use. Open one for API docs, MCP setup and a playground."
        actions={
          can('catalog.read') && (
            <Link to="/catalog" className="btn btn-primary">
              Deploy a model
            </Link>
          )
        }
      />
      {(models.data?.length ?? 0) > 0 && (
        <div className="toolbar">
          <label className="search">
            <Search size={16} aria-hidden />
            <input type="search" placeholder="Search models" aria-label="Search models" value={q} onChange={(e) => setQ(e.target.value)} />
          </label>
          <ChipSelect label="Filter by capability" options={present} value={caps} onChange={setCaps} render={capabilityLabel} />
        </div>
      )}
      {models.isPending ? (
        <SkeletonGrid />
      ) : models.isError ? (
        <ErrorBox error={models.error} retry={() => models.refetch()} />
      ) : models.data.length === 0 ? (
        <Empty
          icon={<Boxes size={28} />}
          title="No models yet"
          action={
            can('catalog.read') ? (
              <Link to="/catalog" className="btn btn-primary">
                Browse the catalog
              </Link>
            ) : undefined
          }
        >
          {can('catalog.read') ? 'Deploy a model from the catalog to get started.' : 'An installer or administrator has to deploy a model and grant you access.'}
        </Empty>
      ) : list.length === 0 ? (
        <Empty title="No matching models">Try a different search or filter.</Empty>
      ) : (
        <div className="grid-cards">
          {list.map((m) => (
            <ModelCard key={m.slug} m={m} />
          ))}
        </div>
      )}
    </div>
  )
}

function ModelCard({ m }: { m: ModelInfo }) {
  return (
    <Link to={`/models/${m.slug}`} className="card card-link model-card">
      <div className="between">
        <h2 className="truncate">{m.name}</h2>
        <ModelStatus ready={m.ready} phase={m.phase} />
      </div>
      <code className="slug">{m.slug}</code>
      {m.description && <p className="muted clamp-2">{m.description}</p>}
      <div className="card-foot">
        <CapBadges caps={m.capabilities} />
        <span className="muted small">{m.driver === 'whispercpp' ? 'whisper.cpp' : 'Ollama'}</span>
      </div>
    </Link>
  )
}
