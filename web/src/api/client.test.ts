import { describe, expect, it } from 'vitest'
import { ApiError, buildQuery, errorFromResponse, inferenceHeadersFor, sessionHeaders } from './client'

describe('client helpers', () => {
  it('buildQuery skips empty values', () => {
    expect(buildQuery({ all: false, a: undefined, b: '', limit: 50, action: 'auth.' })).toBe('?limit=50&action=auth.')
    expect(buildQuery({ all: true })).toBe('?all=true')
    expect(buildQuery({})).toBe('')
  })
  it('sends the CSRF header on unsafe methods only', () => {
    expect(sessionHeaders('GET', false)['X-Modelbox-CSRF']).toBeUndefined()
    expect(sessionHeaders('POST', true)).toMatchObject({ 'X-Modelbox-CSRF': '1', 'Content-Type': 'application/json' })
    expect(sessionHeaders('DELETE', false)['X-Modelbox-CSRF']).toBe('1')
    expect(inferenceHeadersFor(true)).toMatchObject({ 'X-Modelbox-CSRF': '1', 'Content-Type': 'application/json' })
    expect(inferenceHeadersFor(false)['Content-Type']).toBeUndefined()
  })
  it('parses both error envelopes', async () => {
    const a = await errorFromResponse(new Response(JSON.stringify({ error: 'nope', code: 'no_capacity', details: { reasons: ['x'] } }), { status: 409, headers: { 'X-Request-Id': 'r1' } }))
    expect(a).toBeInstanceOf(ApiError)
    expect(a).toMatchObject({ status: 409, code: 'no_capacity', message: 'nope', requestId: 'r1', details: { reasons: ['x'] } })
    const b = await errorFromResponse(new Response(JSON.stringify({ error: { message: 'bad key', type: 'authentication_error', code: 'unauthorized' } }), { status: 401 }))
    expect(b).toMatchObject({ status: 401, code: 'unauthorized', message: 'bad key' })
    const c = await errorFromResponse(new Response('<html>', { status: 502, statusText: 'Bad Gateway' }))
    expect(c).toMatchObject({ status: 502, code: 'internal', message: 'Bad Gateway' })
  })
})
