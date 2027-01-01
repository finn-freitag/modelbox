import { useState } from 'react'
import { Cpu, HardDrive, KeyRound, MemoryStick, Pencil, Plus, Server, ShieldX, Trash2 } from 'lucide-react'
import { api } from '../api/client'
import { qk, useAction, useEnrollTokens, useNodes } from '../api/hooks'
import type { EnrollTokenCreated, Node, NodeLimits } from '../api/types'
import { useAuth } from '../auth'
import { Badge, Card, CodeBlock, Confirm, Empty, ErrorBox, Field, Meter, Modal, OneTimeSecret, PageHead, Segmented, Skeleton, Switch } from '../components/ui'
import { useToast } from '../components/toast'
import { formatBytes, formatDateTime, formatRelative, parseBytes } from '../lib/format'
import { nodeSetupCommands } from '../lib/snippets'
import type { GpuKind } from '../lib/snippets'

function NodeStatus({ n }: { n: Node }) {
  if (n.revoked) return <Badge tone="error">revoked</Badge>
  if (n.online)
    return (
      <Badge tone="ok">
        <span className="dot" aria-hidden /> online
      </Badge>
    )
  if (!n.last_seen_at) return <Badge tone="neutral">waiting for first connect</Badge>
  return (
    <Badge tone="error" title={`Last seen ${formatDateTime(n.last_seen_at)}`}>
      <span className="dot" aria-hidden /> offline
    </Badge>
  )
}

export function Nodes() {
  const { can } = useAuth()
  const admin = can('nodes.manage')
  const nodes = useNodes()
  const [enroll, setEnroll] = useState<{ nodeId?: string; name?: string } | null>(null)
  const [edit, setEdit] = useState<Node | null>(null)
  const [revoke, setRevoke] = useState<Node | null>(null)
  const [del, setDel] = useState<Node | null>(null)
  const [force, setForce] = useState(false)
  const doRevoke = useAction((n: Node) => api.revokeNode(n.id), { invalidate: [qk.nodes], success: 'Node revoked and disconnected', onSuccess: () => setRevoke(null) })
  const doDelete = useAction((n: Node) => api.deleteNode(n.id, force), { invalidate: [qk.nodes, qk.deployments], success: 'Node deleted', onSuccess: () => setDel(null) })

  return (
    <div className="page">
      <PageHead
        title="Nodes"
        sub={admin ? 'Machines that run models. Nodes connect outbound to the dashboard.' : 'Machines that run models (read-only).'}
        actions={
          admin && (
            <button className="btn btn-primary" onClick={() => setEnroll({})}>
              <Plus size={14} /> Add node
            </button>
          )
        }
      />
      {nodes.isPending ? (
        <div className="stack">
          <Skeleton card lines={5} />
          <Skeleton card lines={5} />
        </div>
      ) : nodes.isError ? (
        <ErrorBox error={nodes.error} retry={() => nodes.refetch()} />
      ) : nodes.data.length === 0 ? (
        <Empty
          icon={<Server size={28} />}
          title="No nodes yet"
          action={
            admin && (
              <button className="btn btn-primary" onClick={() => setEnroll({})}>
                <Plus size={14} /> Add your first node
              </button>
            )
          }
        >
          A node is any Linux machine with Docker. It needs an enrollment token to connect.
        </Empty>
      ) : (
        <div className="node-list">
          {nodes.data
            .slice()
            .sort((a, b) => Number(b.online) - Number(a.online) || a.name.localeCompare(b.name))
            .map((n) => (
              <NodeCard
                key={n.id}
                n={n}
                admin={admin}
                onEdit={() => setEdit(n)}
                onRevoke={() => setRevoke(n)}
                onReenroll={() => setEnroll({ nodeId: n.id, name: n.name })}
                onDelete={() => {
                  setForce(false)
                  setDel(n)
                }}
              />
            ))}
        </div>
      )}
      {admin && <EnrollTokens />}
      {enroll && <EnrollDialog nodeId={enroll.nodeId} nodeName={enroll.name} onClose={() => setEnroll(null)} />}
      {edit && <LimitsDialog n={edit} onClose={() => setEdit(null)} />}
      {revoke && (
        <Confirm
          title={`Revoke ${revoke.name}?`}
          danger
          confirmLabel="Revoke"
          busy={doRevoke.isPending}
          onClose={() => setRevoke(null)}
          onConfirm={() => doRevoke.mutate(revoke)}
          text="The node certificate is revoked and the node is disconnected immediately. Its deployments stay in the database but cannot serve requests until the node is re-enrolled with a new token."
        />
      )}
      {del && (
        <Confirm
          title={`Delete ${del.name}?`}
          danger
          confirmLabel="Delete node"
          requireText={del.name}
          busy={doDelete.isPending}
          onClose={() => setDel(null)}
          onConfirm={() => doDelete.mutate(del)}
          text={
            <div className="stack-sm">
              <p>The node is revoked, disconnected and removed.</p>
              {(del.deployment_count ?? 0) > 0 && (
                <>
                  <p className="text-warn">
                    {del.deployment_count} deployment(s) still exist on this node. Deleting fails unless you force it, which also deletes those deployments.
                  </p>
                  <Switch checked={force} onChange={setForce} label="Also delete its deployments" showLabel />
                </>
              )}
            </div>
          }
        />
      )}
    </div>
  )
}

function NodeCard({ n, admin, onEdit, onRevoke, onReenroll, onDelete }: { n: Node; admin: boolean; onEdit: () => void; onRevoke: () => void; onReenroll: () => void; onDelete: () => void }) {
  const hw = n.hardware ?? {}
  const u = n.usage ?? {}
  const gpus = hw.gpus ?? []
  const vramTotal = gpus.reduce((s, g) => s + (g.vram_bytes ?? 0), 0)
  const diskTotal = hw.disk_total_bytes ?? (u.disk_used_bytes ?? 0) + (u.disk_free_bytes ?? hw.disk_free_bytes ?? 0)
  const cap = n.capacity ?? {}
  const res = n.reserved ?? {}
  return (
    <Card className={`node-card ${n.online ? '' : 'node-off'}`}>
      <div className="between wrap gap-sm">
        <div className="min0">
          <div className="row gap-sm wrap">
            <h2>{n.name}</h2>
            <NodeStatus n={n} />
            {gpus.length > 0 && <Badge tone="info">GPU</Badge>}
          </div>
          <p className="muted small">
            {[n.hostname, n.advertise_url, n.agent_version && `agent ${n.agent_version}`, hw.os && hw.arch && `${hw.os}/${hw.arch}`].filter(Boolean).join(' · ')}
          </p>
          <p className="muted small">
            {n.online ? `Connected ${formatRelative(n.connected_at)}` : `Last seen ${formatRelative(n.last_seen_at)}`}
            {n.cert_not_after && ` · certificate valid until ${formatDateTime(n.cert_not_after)}`}
          </p>
        </div>
        {admin && (
          <div className="row gap-xs">
            <button className="btn btn-sm" onClick={onEdit}>
              <Pencil size={14} /> Limits
            </button>
            {n.revoked ? (
              <button className="btn btn-sm" onClick={onReenroll}>
                <KeyRound size={14} /> Re-enroll
              </button>
            ) : (
              <button className="btn btn-sm btn-danger-ghost" onClick={onRevoke}>
                <ShieldX size={14} /> Revoke
              </button>
            )}
            <button className="icon-btn icon-danger" aria-label={`Delete ${n.name}`} title="Delete" onClick={onDelete}>
              <Trash2 size={16} />
            </button>
          </div>
        )}
      </div>

      <div className="hw-row">
        <span>
          <Cpu size={14} aria-hidden /> {hw.cpu_cores ?? '–'} cores
        </span>
        <span>
          <MemoryStick size={14} aria-hidden /> {formatBytes(hw.ram_bytes)} RAM
        </span>
        <span>
          <HardDrive size={14} aria-hidden /> {formatBytes(diskTotal)} disk
        </span>
        {gpus.map((g, i) => (
          <span key={i}>
            {g.name ?? g.vendor} · {formatBytes(g.vram_bytes)}
          </span>
        ))}
      </div>

      <div className="node-meters">
        <div>
          <h3 className="meters-title">Usage</h3>
          <Meter label="RAM" used={u.ram_used_bytes ?? 0} total={hw.ram_bytes ?? 0} />
          {vramTotal > 0 && <Meter label="VRAM" used={u.vram_used_bytes ?? 0} total={vramTotal} />}
          <Meter label="Disk" used={u.disk_used_bytes ?? 0} total={diskTotal} />
        </div>
        <div>
          <h3 className="meters-title">Scheduling budget (reserved / limit)</h3>
          <Meter
            label={(n.ram_overcommit ?? 1) > 1 ? `RAM (${n.ram_overcommit}× overcommit of ${formatBytes(cap.ram_bytes)})` : 'RAM'}
            used={res.ram_bytes ?? 0}
            total={n.schedulable_ram_bytes ?? cap.ram_bytes ?? 0}
          />
          {(cap.vram_bytes ?? 0) > 0 && <Meter label="VRAM" used={res.vram_bytes ?? 0} total={cap.vram_bytes ?? 0} />}
          <Meter label="Disk" used={res.disk_bytes ?? 0} total={cap.disk_bytes ?? 0} />
        </div>
      </div>

      <div className="node-foot">
        <div>
          <h3 className="meters-title">Drivers</h3>
          <div className="row gap-xs wrap">
            {(n.drivers ?? []).length === 0 && <span className="muted small">none reported</span>}
            {(n.drivers ?? []).map((d) => (
              <Badge key={d.name} tone={d.healthy ? 'ok' : 'error'} title={d.message}>
                {d.name} {d.version}
                {!d.healthy && ' · unhealthy'}
              </Badge>
            ))}
          </div>
        </div>
        <div>
          <h3 className="meters-title">
            Loaded models <span className="muted">· {n.deployment_count ?? 0} deployments</span>
          </h3>
          {(n.loaded_models ?? []).length === 0 ? (
            <span className="muted small">none in memory</span>
          ) : (
            <ul className="loaded">
              {(n.loaded_models ?? []).map((m, i) => (
                <li key={i}>
                  <code>{m.model}</code>
                  <span className="muted small">
                    {formatBytes(m.size_bytes)}
                    {(m.vram_bytes ?? 0) > 0 && ` · ${formatBytes(m.vram_bytes)} VRAM`}
                    {m.expires_at && ` · unloads ${formatRelative(m.expires_at)}`}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>
    </Card>
  )
}

const EXPIRY = [
  { s: 3600, label: '1 hour' },
  { s: 86400, label: '24 hours' },
  { s: 7 * 86400, label: '7 days' },
]

function EnrollDialog({ nodeId, nodeName, onClose }: { nodeId?: string; nodeName?: string; onClose: () => void }) {
  const [name, setName] = useState(nodeName ?? '')
  const [expiry, setExpiry] = useState(86400)
  const [gpu, setGpu] = useState<GpuKind>('none')
  const [images, setImages] = useState(false)
  const [cutout, setCutout] = useState(false)
  const [created, setCreated] = useState<EnrollTokenCreated | null>(null)
  const create = useAction(() => api.createEnrollToken({ name: name.trim() || undefined, expires_in_seconds: expiry, node_id: nodeId }), {
    invalidate: [qk.enrollTokens],
    onSuccess: (r) => setCreated(r),
  })
  const endpoint = created?.grpc_endpoint || `${location.hostname}:7443`
  return (
    <Modal
      wide
      title={nodeId ? `Re-enroll ${nodeName}` : 'Add a node'}
      onClose={onClose}
      onSubmit={created ? onClose : () => create.mutate(undefined)}
      footer={
        created ? (
          <button type="submit" className="btn btn-primary">
            Done
          </button>
        ) : (
          <>
            <button type="button" className="btn" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" className="btn btn-primary" disabled={create.isPending}>
              Create enrollment token
            </button>
          </>
        )
      }
    >
      {!created ? (
        <div className="stack">
          <p className="muted">
            The token lets one machine join this dashboard. It is single-use, expires, and pins the dashboard&apos;s CA, so the node can verify it talks to the right
            dashboard.
          </p>
          <div className="grid-2">
            <Field label="Name (optional)" hint="A label to recognize the token.">
              <input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} placeholder="e.g. gpu-box" />
            </Field>
            <Field label="Valid for">
              <select value={expiry} onChange={(e) => setExpiry(Number(e.target.value))}>
                {EXPIRY.map((x) => (
                  <option key={x.s} value={x.s}>
                    {x.label}
                  </option>
                ))}
              </select>
            </Field>
          </div>
        </div>
      ) : (
        <div className="stack">
          <OneTimeSecret value={created.token} what="enrollment token" />
          <p className="muted small">
            CA fingerprint: <code className="break">{created.ca_fingerprint}</code>
          </p>
          <div className="between wrap gap-sm">
            <h3>Set up the node</h3>
            <Segmented<GpuKind>
              label="GPU"
              value={gpu}
              onChange={setGpu}
              options={[
                { id: 'none', label: 'CPU only' },
                { id: 'nvidia', label: 'NVIDIA' },
                { id: 'amd', label: 'AMD' },
                { id: 'intel', label: 'Intel' },
              ]}
            />
          </div>
          <Switch checked={images} onChange={setImages} label="Image models (needs 8 GB of free RAM or more)" showLabel />
          <Switch checked={cutout} onChange={setCutout} label="Background removal (needs 2 to 9 GB of free RAM, depending on the model)" showLabel />
          <CodeBlock code={nodeSetupCommands(created.token, endpoint, gpu, { images, cutout })} label="shell" />
          <p className="muted small">
            The node must reach <code>{endpoint}</code> (outbound) and the dashboard must reach the node on port 7444. Optional resource ceilings go into{' '}
            <code>.env</code> as well, e.g. <code>MODELBOX_NODE_LIMITS_RAM=16G</code>.
          </p>
        </div>
      )}
    </Modal>
  )
}

function EnrollTokens() {
  const tokens = useEnrollTokens()
  const del = useAction((id: string) => api.deleteEnrollToken(id), { invalidate: [qk.enrollTokens], success: 'Token deleted' })
  const open = (tokens.data ?? []).filter((t) => !t.used_at)
  if (open.length === 0) return null
  return (
    <Card title="Unused enrollment tokens">
      <div className="table-wrap">
        <table className="table table-compact">
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Created</th>
              <th scope="col">Expires</th>
              <th scope="col">
                <span className="sr-only">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {open.map((t) => {
              const expired = Date.parse(t.expires_at) < Date.now()
              return (
                <tr key={t.id}>
                  <td>
                    {t.name || <span className="muted">unnamed</span>} {t.node_id && <Badge>re-enroll</Badge>}
                  </td>
                  <td className="small">{formatRelative(t.created_at)}</td>
                  <td className="small">{expired ? <Badge tone="neutral">expired</Badge> : formatRelative(t.expires_at)}</td>
                  <td className="actions">
                    <button className="btn btn-sm btn-ghost" onClick={() => del.mutate(t.id)}>
                      Delete
                    </button>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </Card>
  )
}

const LIMIT_FIELDS: { key: keyof NodeLimits; label: string; bytes: boolean; hint: string }[] = [
  { key: 'max_ram_bytes', label: 'RAM budget', bytes: true, hint: 'Sum of model RAM requirements the scheduler may place here.' },
  { key: 'max_vram_bytes', label: 'VRAM budget', bytes: true, hint: 'GPU memory available for models.' },
  { key: 'max_disk_bytes', label: 'Disk budget', bytes: true, hint: 'Space for downloaded model files.' },
  { key: 'max_loaded_models', label: 'Max. loaded models', bytes: false, hint: 'Models kept in memory at the same time.' },
  { key: 'num_parallel', label: 'Parallel requests per model', bytes: false, hint: 'Concurrent requests per loaded model.' },
  { key: 'cpu_threads', label: 'CPU threads', bytes: false, hint: 'Upper bound for num_thread.' },
  {
    key: 'ram_overcommit',
    label: 'RAM overcommit ratio',
    bytes: false,
    hint: 'Deployments may reserve up to this multiple of the RAM budget (1–4; idle models get unloaded). Empty = instance default. Dashboard only.',
  },
]

/** Bytes as a compact editable size ("48G", "1.5G"). */
function editableSize(v: number): string {
  return formatBytes(v).replace(/ (\w)iB$/, '$1').replace(/ B$/, '')
}

function LimitsDialog({ n, onClose }: { n: Node; onClose: () => void }) {
  const toast = useToast()
  const [vals, setVals] = useState<Record<string, string>>(() =>
    Object.fromEntries(
      LIMIT_FIELDS.map((f) => {
        const v = n.limits?.[f.key] ?? 0
        return [f.key, v ? (f.bytes ? editableSize(v) : String(v)) : '']
      }),
    ),
  )
  const save = useAction((l: NodeLimits) => api.updateNode(n.id, { limits: l }), { invalidate: [qk.nodes], success: 'Limits saved and pushed to the node', onSuccess: onClose })

  const hwMax: Partial<Record<keyof NodeLimits, number>> = {
    max_ram_bytes: n.hardware?.ram_bytes,
    max_vram_bytes: (n.hardware?.gpus ?? []).reduce((s, g) => s + (g.vram_bytes ?? 0), 0) || undefined,
    cpu_threads: n.hardware?.cpu_cores,
  }
  const parsed: NodeLimits = {}
  const errors: Record<string, string> = {}
  for (const f of LIMIT_FIELDS) {
    const raw = (vals[f.key] ?? '').trim()
    if (!raw) {
      parsed[f.key] = 0
      continue
    }
    if (f.key === 'ram_overcommit') {
      const r = /^\d+(\.\d+)?$/.test(raw) ? Number(raw) : NaN
      if (!(r >= 1 && r <= 4)) errors[f.key] = 'Enter a ratio between 1 and 4'
      parsed[f.key] = r
      continue
    }
    const v = f.bytes ? parseBytes(raw) : /^\d+$/.test(raw) ? Number(raw) : null
    if (v === null) {
      errors[f.key] = f.bytes ? 'Use a size like 16G or 512M' : 'Enter a whole number'
      continue
    }
    const ceil = n.ceilings?.[f.key] ?? 0
    const hw = hwMax[f.key] ?? 0
    if (ceil > 0 && v > ceil) errors[f.key] = `Above the node ceiling (${f.bytes ? formatBytes(ceil) : ceil})`
    else if (hw > 0 && v > hw) errors[f.key] = `Above the detected hardware (${f.bytes ? formatBytes(hw) : hw})`
    parsed[f.key] = v
  }
  const hasErr = Object.keys(errors).length > 0
  return (
    <Modal
      wide
      title={`Limits for ${n.name}`}
      onClose={onClose}
      onSubmit={() => (hasErr ? toast('Fix the highlighted fields', 'error') : save.mutate(parsed))}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn btn-primary" disabled={save.isPending || hasErr}>
            {save.isPending ? 'Saving…' : 'Save limits'}
          </button>
        </>
      }
    >
      <p className="muted small">
        Effective limits must stay within the ceilings from the node&apos;s node.yaml. Leave a field empty for no limit (the ceiling or hardware applies).
      </p>
      <div className="grid-2">
        {LIMIT_FIELDS.map((f) => {
          const ceil = n.ceilings?.[f.key] ?? 0
          return (
            <Field
              key={f.key}
              label={f.label}
              error={errors[f.key]}
              hint={
                <>
                  {f.hint} {f.key === 'ram_overcommit' ? '' : ceil > 0 ? `Ceiling: ${f.bytes ? formatBytes(ceil) : ceil}.` : 'No ceiling.'}
                  {f.bytes && vals[f.key] && !errors[f.key] && ` = ${formatBytes(parsed[f.key])}`}
                </>
              }
            >
              <input
                value={vals[f.key] ?? ''}
                inputMode={f.bytes ? 'text' : f.key === 'ram_overcommit' ? 'decimal' : 'numeric'}
                placeholder={f.bytes ? 'e.g. 16G' : f.key === 'ram_overcommit' ? 'instance default' : 'unset'}
                onChange={(e) => setVals({ ...vals, [f.key]: e.target.value })}
              />
            </Field>
          )
        })}
      </div>
    </Modal>
  )
}
