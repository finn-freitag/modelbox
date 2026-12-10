import { describe, expect, it } from 'vitest'
import { NDJSONParser, SSEParser } from './sse'

describe('SSEParser', () => {
  it('handles split chunks, comments and multi-line data', () => {
    const p = new SSEParser()
    expect(p.push(': ping\n\nevent: deployment\nda')).toEqual([])
    expect(p.push('ta: {"a":1}\n\ndata: x\ndata: y\r\n\r\n')).toEqual([
      { event: 'deployment', data: '{"a":1}', id: undefined },
      { event: 'message', data: 'x\ny', id: undefined },
    ])
  })
})

describe('NDJSONParser', () => {
  it('splits lines across chunks', () => {
    const p = new NDJSONParser()
    expect(p.push('{"a":1}\n{"b"')).toEqual([{ a: 1 }])
    expect(p.push(':2}\n\n')).toEqual([{ b: 2 }])
    expect(p.push('{"done":true}')).toEqual([])
    expect(p.flush()).toEqual([{ done: true }])
  })
})
