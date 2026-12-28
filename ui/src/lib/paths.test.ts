import { expect, test } from 'vitest'
import { isWithin } from './paths'

test('what is in a folder', () => {
  expect(isWithin('photos', 'photos')).toBe(true)
  expect(isWithin('photos', 'photos/2026')).toBe(true)
  expect(isWithin('photos', 'photos 2026')).toBe(false)
  expect(isWithin('', 'photos')).toBe(true)
})
