import { describe, expect, test } from 'vitest'
import {
  formatBytes,
  formatCount,
  formatDay,
  formatDuration,
  formatPercent,
  formatSecond,
  formatSpeed,
  formatTime,
  plural,
  unknown,
} from './format'

test.each([
  [0, '0 B'],
  [999, '999 B'],
  [1000, '1.00 kB'],
  [1240, '1.24 kB'],
  [12_400, '12.4 kB'],
  [99_960, '100 kB'],
  [999_499, '999 kB'],
  [999_500, '1.00 MB'],
  [81_300_000, '81.3 MB'],
  [1536 * 2 ** 20, '1.61 GB'],
  [5_000_000_000_000, '5.00 TB'],
])('%d bytes are %s', (bytes, text) => {
  expect(formatBytes(bytes)).toBe(text)
})

test('an unknown value is never shown as zero', () => {
  expect(formatBytes(null)).toBe(unknown)
  expect(formatTime(null)).toBe(unknown)
  expect(formatTime('nonsense')).toBe(unknown)
  expect([formatSecond(null), formatSecond('nonsense')]).toEqual([unknown, unknown])
  expect(formatDay('nonsense')).toBe(unknown)
})

test.each([
  [0, '0 s'],
  [45, '45 s'],
  [90, '2 min'],
  [3600, '1 h'],
  [11_100, '3 h 5 min'],
  [187_200, '2 d 4 h'],
])('%d seconds are %s', (seconds, text) => {
  expect(formatDuration(seconds)).toBe(text)
})

describe('formatPercent', () => {
  test('does not round up to done', () => {
    expect(formatPercent(0.999_99)).toBe('99%')
    expect(formatPercent(1)).toBe('100%')
    expect(formatPercent(0)).toBe('0%')
  })
})

test('counts, plurals, speeds and times', () => {
  expect(formatCount(20_000)).toBe('20,000')
  expect(plural(1, 'file')).toBe('1 file')
  expect(plural(2, 'entry', 'entries')).toBe('2 entries')
  expect(formatSpeed(82_000_000)).toBe('82.0 MB/s')
  const local = new Date(2026, 11, 23, 4, 5)
  expect(formatTime(local.toISOString())).toBe('2026-12-23 04:05')
  expect(formatSecond(new Date(2026, 11, 23, 4, 5, 6).toISOString())).toBe('2026-12-23 04:05:06')
  expect(formatDay(local.toISOString())).toBe('23 December 2026')
})
