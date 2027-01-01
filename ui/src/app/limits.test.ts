import { expect, test } from 'vitest'
import type { Speed } from '../engine/types'
import { choicesFor, dayChoices, daysOf, leastDown, leastUp, limitsText, limitText, readLimit, speedText } from './limits'

const speed = (change: Partial<Speed>): Speed => ({ up: 0, down: 0, times: [], off: false, until: null, now: { up: 0, down: 0 }, changes: null, ...change })
const at = (hour: number, minute: number, day = 31) => new Date(2026, 11, day, hour, minute)

test.each([
  [2_000_000, '2 MB/s'],
  [1_500_000, '1.5 MB/s'],
  [500_000, '500 kB/s'],
  [10_000, '10 kB/s'],
])('%d is %s', (limit, text) => expect(limitText(limit)).toBe(text))

test('what holds is said in words', () => {
  expect(limitsText({ up: 0, down: 0 })).toBe('no limit')
  expect(limitsText({ up: 1_000_000, down: 0 })).toBe('at most 1 MB/s up, no limit down')
  expect(limitsText({ up: 0, down: 1_000_000 })).toBe('no limit up, at most 1 MB/s down')
  expect(limitsText({ up: 500_000, down: 1_000_000 })).toBe('at most 500 kB/s up and 1 MB/s down')
  const now = at(12, 0)
  const limits = { up: 2_000_000, down: 0 }
  expect(speedText(speed({ ...limits, now: limits }), now)).toBe('Speed: at most 2 MB/s up, no limit down.')
  expect(speedText(speed({ now: limits, changes: at(23, 0).toISOString() }), now)).toBe('Speed: at most 2 MB/s up, no limit down. That changes at 23:00.')
  expect(speedText(speed({ changes: at(8, 0, 32).toISOString() }), now)).toBe('No limit for the speed at the moment. That changes at 2027-01-01 08:00.')
  expect(speedText(speed({ ...limits, off: true, until: at(13, 5).toISOString() }), now)).toBe('All limits for the speed are off until 13:05.')
  expect(speedText(speed({ ...limits, off: true }), now)).toBe('All limits for the speed are off.')
})

test('a limit is read as somebody types it', () => {
  expect(readLimit({ choice: '500000', text: '' }, leastUp)).toBe(500_000)
  expect(readLimit({ choice: '0', text: 'x' }, leastUp)).toBe(0)
  expect(readLimit({ choice: 'other', text: ' 1,5 ' }, leastUp)).toBe(1_500_000)
  expect(readLimit({ choice: 'other', text: 'fast' }, leastUp)).toBe('Write a number, such as 1.5.')
  expect(readLimit({ choice: 'other', text: '0.02' }, leastDown)).toBe('The lowest limit is 50 kB/s. For none, choose “No limit”.')
  expect(readLimit({ choice: 'other', text: '0.02' }, leastUp)).toBe(20_000)
})

test('the choices have what is set now', () => {
  expect(choicesFor(1_234_000, leastDown).map(({ label }) => label)).toContain('1.23 MB/s')
  expect(choicesFor(0, leastDown)[0]).toEqual({ value: '0', label: 'No limit' })
  expect(dayChoices('mon,wed').at(-1)).toEqual({ value: 'mon,wed', label: 'Monday, Wednesday' })
  expect(daysOf({ days: ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'], from: '', to: '', up: 0, down: 0 })).toBe('')
})
