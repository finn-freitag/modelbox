import { useEffect, useMemo, useRef, useState } from 'react'
import { FileAudio, ImagePlus, Loader2, Paperclip, RotateCcw, Send, Square, X } from 'lucide-react'
import { modelPost } from '../api/client'
import type { ModelDetail, NativeChatChunk, NativeEmbedResponse, NativeMessage, NativeOCRResponse, Timings, TranscriptionResponse, Usage } from '../api/types'
import { buildOptions, describeSchema } from '../lib/schemaForm'
import type { RawValue } from '../lib/schemaForm'
import { readNDJSON } from '../lib/sse'
import { cosine, fileToBase64 } from '../lib/vector'
import { errorMessage } from '../lib/format'
import { clearImage, imageFor } from '../lib/handoff'
import { IMAGE_MODES, MODE_INFO } from '../lib/image'
import type { ImageMode } from '../lib/image'
import { FilePick } from './FilePick'
import { ImagePane } from './ImagePane'
import { OptionsForm } from './OptionsForm'
import { Badge, CopyButton, Field, Segmented } from './ui'
import { useToast } from './toast'

type Mode = 'chat' | 'embed' | 'ocr' | 'stt' | ImageMode

export function Playground({ model }: { model: ModelDetail }) {
  const caps = model.capabilities
  const modes = useMemo(() => {
    const m: { id: Mode; label: string }[] = []
    if (caps.includes('chat') || caps.includes('completion')) m.push({ id: 'chat', label: 'Chat' })
    if (caps.includes('ocr')) m.push({ id: 'ocr', label: 'OCR' })
    if (caps.includes('embeddings')) m.push({ id: 'embed', label: 'Embeddings' })
    if (caps.includes('stt')) m.push({ id: 'stt', label: 'Transcription' })
    for (const c of IMAGE_MODES) if (caps.includes(c)) m.push({ id: c, label: MODE_INFO[c].label })
    return m
  }, [caps])
  // An image from another model's playground opens the mode it was sent to.
  const [input, setInput] = useState<{ mode: Mode; blob: Blob } | null>(() => imageFor(model.slug) as { mode: Mode; blob: Blob } | null)
  useEffect(clearImage, [])
  const [mode, setMode] = useState<Mode>(input?.mode ?? modes[0]?.id ?? 'chat')
  // strength only exists for edits; the API rejects it otherwise.
  const fields = useMemo(() => describeSchema(model.options_schema).filter((f) => mode !== 'image-gen' || f.name !== 'strength'), [model.options_schema, mode])
  const [raw, setRaw] = useState<Record<string, RawValue>>({})
  const { options, errors } = buildOptions(fields, raw)
  const continueWith = (m: ImageMode, blob: Blob) => {
    setInput({ mode: m, blob })
    setMode(m)
    window.scrollTo({ top: 0 })
  }
  const invalid = Object.keys(errors).length > 0

  if (modes.length === 0) return <p className="muted">This model has no capability that the playground supports.</p>

  return (
    <div className="playground">
      <div className="playground-main">
        {!model.ready && (
          <div className="alert alert-warn">The model is not ready ({model.phase}). Requests will fail until it is.</div>
        )}
        {modes.length > 1 && <Segmented label="Playground mode" options={modes} value={mode} onChange={setMode} />}
        {mode === 'chat' && <ChatPane model={model} options={options} invalid={invalid} />}
        {mode === 'embed' && <EmbedPane model={model} options={options} invalid={invalid} />}
        {mode === 'ocr' && <OcrPane model={model} options={options} invalid={invalid} />}
        {mode === 'stt' && <SttPane model={model} options={options} invalid={invalid} />}
        {/* All stay mounted, so that switching does not lose images or cancel a job. */}
        {IMAGE_MODES.filter((c) => caps.includes(c)).map((c) => (
          <div key={c} className="image-pane" hidden={mode !== c}>
            <ImagePane model={model} options={options} invalid={invalid} mode={c} start={input?.mode === c ? input : null} onContinue={continueWith} />
          </div>
        ))}
      </div>
      <aside className="playground-side card" aria-label="Request options">
        <div className="between">
          <h2>Options</h2>
          {Object.keys(raw).some((k) => raw[k] !== undefined) && (
            <button type="button" className="btn btn-sm btn-ghost" onClick={() => setRaw({})}>
              <RotateCcw size={13} /> Reset
            </button>
          )}
        </div>
        <p className="muted small">Empty fields use the deployment defaults (shown as placeholders).</p>
        <OptionsForm fields={fields} values={raw} onChange={setRaw} compact />
      </aside>
    </div>
  )
}

type PaneProps = { model: ModelDetail; options: Record<string, unknown>; invalid: boolean }

function Stats({ usage, timings }: { usage?: Usage; timings?: Timings }) {
  if (!usage && !timings) return null
  const tps = usage?.completion_tokens && timings?.eval_ms ? (usage.completion_tokens / (timings.eval_ms / 1000)).toFixed(1) : null
  return (
    <div className="stats muted small">
      {usage?.prompt_tokens !== undefined && <span>{usage.prompt_tokens} prompt tokens</span>}
      {usage?.completion_tokens !== undefined && <span>{usage.completion_tokens} completion tokens</span>}
      {timings?.total_ms !== undefined && <span>{(timings.total_ms / 1000).toFixed(2)} s</span>}
      {tps && <span>{tps} tok/s</span>}
    </div>
  )
}

type ChatMsg = NativeMessage & { files?: string[]; error?: string }

function ChatPane({ model, options, invalid }: PaneProps) {
  const toast = useToast()
  const vision = model.capabilities.includes('vision')
  const [system, setSystem] = useState('')
  const [input, setInput] = useState('')
  const [msgs, setMsgs] = useState<ChatMsg[]>([])
  const [images, setImages] = useState<{ name: string; b64: string }[]>([])
  const [busy, setBusy] = useState(false)
  const [stats, setStats] = useState<{ usage?: Usage; timings?: Timings }>({})
  const abort = useRef<AbortController | null>(null)
  const logRef = useRef<HTMLDivElement>(null)
  const fileRef = useRef<HTMLInputElement>(null)

  const scroll = () => requestAnimationFrame(() => logRef.current?.scrollTo({ top: logRef.current.scrollHeight }))

  const send = async () => {
    const text = input.trim()
    if (!text || busy) return
    const user: ChatMsg = { role: 'user', content: text, images: images.map((i) => i.b64), files: images.map((i) => i.name) }
    const history = [...msgs.filter((m) => !m.error), user]
    setMsgs([...history, { role: 'assistant', content: '' }])
    setInput('')
    setImages([])
    setBusy(true)
    setStats({})
    scroll()
    const ac = new AbortController()
    abort.current = ac
    const payload = {
      messages: [
        ...(system.trim() ? [{ role: 'system', content: system.trim() }] : []),
        ...history.map(({ role, content, images }) => ({ role, content, ...(images?.length ? { images } : {}) })),
      ],
      options,
      stream: true,
    }
    const patchLast = (fn: (m: ChatMsg) => ChatMsg) => setMsgs((all) => [...all.slice(0, -1), fn(all[all.length - 1])])
    try {
      const res = await modelPost(model.slug, 'chat', payload, ac.signal)
      if (!res.body) throw new Error('empty response')
      await readNDJSON(res.body, (v) => {
        const c = v as NativeChatChunk
        if (c.error) {
          patchLast((m) => ({ ...m, error: c.error }))
          return
        }
        if (c.message?.content || c.message?.thinking)
          patchLast((m) => ({ ...m, content: (m.content ?? '') + (c.message?.content ?? ''), thinking: (m.thinking ?? '') + (c.message?.thinking ?? '') }))
        if (c.done) setStats({ usage: c.usage, timings: c.timings })
        scroll()
      })
    } catch (e) {
      if (ac.signal.aborted) patchLast((m) => ({ ...m, content: (m.content ?? '') + ' [stopped]' }))
      else {
        patchLast((m) => ({ ...m, error: errorMessage(e) }))
        toast(errorMessage(e), 'error')
      }
    } finally {
      setBusy(false)
      abort.current = null
    }
  }

  return (
    <div className="chat card">
      <details className="system-prompt">
        <summary>System prompt {system && <Badge tone="accent">set</Badge>}</summary>
        <textarea rows={3} value={system} onChange={(e) => setSystem(e.target.value)} placeholder="You are a helpful assistant for our office." aria-label="System prompt" />
      </details>
      <div className="chat-log" ref={logRef} aria-live="polite">
        {msgs.length === 0 && <p className="muted center chat-empty">Send a message to try {model.name}.</p>}
        {msgs.map((m, i) => (
          <div key={i} className={`msg msg-${m.role}`}>
            <div className="msg-role">{m.role === 'user' ? 'You' : model.slug}</div>
            {m.thinking && (
              <details className="thinking">
                <summary>Thinking</summary>
                <p>{m.thinking}</p>
              </details>
            )}
            <div className="msg-body">
              {m.content || (busy && i === msgs.length - 1 && !m.error ? <Loader2 size={14} className="spin" aria-label="Generating" /> : null)}
            </div>
            {m.files && m.files.length > 0 && (
              <div className="msg-files muted small">
                <Paperclip size={12} aria-hidden /> {m.files.join(', ')}
              </div>
            )}
            {m.error && (
              <div className="field-error" role="alert">
                {m.error}
              </div>
            )}
            {m.role === 'assistant' && m.content && !busy && <CopyButton value={m.content} label="Copy reply" />}
          </div>
        ))}
      </div>
      <Stats {...stats} />
      <form
        className="chat-input"
        onSubmit={(e) => {
          e.preventDefault()
          send()
        }}
      >
        {images.length > 0 && (
          <div className="chips">
            {images.map((im, i) => (
              <span key={i} className="chip chip-on">
                <ImagePlus size={12} aria-hidden /> {im.name}
                <button type="button" className="chip-x" aria-label={`Remove ${im.name}`} onClick={() => setImages(images.filter((_, j) => j !== i))}>
                  <X size={12} />
                </button>
              </span>
            ))}
          </div>
        )}
        <div className="chat-input-row">
          <textarea
            rows={2}
            value={input}
            placeholder="Message (Enter to send, Shift+Enter for a new line)"
            aria-label="Message"
            onChange={(e) => setInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault()
                send()
              }
            }}
          />
          <div className="chat-actions">
            {vision && (
              <>
                <input
                  ref={fileRef}
                  type="file"
                  accept="image/png,image/jpeg,image/webp,image/gif"
                  multiple
                  hidden
                  onChange={async (e) => {
                    const files = Array.from(e.target.files ?? [])
                    const loaded = await Promise.all(files.map(async (f) => ({ name: f.name, b64: await fileToBase64(f) })))
                    setImages((cur) => [...cur, ...loaded])
                    e.target.value = ''
                  }}
                />
                <button type="button" className="icon-btn" aria-label="Attach image" title="Attach image" onClick={() => fileRef.current?.click()}>
                  <ImagePlus size={18} />
                </button>
              </>
            )}
            {msgs.length > 0 && !busy && (
              <button type="button" className="icon-btn" aria-label="Clear conversation" title="Clear conversation" onClick={() => setMsgs([])}>
                <RotateCcw size={18} />
              </button>
            )}
            {busy ? (
              <button type="button" className="btn btn-danger" onClick={() => abort.current?.abort()}>
                <Square size={14} /> Stop
              </button>
            ) : (
              <button type="submit" className="btn btn-primary" disabled={!input.trim() || invalid}>
                <Send size={14} /> Send
              </button>
            )}
          </div>
        </div>
        {invalid && <span className="field-error">Fix the invalid options first.</span>}
      </form>
    </div>
  )
}

function EmbedPane({ model, options, invalid }: PaneProps) {
  const [text, setText] = useState('The invoice is due at the end of the month.\nPayment must be made within 30 days.\nThe cat sleeps on the sofa.')
  const [busy, setBusy] = useState(false)
  const [res, setRes] = useState<{ r: NativeEmbedResponse; inputs: string[]; ms: number } | null>(null)
  const [err, setErr] = useState('')
  const run = async () => {
    const inputs = text.split('\n').map((s) => s.trim()).filter(Boolean)
    if (!inputs.length) return
    setBusy(true)
    setErr('')
    const t0 = performance.now()
    try {
      const r = (await (await modelPost(model.slug, 'embed', { input: inputs, options })).json()) as NativeEmbedResponse
      setRes({ r, inputs, ms: performance.now() - t0 })
    } catch (e) {
      setErr(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="card stack">
      <Field label="Texts (one per line)" hint="Embeds every line and compares them pairwise with cosine similarity.">
        <textarea rows={5} value={text} onChange={(e) => setText(e.target.value)} />
      </Field>
      <div>
        <button className="btn btn-primary" onClick={run} disabled={busy || invalid}>
          {busy && <Loader2 size={14} className="spin" />} Embed
        </button>
      </div>
      {err && (
        <div className="alert alert-error" role="alert">
          {err}
        </div>
      )}
      {res && (
        <div className="stack-sm">
          <div className="stats muted small">
            <span>{res.r.dimensions} dimensions</span>
            <span>{res.r.embeddings.length} vectors</span>
            {res.r.usage?.prompt_tokens !== undefined && <span>{res.r.usage.prompt_tokens} tokens</span>}
            <span>{Math.round(res.ms)} ms</span>
          </div>
          {res.inputs.length > 1 && (
            <div className="table-wrap">
              <table className="table table-compact sim-table">
                <caption className="sr-only">Cosine similarity between inputs</caption>
                <thead>
                  <tr>
                    <th scope="col">Similarity</th>
                    {res.inputs.map((_, i) => (
                      <th key={i} scope="col">
                        #{i + 1}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {res.inputs.map((s, i) => (
                    <tr key={i}>
                      <th scope="row" className="truncate sim-label" title={s}>
                        #{i + 1} {s}
                      </th>
                      {res.inputs.map((_, j) => {
                        const v = cosine(res.r.embeddings[i], res.r.embeddings[j])
                        return (
                          <td key={j} className={`num sim sim-${Math.max(0, Math.min(9, Math.floor(v * 10)))}`}>
                            {v.toFixed(3)}
                          </td>
                        )
                      })}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <code className="vector-preview">
            [{res.r.embeddings[0].slice(0, 8).map((x) => x.toFixed(4)).join(', ')}, …]
          </code>
        </div>
      )}
    </div>
  )
}

function OcrPane({ model, options, invalid }: PaneProps) {
  const [file, setFile] = useState<File | null>(null)
  const [prompt, setPrompt] = useState('')
  const [busy, setBusy] = useState(false)
  const [res, setRes] = useState<NativeOCRResponse | null>(null)
  const [err, setErr] = useState('')
  const fixed = !!model.system_prompt
  const run = async () => {
    if (!file) return
    setBusy(true)
    setErr('')
    setRes(null)
    try {
      const fd = new FormData()
      fd.append('file', file)
      if (!fixed && prompt.trim()) fd.append('prompt', prompt.trim())
      if (Object.keys(options).length) fd.append('options', JSON.stringify(options))
      setRes((await (await modelPost(model.slug, 'ocr', fd)).json()) as NativeOCRResponse)
    } catch (e) {
      setErr(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="card stack">
      <FilePick accept="image/png,image/jpeg,image/webp,image/gif" file={file} onFile={setFile} icon={<ImagePlus size={22} aria-hidden />} label="Choose image" />
      <p className="muted small">PNG, JPEG, WebP or GIF. For PDFs, export the page as an image first.</p>
      {fixed ? (
        <p className="muted small">This model uses a fixed OCR prompt.</p>
      ) : (
        <Field label="Prompt (optional)">
          <input value={prompt} onChange={(e) => setPrompt(e.target.value)} placeholder="Extract all text from this image. Return it as Markdown…" />
        </Field>
      )}
      <div>
        <button className="btn btn-primary" onClick={run} disabled={!file || busy || invalid}>
          {busy && <Loader2 size={14} className="spin" />} Recognize text
        </button>
      </div>
      {err && (
        <div className="alert alert-error" role="alert">
          {err}
        </div>
      )}
      {res && (
        <div className="result">
          <div className="between">
            <h3>Result</h3>
            <CopyButton value={res.text} label="Copy text" text="Copy" />
          </div>
          <pre className="result-text">{res.text}</pre>
          <Stats usage={res.usage} timings={res.timings} />
        </div>
      )}
    </div>
  )
}

function SttPane({ model, options, invalid }: PaneProps) {
  const [file, setFile] = useState<File | null>(null)
  const [busy, setBusy] = useState(false)
  const [text, setText] = useState<string | null>(null)
  const [meta, setMeta] = useState<TranscriptionResponse | null>(null)
  const [err, setErr] = useState('')
  const run = async () => {
    if (!file) return
    setBusy(true)
    setErr('')
    setText(null)
    try {
      const fd = new FormData()
      fd.append('file', file)
      if (Object.keys(options).length) fd.append('options', JSON.stringify(options))
      const res = await modelPost(model.slug, 'transcribe', fd)
      if ((res.headers.get('Content-Type') ?? '').includes('json')) {
        const j = (await res.json()) as TranscriptionResponse
        setMeta(j)
        setText(j.text)
      } else {
        setMeta(null)
        setText(await res.text())
      }
    } catch (e) {
      setErr(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="card stack">
      <FilePick accept="audio/*,video/webm,.m4a,.flac,.ogg,.opus" file={file} onFile={setFile} icon={<FileAudio size={22} aria-hidden />} label="Choose audio" />
      <p className="muted small">wav, mp3, m4a, ogg, flac or webm. Language, translation and output format are in the options panel.</p>
      <div>
        <button className="btn btn-primary" onClick={run} disabled={!file || busy || invalid}>
          {busy && <Loader2 size={14} className="spin" />} Transcribe
        </button>
      </div>
      {err && (
        <div className="alert alert-error" role="alert">
          {err}
        </div>
      )}
      {text !== null && (
        <div className="result">
          <div className="between">
            <h3>Transcript</h3>
            <CopyButton value={text} label="Copy transcript" text="Copy" />
          </div>
          <pre className="result-text">{text}</pre>
          {meta && (
            <div className="stats muted small">
              {meta.language && <span>language: {meta.language}</span>}
              {meta.duration !== undefined && <span>{meta.duration.toFixed(1)} s audio</span>}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
