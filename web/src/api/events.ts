import { useEffect } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { API_BASE } from './client'
import { qk, removeDeployment, removeNode, upsertDeployment, upsertNode } from './hooks'
import type { Deployment, LiveEvent, Node } from './types'

const EVENTS = ['deployment', 'deployment.deleted', 'node', 'node.deleted', 'catalog'] as const

/** Subscribes to GET /api/v1/events (SSE) and keeps the query cache live. */
export function useLiveEvents(enabled: boolean) {
  const qc = useQueryClient()
  useEffect(() => {
    if (!enabled) return
    const handle = (ev: LiveEvent) => {
      switch (ev.type) {
        case 'deployment':
          upsertDeployment(qc, ev.data as Deployment)
          // Status on the models page derives from deployments.
          qc.invalidateQueries({ queryKey: qk.models })
          break
        case 'deployment.deleted':
          removeDeployment(qc, ev.data.id)
          qc.invalidateQueries({ queryKey: qk.models })
          break
        case 'node':
          upsertNode(qc, ev.data as Node)
          break
        case 'node.deleted':
          removeNode(qc, ev.data.id)
          break
        case 'catalog':
          qc.invalidateQueries({ queryKey: qk.catalog })
          break
      }
    }

    if (import.meta.env.VITE_MOCK === '1') {
      let off: (() => void) | undefined
      let cancelled = false
      import('./mock').then((m) => {
        if (!cancelled) off = m.mockSubscribe(handle)
      })
      return () => {
        cancelled = true
        off?.()
      }
    }

    let es: EventSource | null = null
    let retry: ReturnType<typeof setTimeout> | undefined
    let opened = false
    let delay = 2000
    const connect = () => {
      es = new EventSource(`${API_BASE}/events`, { withCredentials: true })
      for (const type of EVENTS) {
        es.addEventListener(type, (e) => {
          try {
            handle({ type, data: JSON.parse((e as MessageEvent).data) } as LiveEvent)
          } catch {
            /* ignore malformed event */
          }
        })
      }
      es.onopen = () => {
        delay = 2000
        // Re-fetch after a reconnect so nothing is missed.
        if (opened) {
          qc.invalidateQueries({ queryKey: qk.deployments })
          qc.invalidateQueries({ queryKey: qk.nodes })
        }
        opened = true
      }
      es.onerror = () => {
        es?.close()
        retry = setTimeout(connect, delay)
        delay = Math.min(delay * 2, 30_000)
      }
    }
    connect()
    return () => {
      clearTimeout(retry)
      es?.close()
    }
  }, [enabled, qc])
}
