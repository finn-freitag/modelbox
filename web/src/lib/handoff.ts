// Carries an image from the playground of one model to that of another.
import type { Capability } from '../api/types'

export interface Handoff {
  slug: string
  mode: Capability
  blob: Blob
}

let next: Handoff | null = null

export function giveImage(h: Handoff) {
  next = h
}

/** The image meant for a model, if there is one. */
export const imageFor = (slug: string): Handoff | null => (next?.slug === slug ? next : null)

export function clearImage() {
  next = null
}
