import { useMemo, useState } from 'react'
import { Link } from 'react-router'
import { BookOpen, PackagePlus, RefreshCw, Search } from 'lucide-react'
import { api } from '../api/client'
import { qk, useAction, useCatalog } from '../api/hooks'
import { CAPABILITIES } from '../api/types'
import type { Capability, Template } from '../api/types'
import { useAuth } from '../auth'
import { DeployDialog } from '../components/DeployDialog'
import { Badge, CapBadges, capabilityLabel, ChipSelect, Empty, ErrorBox, PageHead, SkeletonGrid } from '../components/ui'
import { formatBytes, formatRelative } from '../lib/format'

const SIZES = [
  { id: 'xs', label: '≤ 2 GiB RAM', max: 2 * 1024 ** 3 },
  { id: 's', label: '≤ 8 GiB', max: 8 * 1024 ** 3 },
  { id: 'm', label: '≤ 16 GiB', max: 16 * 1024 ** 3 },
  { id: 'l', label: 'any size', max: Infinity },
] as const

export function Catalog() {
  const { can, me } = useAuth()
  const catalog = useCatalog()
  const [q, setQ] = useState('')
  const [caps, setCaps] = useState<Capability[]>([])
  const [tag, setTag] = useState('')
  const [license, setLicense] = useState('')
  const [size, setSize] = useState<(typeof SIZES)[number]['id']>('l')
  const [custom, setCustom] = useState(false)
  const reload = useAction(() => api.reloadCatalog(), {
    invalidate: [qk.catalog],
    success: (r) => {
      const bad = r.sources.filter((s) => !s.ok)
      return bad.length ? `Catalog reloaded; ${bad.length} source(s) failed and kept their last good copy` : `Catalog reloaded (${r.templates.length} templates)`
    },
  })

  const templates = useMemo(() => catalog.data?.templates ?? [], [catalog.data])
  const tags = useMemo(() => [...new Set(templates.flatMap((t) => t.tags ?? []))].sort(), [templates])
  const licenses = useMemo(() => [...new Set(templates.map((t) => t.license))].sort(), [templates])
  const maxRam = SIZES.find((s) => s.id === size)!.max

  const list = useMemo(() => {
    const s = q.trim().toLowerCase()
    return templates
      .filter((t) => !s || [t.id, t.name, t.vendor, t.description, ...(t.tags ?? [])].some((x) => x?.toLowerCase().includes(s)))
      .filter((t) => caps.every((c) => t.capabilities.includes(c)))
      .filter((t) => !tag || t.tags?.includes(tag))
      .filter((t) => !license || t.license === license)
      .filter((t) => t.requirements.ram_bytes <= maxRam)
      .sort((a, b) => a.requirements.ram_bytes - b.requirements.ram_bytes)
  }, [templates, q, caps, tag, license, maxRam])

  const allowCustom = can('custom_models.create') && me.settings.allow_custom_models

  return (
    <div className="page">
      <PageHead
        title="Catalog"
        sub={catalog.data ? `${templates.length} verified model templates · updated ${formatRelative(catalog.data.generated_at)}` : 'Verified model templates'}
        actions={
          <>
            {can('catalog.reload') && (
              <button className="btn" onClick={() => reload.mutate(undefined)} disabled={reload.isPending}>
                <RefreshCw size={14} className={reload.isPending ? 'spin' : ''} /> Reload
              </button>
            )}
            {allowCustom && (
              <button className="btn btn-primary" onClick={() => setCustom(true)}>
                <PackagePlus size={14} /> Custom model
              </button>
            )}
          </>
        }
      />
      <div className="toolbar toolbar-wrap">
        <label className="search">
          <Search size={16} aria-hidden />
          <input type="search" placeholder="Search name, vendor, tag" aria-label="Search catalog" value={q} onChange={(e) => setQ(e.target.value)} />
        </label>
        <select aria-label="Size" value={size} onChange={(e) => setSize(e.target.value as typeof size)}>
          {SIZES.map((s) => (
            <option key={s.id} value={s.id}>
              {s.label}
            </option>
          ))}
        </select>
        <select aria-label="Tag" value={tag} onChange={(e) => setTag(e.target.value)}>
          <option value="">All tags</option>
          {tags.map((t) => (
            <option key={t}>{t}</option>
          ))}
        </select>
        <select aria-label="License" value={license} onChange={(e) => setLicense(e.target.value)}>
          <option value="">All licenses</option>
          {licenses.map((l) => (
            <option key={l}>{l}</option>
          ))}
        </select>
      </div>
      <ChipSelect label="Capabilities" options={CAPABILITIES} value={caps} onChange={setCaps} render={capabilityLabel} />

      {catalog.isPending ? (
        <SkeletonGrid />
      ) : catalog.isError ? (
        <ErrorBox error={catalog.error} retry={() => catalog.refetch()} />
      ) : list.length === 0 ? (
        <Empty icon={<BookOpen size={28} />} title="No templates match">
          Clear a filter to see more models.
        </Empty>
      ) : (
        <div className="grid-cards">
          {list.map((t) => (
            <TemplateCard key={t.id} t={t} />
          ))}
        </div>
      )}
      {catalog.data && catalog.data.sources.some((s) => !s.ok) && (
        <div className="alert alert-warn">
          Some catalog sources failed: {catalog.data.sources.filter((s) => !s.ok).map((s) => `${s.url} (${s.last_error ?? 'error'})`).join(', ')}
        </div>
      )}
      {custom && <DeployDialog onClose={() => setCustom(false)} />}
    </div>
  )
}

function TemplateCard({ t }: { t: Template }) {
  return (
    <Link to={`/catalog/${t.id}`} className="card card-link tpl-card">
      <div className="between">
        <div className="min0">
          <h2 className="truncate">{t.name}</h2>
          <span className="muted small">{t.vendor}</span>
        </div>
        {(t.deployment_count ?? 0) > 0 && <Badge tone="accent">{t.deployment_count} deployed</Badge>}
      </div>
      <p className="muted clamp-2">{t.description}</p>
      <div className="req">
        <span title="RAM required">
          RAM <strong>{formatBytes(t.requirements.ram_bytes)}</strong>
        </span>
        <span title="Disk required">
          Disk <strong>{formatBytes(t.requirements.disk_bytes)}</strong>
        </span>
        {t.requirements.prefers_gpu && <Badge tone="info">GPU preferred</Badge>}
      </div>
      <div className="card-foot">
        <CapBadges caps={t.capabilities} />
        <span className="muted small">{t.license}</span>
      </div>
    </Link>
  )
}
