import { useCallback, useEffect, useRef, useState } from 'react'
import { Brush, Download, Eraser, ImagePlus, Loader2, Pencil, Square, Trash2, Undo2, X } from 'lucide-react'
import { api, modelPost } from '../api/client'
import type { ImageJob, ModelDetail } from '../api/types'
import { errorMessage } from '../lib/format'
import { base64ToBlob, jobText, loadImage, maskBlob, MAX_REFERENCES, resultName, SIZES } from '../lib/image'
import type { LoadedImage } from '../lib/image'
import { FilePick } from './FilePick'
import { Field, ProgressBar, Segmented, Switch } from './ui'

type Props = {
  model: ModelDetail
  options: Record<string, unknown>
  invalid: boolean
  /** Edit shows the input image, mask and references; otherwise an image is made from text. */
  edit: boolean
  /** Image to start editing with (a result of this page). */
  start?: { blob: Blob } | null
  /** Called with a result the user wants to change further. */
  onEdit?: (b: Blob) => void
}

interface Result {
  id: string
  url: string
  blob: Blob
  name: string
  prompt: string
  info: string
}

/** Generates or edits images as background jobs. */
export function ImagePane({ model, options, invalid, edit, start, onEdit }: Props) {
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
    if (!edit) {
      delete opts.strength
      const s = SIZES.find((x) => x.id === size)
      if (s?.width && opts.width === undefined && opts.height === undefined) Object.assign(opts, { width: s.width, height: s.height })
      const res = await modelPost(model.slug, 'images/generate', { prompt: prompt.trim(), options: opts }, undefined, true)
      return (await res.json()) as ImageJob
    }
    const fd = new FormData()
    fd.append('prompt', prompt.trim())
    for (const img of [source!, ...refs]) fd.append('image', img.blob, 'image')
    if (painted && mask.current) {
      fd.append('mask', await maskBlob(mask.current), 'mask.png')
      fd.append('keep_unmasked', String(keep))
    }
    if (Object.keys(opts).length) fd.append('options', JSON.stringify(opts))
    return (await (await modelPost(model.slug, 'images/edit', fd, undefined, true)).json()) as ImageJob
  }

  const run = async () => {
    const text = prompt.trim()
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
          prompt: text,
          info: `${r.width} × ${r.height} · seed ${r.seed} · ${(r.timings.total_ms / 1000).toFixed(1)} s`,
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

  const ready = prompt.trim() !== '' && !invalid && (!edit || source !== null)
  const p = job?.progress
  return (
    <>
      <div className="card stack">
        {edit &&
          (source ? (
            <MaskEditor key={source.url} image={source} canvasRef={mask} disabled={busy} onPainted={setPainted} onRemove={() => setSource(null)} />
          ) : (
            <FilePick accept="image/png,image/jpeg,image/webp" file={null} onFile={pick} icon={<ImagePlus size={22} aria-hidden />} label="Choose the image to change" />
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
        <Field label={edit ? 'What should change?' : 'What should the image show?'}>
          <textarea
            rows={3}
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder={edit ? 'Replace the plant with a blue vase…' : 'A red fox in a snowy forest at sunrise, photo…'}
          />
        </Field>
        <div className="image-run">
          {!edit && (
            <select aria-label="Image size" value={size} onChange={(e) => setSize(e.target.value)}>
              {SIZES.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.label}
                </option>
              ))}
            </select>
          )}
          <button type="button" className="btn btn-primary" onClick={run} disabled={!ready || busy}>
            {busy && <Loader2 size={14} className="spin" />} {edit ? 'Change image' : 'Create image'}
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
          <img src={r.url} alt={r.prompt} />
          <figcaption>
            <p>{r.prompt}</p>
            <p className="muted small">{r.info}</p>
            <div className="row gap-xs">
              <a className="btn btn-sm" href={r.url} download={r.name}>
                <Download size={14} /> Download
              </a>
              {onEdit && (
                <button type="button" className="btn btn-sm" onClick={() => onEdit(r.blob)}>
                  <Pencil size={14} /> Edit this image
                </button>
              )}
            </div>
          </figcaption>
        </figure>
      ))}
    </>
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
