// Minimal incremental parser for text/event-stream (used for streaming chat
// completions over fetch, where EventSource cannot send an Authorization header).

export interface SSEMessage {
  event: string
  data: string
  id?: string
}

/** Feed chunks of text; complete events are returned, partial input is buffered. */
export class SSEParser {
  private buf = ''

  push(chunk: string): SSEMessage[] {
    this.buf += chunk.replace(/\r\n?/g, '\n')
    const out: SSEMessage[] = []
    let idx: number
    while ((idx = this.buf.indexOf('\n\n')) !== -1) {
      const block = this.buf.slice(0, idx)
      this.buf = this.buf.slice(idx + 2)
      const msg = parseBlock(block)
      if (msg) out.push(msg)
    }
    return out
  }
}

function parseBlock(block: string): SSEMessage | null {
  let event = 'message'
  let id: string | undefined
  const data: string[] = []
  for (const line of block.split('\n')) {
    if (line === '' || line.startsWith(':')) continue
    const c = line.indexOf(':')
    const field = c === -1 ? line : line.slice(0, c)
    let value = c === -1 ? '' : line.slice(c + 1)
    if (value.startsWith(' ')) value = value.slice(1)
    if (field === 'event') event = value
    else if (field === 'data') data.push(value)
    else if (field === 'id') id = value
  }
  if (data.length === 0) return null
  return { event, data: data.join('\n'), id }
}

/** Reads an SSE response body, calling onMessage per event. */
export async function readSSE(body: ReadableStream<Uint8Array>, onMessage: (m: SSEMessage) => void, signal?: AbortSignal): Promise<void> {
  const reader = body.getReader()
  const dec = new TextDecoder()
  const p = new SSEParser()
  try {
    for (;;) {
      if (signal?.aborted) break
      const { done, value } = await reader.read()
      if (done) break
      for (const m of p.push(dec.decode(value, { stream: true }))) onMessage(m)
    }
    for (const m of p.push('\n\n')) onMessage(m)
  } finally {
    reader.releaseLock()
  }
}

/** Incremental NDJSON line splitter (native API streaming). */
export class NDJSONParser {
  private buf = ''

  push(chunk: string): unknown[] {
    this.buf += chunk
    const out: unknown[] = []
    let idx: number
    while ((idx = this.buf.indexOf('\n')) !== -1) {
      const line = this.buf.slice(0, idx).trim()
      this.buf = this.buf.slice(idx + 1)
      if (line) out.push(JSON.parse(line))
    }
    return out
  }

  /** Remaining buffered line at end of stream. */
  flush(): unknown[] {
    const line = this.buf.trim()
    this.buf = ''
    return line ? [JSON.parse(line)] : []
  }
}

/** Reads an NDJSON response body, calling onLine per decoded object. */
export async function readNDJSON(body: ReadableStream<Uint8Array>, onLine: (v: unknown) => void): Promise<void> {
  const reader = body.getReader()
  const dec = new TextDecoder()
  const p = new NDJSONParser()
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      for (const v of p.push(dec.decode(value, { stream: true }))) onLine(v)
    }
    for (const v of p.flush()) onLine(v)
  } finally {
    reader.releaseLock()
  }
}
