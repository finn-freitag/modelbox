// Typed client for the modelbox management API (/api/v1) and the public
// inference APIs used by the playground. In mock mode (VITE_MOCK=1) requests
// are answered by ./mock; that module is tree-shaken from production builds.

import type {
  ApiErrorBody,
  ApiKey,
  ApiKeyCreate,
  ApiKeyCreated,
  ApiKeyUpdate,
  AuditPage,
  CatalogResponse,
  Deployment,
  DeploymentCreate,
  DeploymentUpdate,
  EnrollToken,
  EnrollTokenCreate,
  EnrollTokenCreated,
  ImageJob,
  ImageOperation,
  Info,
  Me,
  ModelDetail,
  ModelInfo,
  Node,
  NodeUpdate,
  PlanRequest,
  PlanResponse,
  Role,
  Settings,
  TemplateDetail,
  UsageQuery,
  UsageResponse,
  User,
} from './types'
import type { JSONSchema } from '../lib/schemaForm'

export const MOCK = import.meta.env.VITE_MOCK === '1'
export const API_BASE = '/api/v1'
export const CSRF_HEADER = 'X-Modelbox-CSRF'

export class ApiError extends Error {
  status: number
  code: string
  requestId?: string
  details?: ApiErrorBody['details']
  constructor(status: number, body: ApiErrorBody) {
    super(body.error || `Request failed (${status})`)
    this.status = status
    this.code = body.code || 'internal'
    this.requestId = body.request_id
    this.details = body.details
  }
}

export type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

let unauthorizedHandler: (() => void) | null = null
/** Called on any 401 (except the login call itself). */
export function onUnauthorized(fn: () => void) {
  unauthorizedHandler = fn
}

export function buildQuery(params: Record<string, string | number | boolean | undefined | null>): string {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '' || v === false) continue
    q.set(k, String(v))
  }
  const s = q.toString()
  return s ? `?${s}` : ''
}

/** Headers for a cookie-authenticated request (CSRF header on unsafe methods). */
export function sessionHeaders(method: Method, json: boolean): Record<string, string> {
  const h: Record<string, string> = { Accept: 'application/json' }
  if (method !== 'GET') h[CSRF_HEADER] = '1'
  if (json) h['Content-Type'] = 'application/json'
  return h
}

export async function errorFromResponse(res: Response): Promise<ApiError> {
  let body: ApiErrorBody = { error: res.statusText || `HTTP ${res.status}` }
  try {
    const j = await res.json()
    // Management API: {error, code}; OpenAI-compatible API: {error:{message,type,code}}
    if (j && typeof j.error === 'object' && j.error) body = { error: j.error.message, code: j.error.code ?? j.error.type }
    else if (j && typeof j.error === 'string') body = j
  } catch {
    /* non-JSON error */
  }
  body.request_id ??= res.headers.get('X-Request-Id') ?? undefined
  return new ApiError(res.status, body)
}

async function request<T>(method: Method, path: string, body?: unknown): Promise<T> {
  if (import.meta.env.VITE_MOCK === '1') {
    const { mockRequest } = await import('./mock')
    return mockRequest<T>(method, path, body)
  }
  const res = await fetch(API_BASE + path, {
    method,
    headers: sessionHeaders(method, body !== undefined),
    credentials: 'same-origin',
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.status === 401 && path !== '/auth/login') unauthorizedHandler?.()
  if (!res.ok) throw await errorFromResponse(res)
  if (res.status === 204) return undefined as T
  const text = await res.text()
  return (text ? JSON.parse(text) : undefined) as T
}

const enc = encodeURIComponent

export const api = {
  info: () => request<Info>('GET', '/info'),

  login: (email: string, password: string) => request<Me>('POST', '/auth/login', { email, password }),
  logout: () => request<void>('POST', '/auth/logout'),
  me: () => request<Me>('GET', '/auth/me'),
  changePassword: (current_password: string, new_password: string) =>
    request<void>('POST', '/auth/change-password', { current_password, new_password }),

  models: () => request<{ models: ModelInfo[] }>('GET', '/models').then((r) => r.models),
  model: (slug: string) => request<ModelDetail>('GET', `/models/${enc(slug)}`),
  modelSchema: (slug: string) => request<JSONSchema>('GET', `/models/${enc(slug)}/schema`),

  catalog: () => request<CatalogResponse>('GET', '/catalog'),
  template: (id: string) => request<TemplateDetail>('GET', `/catalog/${enc(id)}`),
  reloadCatalog: () => request<CatalogResponse>('POST', '/catalog/reload'),

  deployments: () => request<{ deployments: Deployment[] }>('GET', '/deployments').then((r) => r.deployments),
  deployment: (id: string) => request<Deployment>('GET', `/deployments/${enc(id)}`),
  planDeployment: (req: PlanRequest) => request<PlanResponse>('POST', '/deployments/plan', req),
  createDeployment: (req: DeploymentCreate) => request<Deployment>('POST', '/deployments', req),
  updateDeployment: (id: string, req: DeploymentUpdate) => request<Deployment>('PATCH', `/deployments/${enc(id)}`, req),
  deleteDeployment: (id: string, force = false) => request<Deployment | undefined>('DELETE', `/deployments/${enc(id)}${buildQuery({ force })}`),

  nodes: () => request<{ nodes: Node[] }>('GET', '/nodes').then((r) => r.nodes),
  node: (id: string) => request<Node>('GET', `/nodes/${enc(id)}`),
  updateNode: (id: string, req: NodeUpdate) => request<Node>('PATCH', `/nodes/${enc(id)}`, req),
  revokeNode: (id: string) => request<Node>('POST', `/nodes/${enc(id)}/revoke`),
  deleteNode: (id: string, force = false) => request<void>('DELETE', `/nodes/${enc(id)}${buildQuery({ force })}`),

  enrollTokens: () => request<{ enroll_tokens: EnrollToken[] }>('GET', '/enroll-tokens').then((r) => r.enroll_tokens),
  createEnrollToken: (req: EnrollTokenCreate) => request<EnrollTokenCreated>('POST', '/enroll-tokens', req),
  deleteEnrollToken: (id: string) => request<void>('DELETE', `/enroll-tokens/${enc(id)}`),

  apiKeys: (all = false) => request<{ api_keys: ApiKey[] }>('GET', `/api-keys${buildQuery({ all })}`).then((r) => r.api_keys),
  createApiKey: (req: ApiKeyCreate) => request<ApiKeyCreated>('POST', '/api-keys', req),
  updateApiKey: (id: string, req: ApiKeyUpdate) => request<{ api_key: ApiKey }>('PATCH', `/api-keys/${enc(id)}`, req).then((r) => r.api_key),
  rotateApiKey: (id: string) => request<ApiKeyCreated>('POST', `/api-keys/${enc(id)}/rotate`),
  deleteApiKey: (id: string) => request<void>('DELETE', `/api-keys/${enc(id)}`),

  users: () => request<{ users: User[] }>('GET', '/users').then((r) => r.users),
  createUser: (req: { email: string; name?: string; role: Role; password: string }) => request<User>('POST', '/users', req),
  updateUser: (id: string, req: { name?: string; role?: Role; disabled?: boolean; password?: string }) =>
    request<User>('PATCH', `/users/${enc(id)}`, req),
  deleteUser: (id: string) => request<void>('DELETE', `/users/${enc(id)}`),

  settings: () => request<Settings>('GET', '/settings'),
  updateSettings: (s: Settings) => request<Settings>('PUT', '/settings', s),

  audit: (q: { before?: number; action?: string; limit?: number }) => request<AuditPage>('GET', `/audit${buildQuery({ limit: 50, ...q })}`),
  job: (id: string) => request<ImageJob>('GET', `/jobs/${enc(id)}`),
  deleteJob: (id: string) => request<void>('DELETE', `/jobs/${enc(id)}`),

  usage: (q: UsageQuery) => request<UsageResponse>('GET', `/usage${buildQuery({ ...q })}`),
}

// ---------------------------------------------------------------- inference

/** Headers for session-authenticated native inference calls (JSON or multipart). */
export function inferenceHeadersFor(json: boolean): Record<string, string> {
  return sessionHeaders('POST', json)
}

/**
 * POST to the native per-model API (/api/v1/models/{slug}/...) with the web
 * session (the spec allows cookie auth there; CSRF header required). JSON
 * bodies or FormData (OCR/transcription uploads). Returns the raw Response so
 * callers can stream NDJSON. async asks for a background job (images).
 */
export async function modelPost(slug: string, action: 'chat' | 'generate' | 'embed' | 'ocr' | 'transcribe' | `images/${ImageOperation}`, body: unknown, signal?: AbortSignal, async = false): Promise<Response> {
  const path = `${API_BASE}/models/${encodeURIComponent(slug)}/${action}`
  if (import.meta.env.VITE_MOCK === '1') {
    const { mockInference } = await import('./mock')
    return mockInference(path, body, signal)
  }
  const isForm = body instanceof FormData
  const res = await fetch(path, {
    method: 'POST',
    headers: { ...inferenceHeadersFor(!isForm), ...(async ? { Prefer: 'respond-async' } : {}) },
    credentials: 'same-origin',
    body: isForm ? body : JSON.stringify(body),
    signal,
  })
  if (res.status === 401) unauthorizedHandler?.()
  if (!res.ok) throw await errorFromResponse(res)
  return res
}
