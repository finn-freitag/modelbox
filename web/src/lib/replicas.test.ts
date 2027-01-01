import { describe, expect, it } from 'vitest'
import type { Deployment, Replica } from '../api/types'
import { placementChoices, placementError, placementOf, samePlacement, togglePlacement, toReplicas } from './replicas'

const replica = (id: string, priority: number, phase: Replica['status']['phase'] = 'ready'): Replica => ({
  node_id: id,
  node_name: id,
  node_online: true,
  priority,
  revision: 1,
  status: { phase },
  in_flight: 0,
})

describe('placement', () => {
  it('leaves out replicas that are being removed', () => {
    const d = { replicas: [replica('a', 1), replica('b', 2, 'removing')] } as Deployment
    expect(placementOf(d)).toEqual([{ node_id: 'a', priority: '1' }])
    expect(placementOf({} as Deployment)).toEqual([])
  })

  it('appends nodes behind the last priority and removes them again', () => {
    let l = togglePlacement([], 'a')
    l = togglePlacement([{ ...l[0], priority: '5' }], 'b')
    expect(l).toEqual([
      { node_id: 'a', priority: '5' },
      { node_id: 'b', priority: '6' },
    ])
    expect(togglePlacement(l, 'a')).toEqual([{ node_id: 'b', priority: '6' }])
    expect(togglePlacement([{ node_id: 'a', priority: '100' }], 'b')[1].priority).toBe('100')
  })

  it('validates', () => {
    expect(placementError([])).toMatch(/at least one/)
    for (const priority of ['', '0', '101', '1.5', '-1', 'x']) expect(placementError([{ node_id: 'a', priority }])).toMatch(/1 to 100/)
    expect(placementError([{ node_id: 'a', priority: '1' }, { node_id: 'b', priority: '1' }])).toBeUndefined()
  })

  it('sends the preferred node first', () => {
    expect(toReplicas([{ node_id: 'a', priority: '2' }, { node_id: 'b', priority: '1' }])).toEqual([
      { node_id: 'b', priority: 1 },
      { node_id: 'a', priority: 2 },
    ])
  })

  it('compares regardless of order', () => {
    const a = [{ node_id: 'a', priority: '1' }, { node_id: 'b', priority: '2' }]
    expect(samePlacement(a, [a[1], a[0]])).toBe(true)
    expect(samePlacement(a, [a[0], { node_id: 'b', priority: '3' }])).toBe(false)
    expect(samePlacement(a, [a[0]])).toBe(false)
  })

  it('offers current nodes that are missing in the plan', () => {
    const c = placementChoices([{ node_id: 'a', node_name: 'a', fits: true, reasons: [] }], [replica('a', 1), replica('b', 2)])
    expect(c.map((x) => [x.node_id, x.fits])).toEqual([['a', true], ['b', false]])
  })
})
