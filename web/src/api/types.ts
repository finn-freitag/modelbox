// Types of the modelbox dashboard API, hand-written from docs/openapi.yaml
// (components/schemas). Keep in sync with the spec.

import type { JSONSchema, Limits } from '../lib/schemaForm'

export type Role = 'user' | 'installer' | 'admin'
export const ROLES: Role[] = ['user', 'installer', 'admin']

export type Capability = 'chat' | 'completion' | 'vision' | 'embeddings' | 'ocr' | 'stt' | 'tools' | 'image-gen' | 'image-edit' | 'image-upscale' | 'image-cutout' | 'image-layers'
export const CAPABILITIES: Capability[] = ['chat', 'completion', 'vision', 'tools', 'embeddings', 'ocr', 'stt', 'image-gen', 'image-edit', 'image-upscale', 'image-cutout', 'image-layers']

export type Driver = 'ollama' | 'whispercpp' | 'sdcpp' | 'rembg'

export type ErrorCode =
  | 'unauthorized'
  | 'forbidden'
  | 'csrf'
  | 'not_found'
  | 'method_not_allowed'
  | 'validation'
  | 'invalid_option'
  | 'conflict'
  | 'payload_too_large'
  | 'unsupported_media_type'
  | 'rate_limited'
  | 'no_capacity'
  | 'unavailable'
  | 'upstream_error'
  | 'upstream_timeout'
  | 'internal'

export interface ApiErrorBody {
  error: string
  code?: ErrorCode | string
  request_id?: string
  details?: { reasons?: string[]; fields?: Record<string, string>; option?: string; allowed?: string[]; [k: string]: unknown }
}

export interface Info {
  name: 'modelbox'
  version: string
  public_url: string
}

export interface User {
  id: string
  email: string
  name: string
  role: Role
  disabled: boolean
  /** Set for the bootstrap admin with a generated password and after an admin reset. */
  must_change_password: boolean
  created_at: string
  updated_at?: string
  last_login_at?: string | null
}

export type Permission =
  | 'models.use'
  | 'api_keys.manage_own'
  | 'usage.read_own'
  | 'catalog.read'
  | 'deployments.create'
  | 'deployments.manage_own'
  | 'deployments.manage_all'
  | 'custom_models.create'
  | 'nodes.read'
  | 'nodes.manage'
  | 'users.manage'
  | 'api_keys.manage_all'
  | 'settings.manage'
  | 'audit.read'
  | 'usage.read_all'
  | 'catalog.reload'

export interface Me {
  user: User
  /** Until changed, the server only allows auth/me, auth/logout and auth/change-password. */
  must_change_password: boolean
  permissions: Permission[]
  settings: Settings
  auth: 'session' | 'api_key'
  api_key?: ApiKey
}

export type ApiKeyScope = 'inference' | 'mcp' | 'manage'

export interface ApiKey {
  id: string
  name: string
  prefix: string
  user_id: string
  user_email?: string
  scopes: ApiKeyScope[]
  all_models: boolean
  deployment_ids: string[]
  expires_at?: string | null
  rate_limit_per_minute?: number | null
  /** Deployment id → requests/min; replaces the general limit for that model (counted separately). */
  model_rate_limits?: Record<string, number>
  last_used_at?: string | null
  created_at: string
}

export interface ApiKeyCreate {
  name: string
  scopes: ApiKeyScope[]
  all_models: boolean
  deployment_ids?: string[]
  expires_at?: string | null
  rate_limit_per_minute?: number | null
  model_rate_limits?: Record<string, number>
}

/** PATCH body: absent = unchanged, null = clear (expiry / own rate limit); model_rate_limits replaces all entries. */
export interface ApiKeyUpdate {
  name?: string
  scopes?: ApiKeyScope[]
  all_models?: boolean
  deployment_ids?: string[]
  expires_at?: string | null
  rate_limit_per_minute?: number | null
  model_rate_limits?: Record<string, number>
}

export interface ApiKeyCreated {
  api_key: ApiKey
  secret: string
}

export interface ModelRef {
  name?: string
  digest?: string
  url?: string
  sha256?: string
  filename?: string
  /** Image models: recipe of stable-diffusion.cpp and the files it is made of. */
  recipe?: string
  files?: ModelFile[]
}

export interface ModelFile {
  role: string
  url: string
  sha256: string
  filename: string
  size?: number
}

export type ImageOperation = 'generate' | 'edit' | 'upscale' | 'cutout' | 'layers'

/** A background image job (Prefer: respond-async). */
export interface ImageJob {
  id: string
  model: string
  operation: ImageOperation
  status: 'queued' | 'running' | 'done' | 'failed' | 'canceled'
  progress?: { stage?: string; completed?: number; total?: number; image?: number; elapsed_ms?: number }
  error?: { code: string; message: string }
  result?: ImageResult
}

export interface ImageResult {
  images: { b64_json: string; media_type: string }[]
  width: number
  height: number
  /** Missing when nothing is random (cut-outs). */
  seed?: number
  timings: { total_ms: number }
}

export interface Requirements {
  ram_bytes: number
  vram_bytes?: number
  disk_bytes: number
  prefers_gpu?: boolean
}

export interface Template {
  id: string
  name: string
  vendor?: string
  description?: string
  license: string
  license_url?: string
  capabilities: Capability[]
  driver: Driver
  model_ref: ModelRef
  requirements: Requirements
  defaults?: Record<string, unknown>
  limits?: Limits
  tags?: string[]
  mcp_tools?: string[]
  system_prompt?: string
  /** Catalog list only. */
  source?: string
  deployment_count?: number
}

export interface TemplateDetail extends Template {
  options_schema: JSONSchema
}

export interface CatalogSource {
  url: string
  ok: boolean
  template_count?: number
  last_success_at?: string | null
  last_attempt_at?: string | null
  last_error?: string
}

export interface CatalogResponse {
  generated_at: string
  templates: Template[]
  sources: CatalogSource[]
}

export type Phase = 'pending' | 'pulling' | 'ready' | 'failed' | 'removing'

export interface DeploymentStatus {
  phase: Phase
  progress_bytes?: number
  total_bytes?: number
  message?: string
  updated_at?: string
  applied_revision?: number
}

/** Placement of a deployment on one node. */
export interface Replica {
  node_id: string
  node_name: string
  node_online: boolean
  /** 1 = preferred; equal values share the load. */
  priority: number
  revision: number
  status: DeploymentStatus
  in_flight: number
}

export interface ReplicaInput {
  node_id: string
  priority?: number
}

export interface Deployment {
  id: string
  slug: string
  name: string
  description?: string
  template_id?: string | null
  custom?: boolean
  driver: Driver
  capabilities: Capability[]
  mcp_tools: string[]
  model_ref: ModelRef
  requirements: Requirements
  template?: Template
  /** The preferred replica's node. */
  node_id: string
  node_name?: string
  node_online?: boolean
  /** All nodes, preferred first (installers and admins only). */
  replicas?: Replica[]
  defaults: Record<string, unknown>
  limits: Limits
  available_to_all: boolean
  grants: string[]
  created_by?: string | null
  created_by_email?: string
  revision: number
  status: DeploymentStatus
  /** Request load (installers and admins only). */
  load?: { in_flight: number; queued: number }
  can_edit?: boolean
  created_at: string
  updated_at?: string
}

export interface CustomModel {
  driver: Driver
  name?: string
  description?: string
  model_ref: ModelRef
  capabilities: Capability[]
  requirements: { ram: number | string; vram?: number | string; disk: number | string; prefers_gpu?: boolean }
  system_prompt?: string
}

export interface DeploymentCreate {
  template_id?: string
  custom?: CustomModel
  slug?: string
  name?: string
  /** Short form for one node; exclusive with replicas. Neither = the scheduler picks a node. */
  node_id?: string
  replicas?: ReplicaInput[]
  defaults?: Record<string, unknown>
  limits?: Limits
  available_to_all?: boolean
  grants?: string[]
}

/** Dry run: a new deployment, or more nodes for an existing one (deployment_id). */
export type PlanRequest = DeploymentCreate | { deployment_id: string }

export interface DeploymentUpdate {
  /** Replaces the set of nodes. */
  replicas?: ReplicaInput[]
  slug?: string
  name?: string
  defaults?: Record<string, unknown>
  limits?: Limits
  available_to_all?: boolean
  grants?: string[]
}

export interface Resources {
  ram_bytes?: number
  vram_bytes?: number
  disk_bytes?: number
}

export interface PlanCandidate {
  node_id: string
  node_name: string
  fits: boolean
  reasons: string[]
  free?: Resources
  gpu?: boolean
}

export interface PlanResponse {
  selected_node_id?: string | null
  candidates: PlanCandidate[]
}

export interface NodeLimits {
  max_ram_bytes?: number
  max_vram_bytes?: number
  max_disk_bytes?: number
  max_loaded_models?: number
  num_parallel?: number
  cpu_threads?: number
  /** Dashboard-only: reservations may reach this multiple of the RAM budget; 0/absent = instance default. */
  ram_overcommit?: number
}

export interface Gpu {
  vendor?: string
  name?: string
  vram_bytes?: number
}

export interface DriverInfo {
  name?: string
  version?: string
  healthy?: boolean
  message?: string
  capabilities?: string[]
}

export interface LoadedModel {
  driver?: string
  model?: string
  size_bytes?: number
  vram_bytes?: number
  expires_at?: string | null
}

export interface Node {
  id: string
  name: string
  hostname?: string
  advertise_url?: string
  agent_version?: string
  online: boolean
  revoked: boolean
  connected_at?: string | null
  last_seen_at?: string | null
  cert_not_after?: string | null
  hardware?: {
    cpu_cores?: number
    ram_bytes?: number
    gpus?: Gpu[]
    disk_free_bytes?: number
    disk_total_bytes?: number
    os?: string
    arch?: string
  }
  drivers?: DriverInfo[]
  ceilings?: NodeLimits
  limits?: NodeLimits
  usage?: {
    ram_used_bytes?: number
    vram_used_bytes?: number
    disk_used_bytes?: number
    disk_free_bytes?: number
    updated_at?: string | null
  }
  loaded_models?: LoadedModel[]
  capacity?: Resources
  reserved?: Resources
  ram_overcommit?: number
  schedulable_ram_bytes?: number
  deployment_count?: number
  revision?: number
  created_at: string
}

export interface NodeUpdate {
  name?: string
  limits?: NodeLimits
}

export interface EnrollToken {
  id: string
  name: string
  node_id?: string | null
  created_by?: string | null
  created_at: string
  expires_at: string
  used_at?: string | null
  used_by_node_id?: string | null
  /** Registered from MODELBOX_BOOTSTRAP_ENROLL_TOKEN (all-in-one setup). */
  bootstrap?: boolean
}

export interface EnrollTokenCreate {
  name?: string
  expires_in_seconds?: number
  node_id?: string
}

export interface EnrollTokenCreated {
  enroll_token: EnrollToken
  token: string
  ca_fingerprint: string
  grpc_endpoint?: string
}

export interface Settings {
  allow_custom_models: boolean
  allow_url_fetch: boolean
  max_binary_input_bytes: number
  default_rate_limit_per_minute: number
  default_concurrency_per_key: number
  max_concurrency_per_user: number
  max_api_keys_per_user: number
  default_ram_overcommit: number
  max_queue_per_model: number
  queue_timeout_seconds: number
}

export interface AuditEntry {
  id: number
  at: string
  actor_id?: string | null
  actor_email?: string
  action: string
  target_type?: string
  target_id?: string
  ip?: string
  detail?: Record<string, unknown>
}

export interface AuditPage {
  entries: AuditEntry[]
  next_before?: number | null
}

export type UsageGroupBy = 'hour' | 'day' | 'total'

export interface UsageRow {
  bucket?: string | null
  deployment_id?: string | null
  slug?: string
  api_key_id?: string | null
  api_key_name?: string
  user_id?: string | null
  requests: number
  errors: number
  /** Errors split by code (upstream_timeout, client_canceled, ...); absent when none were recorded. */
  error_codes?: Record<string, number>
  prompt_tokens: number
  completion_tokens: number
  avg_latency_ms?: number
}

export interface UsageResponse {
  from: string
  to: string
  group_by: UsageGroupBy
  rows: UsageRow[]
  totals: UsageRow
}

export interface UsageQuery {
  from?: string
  to?: string
  group_by?: UsageGroupBy
  deployment_id?: string
  api_key_id?: string
  user_id?: string
  all?: boolean
}

export interface ModelInfo {
  id?: string
  slug: string
  name: string
  description?: string
  template_id?: string | null
  driver: Driver
  capabilities: Capability[]
  mcp_tools: string[]
  ready: boolean
  phase: Phase
  defaults: Record<string, unknown>
  limits: Limits
  system_prompt?: string
  license?: string
  endpoints?: { native?: string; openai_model?: string; mcp?: string }
}

export interface ModelDetail extends ModelInfo {
  options_schema: JSONSchema
}

// ---------------------------------------------------------------- native inference

export interface Usage {
  prompt_tokens?: number
  completion_tokens?: number
  total_tokens?: number
}

export interface Timings {
  total_ms?: number
  load_ms?: number
  prompt_eval_ms?: number
  eval_ms?: number
}

export interface NativeMessage {
  role: 'system' | 'user' | 'assistant' | 'tool'
  content?: string
  images?: string[]
  thinking?: string
}

export interface NativeChatChunk {
  model?: string
  message?: NativeMessage
  done?: boolean
  done_reason?: string
  usage?: Usage
  timings?: Timings
  error?: string
  code?: string
}

export interface NativeEmbedResponse {
  model: string
  embeddings: number[][]
  dimensions: number
  usage: Usage
}

export interface NativeOCRResponse {
  model: string
  text: string
  usage: Usage
  timings?: Timings
}

export interface TranscriptionResponse {
  text: string
  language?: string
  duration?: number
  segments?: Record<string, unknown>[]
}

// ---------------------------------------------------------------- SSE (/api/v1/events)
export type LiveEvent =
  | { type: 'hello'; data: Record<string, never> }
  | { type: 'deployment'; data: Deployment }
  | { type: 'deployment.deleted'; data: { id: string } }
  | { type: 'node'; data: Node }
  | { type: 'node.deleted'; data: { id: string } }
  | { type: 'catalog'; data: { generated_at: string } }
