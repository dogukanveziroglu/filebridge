import { expect, test } from 'vitest'
import type { Entry } from '../../engine/types'
import { leftOutText, nameProblem, refusal, requestsFor, type Task, targetHas } from './requests'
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
const copy: Task = { operation: 'copy', target, onConflict: 'keep_both' }

test('a copy is one request with the full path of every row', () => {
  const rows = toRows([entry('home/a b.txt'), entry('home/Çalışma', { kind: 'folder' })])
  expect(requestsFor({ from, rows }, copy)).toEqual({
    requests: [
      {
        operation: 'copy',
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
  expect(requestsFor({ from, rows }, { ...copy, onConflict: 'skip' }).requests[0]?.on_conflict).toBe('skip')
})

test('very many files become several requests that the engine takes, and none is lost', () => {
  const rows = toRows(Array.from({ length: 20_000 }, (_, n) => entry(`home/${'ş'.repeat(60)} ${n}.jpg`)))
  const { requests } = requestsFor({ from, rows }, copy)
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
  const { requests } = requestsFor({ from, rows }, copy, 100)
  expect(requests.flatMap((request) => request.sources)).toHaveLength(3)
})

test('what the engine cannot be asked for exactly is left out and named', () => {
  const rows = toRows([
    entry('home/good'),
    entry('home/twice'),
    entry('home/twice'),
    entry('home/a\ufffd', { path_b64: 'aG9tZS9h_w' }),
  ])
  const { requests, leftOut } = requestsFor({ from, rows }, copy)
  expect(requests.map((request) => request.sources)).toEqual([[{ connection: 'local', path: 'home/good' }]])
  expect(leftOut).toHaveLength(3)
  expect(leftOutText(leftOut, 'copy')).toBe(
    '"twice" and 2 more were not copied: filebridge can copy names that are not valid text only with the folder that they are in, ' +
      'and filebridge cannot tell entries with the same name in one folder apart.',
  )
  expect(requestsFor({ from, rows: leftOut }, copy).requests).toEqual([])
})

test('a move into the same folder, or of a folder into itself, is refused', () => {
  const rows = toRows([entry('home/a.txt'), entry('home/a', { kind: 'folder' })])
  const to = (path: string, connection = 'local') => refusal({ from, rows }, { operation: 'copy', target: { connection, path } })
  expect(refusal({ from, rows }, { operation: 'move', target: from })).toBe('The files are in this folder already.')
  // Beside the originals, the copies get other names.
  expect(to('home')).toBeNull()
  expect(to('home/a')).toBe('The folder "a" cannot be copied into itself.')
  expect(to('home/a/deep/er')).toContain('into itself')
  expect(to('home/ab')).toBeNull()
  expect(to('home/a', 'c_abc')).toBeNull()
  expect(to('')).toBeNull()
})

test('a move and a delete say what the list has shown, so that nothing else goes away in its place', () => {
  const time = '2026-01-02T03:04:05Z'
  const rows = toRows([entry('home/a.txt', { size: 0, mtime: time }), entry('home/a', { kind: 'folder', size: null, mtime: time })])
  const sources = [
    { connection: 'local', path: 'home/a.txt', kind: 'file', size: 0, mtime: time },
    { connection: 'local', path: 'home/a', kind: 'folder' },
  ]
  expect(requestsFor({ from, rows }, { operation: 'delete' }).requests).toEqual([{ operation: 'delete', sources }])
  const into = { connection: 'local', path: 'archive' }
  const move: Task = { operation: 'move', target: into, onConflict: 'skip', seen: [entry('archive/2024', { kind: 'folder' })] }
  expect(requestsFor({ from, rows }, move).requests).toEqual([
    { operation: 'move', sources, target: into, target_has: '2024', on_conflict: 'skip' },
  ])
  expect(requestsFor({ from, rows }, { ...move, seen: [] }).requests[0]).not.toHaveProperty('target_has')
})

test('the proof for the target folder is something that stays, if there is one', () => {
  const folder = (name: string) => entry(name, { kind: 'folder' })
  expect(targetHas([entry('b.txt'), folder('.filebridge-trash'), folder('c')])).toBe('c')
  expect(targetHas([entry('.fb-i_1.partial'), entry('b.txt')])).toBe('b.txt')
  expect(targetHas([entry('a\ufffd', { path_b64: 'Yf8' }), folder('filebridge-trash-1')])).toBeUndefined()
})

test('the words fit to what was asked for', () => {
  const rows = toRows([entry('home/a', { kind: 'folder' })])
  expect(refusal({ from, rows }, { operation: 'move', target: { connection: 'local', path: 'home/a/b' } })).toBe(
    'The folder "a" cannot be moved into itself.',
  )
  expect(refusal({ from, rows, partial: true }, { operation: 'delete' })).toMatch(/still being read\. Delete it when/)
  expect(refusal({ from, rows }, { operation: 'delete' })).toBeNull()
  expect(leftOutText(toRows([entry('home/a\ufffd', { path_b64: 'Yf8' })]), 'delete')).toBe(
    String.raw`"a\ufffd" was not deleted: filebridge can delete names that are not valid text only with the folder that they are in.`,
  )
})

test('a name that cannot work is refused before the engine is asked', () => {
  const others = new Set(['b.txt'])
  expect(nameProblem('c.txt', others)).toBeNull()
  expect(nameProblem('B.txt', others)).toBeNull() // which only the server can know
  expect(nameProblem(' ', others)).toBe('Type a name.')
  expect(nameProblem('a/b', others)).toBe('A name cannot contain a slash.')
  expect(nameProblem('b.txt', others)).toBe('There is already something with this name here.')
  for (const name of ['.', '..', '.filebridge-trash', 'fb-x.partial']) expect(nameProblem(name, others)).not.toBeNull()
})
