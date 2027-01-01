import { describe, expect, it } from 'vitest'
import { jobText, MAX_PIXELS, resultName, shrink, SIZES } from './image'

describe('image helpers', () => {
  it('shrinks only images above the pixel limit and keeps the proportions', () => {
    expect(shrink(4000, 3000)).toEqual({ w: 4000, h: 3000 })
    const { w, h } = shrink(8000, 6000)
    expect(w * h).toBeLessThanOrEqual(MAX_PIXELS)
    expect(w / h).toBeCloseTo(4 / 3, 2)
  })
  it('offers sizes the models support (multiples of 16)', () => {
    for (const s of SIZES) expect([(s.width ?? 0) % 16, (s.height ?? 0) % 16]).toEqual([0, 0])
  })
  it('describes what a job is doing', () => {
    expect(jobText({ status: 'queued' })).toMatch(/Waiting/)
    expect(jobText({ status: 'running' })).toBe('Starting…')
    expect(jobText({ status: 'running', progress: { stage: 'sampling', completed: 2, total: 4 } })).toBe('Drawing (step 2 of 4)…')
    expect(jobText({ status: 'running', progress: { stage: 'tiling', completed: 3, total: 9 } })).toBe('Working on the image (part 3 of 9)…')
    expect(jobText({ status: 'running', progress: { stage: 'new_stage' } })).toBe('New stage…')
  })
  it('names downloads', () => {
    expect(resultName('flux', 7, 0, 'image/png')).toBe('flux-7.png')
    expect(resultName('flux', 7, 1, 'image/jpeg')).toBe('flux-7-2.jpg')
    expect(resultName('isnet', undefined, 0, 'image/png')).toBe('isnet.png')
  })
})
