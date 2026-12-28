import { expect, test } from 'vitest'
import type { Entry, Location, Transfer } from '../../engine/types'
import { connections } from '../../fake/world'
import { aDelete, aMove, aMoveAway, aRename, aRestore, aTransfer, counts } from '../transfers/samples'
import { toRows } from './rows'
import { markTaken, takenBy } from './useSearch'

const place = { connection: 'c_1', path: 'photos' }
const at = (path: string) => ({ connection: 'c_1', path })
/** What stands at one of the sources, if `all` were seen and `listed` still are. */
const word = (all: readonly Transfer[], path: string, listed: readonly Transfer[] | null = all) => takenBy(all, listed, place, null).get(path)

test('it says what has become of a hit, and only as much as is certain', () => {
  const sources = [at('photos/a')]
  const running = { state: 'active' as const, finished_at: null, sources }
  expect(word([aDelete(running)], 'photos/a')).toBe('being deleted')
  expect(word([aMove(running)], 'photos/a')).toBe('being moved')
  expect(word([aDelete({ sources })], 'photos/a')).toBe('deleted')
  expect(word([aMove({ sources })], 'photos/a')).toBe('moved')
  expect(word([aRename({ sources: [at('photos/a')], target: place })], 'photos/a')).toBe('renamed')
  // One of two has stayed, and nobody here knows which.
  expect(word([aDelete({ sources, files: counts(2, 1, 0, 1) })], 'photos/a')).toBe('perhaps deleted')
  expect(word([aMove({ sources, files: counts(2, 1, 1) })], 'photos/a')).toBe('perhaps moved')
  expect(word([aMoveAway({ sources }, { done: 2, failed: 1 })], 'photos/a')).toBe('perhaps moved')
  // Nothing has happened.
  expect(word([aDelete({ sources, files: counts(1, 0, 0, 1), in_trash: 0 })], 'photos/a')).toBeUndefined()
  expect(word([aDelete({ sources, state: 'cancelled', files: counts(1, 0), in_trash: 0 })], 'photos/a')).toBeUndefined()
  // Somebody has taken it off the list. How it has ended is known only if it had by then.
  expect(word([aDelete({ sources })], 'photos/a', [])).toBe('deleted')
  expect(word([aDelete(running)], 'photos/a', [])).toBe('perhaps deleted')
  expect(word([aDelete(running)], 'photos/a', null)).toBe('being deleted')
  // Neither a copy nor something of another connection.
  expect(word([aTransfer({ sources })], 'photos/a')).toBeUndefined()
  expect(word([aDelete({ sources: [{ connection: 'c_2', path: 'photos/a' }] })], 'photos/a')).toBeUndefined()
})

test('what was put back is there again, until it is deleted once more', () => {
  const sources = [at('photos/a')]
  const deleted = aDelete({ id: 't_1', sources, created_at: '2026-01-01T00:00:01Z' })
  const back = aRestore({ id: 't_2', sources, created_at: '2026-01-01T00:00:02Z' })
  const again = aDelete({ id: 't_3', sources, created_at: '2026-01-01T00:00:03Z' })
  // The engine lists the newest one first.
  expect(word([back, deleted], 'photos/a')).toBeUndefined()
  expect(word([again, back, deleted], 'photos/a')).toBe('deleted')
  expect(word([aRestore({ ...back, files: counts(1, 0, 0, 1) }), deleted], 'photos/a')).toBe('deleted')
  expect(word([aRestore({ ...back, finished_at: null, state: 'active' }), deleted], 'photos/a')).toBe('deleted')
})

test('what was moved or copied back is there again', () => {
  const x = { connection: 'c_1', path: 'x' }
  const far = { connection: 'c_2', path: 'x' }
  const away = (target: typeof x) => aMove({ id: 't_1', sources: [at('photos/a')], target, created_at: '2026-01-01T00:00:01Z' })
  const back = (from: typeof x, more = {}) =>
    aMove({ id: 't_2', sources: [{ ...from, path: 'x/a' }], target: place, created_at: '2026-01-01T00:00:02Z', ...more })
  expect(word([back(x), away(x)], 'photos/a')).toBeUndefined()
  expect(word([back(x), away(x)], 'x/a')).toBe('moved')
  expect(word([back(far), away(far)], 'photos/a')).toBeUndefined()
  expect(word([back(far, { operation: 'copy' }), away(far)], 'photos/a')).toBeUndefined()
  // It is not there yet, or not under this name, or nobody knows.
  expect(word([back(x, { state: 'active', finished_at: null }), away(x)], 'photos/a')).toBe('moved')
  expect(word([back(x, { files: counts(2, 1, 1) }), away(x)], 'photos/a')).toBe('moved')
  expect(word([back(x, { name: 'b' }), away(x)], 'photos/a')).toBe('moved')
  expect(word([aRestore({ ...away(x), operation: 'restore', target: null, state: 'cancelled', created_at: '2026-01-01T00:00:03Z' }), away(x)], 'photos/a')).toBe('moved')
  // A new name, and the old one again.
  const renamed = aRename({ id: 't_1', sources: [at('photos/a')], target: place, name: 'b', created_at: '2026-01-01T00:00:01Z' })
  const again = aRename({ id: 't_2', sources: [at('photos/b')], target: place, name: 'a', created_at: '2026-01-01T00:00:02Z' })
  expect(word([again, renamed], 'photos/a')).toBeUndefined()
  expect(word([again, renamed], 'photos/b')).toBe('renamed')
})

test('what is in a folder that was taken away has gone with it', () => {
  const entry = (path: string): Entry => ({ name: path, path, kind: 'file', size: 1, mtime: null })
  const rows = toRows(['photos/a', 'photos/a/b/c', 'photos/ab', 'photos'].map(entry))
  const taken = takenBy([aDelete({ sources: [at('photos/a')] })], null, place, null)
  expect(markTaken(rows, taken).map(({ leaving }) => leaving)).toEqual(['deleted', 'deleted', undefined, undefined])
  expect(markTaken(rows, new Map())).toBe(rows)

  // Somebody makes the folder anew, and brings one thing back into it. The others are still gone, until all of it is there again.
  const wordsOf = (...all: Transfer[]) => markTaken(toRows(['photos/a/b', 'photos/a/b/c', 'photos/a/d'].map(entry)), takenBy(all, null, place, null)).map(({ leaving }) => leaving)
  const time = (second: number) => `2026-01-01T00:00:0${second}Z`
  const far = { connection: 'c_1', path: 'far' }
  const away = aMove({ id: 't_1', sources: [at('photos/a')], target: far, created_at: time(1) })
  const back = aMove({ id: 't_2', sources: [at('far/a/b')], target: at('photos/a'), created_at: time(2) })
  expect(wordsOf(away)).toEqual(['moved', 'moved', 'moved'])
  expect(wordsOf(away, back)).toEqual([undefined, undefined, 'moved'])
  expect(wordsOf(away, back, aDelete({ id: 't_3', sources: [at('photos/a')], created_at: time(3) }))).toEqual(['deleted', 'deleted', 'deleted'])
  expect(wordsOf(away, back, aDelete({ id: 't_3', sources: [at('photos/a/b/c')], created_at: time(3) }))).toEqual([undefined, 'deleted', 'moved'])
  expect(wordsOf(away, back, aMove({ id: 't_3', sources: [at('far/a')], target: place, created_at: time(3) }))).toEqual([undefined, undefined, undefined])
})

test('what is around the searched folder can be back without it, also through another connection', () => {
  const [nas] = connections()
  if (!nas) throw new Error('the world has no connection')
  const desk = { ...nas, id: 'c_2', type: 'alias', builds_on: [at('photos')], servers: ['c_1'] }
  const time = (second: number) => `2026-01-01T00:00:0${second}Z`
  const steps = [
    aDelete({ id: 't_1', sources: [at('photos/a/b')], created_at: time(1) }),
    aDelete({ id: 't_2', sources: [at('photos/a')], created_at: time(2) }),
    aRestore({ id: 't_3', sources: [at('photos/a')], created_at: time(3) }),
    aRestore({ id: 't_4', sources: [at('photos/a/b')], created_at: time(4) }),
  ]
  // A folder of the same name is copied into the one around it, and nothing says that what is gone is in that one.
  const copied = aTransfer({ id: 't_5', sources: [at('x/photos')], target: at(''), created_at: time(5) })
  const wordOf = (searched: Location, ...all: Transfer[]) => {
    const hit: Entry = { name: 'c', path: `${searched.path}/c`, kind: 'file', size: 1, mtime: null }
    return markTaken(toRows([hit]), takenBy(all, null, searched, [{ ...nas, id: 'c_1' }, desk])).map(({ leaving }) => leaving)[0]
  }
  for (const searched of [at('photos/a/b'), { connection: 'c_2', path: 'a/b' }]) {
    expect([1, 2, 3, 4].map((count) => wordOf(searched, ...steps.slice(0, count)))).toEqual(['deleted', 'deleted', 'deleted', undefined])
    expect(wordOf(searched, ...steps.slice(0, 1), copied)).toBe('deleted')
    expect(wordOf(searched, ...steps.slice(1, 3))).toBeUndefined()
  }
})
