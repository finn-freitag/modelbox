// Node placement of a deployment: which nodes, and in which order requests
// use them (priority 1 first, equal priorities share the load).
import type { Deployment, PlanCandidate, Replica, ReplicaInput } from '../api/types'

export const MAX_PRIORITY = 100

/** A node in the editor; the priority is the raw text of its input. */
export interface Placement {
  node_id: string
  priority: string
}

/** The placement of an existing deployment, without replicas that are being removed. */
export function placementOf(d: Deployment): Placement[] {
  return (d.replicas ?? []).filter((r) => r.status.phase !== 'removing').map((r) => ({ node_id: r.node_id, priority: String(r.priority) }))
}

/** Adds a node behind the selected ones, or removes it. */
export function togglePlacement(list: Placement[], nodeId: string): Placement[] {
  if (list.some((p) => p.node_id === nodeId)) return list.filter((p) => p.node_id !== nodeId)
  const last = Math.max(0, ...list.map((p) => parsePriority(p.priority) ?? 0))
  return [...list, { node_id: nodeId, priority: String(Math.min(last + 1, MAX_PRIORITY)) }]
}

export function parsePriority(s: string): number | null {
  const v = /^\d+$/.test(s.trim()) ? Number(s) : 0
  return v >= 1 && v <= MAX_PRIORITY ? v : null
}

export function placementError(list: Placement[]): string | undefined {
  if (list.length === 0) return 'Select at least one node'
  if (list.some((p) => parsePriority(p.priority) === null)) return `Priorities must be whole numbers from 1 to ${MAX_PRIORITY}`
  return undefined
}

/** Request value, preferred node first. Call only without placementError. */
export function toReplicas(list: Placement[]): ReplicaInput[] {
  return list.map((p) => ({ node_id: p.node_id, priority: parsePriority(p.priority) ?? 1 })).sort((a, b) => a.priority - b.priority)
}

export function samePlacement(a: Placement[], b: Placement[]): boolean {
  const key = (l: Placement[]) =>
    l
      .map((p) => `${p.node_id}:${Number(p.priority)}`)
      .sort()
      .join()
  return key(a) === key(b)
}

/**
 * Nodes to offer: the plan's candidates plus nodes that already run the
 * deployment but are not part of the plan (e.g. revoked ones).
 */
export function placementChoices(candidates: PlanCandidate[], current: Replica[] = []): PlanCandidate[] {
  const known = new Set(candidates.map((c) => c.node_id))
  return [...candidates, ...current.filter((r) => !known.has(r.node_id)).map((r) => ({ node_id: r.node_id, node_name: r.node_name, fits: false, reasons: ['not available'] }))]
}
