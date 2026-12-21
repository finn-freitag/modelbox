import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { api } from './client'
import type { Deployment, Node, UsageQuery } from './types'
import { useToast } from '../components/toast'
import { errorMessage } from '../lib/format'

export const qk = {
  me: ['me'] as const,
  info: ['info'] as const,
  models: ['models'] as const,
  model: (slug: string) => ['models', slug] as const,
  catalog: ['catalog'] as const,
  template: (id: string) => ['catalog', id] as const,
  deployments: ['deployments'] as const,
  nodes: ['nodes'] as const,
  enrollTokens: ['enroll-tokens'] as const,
  apiKeys: (all: boolean) => ['api-keys', all] as const,
  users: ['users'] as const,
  settings: ['settings'] as const,
  audit: (action: string) => ['audit', action] as const,
  usage: (q: UsageQuery) => ['usage', q] as const,
}

export const useInfo = () => useQuery({ queryKey: qk.info, queryFn: api.info, staleTime: 300_000 })
export const useModels = () => useQuery({ queryKey: qk.models, queryFn: api.models })
export const useModel = (slug: string) => useQuery({ queryKey: qk.model(slug), queryFn: () => api.model(slug) })
export const useCatalog = (enabled = true) => useQuery({ queryKey: qk.catalog, queryFn: api.catalog, staleTime: 60_000, enabled })
export const useTemplate = (id: string | undefined) =>
  useQuery({ queryKey: qk.template(id ?? ''), queryFn: () => api.template(id!), enabled: !!id, staleTime: 300_000 })
export const useDeployments = (enabled = true, refetchInterval: number | false = false) =>
  useQuery({ queryKey: qk.deployments, queryFn: api.deployments, enabled, refetchInterval })
export const useNodes = (enabled = true) => useQuery({ queryKey: qk.nodes, queryFn: api.nodes, enabled })
export const useEnrollTokens = () => useQuery({ queryKey: qk.enrollTokens, queryFn: api.enrollTokens })
export const useApiKeys = (all: boolean) => useQuery({ queryKey: qk.apiKeys(all), queryFn: () => api.apiKeys(all) })
export const useUsers = (enabled = true) => useQuery({ queryKey: qk.users, queryFn: api.users, enabled, staleTime: 60_000 })
export const useSettings = () => useQuery({ queryKey: qk.settings, queryFn: api.settings })
export const useUsage = (q: UsageQuery) => useQuery({ queryKey: qk.usage(q), queryFn: () => api.usage(q) })

/** Mutation with a success toast, error toast and cache invalidation. */
export function useAction<A, R>(
  fn: (a: A) => Promise<R>,
  opts: { success?: string | ((r: R) => string); invalidate?: readonly (readonly unknown[])[]; onSuccess?: (r: R, a: A) => void } = {},
) {
  const qc = useQueryClient()
  const toast = useToast()
  return useMutation({
    mutationFn: fn,
    onSuccess: (r, a) => {
      for (const k of opts.invalidate ?? []) qc.invalidateQueries({ queryKey: k })
      if (opts.success) toast(typeof opts.success === 'function' ? opts.success(r) : opts.success)
      opts.onSuccess?.(r, a)
    },
    onError: (e) => toast(errorMessage(e), 'error'),
  })
}

export function upsertDeployment(qc: QueryClient, d: Deployment) {
  qc.setQueryData<Deployment[]>(qk.deployments, (list) => {
    if (!list) return list
    const i = list.findIndex((x) => x.id === d.id)
    if (i === -1) return [...list, d]
    const next = list.slice()
    next[i] = d
    return next
  })
}

export function removeDeployment(qc: QueryClient, id: string) {
  qc.setQueryData<Deployment[]>(qk.deployments, (list) => list?.filter((x) => x.id !== id))
}

export function upsertNode(qc: QueryClient, n: Node) {
  qc.setQueryData<Node[]>(qk.nodes, (list) => {
    if (!list) return list
    const i = list.findIndex((x) => x.id === n.id)
    if (i === -1) return [...list, n]
    const next = list.slice()
    next[i] = n
    return next
  })
}

export function removeNode(qc: QueryClient, id: string) {
  qc.setQueryData<Node[]>(qk.nodes, (list) => list?.filter((x) => x.id !== id))
}
