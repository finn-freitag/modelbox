import { describe, expect, it } from 'vitest'
import { bucketStarts, byModel, errorBreakdown, niceMax, toSeries } from './usage'
import { cosine } from './vector'

describe('usage helpers', () => {
  it('fills missing buckets with zeros', () => {
    const from = new Date(2026, 0, 1, 10)
    const to = new Date(2026, 0, 1, 13)
    const b = bucketStarts(from, to, 'hour')
    expect(b).toHaveLength(3)
    const s = toSeries([{ bucket: new Date(2026, 0, 1, 11, 0).toISOString(), requests: 5, errors: 1, prompt_tokens: 10, completion_tokens: 5 }], b)
    expect(s.map((x) => x.requests)).toEqual([0, 5, 0])
    expect(s[1].tokens).toBe(15)
  })
  it('aggregates by model with weighted latency', () => {
    const r = byModel([
      { slug: 'a', requests: 1, errors: 0, prompt_tokens: 1, completion_tokens: 1, avg_latency_ms: 100 },
      { slug: 'a', requests: 3, errors: 1, prompt_tokens: 1, completion_tokens: 1, avg_latency_ms: 200 },
      { slug: 'b', requests: 10, errors: 0, prompt_tokens: 0, completion_tokens: 0 },
    ])
    expect(r[0].slug).toBe('b')
    expect(r[1]).toMatchObject({ slug: 'a', requests: 4, errors: 1, avg_latency_ms: 175 })
  })
  it('byModel merges error codes and errorBreakdown formats them', () => {
    const r = byModel([
      { slug: 'a', requests: 2, errors: 2, error_codes: { upstream_timeout: 1, client_canceled: 1 }, prompt_tokens: 0, completion_tokens: 0 },
      { slug: 'a', requests: 1, errors: 1, error_codes: { upstream_timeout: 1 }, prompt_tokens: 0, completion_tokens: 0 },
    ])
    expect(r[0].error_codes).toEqual({ upstream_timeout: 2, client_canceled: 1 })
    expect(errorBreakdown(r[0].error_codes)).toBe('upstream_timeout ×2, client_canceled ×1')
    expect(errorBreakdown(undefined)).toBe('')
  })
  it('niceMax', () => {
    expect(niceMax(0)).toBe(1)
    expect(niceMax(7)).toBe(10)
    expect(niceMax(130)).toBe(200)
    expect(niceMax(450)).toBe(500)
  })
  it('cosine', () => {
    expect(cosine([1, 0], [1, 0])).toBe(1)
    expect(cosine([1, 0], [0, 1])).toBe(0)
    expect(cosine([0, 0], [1, 1])).toBe(0)
  })
})
