import { useCallback, useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { Brush, Download, Eraser, ImagePlus, Loader2, Square, Trash2, Undo2, X } from 'lucide-react'
import { api, modelPost } from '../api/client'
import { useModels } from '../api/hooks'
import type { ImageJob, ModelDetail } from '../api/types'
import { errorMessage } from '../lib/format'
import { giveImage } from '../lib/handoff'
import { base64ToBlob, IMAGE_MODES, jobText, loadImage, maskBlob, MAX_REFERENCES, MODE_INFO, resultName, SIZES } from '../lib/image'
import type { ImageMode, LoadedImage } from '../lib/image'
import { FilePick } from './FilePick'
import { Field, ProgressBar, Segmented, Switch } from './ui'

type Props = {
  model: ModelDetail
  options: Record<string, unknown>
  invalid: boolean
  mode: ImageMode
  /** Image to start with (a result of this page or of another model). */
  start?: { blob: Blob } | null
  /** Called with a result the user wants to process further with this model. */
  onContinue: (mode: ImageMode, b: Blob) => void
}

interface Result {
  id: string
  url: string
  blob: Blob
  name: string
  title: string
  info: string
  /** Object URL of the input, to compare the result with. */
  before?: string
}

/** Creates or processes images as background jobs. */
export function ImagePane({ model, options, invalid, mode, start, onContinue }: Props) {
  const info = MODE_INFO[mode]
  const create = mode === 'image-gen'
  const edit = mode === 'image-edit'
  const describe = create || edit || mode === 'image-layers'
  const [prompt, setPrompt] = useState('')
  const [size, setSize] = useState('default')
  const [source, setSource] = useState<LoadedImage | null>(null)
  const [refs, setRefs] = useState<LoadedImage[]>([])
  const [painted, setPainted] = useState(false)
  const [keep, setKeep] = useState(true)
  const [job, setJob] = useState<ImageJob | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [results, setResults] = useState<Result[]>([])
  const navigate = useNavigate()
  const mask = useRef<HTMLCanvasElement>(null)
  const running = useRef<string | null>(null)
  const alive = useRef(true)
  const urls = useRef<string[]>([])

  const load = useCallback(async (f: Blob) => {
    setErr('')
    try {
      const img = await loadImage(f)
      urls.current.push(img.url)
      return img
    } catch (e) {
      setErr(errorMessage(e))
      return null
    }
  }, [])

  const pick = useCallback(
    async (f: Blob | null) => {
      const img = f && (await load(f))
      if (!img) return
      setSource(img)
      setPainted(false)
    },
    [load],
  )

  useEffect(() => {
    if (start) void pick(start.blob)
  }, [start, pick])

  useEffect(() => {
    alive.current = true
    const list = urls.current
    return () => {
      alive.current = false
      if (running.current) void api.deleteJob(running.current).catch(() => {})
      list.forEach((u) => URL.revokeObjectURL(u))
    }
  }, [])

  const submit = async (): Promise<ImageJob> => {
    const opts = { ...options }
    if (create) {
      delete opts.strength
      const s = SIZES.find((x) => x.id === size)
      if (s?.width && opts.width === undefined && opts.height === undefined) Object.assign(opts, { width: s.width, height: s.height })
      const res = await modelPost(model.slug, 'images/generate', { prompt: prompt.trim(), options: opts }, undefined, true)
      return (await res.json()) as ImageJob
    }
    const fd = new FormData()
    if (describe && prompt.trim()) fd.append('prompt', prompt.trim())
    for (const img of [source!, ...refs]) fd.append('image', img.blob, 'image')
    if (painted && mask.current) {
      fd.append('mask', await maskBlob(mask.current), 'mask.png')
      fd.append('keep_unmasked', String(keep))
    }
    if (Object.keys(opts).length) fd.append('options', JSON.stringify(opts))
    return (await (await modelPost(model.slug, `images/${info.operation}`, fd, undefined, true)).json()) as ImageJob
  }

  const run = async () => {
    const text = describe ? prompt.trim() : ''
    const before = mode === 'image-upscale' ? source?.url : undefined
    setBusy(true)
    setErr('')
    setJob(null)
    try {
      let j = await submit()
      running.current = j.id
      let misses = 0
      while (j.status === 'queued' || j.status === 'running') {
        if (!alive.current) {
          void api.deleteJob(j.id).catch(() => {}) // left the page while the request was being sent
          return
        }
        setJob(j)
        await new Promise((r) => setTimeout(r, 1000))
        if (running.current !== j.id) return // cancelled
        try {
          j = await api.job(j.id)
          misses = 0
        } catch (e) {
          // A short network problem must not lose a job that took minutes.
          if (running.current !== j.id) return
          if (!(e instanceof TypeError) || ++misses > 30) throw e
        }
      }
      running.current = null
      void api.deleteJob(j.id).catch(() => {})
      if (j.status !== 'done' || !j.result) throw new Error(j.error?.message ?? 'The job was cancelled')
      const r = j.result
      const made = r.images.map((img, i): Result => {
        const blob = base64ToBlob(img.b64_json, img.media_type)
        const url = URL.createObjectURL(blob)
        urls.current.push(url)
        return {
          id: `${j.id}-${i}`,
          url,
          blob,
          name: resultName(model.slug, r.seed, i, img.media_type),
          title: mode === 'image-layers' ? `Layer ${i + 1} of ${r.images.length}${i === 0 ? ' (background)' : ''}` : text || MODE_INFO[mode].label,
          info: [`${r.width} × ${r.height}`, r.seed !== undefined && `seed ${r.seed}`, `${(r.timings.total_ms / 1000).toFixed(1)} s`].filter(Boolean).join(' · '),
          before,
        }
      })
      setResults((old) => [...made, ...old])
    } catch (e) {
      setErr(errorMessage(e))
    } finally {
      running.current = null
      setBusy(false)
      setJob(null)
    }
  }

  const cancel = () => {
    const id = running.current
    running.current = null
    if (id) void api.deleteJob(id).catch((e) => setErr(errorMessage(e)))
  }

  const addRef = async (f: File | null) => {
    const img = f && (await load(f))
    if (img) setRefs((l) => [...l, img].slice(0, MAX_REFERENCES))
  }

  const openIn = (slug: string, m: ImageMode, blob: Blob) => {
    giveImage({ slug, mode: m, blob })
    void navigate(`/models/${encodeURIComponent(slug)}`)
  }

  const ready = (prompt.trim() !== '' || !(create || edit)) && !invalid && (create || source !== null)
  const p = job?.progress
  return (
    <>
      <div className="card stack">
        {!create &&
          (!source ? (
            <FilePick accept="image/png,image/jpeg,image/webp" file={null} onFile={pick} icon={<ImagePlus size={22} aria-hidden />} label={info.pick!} />
          ) : edit ? (
            <MaskEditor key={source.url} image={source} canvasRef={mask} disabled={busy} onPainted={setPainted} onRemove={() => setSource(null)} />
          ) : (
            <>
              <img className="image-source checker" src={source.url} alt="The chosen image" />
              <div className="row gap-xs wrap">
                <span className="muted small">{sizeText(source, mode, options, model)}</span>
                <button type="button" className="btn btn-sm btn-ghost" disabled={busy} onClick={() => setSource(null)}>
                  <Trash2 size={14} /> Remove image
                </button>
              </div>
            </>
          ))}
        {edit && painted && <Switch checked={keep} onChange={setKeep} label="Keep everything outside the marked area exactly as it is" showLabel />}
        {edit && source && (
          <div className="image-refs">
            {refs.map((r, i) => (
              <div key={r.url} className="image-ref">
                <img src={r.url} alt={`Reference ${i + 1}`} />
                <button type="button" className="icon-btn" aria-label={`Remove reference ${i + 1}`} onClick={() => setRefs((l) => l.filter((x) => x !== r))}>
                  <X size={13} />
                </button>
              </div>
            ))}
            {refs.length < MAX_REFERENCES && (
              <label className="btn btn-sm">
                <ImagePlus size={14} /> Add reference image
                <input type="file" accept="image/png,image/jpeg,image/webp" className="sr-only" onChange={(e) => { void addRef(e.target.files?.[0] ?? null); e.target.value = '' }} />
              </label>
            )}
          </div>
        )}
        {describe && (
          <Field label={edit ? 'What should change?' : create ? 'What should the image show?' : 'What does the image show? (optional)'}>
            <textarea
              rows={create || edit ? 3 : 2}
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              placeholder={edit ? 'Replace the plant with a blue vase…' : create ? 'A red fox in a snowy forest at sunrise, photo…' : 'A poster with a title, a person and a mountain in the background…'}
            />
          </Field>
        )}
        <div className="image-run">
          {create && (
            <select aria-label="Image size" value={size} onChange={(e) => setSize(e.target.value)}>
              {SIZES.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.label}
                </option>
              ))}
            </select>
          )}
          <button type="button" className="btn btn-primary" onClick={run} disabled={!ready || busy}>
            {busy && <Loader2 size={14} className="spin" />} {info.button}
          </button>
          {busy && job && (
            <button type="button" className="btn" onClick={cancel}>
              <Square size={13} /> Cancel
            </button>
          )}
        </div>
        {job && (
          <div className="stack image-progress" role="status">
            <span className="muted small">{jobText(job)}</span>
            <ProgressBar value={p?.completed ?? 0} total={p?.total || 1} label="Progress of this step" />
          </div>
        )}
        {err && (
          <div className="alert alert-error" role="alert">
            {err}
          </div>
        )}
      </div>
      {results.map((r) => (
        <figure key={r.id} className="card image-result">
          {r.before ? <Compare before={r.before} after={r.url} /> : <img className="checker" src={r.url} alt={r.title} />}
          <figcaption>
            <p>{r.title}</p>
            <p className="muted small">{r.info}</p>
            <div className="row gap-xs wrap">
              <a className="btn btn-sm" href={r.url} download={r.name}>
                <Download size={14} /> Download
              </a>
              <ContinueWith model={model} onPick={(slug, m) => (slug === model.slug ? onContinue(m, r.blob) : openIn(slug, m, r.blob))} />
            </div>
          </figcaption>
        </figure>
      ))}
    </>
  )
}

/** Size of the chosen image, and of the result when it gets larger. */
function sizeText(img: LoadedImage, mode: ImageMode, options: Record<string, unknown>, model: ModelDetail): string {
  const size = (f: number) => `${img.width * f} × ${img.height * f}`
  const p = model.options_schema.properties?.scale
  const scale = Number(options.scale ?? p?.default ?? p?.const)
  return mode === 'image-upscale' && scale > 1 ? `${size(1)} → ${size(scale)}` : size(1)
}

/** Menu of everything that can be done next with a result, here or in another model. */
function ContinueWith({ model, onPick }: { model: ModelDetail; onPick: (slug: string, mode: ImageMode) => void }) {
  const models = useModels()
  const list = (models.data ?? [])
    .filter((m) => m.ready || m.slug === model.slug)
    .sort((a, b) => Number(b.slug === model.slug) - Number(a.slug === model.slug))
    .flatMap((m) => IMAGE_MODES.filter((c) => MODE_INFO[c].next && m.capabilities.includes(c)).map((c) => ({ m, c })))
  if (list.length === 0) return null
  return (
    <select
      className="image-next"
      aria-label="Continue with this image"
      value=""
      onChange={(e) => {
        const { m, c } = list[Number(e.target.value)]
        onPick(m.slug, c)
      }}
    >
      <option value="" disabled>
        Continue with this image…
      </option>
      {list.map(({ m, c }, i) => (
        <option key={`${m.slug} ${c}`} value={i}>
          {MODE_INFO[c].next} · {m.name}
        </option>
      ))}
    </select>
  )
}

/** Before and after on top of each other, divided by a slider. */
function Compare({ before, after }: { before: string; after: string }) {
  const [pos, setPos] = useState(50)
  return (
    <div className="image-compare">
      <div className="mask-stage checker">
        <img src={after} alt="Result" style={{ clipPath: `inset(0 0 0 ${pos}%)` }} />
        <img className="image-before" src={before} alt="Before" style={{ clipPath: `inset(0 ${100 - pos}% 0 0)` }} />
        <span className="image-divider" style={{ left: `${pos}%` }} />
      </div>
      <label className="image-slider">
        <span className="muted small">Before</span>
        <input type="range" min={0} max={100} value={pos} aria-label="Share of the image that shows the original" onChange={(e) => setPos(Number(e.target.value))} />
        <span className="muted small">After</span>
      </label>
    </div>
  )
}

/** Shows the image; painting on it marks the area to redraw. */
function MaskEditor({
  image,
  canvasRef,
  disabled,
  onPainted,
  onRemove,
}: {
  image: LoadedImage
  canvasRef: React.RefObject<HTMLCanvasElement | null>
  disabled: boolean
  onPainted: (painted: boolean) => void
  onRemove: () => void
}) {
  const [tool, setTool] = useState<'brush' | 'eraser'>('brush')
  const [width, setWidth] = useState(8) // percent of the longer side
  const [strokes, setStrokes] = useState<Stroke[]>([])
  const current = useRef<Stroke | null>(null)

  // The canvas has the size of the image; strokes are kept to undo them.
  useEffect(() => {
    const c = canvasRef.current
    const ctx = c?.getContext('2d')
    if (!c || !ctx) return
    ctx.clearRect(0, 0, c.width, c.height)
    strokes.forEach((s) => drawStroke(ctx, s, 0))
    onPainted(strokes.length > 0 && hasPaint(ctx, c))
  }, [strokes, canvasRef, onPainted])

  const point = (e: React.PointerEvent<HTMLCanvasElement>): [number, number] => {
    const c = e.currentTarget
    const r = c.getBoundingClientRect()
    return [((e.clientX - r.left) / r.width) * c.width, ((e.clientY - r.top) / r.height) * c.height]
  }
  const down = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (disabled || e.button !== 0) return
    e.currentTarget.setPointerCapture(e.pointerId)
    const s: Stroke = { erase: tool === 'eraser', width: (Math.max(image.width, image.height) * width) / 100, points: [point(e)] }
    current.current = s
    drawStroke(e.currentTarget.getContext('2d')!, s, 0)
  }
  const move = (e: React.PointerEvent<HTMLCanvasElement>) => {
    const s = current.current
    if (!s) return
    s.points.push(point(e))
    drawStroke(e.currentTarget.getContext('2d')!, s, s.points.length - 2)
  }
  const up = () => {
    const s = current.current
    current.current = null
    if (s) setStrokes((l) => [...l, s])
  }

  return (
    <div className="stack">
      <div className="mask-tools">
        <Segmented<'brush' | 'eraser'>
          label="Tool"
          value={tool}
          onChange={setTool}
          options={[
            { id: 'brush', label: <><Brush size={14} aria-hidden /> Mark</> },
            { id: 'eraser', label: <><Eraser size={14} aria-hidden /> Erase</> },
          ]}
        />
        <label className="mask-size">
          <span className="muted small">Brush size</span>
          <input type="range" min={1} max={30} value={width} onChange={(e) => setWidth(Number(e.target.value))} />
        </label>
        <button type="button" className="btn btn-sm btn-ghost" disabled={disabled || strokes.length === 0} onClick={() => setStrokes((l) => l.slice(0, -1))}>
          <Undo2 size={14} /> Undo
        </button>
        <button type="button" className="btn btn-sm btn-ghost" disabled={disabled} onClick={onRemove}>
          <Trash2 size={14} /> Remove image
        </button>
      </div>
      <div className="mask-stage">
        <img src={image.url} alt="Image to change" />
        <canvas
          ref={canvasRef}
          width={image.width}
          height={image.height}
          aria-label="Paint over the area to change"
          onPointerDown={down}
          onPointerMove={move}
          onPointerUp={up}
          onPointerCancel={up}
        />
      </div>
      <p className="muted small">Paint over the part that should change, or leave the image unmarked to change all of it.</p>
    </div>
  )
}

interface Stroke {
  erase: boolean
  width: number
  points: [number, number][]
}

/** Draws a stroke from point `from` on. */
function drawStroke(ctx: CanvasRenderingContext2D, s: Stroke, from: number) {
  ctx.globalCompositeOperation = s.erase ? 'destination-out' : 'source-over'
  ctx.strokeStyle = ctx.fillStyle = '#e5484d'
  ctx.lineWidth = s.width
  ctx.lineCap = ctx.lineJoin = 'round'
  ctx.beginPath()
  const [x, y] = s.points[from]
  if (s.points.length === 1) {
    ctx.arc(x, y, s.width / 2, 0, 2 * Math.PI)
    ctx.fill()
  } else {
    ctx.moveTo(x, y)
    for (const p of s.points.slice(from + 1)) ctx.lineTo(p[0], p[1])
    ctx.stroke()
  }
}

function hasPaint(ctx: CanvasRenderingContext2D, c: HTMLCanvasElement): boolean {
  const d = ctx.getImageData(0, 0, c.width, c.height).data
  for (let i = 3; i < d.length; i += 4) if (d[i] > 127) return true
  return false
}
