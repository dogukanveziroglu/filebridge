import { beforeEach, expect, test, vi } from 'vitest'
import type { EngineClient } from '../../engine/client'
import { EngineError } from '../../engine/errors'
import type { Code, Entry, Size } from '../../engine/types'
import { toRows } from './rows'
import { countingText, isMuch, sizeOfAll, sizeTexts, titleFor, waitingText } from './sizes'

const from = { connection: 'c_1', path: '' }
const entry = (path: string, more: Partial<Entry> = {}): Entry => ({ name: path, path, kind: 'folder', size: null, mtime: null, ...more })
const picked = (...entries: Entry[]) => ({ from, rows: toRows(entries) })
const size = (change: Partial<Size> = {}): Size => ({ way: 'copy', objects: 600, bytes: 6000, complete: true, requests: 607, refused: null, ...change })
const refused = { code: 'cannot_move', message: 'why', retryable: false } as const

const ask = vi.fn<EngineClient['size']>()
const all = (...entries: Entry[]) => sizeOfAll({ size: ask } as unknown as EngineClient, picked(...entries), 'delete', new AbortController().signal, () => {})

// A function that it returned would be called after each test.
beforeEach(() => {
  ask.mockReset()
})

test('all chosen things together can be much, although none of them is', async () => {
  ask.mockResolvedValue(size())
  expect(isMuch(size())).toBe(false)
  const sum = await all(entry('a'), entry('b'))
  expect(sum).toEqual(size({ objects: 1200, bytes: 12_000, requests: 1214 }))
  expect(isMuch(sum)).toBe(true)
  // The list has the sizes of the files, so one answer stands for all of them.
  ask.mockResolvedValue(size({ objects: 1, bytes: 10, requests: 9 }))
  const files = ['a', 'b', 'c'].map((name) => entry(name, { kind: 'file', size: 10 }))
  expect(await all(...files)).toEqual(size({ objects: 3, bytes: 30, requests: 27 }))
  expect(ask).toHaveBeenCalledTimes(3)
})

const gib = 2 ** 30
const several = (count: number, bytes: (n: number) => number) => Array.from({ length: count }, (_, n) => bytes(n))

test.each<[name: string, sizes: number[], most: number, isExact: boolean]>([
  ['a small one first', [1024, ...several(10, () => 512 * gib)], 2, true],
  ['a small one at the end', [...several(10, () => 512 * gib), 1024], 2, true],
  ['one large among small', [...several(999, (n) => n * 1e6), 5000 * gib], 3, true],
  ['many that are large', several(1000, (n) => (5 + (n % 46)) * gib), 6, false],
  ['of every size', several(3000, (n) => 2 ** (n % 43)), 16, false],
  ['only small ones', several(1000, (n) => n * 1024), 2, true],
  ['many that are empty', [...several(1000, () => 0), 1024], 2, true],
])('a large file takes a request for each of its parts, and the engine is not asked about every file: %s', async (_name, sizes, most, isExact) => {
  // As the engine counts it, with parts of 512 MiB from 5 GiB on.
  const requestsOf = (bytes: number) => (bytes < 5 * gib ? 15 : 20 + Math.ceil(bytes / (gib / 2)))
  ask.mockImplementation(async (_, { path, kind }) => {
    const bytes = sizes[Number(path)] ?? 0
    return kind === 'folder' ? size({ objects: 5, bytes: 0, requests: 0, complete: false }) : size({ objects: 1, bytes, requests: requestsOf(bytes) })
  })
  const files = sizes.map((bytes, n) => entry(`${n}`, { kind: 'file', size: bytes }))
  const want = sizes.reduce((sum, bytes) => sum + requestsOf(bytes), 0)
  const { requests, objects } = await all(...files)
  expect(objects).toBe(sizes.length)
  expect(requests).toBeGreaterThanOrEqual(want)
  expect(requests).toBeLessThanOrEqual(isExact ? want : 2 * want)
  expect(ask.mock.calls.length).toBeLessThanOrEqual(most)
  // What is "at least" is not too much either.
  expect((await all(...files, entry('docs'))).requests).toBeLessThanOrEqual(want)
})

test('if a list does not say how large the files are, the engine is asked about each of them', async () => {
  ask.mockImplementation(async (_, { path }) => size({ objects: 1, bytes: 2 ** 40, requests: path === 'b' ? 5000 : 2068 }))
  const files = ['a', 'b', 'c'].map((name) => entry(name, { kind: 'file', size: name === 'c' ? null : 0 }))
  expect(await all(...files)).toEqual(size({ objects: 3, bytes: 3 * 2 ** 40, requests: 9136 }))
  // The list has 0 for an empty one too, but there that is true.
  ask.mockImplementation(async (_, { path }) => (path === 'empty' ? size({ objects: 1, bytes: 0, requests: 15 }) : size({ objects: 1, bytes: 2 ** 40, requests: 2068 })))
  const large = ['a', 'b', 'c', 'd', 'e'].map((name) => entry(name, { kind: 'file', size: 0 }))
  const empty = entry('empty', { kind: 'file', size: 0 })
  for (const chosen of [[empty, ...large], [...large, empty]]) {
    expect(await all(...chosen)).toEqual(size({ objects: 6, bytes: 5 * 2 ** 40, requests: 5 * 2068 + 15 }))
  }
})

test('what a search has found in a chosen folder counts only with that folder', async () => {
  ask.mockResolvedValue(size())
  expect(await all(entry('a'), entry('a/b'), entry('a/b/c', { kind: 'file', size: 10 }))).toEqual(size())
  expect(ask).toHaveBeenCalledTimes(1)
})

test('files that were chosen one by one take more requests, and those count too', async () => {
  expect(isMuch(size({ requests: 9_999 }))).toBe(false)
  expect(isMuch(size({ requests: 10_000 }))).toBe(true)
  ask.mockResolvedValue(size({ objects: 1, bytes: 10, requests: 15 }))
  const files = (count: number) => Array.from({ length: count }, (_, n) => entry(`${n}`, { kind: 'file', size: 10 }))
  expect(isMuch(await all(...files(666)))).toBe(false)
  expect(isMuch(await all(...files(667)))).toBe(true)
  // A bucket that only hides them copies nothing.
  expect(isMuch(size({ way: 'versions', requests: 50_000 }))).toBe(false)
})

test('if the service does not say how much something is, the user hears that', async () => {
  const error = (code: Code | 'engine_unreachable') => new EngineError({ code, message: 'the service does not answer.', retryable: true })
  const one = picked(entry('a'))
  ask.mockRejectedValue(error('remote_unreachable'))
  const nobodyKnows = await all(entry('a'), entry('b'))
  expect(ask).toHaveBeenCalledTimes(1) // the other one would only wait for the same service
  expect(isMuch(nobodyKnows)).toBe(true)
  const texts = (wish: 'delete' | 'move') => sizeTexts(one, wish, nobodyKnows)
  expect(texts('move')[0]).toBe('Nobody knows how much "a" has: the service does not answer. This service cannot rename, so it copies every file, and then the original goes.')
  expect(texts('delete')[0]).toContain('This service cannot rename, so unless the bucket keeps versions, it copies every file')
  expect(texts('move')[1]).toMatch(/^That can be very many requests, and it can charge for them\./)
  expect(sizeTexts(picked(entry('a'), entry('b')), 'move', nobodyKnows)[0]).toMatch(/^Nobody knows how much these 2 entries have: /)

  ask.mockReset()
  ask.mockResolvedValueOnce(size()).mockRejectedValueOnce(error('remote_error'))
  const some = await all(entry('a'), entry('b'))
  expect(sizeTexts(one, 'move', some)[0]).toMatch(/^"a" has at least 600 files, 6\.00 kB\./)
  expect(sizeTexts(one, 'move', some)[1]).toMatch(/^That is at least 607 requests/)

  // Nothing is there that could be copied, and the others can go.
  ask.mockReset()
  ask.mockRejectedValueOnce(error('path_not_found')).mockResolvedValueOnce(size())
  expect(await all(entry('a'), entry('b'))).toEqual(size())
  ask.mockRejectedValue(error('path_not_found'))
  expect((await all(entry('a'))).refused?.code).toBe('path_not_found')
  ask.mockRejectedValue(error('engine_unreachable'))
  await expect(all(entry('a'))).rejects.toMatchObject({ code: 'engine_unreachable' })
})

test('what needs no copy is the answer for all', async () => {
  ask.mockResolvedValueOnce(size({ way: 'versions', objects: 0 }))
  expect(isMuch(await all(entry('a'), entry('b')))).toBe(false)
  expect(ask).toHaveBeenCalledTimes(1)
})

test('what cannot be done does not hold up the rest, and is the answer if nothing else is chosen', async () => {
  const no = size({ way: 'none', objects: 0, bytes: 0, requests: 0, refused })
  const [a, b] = ['a', 'b'].map((name) => entry(name, { kind: 'file', size: 10 })) as [Entry, Entry]
  ask.mockResolvedValueOnce(no).mockResolvedValueOnce(size({ objects: 1, bytes: 10, requests: 9 })).mockResolvedValueOnce(no).mockResolvedValueOnce(size())
  // What stays is not copied, so it does not count.
  expect(await all(a, b, entry('c'), entry('d'))).toEqual(size({ objects: 601, bytes: 6010, requests: 616 }))
  ask.mockResolvedValue(no)
  expect((await all(a, b, entry('c'))).refused).toEqual(refused)
  expect((await all(entry('c'))).refused).toEqual(refused)
})

test('very many folders are not counted for ever, and then nobody says that this is all', async () => {
  let time = 1_000
  vi.spyOn(performance, 'now').mockImplementation(() => time)
  ask.mockImplementation(async () => {
    time += 4_000
    return size({ objects: 2, bytes: 20, requests: 9 })
  })
  const folders = ['a', 'b', 'c', 'd', 'e'].map((name) => entry(name))
  const sum = await all(...folders)
  expect(sum).toEqual(size({ objects: 6, bytes: 60, requests: 27, complete: false }))
  expect(isMuch(sum)).toBe(true)
  expect(sizeTexts(picked(...folders), 'move', sum)[0]).toBe('These 5 entries have at least 6 files, 60 B. This service cannot rename, so it copies every file, and then the original goes.')
  expect(sizeTexts(picked(...folders), 'move', sum)[1]).toMatch(/^That is at least 27 requests/)
})

test('if time is over while everything was refused, the refusal does not count for what nobody has asked about', async () => {
  let time = 1_000
  vi.spyOn(performance, 'now').mockImplementation(() => time)
  ask.mockImplementation(async (_, { path }) => {
    time += 40
    return path === 'good' ? size() : size({ way: 'none', objects: 0, refused })
  })
  const archived = Array.from({ length: 300 }, (_, n) => entry(`${n}`, { kind: 'file', size: 10 }))
  const sum = await all(...archived, entry('good'))
  expect(sum.refused).toBeNull()
  expect(isMuch(sum)).toBe(true)
  expect(sizeTexts(picked(...archived, entry('good')), 'delete', sum)[0]).toMatch(/^Nobody knows how much these 301 entries have: counting it takes too long\. /)
  // If all of them were asked for in that time, it is the answer.
  expect((await all(...archived.slice(0, 200))).refused).toEqual(refused)
})

test('what the engine is not asked for is not counted either', async () => {
  ask.mockResolvedValue(size())
  await all(entry('twice'), entry('twice', { kind: 'file', size: 5 }), entry('good'))
  expect(ask.mock.calls.map(([, { path }]) => path)).toEqual(['good'])
})

test('the title has the verb of the button, and a name shows what is hidden in it', () => {
  const one = picked(entry('a\u202eb'))
  expect(titleFor(one, 'delete')).toBe(String.raw`Move "a\u202eb" to the trash?`)
  expect(titleFor(one, 'rename')).toBe(String.raw`Rename "a\u202eb"?`)
  expect(titleFor(picked(entry(`${'a'.repeat(4096)}last.txt`)), 'delete')).toContain('last.txt" to the trash?')
  expect(titleFor(picked(entry('a'), entry('b')), 'move')).toBe('Move 2 entries?')
  expect(countingText(one, size({ objects: 0 }))).toBe(String.raw`Counting what is in "a\u202eb"…`)
  expect(countingText(one, size())).toBe(String.raw`Counting what is in "a\u202eb"… 600 files so far.`)
  expect(waitingText(one, 'rename')).toBe(String.raw`"a\u202eb" is not renamed yet, because filebridge has to ask you something first.`)
  expect(waitingText(picked(entry('a'), entry('b')), 'move')).toMatch(/^2 entries are not moved yet, /)
})
