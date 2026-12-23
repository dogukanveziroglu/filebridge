import { expect, test } from 'vitest'
import type { Entry } from '../../engine/types'
import { copyRequests, leftOutText, refusal } from './copy'
import { toRows } from './rows'

const entry = (path: string, more: Partial<Entry> = {}): Entry => ({
  name: path.slice(path.lastIndexOf('/') + 1),
  path,
  kind: 'file',
  size: 1,
  mtime: null,
  ...more,
})
const from = { connection: 'local', path: 'home' }
const target = { connection: 'c_abc', path: 'photos' }

test('a copy is one request with the full path of every row', () => {
  const rows = toRows([entry('home/a b.txt'), entry('home/Çalışma', { kind: 'folder' })])
  expect(copyRequests({ from, rows }, target, 'keep_both')).toEqual({
    requests: [
      {
        sources: [
          { connection: 'local', path: 'home/a b.txt' },
          { connection: 'local', path: 'home/Çalışma' },
        ],
        target,
        on_conflict: 'keep_both',
      },
    ],
    leftOut: [],
  })
  expect(copyRequests({ from, rows }, target, 'skip').requests[0]?.on_conflict).toBe('skip')
})

test('very many files become several requests that the engine takes, and none is lost', () => {
  const rows = toRows(Array.from({ length: 20_000 }, (_, n) => entry(`home/${'ş'.repeat(60)} ${n}.jpg`)))
  const { requests } = copyRequests({ from, rows }, target, 'keep_both')
  expect(requests.length).toBeGreaterThan(1)
  for (const request of requests) {
    expect(new TextEncoder().encode(JSON.stringify(request)).length).toBeLessThan(1 << 20)
  }
  expect(requests.flatMap((request) => request.sources.map((source) => source.path))).toEqual(
    rows.map((row) => row.entry.path),
  )
})

test('a single path that is longer than the limit still goes to the engine, which can refuse it', () => {
  const rows = toRows([entry('home/a'), entry(`home/${'b'.repeat(200)}`), entry('home/c')])
  const { requests } = copyRequests({ from, rows }, target, 'keep_both', 100)
  expect(requests.flatMap((request) => request.sources)).toHaveLength(3)
})

test('what the engine cannot be asked for exactly is left out and named', () => {
  const rows = toRows([
    entry('home/good'),
    entry('home/twice'),
    entry('home/twice'),
    entry('home/a\ufffd', { path_b64: 'aG9tZS9h_w' }),
  ])
  const { requests, leftOut } = copyRequests({ from, rows }, target, 'keep_both')
  expect(requests.map((request) => request.sources)).toEqual([[{ connection: 'local', path: 'home/good' }]])
  expect(leftOut).toHaveLength(3)
  expect(leftOutText(leftOut)).toBe(
    '"twice" and 2 more were not copied: filebridge can copy names that are not valid text only with the folder that they are in, ' +
      'and filebridge cannot tell entries with the same name in one folder apart.',
  )
  expect(copyRequests({ from, rows: leftOut }, target, 'keep_both').requests).toEqual([])
})

test('a copy into the same folder, or of a folder into itself, is refused', () => {
  const rows = toRows([entry('home/a.txt'), entry('home/a', { kind: 'folder' })])
  const to = (path: string, connection = 'local') => refusal({ from, rows }, { connection, path })
  expect(to('home')).toBe('The files are in this folder already.')
  expect(to('home/a')).toBe('The folder "a" cannot be copied into itself.')
  expect(to('home/a/deep/er')).toContain('into itself')
  expect(to('home/ab')).toBeNull()
  expect(to('home/a', 'c_abc')).toBeNull()
  expect(to('')).toBeNull()
})
