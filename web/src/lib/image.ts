// Helpers of the image playground (the pure ones are unit tested).
import type { ImageJob } from '../api/types'

/** Limits of the API: decoded size and upload size of one image. */
export const MAX_PIXELS = 16_000_000
export const MAX_IMAGE_BYTES = 10 * 1024 * 1024
/** One image to change and up to three references. */
export const MAX_REFERENCES = 3

export const SIZES: { id: string; label: string; width?: number; height?: number }[] = [
  { id: 'default', label: 'Default size' },
  { id: '1:1', label: 'Square (1024 × 1024)', width: 1024, height: 1024 },
  { id: '4:3', label: 'Landscape (1152 × 864)', width: 1152, height: 864 },
  { id: '3:4', label: 'Portrait (864 × 1152)', width: 864, height: 1152 },
  { id: '16:9', label: 'Wide (1344 × 768)', width: 1344, height: 768 },
  { id: '9:16', label: 'Tall (768 × 1344)', width: 768, height: 1344 },
  { id: 'small', label: 'Small (512 × 512, fast)', width: 512, height: 512 },
]

/** Scales a size down so that it has at most max pixels. */
export function shrink(w: number, h: number, max = MAX_PIXELS): { w: number; h: number } {
  const f = Math.min(1, Math.sqrt(max / (w * h)))
  return { w: Math.max(1, Math.floor(w * f)), h: Math.max(1, Math.floor(h * f)) }
}

const STAGES: Record<string, string> = {
  loading: 'Loading the model',
  conditioning: 'Reading the prompt',
  text_encode: 'Reading the prompt',
  vae_encode: 'Reading the image',
  sampling: 'Drawing',
  vae_decode: 'Finishing',
}

/** What a job is doing, for the progress line. */
export function jobText(j: Pick<ImageJob, 'status' | 'progress'>): string {
  if (j.status === 'queued') return 'Waiting for a free node…'
  const p = j.progress
  if (!p?.stage) return 'Starting…'
  const name = STAGES[p.stage] ?? p.stage.charAt(0).toUpperCase() + p.stage.slice(1).replaceAll('_', ' ')
  const steps = p.stage === 'sampling' && p.total ? ` (step ${p.completed ?? 0} of ${p.total})` : ''
  return `${name}${steps}…`
}

/** File name for a downloaded result. */
export function resultName(slug: string, seed: number, i: number, mediaType: string): string {
  const ext = mediaType === 'image/jpeg' ? 'jpg' : (mediaType.split('/')[1] ?? 'png')
  return `${slug}-${seed}${i > 0 ? `-${i + 1}` : ''}.${ext}`
}

const toBlob = (c: HTMLCanvasElement, type: string, quality?: number) =>
  new Promise<Blob>((resolve, reject) => c.toBlob((b) => (b ? resolve(b) : reject(new Error('The image could not be converted'))), type, quality))

export interface LoadedImage {
  blob: Blob
  url: string
  width: number
  height: number
}

/**
 * Reads an image file as the API needs it: upright (camera orientation is
 * applied here, the API ignores it) and within the limits. The caller must
 * revoke url.
 */
export async function loadImage(file: Blob): Promise<LoadedImage> {
  let bmp: ImageBitmap
  try {
    bmp = await createImageBitmap(file)
  } catch {
    throw new Error('This file is not an image the browser can read')
  }
  const { w, h } = shrink(bmp.width, bmp.height)
  const c = document.createElement('canvas')
  c.width = w
  c.height = h
  c.getContext('2d')!.drawImage(bmp, 0, 0, w, h)
  bmp.close()
  let blob = await toBlob(c, file.type === 'image/png' ? 'image/png' : 'image/jpeg', 0.95)
  if (blob.size > MAX_IMAGE_BYTES) blob = await toBlob(c, 'image/jpeg', 0.9)
  return { blob, url: URL.createObjectURL(blob), width: w, height: h }
}

/** Turns the painted canvas into a mask: painted = white (redraw), the rest black. */
export async function maskBlob(painted: HTMLCanvasElement): Promise<Blob> {
  const c = document.createElement('canvas')
  c.width = painted.width
  c.height = painted.height
  const ctx = c.getContext('2d')!
  ctx.drawImage(painted, 0, 0)
  const img = ctx.getImageData(0, 0, c.width, c.height)
  for (let i = 0; i < img.data.length; i += 4) {
    const v = img.data[i + 3] > 127 ? 255 : 0
    img.data[i] = img.data[i + 1] = img.data[i + 2] = v
    img.data[i + 3] = 255
  }
  ctx.putImageData(img, 0, 0)
  return toBlob(c, 'image/png')
}

export function base64ToBlob(b64: string, type: string): Blob {
  const s = atob(b64)
  const b = new Uint8Array(s.length)
  for (let i = 0; i < s.length; i++) b[i] = s.charCodeAt(i)
  return new Blob([b], { type })
}
