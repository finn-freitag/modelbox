// In-memory mock backend for `npm run dev:mock` (VITE_MOCK=1): realistic
// fixtures, simulated pull progress and streaming inference. Log in with any
// password ("wrong" fails); the e-mail decides the role: admin@…, installer@…,
// anything else = user.
import { ApiError } from '../client'
import type { Method } from '../client'
import type {
  ImageJob,
  ImageOperation,
  ApiKey,
  ApiKeyCreate,
  ApiKeyUpdate,
  ApiKeyCreated,
  CatalogResponse,
  Deployment,
  DeploymentCreate,
  DeploymentUpdate,
  EnrollTokenCreate,
  EnrollTokenCreated,
  LiveEvent,
  Me,
  ModelDetail,
  ModelInfo,
  NodeLimits,
  Permission,
  PlanRequest,
  PlanResponse,
  Replica,
  ReplicaInput,
  Role,
  Settings,
  Template,
  UsageResponse,
  UsageRow,
  User,
} from '../types'
import { optionSchema } from './schema'
import * as fx from './fixtures'

const { GiB, MiB, ago, now, users, nodes, deployments, enrollTokens, audit, templates } = fx
let keys: ApiKey[] = fx.keys
let settings: Settings = fx.settings

const uuid = () => crypto.randomUUID()
const rand = (n: number) => {
  const a = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789'
  return Array.from(crypto.getRandomValues(new Uint8Array(n)), (b) => a[b % a.length]).join('')
}

// ------------------------------------------------------------------ session & events

const SESSION_KEY = 'modelbox-mock-user'
function currentUser(): User | null {
  try {
    const id = sessionStorage.getItem(SESSION_KEY)
    return users.find((u) => u.id === id) ?? null
  } catch {
    return null
  }
}

const PERMS: Record<Role, Permission[]> = {
  user: ['models.use', 'api_keys.manage_own', 'usage.read_own'],
  installer: ['models.use', 'api_keys.manage_own', 'usage.read_own', 'catalog.read', 'deployments.create', 'deployments.manage_own', 'custom_models.create', 'nodes.read'],
  admin: [
    'models.use', 'api_keys.manage_own', 'usage.read_own', 'catalog.read', 'deployments.create', 'deployments.manage_own', 'deployments.manage_all',
    'custom_models.create', 'nodes.read', 'nodes.manage', 'users.manage', 'api_keys.manage_all', 'settings.manage', 'audit.read', 'usage.read_all', 'catalog.reload',
  ],
}
const me = (u: User): Me => ({
  user: u,
  must_change_password: u.must_change_password,
  permissions: PERMS[u.role].filter((p) => p !== 'custom_models.create' || settings.allow_custom_models),
  settings,
  auth: 'session',
})

type Listener = (e: LiveEvent) => void
const listeners = new Set<Listener>()
export function mockSubscribe(fn: Listener): () => void {
  listeners.add(fn)
  return () => listeners.delete(fn)
}
const emit = (e: LiveEvent) => listeners.forEach((l) => l(e))

/** Derives the summary fields from the replicas, like the dashboard does. */
function settle(d: Deployment) {
  const live = (d.replicas ?? []).filter((r) => r.status.phase !== 'removing').sort((a, b) => a.priority - b.priority || a.node_name.localeCompare(b.node_name))
  d.replicas = [...live, ...(d.replicas ?? []).filter((r) => r.status.phase === 'removing')]
  const first = d.replicas[0]
  const shown = live.find((r) => r.status.phase === 'ready') ?? first
  Object.assign(d, { node_id: first.node_id, node_name: first.node_name, node_online: first.node_online, revision: shown.revision, status: { ...shown.status } })
}
function place(d: Deployment, want: ReplicaInput[]) {
  const put = want.map((w, i): Replica => {
    const n = byId(nodes, w.node_id, 'node')
    const old = d.replicas?.find((r) => r.node_id === n.id && r.status.phase !== 'removing')
    const fresh = { phase: 'pending' as const, progress_bytes: 0, total_bytes: d.requirements.disk_bytes }
    return { node_id: n.id, node_name: n.name, node_online: n.online, priority: w.priority || i + 1, revision: (old?.revision ?? 0) + 1, status: old?.status ?? fresh, in_flight: 0 }
  })
  const gone = (d.replicas ?? []).filter((r) => !put.some((p) => p.node_id === r.node_id))
  for (const r of gone) r.status = { ...r.status, phase: 'removing' }
  d.replicas = [...put, ...gone]
  settle(d)
}

// Simulated agents: pulls progress every second, heartbeat updates gpu-box.
setInterval(() => {
  for (const d of [...deployments]) {
    let changed = false
    for (const r of [...(d.replicas ?? [])]) {
      const s = r.status
      if (s.phase === 'pending') {
        r.status = { ...s, phase: 'pulling', progress_bytes: 0 }
      } else if (s.phase === 'pulling') {
        const total = s.total_bytes ?? 0
        const p = Math.min(total, (s.progress_bytes ?? 0) + Math.max(total / 40, 30 * MiB))
        r.status = { ...s, progress_bytes: p, phase: p >= total ? 'ready' : 'pulling' }
      } else if (s.phase === 'removing') {
        d.replicas = d.replicas?.filter((x) => x !== r)
      } else continue
      changed = true
    }
    if (!changed) continue
    if (!d.replicas?.length) {
      deployments.splice(deployments.indexOf(d), 1)
      emit({ type: 'deployment.deleted', data: { id: d.id } })
      continue
    }
    settle(d)
    emit({ type: 'deployment', data: structuredClone(d) })
  }
  const n = nodes[0]
  if (n) {
    n.last_seen_at = now()
    n.usage!.ram_used_bytes = Math.max(8 * GiB, (n.usage!.ram_used_bytes ?? 0) + (Math.random() - 0.5) * 0.6 * GiB)
    emit({ type: 'node', data: structuredClone(n) })
  }
}, 1000)

// ------------------------------------------------------------------ helpers

const delay = (ms: number) => new Promise((r) => setTimeout(r, ms))
function fail(status: number, code: string, msg: string, details?: Record<string, unknown>): never {
  throw new ApiError(status, { error: msg, code, details })
}
const rank: Record<Role, number> = { user: 0, installer: 1, admin: 2 }
function need(min: Role): User {
  const u = currentUser()
  if (!u) fail(401, 'unauthorized', 'not logged in')
  if (rank[u.role] < rank[min]) fail(403, 'forbidden', 'insufficient role')
  return u
}
const canUse = (u: User, d: Deployment) => u.role === 'admin' || d.available_to_all || d.grants.includes(u.id)
const canEdit = (u: User, d: Deployment) => u.role === 'admin' || (u.role === 'installer' && d.created_by === u.id)
const view = (u: User, d: Deployment): Deployment => ({ ...structuredClone(d), ...(u.role === 'user' ? { node_id: '', node_name: undefined, replicas: undefined } : {}), can_edit: canEdit(u, d) })

function modelInfo(d: Deployment): ModelInfo {
  return {
    id: d.id,
    slug: d.slug,
    name: d.name,
    description: d.description,
    template_id: d.template_id,
    driver: d.driver,
    capabilities: d.capabilities,
    mcp_tools: d.mcp_tools,
    ready: d.status.phase === 'ready' && d.node_online !== false,
    phase: d.status.phase,
    defaults: { ...(d.template?.defaults ?? {}), ...d.defaults },
    limits: d.limits,
    system_prompt: d.template?.system_prompt,
    license: d.template?.license,
    endpoints: { native: `/api/v1/models/${d.slug}`, openai_model: d.slug, mcp: `/mcp/${d.slug}` },
  }
}
const bySlug = (slug: string) => deployments.find((d) => d.slug === slug) ?? fail(404, 'not_found', `model "${slug}" not found`)
const byId = <T extends { id: string }>(list: T[], id: string, what: string) => list.find((x) => x.id === id) ?? fail(404, 'not_found', `${what} not found`)
const SLUG = /^[a-z0-9][a-z0-9.-]{1,62}$/

function resolveTemplate(req: DeploymentCreate): Template {
  if (req.custom) {
    if (!settings.allow_custom_models) fail(403, 'forbidden', 'custom models are disabled by the administrator')
    const c = req.custom
    const size = (v: number | string | undefined) => (typeof v === 'number' ? v : parseFloat(String(v ?? '0')) * GiB)
    return {
      id: 'custom',
      name: c.name || c.model_ref.name || c.model_ref.filename || 'custom',
      vendor: 'Custom',
      description: c.description || 'Custom model deployed by an installer.',
      license: 'unknown',
      capabilities: c.capabilities,
      driver: c.driver,
      model_ref: c.model_ref,
      requirements: { ram_bytes: size(c.requirements.ram), disk_bytes: size(c.requirements.disk), vram_bytes: size(c.requirements.vram) },
    }
  }
  return byId(templates, req.template_id ?? '', 'template')
}

function plan(t: Template, nodeId?: string): PlanResponse {
  const cands = nodes
    .filter((n) => !n.revoked)
    .map((n) => {
      const reasons: string[] = []
      const free = {
        ram_bytes: (n.capacity?.ram_bytes ?? 0) - (n.reserved?.ram_bytes ?? 0),
        vram_bytes: (n.capacity?.vram_bytes ?? 0) - (n.reserved?.vram_bytes ?? 0),
        disk_bytes: (n.capacity?.disk_bytes ?? 0) - (n.reserved?.disk_bytes ?? 0),
      }
      if (!n.online) reasons.push('node is offline')
      if (!n.drivers?.some((d) => d.name === t.driver && d.healthy)) reasons.push(`driver ${t.driver} not available`)
      if (free.ram_bytes < t.requirements.ram_bytes) reasons.push(`not enough RAM (need ${(t.requirements.ram_bytes / GiB).toFixed(1)}G, free ${(free.ram_bytes / GiB).toFixed(1)}G)`)
      if (free.disk_bytes < t.requirements.disk_bytes) reasons.push(`not enough disk (need ${(t.requirements.disk_bytes / GiB).toFixed(1)}G)`)
      return { node_id: n.id, node_name: n.name, fits: reasons.length === 0, reasons, free, gpu: (n.hardware?.gpus?.length ?? 0) > 0 }
    })
  const fitting = cands.filter((c) => c.fits && (!nodeId || c.node_id === nodeId))
  fitting.sort((a, b) => (t.requirements.prefers_gpu ? Number(b.gpu) - Number(a.gpu) : 0) || (b.free.ram_bytes ?? 0) - (a.free.ram_bytes ?? 0))
  return { selected_node_id: fitting[0]?.node_id ?? null, candidates: cands }
}

function usageResponse(u: User, q: URLSearchParams): UsageResponse {
  const all = q.get('all') === 'true' && u.role === 'admin'
  const to = q.get('to') ? Date.parse(q.get('to')!) : Date.now()
  const from = q.get('from') ? Date.parse(q.get('from')!) : to - 7 * 86400000
  const group = (q.get('group_by') ?? 'day') as UsageResponse['group_by']
  const dep = q.get('deployment_id')
  const rows = fx.usageHours.filter((r) => (all || r.user_id === u.id || u.role === 'admin') && Date.parse(r.bucket) >= from && Date.parse(r.bucket) < to && (!dep || r.deployment_id === dep))
  const agg = new Map<string, UsageRow>()
  for (const r of rows) {
    const d = new Date(r.bucket)
    if (group === 'day') d.setHours(0, 0, 0, 0)
    const bucket = group === 'total' ? null : d.toISOString()
    const k = `${bucket}|${r.deployment_id}`
    const a = agg.get(k) ?? { bucket, deployment_id: r.deployment_id, slug: r.slug, requests: 0, errors: 0, prompt_tokens: 0, completion_tokens: 0, avg_latency_ms: 0 }
    a.avg_latency_ms = ((a.avg_latency_ms ?? 0) * a.requests + (r.avg_latency_ms ?? 0) * r.requests) / (a.requests + r.requests)
    a.requests += r.requests
    a.errors += r.errors
    a.prompt_tokens += r.prompt_tokens
    a.completion_tokens += r.completion_tokens
    agg.set(k, a)
  }
  const out = [...agg.values()].sort((a, b) => String(a.bucket).localeCompare(String(b.bucket)))
  const totals = out.reduce<UsageRow>(
    (t, r) => ({ ...t, requests: t.requests + r.requests, errors: t.errors + r.errors, prompt_tokens: t.prompt_tokens + r.prompt_tokens, completion_tokens: t.completion_tokens + r.completion_tokens }),
    { requests: 0, errors: 0, prompt_tokens: 0, completion_tokens: 0 },
  )
  return { from: new Date(from).toISOString(), to: new Date(to).toISOString(), group_by: group, rows: out, totals }
}

// ------------------------------------------------------------------ router

export async function mockRequest<T>(method: Method, fullPath: string, body?: unknown): Promise<T> {
  await delay(120 + Math.random() * 180)
  const [path, qs] = fullPath.split('?')
  const q = new URLSearchParams(qs)
  const b = (body ?? {}) as Record<string, unknown>
  const m = (re: RegExp) => re.exec(path)
  let r: RegExpExecArray | null
  const ok = <V>(v: V) => v as unknown as T

  // --- system & auth
  if (method === 'GET' && path === '/info') return ok({ name: 'modelbox', version: '0.1.0-mock', public_url: location.origin })
  if (method === 'POST' && path === '/auth/login') {
    const email = String(b.email ?? '').trim().toLowerCase()
    if (!email || !b.password) fail(400, 'validation', 'e-mail and password are required')
    if (b.password === 'wrong') fail(401, 'unauthorized', 'invalid e-mail or password')
    const role: Role = email.startsWith('admin') ? 'admin' : email.startsWith('installer') ? 'installer' : 'user'
    const u = users.find((x) => x.email === email) ?? users.find((x) => x.role === role)!
    if (u.disabled) fail(401, 'unauthorized', 'invalid e-mail or password')
    sessionStorage.setItem(SESSION_KEY, u.id)
    u.last_login_at = now()
    return ok(me(u))
  }
  if (method === 'POST' && path === '/auth/logout') {
    sessionStorage.removeItem(SESSION_KEY)
    return ok(undefined)
  }
  if (method === 'GET' && path === '/auth/me') return ok(me(need('user')))
  if (method === 'POST' && path === '/auth/change-password') {
    need('user')
    if (String(b.new_password ?? '').length < 12) fail(400, 'validation', 'new password must be at least 12 characters', { fields: { new_password: 'at least 12 characters' } })
    if (b.current_password === 'wrong') fail(400, 'validation', 'current password is wrong', { fields: { current_password: 'wrong password' } })
    return ok(undefined)
  }

  // --- models (native API, session auth)
  if (method === 'GET' && path === '/models') {
    const u = need('user')
    return ok({ models: deployments.filter((d) => canUse(u, d) && d.status.phase !== 'removing').map(modelInfo) })
  }
  if ((r = m(/^\/models\/([^/]+)$/)) && method === 'GET') {
    const u = need('user')
    const d = bySlug(decodeURIComponent(r[1]))
    if (!canUse(u, d)) fail(404, 'not_found', 'model not found')
    return ok<ModelDetail>({ ...modelInfo(d), options_schema: optionSchema(d.driver, modelInfo(d).defaults, d.limits, true, d.capabilities) })
  }
  if ((r = m(/^\/models\/([^/]+)\/schema$/)) && method === 'GET') {
    need('user')
    const d = bySlug(decodeURIComponent(r[1]))
    return ok(optionSchema(d.driver, modelInfo(d).defaults, d.limits, true, d.capabilities))
  }

  // --- catalog
  if (method === 'GET' && path === '/catalog') {
    need('installer')
    return ok<CatalogResponse>({
      generated_at: fx.catalogGeneratedAt,
      templates: templates.map((t) => ({ ...t, deployment_count: deployments.filter((d) => d.template_id === t.id).length })),
      sources: [{ url: 'embedded', ok: true, template_count: templates.length, last_success_at: ago(3600) }],
    })
  }
  if (method === 'POST' && path === '/catalog/reload') {
    need('admin')
    return mockRequest('GET', '/catalog')
  }
  if ((r = m(/^\/catalog\/([^/]+)$/)) && method === 'GET') {
    need('installer')
    const t = byId(templates, decodeURIComponent(r[1]), 'template')
    return ok({ ...t, options_schema: optionSchema(t.driver, t.defaults ?? {}, t.limits ?? {}, false, t.capabilities) })
  }

  // --- deployments
  if (method === 'GET' && path === '/deployments') {
    const u = need('user')
    return ok({ deployments: deployments.filter((d) => u.role !== 'user' || canUse(u, d)).map((d) => view(u, d)) })
  }
  if (method === 'POST' && path === '/deployments/plan') {
    need('installer')
    const req = b as PlanRequest
    if ('deployment_id' in req) return ok(plan(byId(deployments, req.deployment_id, 'deployment').template!))
    return ok(plan(resolveTemplate(req), req.node_id))
  }
  if (method === 'POST' && path === '/deployments') {
    const u = need('installer')
    const req = b as DeploymentCreate
    const t = resolveTemplate(req)
    let slug = req.slug || t.id
    if (!SLUG.test(slug)) fail(400, 'validation', 'slug must be 2–63 lower-case letters, digits, dots or dashes', { fields: { slug: 'invalid' } })
    if (deployments.some((d) => d.slug === slug)) {
      if (req.slug) fail(409, 'conflict', `slug "${slug}" is already in use`, { fields: { slug: 'already in use' } })
      let i = 2
      while (deployments.some((d) => d.slug === `${t.id}-${i}`)) i++
      slug = `${t.id}-${i}`
    }
    const p = plan(t, req.node_id)
    const nodeId = req.replicas?.[0].node_id ?? p.selected_node_id ?? fail(409, 'no_capacity', 'no node can run this model', { reasons: p.candidates.map((c) => `${c.node_name}: ${c.reasons.join(', ')}`) })
    const node = byId(nodes, nodeId, 'node')
    const d: Deployment = {
      id: uuid(),
      slug,
      name: req.name || t.name,
      description: t.description,
      template_id: req.custom ? null : t.id,
      custom: !!req.custom,
      template: t,
      driver: t.driver,
      capabilities: t.capabilities,
      mcp_tools: t.mcp_tools ?? [],
      model_ref: t.model_ref,
      requirements: t.requirements,
      node_id: node.id,
      node_name: node.name,
      node_online: node.online,
      defaults: req.defaults ?? {},
      limits: req.limits ?? {},
      available_to_all: !!req.available_to_all,
      grants: req.grants ?? [],
      created_by: u.id,
      created_by_email: u.email,
      revision: 1,
      status: { phase: 'pending', progress_bytes: 0, total_bytes: t.requirements.disk_bytes },
      can_edit: true,
      created_at: now(),
    }
    place(d, req.replicas ?? [{ node_id: node.id }])
    deployments.push(d)
    emit({ type: 'deployment', data: structuredClone(d) })
    return ok(view(u, d))
  }
  if ((r = m(/^\/deployments\/([^/]+)$/))) {
    const u = need('user')
    const d = byId(deployments, r[1], 'deployment')
    if (method === 'GET') return ok(view(u, d))
    if (!canEdit(u, d)) fail(403, 'forbidden', 'only the creator or an admin can change this deployment')
    if (method === 'PATCH') {
      const { replicas, ...req } = b as DeploymentUpdate
      if (req.slug !== undefined && !SLUG.test(req.slug)) fail(400, 'validation', 'invalid slug')
      if (req.slug && req.slug !== d.slug && deployments.some((x) => x.slug === req.slug)) fail(409, 'conflict', 'slug already in use')
      for (const [k, v] of Object.entries(req)) if (v !== undefined) (d as unknown as Record<string, unknown>)[k] = v
      place(d, replicas ?? (d.replicas ?? []).filter((r) => r.status.phase !== 'removing'))
      emit({ type: 'deployment', data: structuredClone(d) })
      return ok(view(u, d))
    }
    if (method === 'DELETE') {
      place(d, [])
      emit({ type: 'deployment', data: structuredClone(d) })
      return ok(view(u, d))
    }
  }

  // --- nodes
  if (method === 'GET' && path === '/nodes') {
    need('installer')
    return ok({ nodes: structuredClone(nodes) })
  }
  if ((r = m(/^\/nodes\/([^/]+)\/revoke$/)) && method === 'POST') {
    need('admin')
    const n = byId(nodes, r[1], 'node')
    n.revoked = true
    n.online = false
    emit({ type: 'node', data: structuredClone(n) })
    return ok(n)
  }
  if ((r = m(/^\/nodes\/([^/]+)$/))) {
    need(method === 'GET' ? 'installer' : 'admin')
    const n = byId(nodes, r[1], 'node')
    if (method === 'GET') return ok(n)
    if (method === 'PATCH') {
      const l = (b.limits ?? undefined) as NodeLimits | undefined
      if (l) {
        for (const [k, v] of Object.entries(l) as [keyof NodeLimits, number][]) {
          const ceil = n.ceilings?.[k] ?? 0
          if (ceil > 0 && v > ceil) fail(400, 'validation', `${k} exceeds the node ceiling`, { fields: { [k]: 'exceeds ceiling' } })
        }
        n.limits = { ...n.limits, ...l }
        n.capacity = { ram_bytes: n.limits.max_ram_bytes, vram_bytes: n.limits.max_vram_bytes, disk_bytes: n.limits.max_disk_bytes }
      }
      if (typeof b.name === 'string' && b.name) n.name = b.name
      emit({ type: 'node', data: structuredClone(n) })
      return ok(n)
    }
    if (method === 'DELETE') {
      if ((n.deployment_count ?? 0) > 0 && q.get('force') !== 'true') fail(409, 'conflict', `${n.deployment_count} deployments still exist on this node`)
      nodes.splice(nodes.indexOf(n), 1)
      emit({ type: 'node.deleted', data: { id: n.id } })
      return ok(undefined)
    }
  }
  if (path === '/enroll-tokens') {
    const u = need('admin')
    if (method === 'GET') return ok({ enroll_tokens: enrollTokens })
    if (method === 'POST') {
      const req = b as EnrollTokenCreate
      const t = { id: uuid(), name: req.name || '', node_id: req.node_id ?? null, created_by: u.id, created_at: now(), expires_at: ago(-(req.expires_in_seconds ?? 86400)), used_at: null }
      enrollTokens.unshift(t)
      return ok<EnrollTokenCreated>({
        enroll_token: t,
        token: `mbx1.${rand(43)}.${rand(43)}`,
        ca_fingerprint: Array.from({ length: 32 }, () => rand(2).toUpperCase().replace(/[^0-9A-F]/g, 'A').padEnd(2, '0')).join(':'),
        grpc_endpoint: `${location.hostname}:7443`,
      })
    }
  }
  if ((r = m(/^\/enroll-tokens\/([^/]+)$/)) && method === 'DELETE') {
    need('admin')
    const t = byId(enrollTokens, r[1], 'enrollment token')
    enrollTokens.splice(enrollTokens.indexOf(t), 1)
    return ok(undefined)
  }

  // --- api keys
  if (method === 'GET' && path === '/api-keys') {
    const u = need('user')
    if (q.get('all') === 'true') {
      need('admin')
      return ok({ api_keys: keys })
    }
    return ok({ api_keys: keys.filter((k) => k.user_id === u.id) })
  }
  if (method === 'POST' && path === '/api-keys') {
    const u = need('user')
    const req = b as unknown as ApiKeyCreate
    if (!req.name?.trim()) fail(400, 'validation', 'name is required', { fields: { name: 'required' } })
    if (!req.scopes?.length) fail(400, 'validation', 'select at least one scope')
    if (req.scopes.includes('manage') && u.role === 'user') fail(403, 'forbidden', 'scope manage requires role installer or admin')
    const secret = `mbx_${rand(43)}`
    const k: ApiKey = {
      id: uuid(),
      name: req.name.trim(),
      prefix: secret.slice(0, 12),
      user_id: u.id,
      user_email: u.email,
      scopes: req.scopes,
      all_models: !!req.all_models,
      deployment_ids: req.deployment_ids ?? [],
      expires_at: req.expires_at ?? null,
      rate_limit_per_minute: req.rate_limit_per_minute ?? null,
      model_rate_limits: req.model_rate_limits ?? {},
      last_used_at: null,
      created_at: now(),
    }
    keys = [k, ...keys]
    return ok<ApiKeyCreated>({ api_key: k, secret })
  }
  if ((r = m(/^\/api-keys\/([^/]+)$/)) && method === 'PATCH') {
    const u = need('user')
    const k = byId(keys, r[1], 'API key')
    if (k.user_id !== u.id && u.role !== 'admin') fail(404, 'not_found', 'API key not found')
    const req = b as unknown as ApiKeyUpdate
    if (req.name !== undefined && !req.name.trim()) fail(400, 'validation', 'name is required')
    if (req.scopes && !req.scopes.length) fail(400, 'validation', 'at least one scope is required')
    const next: ApiKey = { ...k, ...req, name: req.name?.trim() ?? k.name }
    keys = keys.map((x) => (x.id === k.id ? next : x))
    return ok({ api_key: next })
  }
  if ((r = m(/^\/api-keys\/([^/]+)\/rotate$/)) && method === 'POST') {
    const u = need('user')
    const k = byId(keys, r[1], 'API key')
    if (k.user_id !== u.id && u.role !== 'admin') fail(404, 'not_found', 'API key not found')
    const secret = `mbx_${rand(43)}`
    const next: ApiKey = { ...k, prefix: secret.slice(0, 12) }
    keys = keys.map((x) => (x.id === k.id ? next : x))
    return ok<ApiKeyCreated>({ api_key: next, secret })
  }
  if ((r = m(/^\/api-keys\/([^/]+)$/)) && method === 'DELETE') {
    const u = need('user')
    const k = byId(keys, r[1], 'API key')
    if (k.user_id !== u.id && u.role !== 'admin') fail(404, 'not_found', 'API key not found')
    keys = keys.filter((x) => x.id !== k.id)
    return ok(undefined)
  }

  // --- users
  if (method === 'GET' && path === '/users') {
    const u = need('installer')
    if (u.role === 'installer') return ok({ users: users.filter((x) => !x.disabled).map(({ id, email, name }) => ({ id, email, name })) })
    return ok({ users })
  }
  if (method === 'POST' && path === '/users') {
    need('admin')
    if (users.some((x) => x.email === b.email)) fail(409, 'conflict', 'a user with this e-mail already exists', { fields: { email: 'already exists' } })
    if (String(b.password ?? '').length < 12) fail(400, 'validation', 'password must be at least 12 characters', { fields: { password: 'at least 12 characters' } })
    const nu: User = { id: uuid(), email: String(b.email), name: String(b.name ?? ''), role: b.role as Role, disabled: false, must_change_password: false, created_at: now(), last_login_at: null }
    users.push(nu)
    return ok(nu)
  }
  if ((r = m(/^\/users\/([^/]+)$/))) {
    const self = need('admin')
    const u = byId(users, r[1], 'user')
    const admins = users.filter((x) => x.role === 'admin' && !x.disabled)
    if (method === 'GET') return ok(u)
    if (method === 'PATCH') {
      if (u.role === 'admin' && admins.length === 1 && ((b.role !== undefined && b.role !== 'admin') || b.disabled === true))
        fail(409, 'conflict', 'the last enabled admin cannot be demoted or disabled')
      if (b.password !== undefined && String(b.password).length < 12) fail(400, 'validation', 'password must be at least 12 characters')
      if (b.name !== undefined) u.name = String(b.name)
      if (b.role !== undefined) u.role = b.role as Role
      if (b.disabled !== undefined) u.disabled = Boolean(b.disabled)
      u.updated_at = now()
      return ok(u)
    }
    if (method === 'DELETE') {
      if (u.id === self.id) fail(409, 'conflict', 'you cannot delete your own account')
      users.splice(users.indexOf(u), 1)
      return ok(undefined)
    }
  }

  // --- settings, audit, usage
  if (path === '/settings') {
    if (method === 'GET') {
      need('user')
      return ok(settings)
    }
    need('admin')
    settings = { ...settings, ...(b as unknown as Settings) }
    return ok(settings)
  }
  if (method === 'GET' && path === '/audit') {
    need('admin')
    const action = q.get('action') ?? ''
    const before = q.get('before') ? Number(q.get('before')) : Infinity
    const limit = Number(q.get('limit') ?? 100)
    const list = audit.filter((a) => (!action || a.action.startsWith(action)) && a.id < before)
    const page = list.slice(0, limit)
    return ok({ entries: page, next_before: list.length > limit ? page[page.length - 1].id : null })
  }
  if (method === 'GET' && path === '/usage') return ok(usageResponse(need('user'), q))

  if ((r = m(/^\/jobs\/([^/]+)$/))) {
    const j = imageJobs.get(r[1])
    if (!j) fail(404, 'not_found', 'job not found')
    if (method === 'DELETE') {
      imageJobs.delete(r[1])
      return ok(undefined)
    }
    return ok(j())
  }

  fail(404, 'not_found', `mock: no route for ${method} ${path}`)
}

// ------------------------------------------------------------------ inference (native API)

const SAMPLE_REPLY =
  'Sure! Here is a short overview:\n\n1. **modelbox** runs local AI models on your own hardware.\n2. Every model gets an OpenAI-compatible endpoint, a native API and an MCP server.\n3. Access is controlled with scoped API keys.\n\nLet me know if you want more detail.'

/** Mock image jobs: id → current state. */
const imageJobs = new Map<string, () => ImageJob>()

function startImageJob(slug: string, operation: ImageOperation, b: Record<string, unknown>): ImageJob {
  const id = `job_mock${imageJobs.size + 1}${Date.now()}`
  const o = (typeof b.options === 'string' ? JSON.parse(b.options) : (b.options ?? {})) as Record<string, number>
  const [width, height] = [o.width ?? 1024, o.height ?? 1024]
  const t0 = Date.now()
  const c = document.createElement('canvas')
  c.width = width
  c.height = height
  const ctx = c.getContext('2d')!
  const g = ctx.createLinearGradient(0, 0, width, height)
  g.addColorStop(0, '#5b6ee1')
  g.addColorStop(1, '#e58a6b')
  ctx.fillStyle = g
  ctx.fillRect(0, 0, width, height)
  if (operation === 'cutout' || operation === 'layers') {
    ctx.clearRect(0, 0, width, height)
    ctx.beginPath()
    ctx.arc(width / 2, height / 2, Math.min(width, height) / 3, 0, 2 * Math.PI)
    ctx.fill()
  }
  const base = { id, model: slug, operation }
  const state = (): ImageJob => {
    const s = (Date.now() - t0) / 1000
    if (s < 1) return { ...base, status: 'queued' }
    if (s < 5) return { ...base, status: 'running', progress: { stage: 'sampling', completed: Math.floor(s) - 1, total: 4, image: 1 } }
    const b64_json = c.toDataURL('image/png').split(',')[1]
    return { ...base, status: 'done', result: { images: Array.from({ length: operation === 'layers' ? (o.layers ?? 3) : 1 }, () => ({ b64_json, media_type: 'image/png' })), width, height, ...(operation === 'cutout' ? {} : { seed: o.seed ?? 42 }), timings: { total_ms: 5000 } } }
  }
  imageJobs.set(id, state)
  return state()
}

export async function mockInference(path: string, body: unknown, signal?: AbortSignal): Promise<Response> {
  await delay(300)
  const u = currentUser()
  if (!u) return Response.json({ error: 'not logged in', code: 'unauthorized' }, { status: 401 })
  const slug = decodeURIComponent(path.split('/')[4] ?? '')
  const d = deployments.find((x) => x.slug === slug)
  if (!d) return Response.json({ error: 'model not found', code: 'not_found' }, { status: 404 })
  if (d.status.phase !== 'ready') return Response.json({ error: `model is not ready (${d.status.phase})`, code: 'unavailable' }, { status: 503 })
  const b = (body instanceof FormData ? Object.fromEntries(body.entries()) : body) as Record<string, unknown>
  const action = path.split('/').pop()
  if (action === 'chat' || (action === 'generate' && !path.endsWith('/images/generate'))) {
    const enc = new TextEncoder()
    const words = SAMPLE_REPLY.split(/(?<=\s)/)
    if (!b.stream) return Response.json({ model: slug, message: { role: 'assistant', content: SAMPLE_REPLY }, done_reason: 'stop', usage: { prompt_tokens: 42, completion_tokens: words.length, total_tokens: 42 + words.length } })
    const stream = new ReadableStream<Uint8Array>({
      async start(c) {
        for (const w of words) {
          if (signal?.aborted) break
          c.enqueue(enc.encode(JSON.stringify(action === 'chat' ? { model: slug, message: { role: 'assistant', content: w }, done: false } : { model: slug, response: w, done: false }) + '\n'))
          await delay(30)
        }
        c.enqueue(enc.encode(JSON.stringify({ model: slug, done: true, done_reason: 'stop', usage: { prompt_tokens: 42, completion_tokens: words.length, total_tokens: 42 + words.length }, timings: { total_ms: 1840, load_ms: 12, prompt_eval_ms: 95, eval_ms: 1733 } }) + '\n'))
        c.close()
      },
    })
    return new Response(stream, { headers: { 'Content-Type': 'application/x-ndjson' } })
  }
  const op = /\/images\/(generate|edit|upscale|cutout|layers)$/.exec(path)?.[1] as ImageOperation | undefined
  if (op) return Response.json(startImageJob(slug, op, b), { status: 202 })
  if (action === 'embed') {
    const inputs = Array.isArray(b.input) ? b.input : [b.input]
    const dims = Number((b.options as Record<string, unknown> | undefined)?.dimensions ?? 1024)
    return Response.json({
      model: slug,
      embeddings: inputs.map((s) => Array.from({ length: dims }, (_, j) => Math.sin(j * 0.37 + String(s).length * 0.3) * 0.08)),
      dimensions: dims,
      usage: { prompt_tokens: inputs.join(' ').split(/\s+/).length, total_tokens: inputs.join(' ').split(/\s+/).length },
    })
  }
  if (action === 'ocr') {
    await delay(900)
    return Response.json({ model: slug, text: '# Invoice 2026-118\n\n| Item | Qty | Price |\n|---|---|---|\n| Consulting | 4 h | 480.00 EUR |\n| Hosting | 1 | 25.00 EUR |\n\n**Total: 505.00 EUR**', usage: { prompt_tokens: 812, completion_tokens: 64 } })
  }
  if (action === 'transcribe') {
    await delay(1200)
    return Response.json({ text: 'Good morning everyone, let us start with the quarterly numbers before we move on to the roadmap.', language: 'en', duration: 6.4 })
  }
  return Response.json({ error: 'mock: unknown action', code: 'not_found' }, { status: 404 })
}
