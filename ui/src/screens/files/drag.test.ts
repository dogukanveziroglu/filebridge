import { renderHook } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { useSpring } from './drag'

beforeEach(() => void vi.useFakeTimers())
afterEach(() => void vi.useRealTimers())

test('a folder opens when something was held over it for a moment, and only then', () => {
  const opened: string[] = []
  const folder = (key: string) => ({ key, open: () => opened.push(key) })
  const { result, unmount } = renderHook(() => useSpring())
  const pointer = { at: '', isStill: false }
  const hold = (clientX: number, key: string | null, one = pointer) => result.current(one, { clientX, clientY: 5 }, key === null ? null : folder(key))
  hold(1, 'a')
  vi.advanceTimersByTime(700)
  // The hand is never still. That is no other folder.
  hold(2, 'a')
  vi.advanceTimersByTime(99)
  expect(opened).toEqual([])
  vi.advanceTimersByTime(1)
  expect(opened).toEqual(['a'])

  // What is below the pointer in the new list has to be meant too.
  hold(2, 'b')
  vi.advanceTimersByTime(5_000)
  expect(opened).toEqual(['a'])
  hold(3, 'b')
  vi.advanceTimersByTime(800)
  expect(opened).toEqual(['a', 'b'])

  // On the way to somewhere else, nothing opens.
  hold(4, 'c')
  vi.advanceTimersByTime(500)
  hold(5, 'd')
  vi.advanceTimersByTime(500)
  hold(6, null)
  vi.advanceTimersByTime(5_000)
  expect(opened).toEqual(['a', 'b'])
  // The next drag can begin where the last one has opened something.
  hold(3, 'b', { at: '', isStill: false })
  vi.advanceTimersByTime(800)
  expect(opened).toEqual(['a', 'b', 'b'])
  hold(7, 'e')
  unmount()
  vi.advanceTimersByTime(5_000)
  expect(opened).toEqual(['a', 'b', 'b'])
})
