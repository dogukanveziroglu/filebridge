import { afterEach, expect, test, vi } from 'vitest'
import { withPlace } from './places'

/** What the tabs of one browser share. The tests have no real one. */
function browserLocks() {
  const held = new Set<string>()
  return {
    held,
    request: async (name: string, _: unknown, work: (lock: object | null) => Promise<unknown>) => {
      if (held.has(name)) return work(null)
      held.add(name)
      try {
        return await work({ name })
      } finally {
        held.delete(name)
      }
    },
  }
}

afterEach(() => vi.unstubAllGlobals())

test('three tabs have a place, and the next one gets it when one of them is done', async () => {
  const locks = browserLocks()
  vi.stubGlobal('navigator', { locks })
  const ends: (() => void)[] = []
  const wait = () => new Promise<void>((resolve) => ends.push(resolve))
  const tabs = [withPlace(wait), withPlace(wait), withPlace(wait)]
  await vi.waitFor(() => expect(ends).toHaveLength(3))
  const work = vi.fn<() => Promise<void>>(async () => {})
  expect(await withPlace(work)).toBe(false)
  expect(work).not.toHaveBeenCalled()

  ends[1]?.()
  expect(await tabs[1]).toBe(true)
  expect(await withPlace(work)).toBe(true)
  expect(work).toHaveBeenCalledTimes(1)
})

test('an error reaches the caller and does not keep the place', async () => {
  const locks = browserLocks()
  vi.stubGlobal('navigator', { locks })
  await expect(withPlace(() => Promise.reject(new Error('broken')))).rejects.toThrow('broken')
  expect(locks.held.size).toBe(0)
})

test('a browser without locks does the work all the same', async () => {
  vi.stubGlobal('navigator', {})
  const work = vi.fn<() => Promise<void>>(async () => {})
  expect(await withPlace(work)).toBe(true)
  expect(work).toHaveBeenCalledTimes(1)
})
