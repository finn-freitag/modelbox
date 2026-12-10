import { describe, expect, it } from 'vitest'
import { formatBytes, formatCount, formatRelative, formatSeconds, parseBytes, percent, slugify } from './format'

describe('formatBytes', () => {
  it('uses binary units', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(1536)).toBe('1.5 KiB')
    expect(formatBytes(6 * 1024 ** 3)).toBe('6 GiB')
    expect(formatBytes(500 * 1024 ** 3)).toBe('500 GiB')
    expect(formatBytes(undefined)).toBe('–')
  })
})

describe('parseBytes', () => {
  it('parses human sizes', () => {
    expect(parseBytes('16G')).toBe(16 * 1024 ** 3)
    expect(parseBytes('1.5 GiB')).toBe(1.5 * 1024 ** 3)
    expect(parseBytes('512m')).toBe(512 * 1024 ** 2)
    expect(parseBytes('1024')).toBe(1024)
    expect(parseBytes('12x')).toBeNull()
    expect(parseBytes('')).toBeNull()
  })
  it('round-trips with formatBytes', () => {
    expect(parseBytes(formatBytes(48 * 1024 ** 3))).toBe(48 * 1024 ** 3)
  })
})

describe('misc', () => {
  it('formatCount', () => {
    expect(formatCount(999)).toBe('999')
    expect(formatCount(1234)).toBe('1.2k')
    expect(formatCount(2_500_000)).toBe('2.5M')
  })
  it('formatRelative', () => {
    const now = Date.parse('2026-01-01T12:00:00Z')
    expect(formatRelative(null, now)).toBe('never')
    expect(formatRelative('2026-01-01T11:57:00Z', now)).toBe('3 minutes ago')
    expect(formatRelative('2026-01-03T12:00:00Z', now)).toBe('in 2 days')
  })
  it('formatSeconds', () => {
    expect(formatSeconds(90)).toBe('1m 30s')
    expect(formatSeconds(7200)).toBe('2h')
    expect(formatSeconds(-1)).toBe('forever')
  })
  it('percent clamps', () => {
    expect(percent(5, 10)).toBe(50)
    expect(percent(20, 10)).toBe(100)
    expect(percent(1, 0)).toBe(0)
  })
  it('slugify', () => {
    expect(slugify('Office Assistant (v2)!')).toBe('office-assistant-v2')
  })
})
