// Mock fixtures (users, nodes, deployments, keys, audit, usage).
import catalogJson from '../../../../templates/catalog.json'
import type { ApiKey, AuditEntry, Deployment, EnrollToken, Node, NodeLimits, Settings, Template, UsageRow, User } from '../types'

export const GiB = 1024 ** 3
export const MiB = 1024 ** 2
export const now = () => new Date().toISOString()
export const ago = (sec: number) => new Date(Date.now() - sec * 1000).toISOString()

export const catalogGeneratedAt = (catalogJson as { generated_at: string }).generated_at
export const templates: Template[] = (catalogJson as unknown as { templates: Template[] }).templates.map((t) => ({ ...t, source: 'embedded' }))
export const tpl = (id: string) => {
  const t = templates.find((x) => x.id === id)
  if (!t) throw new Error(`mock: unknown template ${id}`)
  return t
}

export const users: User[] = [
  { id: '0b9c2f4e-0000-4000-8000-000000000001', email: 'admin@example.com', name: 'Alex Admin', role: 'admin', disabled: false, must_change_password: false, created_at: ago(86400 * 40), last_login_at: ago(120) },
  { id: '0b9c2f4e-0000-4000-8000-000000000002', email: 'installer@example.com', name: 'Ingrid Installer', role: 'installer', disabled: false, must_change_password: false, created_at: ago(86400 * 30), last_login_at: ago(3600 * 5) },
  { id: '0b9c2f4e-0000-4000-8000-000000000003', email: 'user@example.com', name: 'Uma User', role: 'user', disabled: false, must_change_password: false, created_at: ago(86400 * 20), last_login_at: ago(86400) },
  { id: '0b9c2f4e-0000-4000-8000-000000000004', email: 'ben@example.com', name: 'Ben Berger', role: 'user', disabled: false, must_change_password: false, created_at: ago(86400 * 2), last_login_at: null },
  { id: '0b9c2f4e-0000-4000-8000-000000000005', email: 'former@example.com', name: 'Former Colleague', role: 'user', disabled: true, must_change_password: false, created_at: ago(86400 * 200), last_login_at: ago(86400 * 90) },
]
export const [ADMIN, INSTALLER, USER] = users

const lim = (ram: number, vram: number, disk: number, loaded = 3, parallel = 2, threads = 0): NodeLimits => ({
  max_ram_bytes: ram,
  max_vram_bytes: vram,
  max_disk_bytes: disk,
  max_loaded_models: loaded,
  num_parallel: parallel,
  cpu_threads: threads,
})

export const nodes: Node[] = [
  {
    id: '6f1d0c3a-0000-4000-8000-0000000000a1',
    name: 'gpu-box',
    hostname: 'gpu-box.lan',
    online: true,
    revoked: false,
    agent_version: '0.1.0',
    advertise_url: 'https://10.0.0.21:7444',
    connected_at: ago(86400 * 3),
    last_seen_at: ago(4),
    created_at: ago(86400 * 35),
    cert_not_after: ago(-86400 * 71),
    hardware: { cpu_cores: 16, ram_bytes: 64 * GiB, gpus: [{ vendor: 'nvidia', name: 'NVIDIA GeForce RTX 4090', vram_bytes: 24 * GiB }], disk_free_bytes: 724 * GiB, disk_total_bytes: 931 * GiB, os: 'linux', arch: 'amd64' },
    usage: { ram_used_bytes: 21.4 * GiB, vram_used_bytes: 15.2 * GiB, disk_used_bytes: 96 * GiB, disk_free_bytes: 724 * GiB, updated_at: ago(4) },
    ceilings: lim(56 * GiB, 24 * GiB, 500 * GiB, 4, 4, 14),
    limits: lim(48 * GiB, 22 * GiB, 300 * GiB, 3, 2, 12),
    capacity: { ram_bytes: 48 * GiB, vram_bytes: 22 * GiB, disk_bytes: 300 * GiB },
    reserved: { ram_bytes: 31 * GiB, vram_bytes: 18 * GiB, disk_bytes: 41 * GiB },
    drivers: [{ name: 'ollama', version: '0.13.2', healthy: true, capabilities: ['chat', 'completion', 'vision', 'tools', 'embeddings', 'ocr'] }],
    loaded_models: [
      { driver: 'ollama', model: 'gemma4:e4b', size_bytes: 7.1 * GiB, vram_bytes: 7.1 * GiB, expires_at: ago(-1500) },
      { driver: 'ollama', model: 'qwen3:8b', size_bytes: 6.4 * GiB, vram_bytes: 6.4 * GiB, expires_at: ago(-600) },
      { driver: 'ollama', model: 'bge-m3:latest', size_bytes: 1.2 * GiB, vram_bytes: 1.2 * GiB, expires_at: ago(-1700) },
    ],
    deployment_count: 5,
    revision: 41,
  },
  {
    id: '6f1d0c3a-0000-4000-8000-0000000000a2',
    name: 'office-mini',
    hostname: 'office-mini',
    online: true,
    revoked: false,
    agent_version: '0.1.0',
    advertise_url: 'https://10.0.0.35:7444',
    connected_at: ago(86400),
    last_seen_at: ago(9),
    created_at: ago(86400 * 12),
    cert_not_after: ago(-86400 * 78),
    hardware: { cpu_cores: 8, ram_bytes: 32 * GiB, gpus: [], disk_free_bytes: 398 * GiB, disk_total_bytes: 476 * GiB, os: 'linux', arch: 'arm64' },
    usage: { ram_used_bytes: 9.8 * GiB, vram_used_bytes: 0, disk_used_bytes: 12 * GiB, disk_free_bytes: 398 * GiB, updated_at: ago(9) },
    ceilings: lim(28 * GiB, 0, 200 * GiB, 2, 2, 8),
    limits: lim(24 * GiB, 0, 120 * GiB, 2, 1, 6),
    capacity: { ram_bytes: 24 * GiB, vram_bytes: 0, disk_bytes: 120 * GiB },
    reserved: { ram_bytes: 7 * GiB, vram_bytes: 0, disk_bytes: 4 * GiB },
    drivers: [
      { name: 'ollama', version: '0.13.2', healthy: true, capabilities: ['chat', 'completion', 'embeddings'] },
      { name: 'whispercpp', version: '1.8.2', healthy: true, capabilities: ['stt'] },
      { name: 'sdcpp', version: '', healthy: true, capabilities: ['image-gen', 'image-edit', 'image-upscale', 'image-layers'] },
      { name: 'rembg', version: '2.0.100', healthy: true, capabilities: ['image-cutout'] },
    ],
    loaded_models: [{ driver: 'whispercpp', model: 'ggml-small.bin', size_bytes: 488 * MiB, vram_bytes: 0 }],
    deployment_count: 1,
    revision: 7,
  },
  {
    id: '6f1d0c3a-0000-4000-8000-0000000000a3',
    name: 'nas',
    hostname: 'nas.lan',
    online: false,
    revoked: false,
    agent_version: '0.1.0',
    advertise_url: 'https://10.0.0.5:7444',
    connected_at: null,
    last_seen_at: ago(86400 * 2 + 3600),
    created_at: ago(86400 * 60),
    cert_not_after: ago(-86400 * 20),
    hardware: { cpu_cores: 4, ram_bytes: 16 * GiB, gpus: [], disk_free_bytes: 2900 * GiB, disk_total_bytes: 3726 * GiB, os: 'linux', arch: 'amd64' },
    usage: { ram_used_bytes: 0, vram_used_bytes: 0, disk_used_bytes: 1 * GiB, disk_free_bytes: 2900 * GiB, updated_at: ago(86400 * 2) },
    ceilings: lim(8 * GiB, 0, 100 * GiB, 1, 1, 2),
    limits: lim(6 * GiB, 0, 50 * GiB, 1, 1, 2),
    capacity: { ram_bytes: 6 * GiB, vram_bytes: 0, disk_bytes: 50 * GiB },
    reserved: { ram_bytes: 0.25 * GiB, vram_bytes: 0, disk_bytes: 0.05 * GiB },
    drivers: [{ name: 'ollama', version: '0.12.9', healthy: false, message: 'connection refused', capabilities: [] }],
    loaded_models: [],
    deployment_count: 1,
    revision: 3,
  },
]
export const [GPU_NODE, MINI_NODE, NAS_NODE] = nodes

let seq = 0
/** on: the nodes, preferred first. */
function mk(templateId: string, slug: string, on: Node | Node[], extra: Partial<Deployment> = {}): Deployment {
  const t = tpl(templateId)
  const list = Array.isArray(on) ? on : [on]
  const node = list[0]
  seq++
  const d: Deployment = {
    id: `9a7e5b10-0000-4000-8000-${String(seq).padStart(12, '0')}`,
    slug,
    name: t.name,
    description: t.description,
    template_id: t.id,
    custom: false,
    template: t,
    driver: t.driver,
    capabilities: t.capabilities,
    mcp_tools: t.mcp_tools ?? [],
    model_ref: t.model_ref,
    requirements: t.requirements,
    node_id: node.id,
    node_name: node.name,
    node_online: node.online,
    defaults: { ...(t.defaults ?? {}) },
    limits: { ...(t.limits ?? {}) },
    available_to_all: true,
    grants: [],
    created_by: INSTALLER.id,
    created_by_email: INSTALLER.email,
    revision: 1,
    status: { phase: 'ready', progress_bytes: t.requirements.disk_bytes, total_bytes: t.requirements.disk_bytes },
    can_edit: true,
    created_at: ago(86400 * 10),
    ...extra,
  }
  d.replicas = list.map((n, i) => ({ node_id: n.id, node_name: n.name, node_online: n.online, priority: i + 1, revision: 1, status: { ...d.status }, in_flight: 0 }))
  return d
}

export const deployments: Deployment[] = [
  mk('gemma4-e4b', 'gemma4-e4b', GPU_NODE),
  mk('qwen3-8b', 'office-assistant', [GPU_NODE, MINI_NODE], {
    name: 'Office assistant',
    defaults: { temperature: 0.4, num_ctx: 16384, keep_alive: '1h' },
    limits: { num_ctx: { max: 32768 }, num_thread: { max: 8 } },
    available_to_all: false,
    grants: [USER.id, INSTALLER.id],
  }),
  mk('bge-m3', 'bge-m3', GPU_NODE),
  mk('glm-ocr', 'ocr', GPU_NODE, { name: 'Document OCR' }),
  mk('whisper-small', 'whisper-small', MINI_NODE),
  mk('flux2-klein-4b', 'flux2-klein-4b', GPU_NODE),
  mk('real-esrgan-x4plus', 'upscaler', GPU_NODE, { name: 'Upscaler' }),
  mk('isnet', 'isnet', MINI_NODE),
  mk('qwen-image-layered', 'layers', GPU_NODE),
  mk('gemma4-26b', 'gemma4-26b', GPU_NODE, {
    created_at: ago(240),
    created_by: ADMIN.id,
    created_by_email: ADMIN.email,
    status: { phase: 'pulling', progress_bytes: 7.2 * GiB, total_bytes: tpl('gemma4-26b').requirements.disk_bytes },
  }),
  mk('smollm2-135m', 'smollm2-135m', NAS_NODE, { node_online: false, status: { phase: 'failed', message: 'node offline since 2 days; pull did not start' } }),
]

export const keys: ApiKey[] = [
  { id: 'c1e2a3b4-0000-4000-8000-000000000001', name: 'Nextcloud Assistant', prefix: 'mbx_7Hq2xP0a', user_id: ADMIN.id, user_email: ADMIN.email, scopes: ['inference'], all_models: true, deployment_ids: [], expires_at: null, rate_limit_per_minute: 120, model_rate_limits: { [deployments[1].id]: 20, [deployments[3].id]: 5 }, last_used_at: ago(300), created_at: ago(86400 * 20) },
  { id: 'c1e2a3b4-0000-4000-8000-000000000002', name: 'Claude Desktop (laptop)', prefix: 'mbx_Pz0cL2mn', user_id: ADMIN.id, user_email: ADMIN.email, scopes: ['mcp'], all_models: false, deployment_ids: [deployments[1].id, deployments[3].id], expires_at: ago(-86400 * 60), rate_limit_per_minute: null, last_used_at: ago(86400 * 2), created_at: ago(86400 * 30) },
  { id: 'c1e2a3b4-0000-4000-8000-000000000003', name: 'Terraform', prefix: 'mbx_Tf9w1kQe', user_id: ADMIN.id, user_email: ADMIN.email, scopes: ['manage'], all_models: false, deployment_ids: [], expires_at: ago(-86400 * 300), rate_limit_per_minute: 30, last_used_at: null, created_at: ago(86400 * 4) },
  { id: 'c1e2a3b4-0000-4000-8000-000000000004', name: 'Paperless OCR', prefix: 'mbx_aa91Rt5v', user_id: INSTALLER.id, user_email: INSTALLER.email, scopes: ['inference'], all_models: false, deployment_ids: [deployments[3].id], expires_at: null, rate_limit_per_minute: 30, last_used_at: ago(1800), created_at: ago(86400 * 9) },
  { id: 'c1e2a3b4-0000-4000-8000-000000000005', name: 'Notes app', prefix: 'mbx_Lm3xYy7u', user_id: USER.id, user_email: USER.email, scopes: ['inference', 'mcp'], all_models: true, deployment_ids: [], expires_at: ago(-86400 * 5), rate_limit_per_minute: 60, last_used_at: null, created_at: ago(86400 * 25) },
]

export const enrollTokens: EnrollToken[] = [
  { id: 'e0e0e0e0-0000-4000-8000-000000000001', name: 'office-mini', created_by: ADMIN.id, created_at: ago(86400 * 12 + 600), expires_at: ago(86400 * 11), used_at: ago(86400 * 12), used_by_node_id: MINI_NODE.id },
  { id: 'e0e0e0e0-0000-4000-8000-000000000002', name: 'lab-laptop', created_by: ADMIN.id, created_at: ago(3600 * 3), expires_at: ago(-3600 * 21), used_at: null },
]

export const settings: Settings = {
  allow_custom_models: true,
  allow_url_fetch: false,
  max_binary_input_bytes: 10 * MiB,
  default_rate_limit_per_minute: 120,
  default_concurrency_per_key: 4,
  max_concurrency_per_user: 8,
  max_api_keys_per_user: 20,
  default_ram_overcommit: 1,
  max_queue_per_model: 200,
  queue_timeout_seconds: 300,
}

export const audit: AuditEntry[] = (() => {
  const acts: [string, string, string, string][] = [
    ['auth.login', ADMIN.email, 'user', ADMIN.email],
    ['deployment.create', ADMIN.email, 'deployment', 'gemma4-26b'],
    ['api_key.create', INSTALLER.email, 'api_key', 'Paperless OCR'],
    ['node.update', ADMIN.email, 'node', 'gpu-box'],
    ['auth.login_failed', '', 'user', 'unknown@example.com'],
    ['user.update', ADMIN.email, 'user', INSTALLER.email],
    ['deployment.update', INSTALLER.email, 'deployment', 'office-assistant'],
    ['node.enroll', '', 'node', 'office-mini'],
    ['settings.update', ADMIN.email, 'settings', ''],
    ['api_key.delete', USER.email, 'api_key', 'old key'],
    ['deployment.delete', INSTALLER.email, 'deployment', 'llama3.2-3b'],
    ['user.create', ADMIN.email, 'user', 'ben@example.com'],
  ]
  const out: AuditEntry[] = []
  for (let i = 0; i < 130; i++) {
    const [action, actor, tt, target] = acts[i % acts.length]
    out.push({
      id: 1000 - i,
      at: ago(i * 3600 * 3 + 60),
      actor_email: actor || undefined,
      action,
      target_type: tt,
      target_id: target,
      ip: i % 5 === 4 ? '203.0.113.7' : '10.0.0.' + (10 + (i % 7)),
      detail: action === 'node.update' ? { max_ram_bytes: 48 * GiB } : action === 'user.update' ? { role: 'installer' } : undefined,
    })
  }
  return out
})()

/** Hourly usage rows for the last 30 days. */
export const usageHours: (UsageRow & { bucket: string; user_id: string })[] = (() => {
  const out: (UsageRow & { bucket: string; user_id: string })[] = []
  const ds = deployments.slice(0, 5)
  const start = Math.floor(Date.now() / 3600000) * 3600000
  for (let h = 0; h < 24 * 30; h++) {
    const t = start - h * 3600000
    const d0 = new Date(t)
    const work = d0.getHours() >= 8 && d0.getHours() <= 18 && d0.getDay() !== 0 && d0.getDay() !== 6 ? 1 : 0.12
    ds.forEach((d, si) => {
      const seed = Math.sin(h * 13.7 + si * 3.1) * 0.5 + 0.5
      const req = Math.round((si === 1 ? 40 : si === 2 ? 70 : 15) * work * (0.4 + seed))
      if (req === 0) return
      const embed = d.capabilities.includes('embeddings')
      const stt = d.capabilities.includes('stt')
      const k = keys[si % keys.length]
      out.push({
        bucket: d0.toISOString(),
        deployment_id: d.id,
        slug: d.slug,
        api_key_id: k.id,
        api_key_name: k.name,
        user_id: k.user_id,
        requests: req,
        errors: seed > 0.93 ? 2 : 0,
        prompt_tokens: req * (embed ? 300 : stt ? 0 : 650),
        completion_tokens: embed || stt ? 0 : req * 280,
        avg_latency_ms: Math.round((embed ? 40 : stt ? 2400 : 1800) * (0.7 + seed * 0.6)),
      })
    })
  }
  return out
})()
