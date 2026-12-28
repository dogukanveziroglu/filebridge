import { expect, test } from 'vitest'
import type { Entry } from '../../engine/types'
import { clashOf, leftOutText, nameProblem, refusal, requestsFor, type Task, targetHas } from './requests'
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

test('what a search has found in many folders goes from each of them, and a folder takes along what is in it', () => {
  const folder = (path: string) => entry(path, { kind: 'folder' })
  const rows = toRows([entry('home/a/x.txt'), folder('home/a'), entry('home/ab/x.txt'), entry('home/x.txt'), entry('home/b/c/x.txt'), folder('home/b/c')])
  const paths = (task: Task) => requestsFor({ from, rows }, task).requests.flatMap(({ sources }) => sources.map(({ path }) => path))
  expect(paths(copy)).toEqual(['home/a', 'home/ab/x.txt', 'home/x.txt', 'home/b/c'])
  expect(paths({ operation: 'delete' })).toEqual(['home/a', 'home/ab/x.txt', 'home/x.txt', 'home/b/c'])

  const to = (operation: 'copy' | 'move', path: string, some = rows) => refusal({ from, rows: some }, { operation, target: { connection: 'local', path } })
  // One of them is there already. A copy beside it gets another name, but nobody wants that of a move.
  expect(to('copy', 'home/ab')).toBeNull()
  expect(to('move', 'home/ab')).toBe('"x.txt" is in this folder already. Leave it out to move the others.')
  expect(to('move', 'home/ab', rows.slice(2, 3))).toBe('The files are in this folder already.')
  expect(to('move', 'home', rows.slice(0, 1))).toBeNull()
  // What is in a selected folder is not the reason, because it goes along with that.
  expect(to('move', 'home/a', rows.slice(0, 2))).toBe('The folder "a" cannot be moved into itself.')
  expect(refusal({ from, rows, partial: 'search' }, { operation: 'delete' })).toContain('but the search still goes on.')

  // What goes along with a folder counts for nothing else: neither for where the files are, nor for what is left out.
  const inside = toRows([folder('home/a'), entry('home/a/x.txt'), entry('home/a/b\ufffd', { path_b64: 'aG9tZS9hL2L_' })])
  expect(to('move', 'home', inside)).toBe('The files are in this folder already.')
  expect(requestsFor({ from, rows: inside }, copy)).toMatchObject({ requests: [{ sources: [{ path: 'home/a' }] }], leftOut: [] })
  // A folder that cannot be asked for takes nothing along.
  const odd = toRows([entry('home/\ufffd', { kind: 'folder', path_b64: 'aG9tZS__' }), entry('home/\ufffd/x.txt')])
  expect(requestsFor({ from, rows: odd }, copy)).toMatchObject({ requests: [{ sources: [{ path: 'home/\ufffd/x.txt' }] }], leftOut: [odd[0]] })
})

test('a second copy goes beside each original, with a transfer for each folder', () => {
  const folder = (path: string) => entry(path, { kind: 'folder' })
  const rows = toRows([entry('home/a/x.txt'), entry('home/b/x.txt'), folder('home/c'), entry('home/c/x.txt'), entry('home/a/y.txt'), entry('z')])
  const wants = (some: typeof rows, task: Task) => requestsFor({ from, rows: some }, task).requests.map(({ sources, target: to, on_conflict: rule }) => [sources.map(({ path }) => path).join(), to?.path, rule])
  expect(wants(rows, { operation: 'copy', target: null })).toEqual([
    ['home/a/x.txt,home/a/y.txt', 'home/a', 'keep_both'],
    ['home/b/x.txt', 'home/b', 'keep_both'],
    ['home/c', 'home', 'keep_both'],
    ['z', '', 'keep_both'],
  ])
  // What is in the target already can only get a second copy, whatever is chosen for names that exist. That is not about the others.
  const into = (path: string): Task => ({ operation: 'copy', target: { connection: 'local', path }, onConflict: 'replace' })
  expect(wants(rows.slice(1, 5), into('home/a'))).toEqual([['home/b/x.txt,home/c', 'home/a', 'replace'], ['home/a/y.txt', 'home/a', 'keep_both']])
  // Being in the folder that was searched is not enough for that: these are further below.
  expect(wants(rows.slice(0, 2), into('home'))).toEqual([['home/a/x.txt,home/b/x.txt', 'home', 'replace']])

  // If one of the others has the same name, the second copy could be one of that. In one transfer, the engine leaves out the second one.
  const both = (names: string[], task: Task, limit?: number) => clashOf(requestsFor({ from, rows: toRows(names.map((path) => entry(path))) }, task, limit).requests)
  const refused = (name: string) => `You have selected two with the name "${name}", and one could replace the other. Copy them one after the other.`
  expect(both(['home/b/X.txt', 'home/a/x.txt'], into('home/a'))).toBe(refused('x.txt'))
  expect(both(['home/a/x.txt', 'home/b/X.txt'], { ...into('home/a'), onConflict: 'update' } as Task)).toBe(refused('X.txt'))
  expect(both(['home/a/x.txt', 'home/b/X.txt'], { ...into('home/a'), onConflict: 'keep_both' } as Task)).toBeNull()
  expect(both(['home/a/x.txt', 'home/b/y.txt'], into('home/a'))).toBeNull()
  expect(both(['home/a/x.txt', 'home/b/x.txt', 'home/c/y.txt'], into('home'))).toBeNull()
  // So many that they need several transfers.
  expect(both(['home/a/x.txt', 'home/b/y.txt', 'home/b/x.txt'], into('home'), 100)).toBe(refused('x.txt'))
  expect(both(['home/a/x.txt', 'home/b/y.txt', 'home/b/x.txt'], { ...into('home'), onConflict: 'skip' } as Task, 100)).toBeNull()
  expect(both(['home/a/x.txt', 'home/b/x.txt'], { operation: 'delete' }, 100)).toBeNull()

  const many = (count: number) => toRows(Array.from({ length: count }, (_, n) => entry(`home/${n}/x.txt`)))
  expect(refusal({ from, rows: many(100) }, { operation: 'copy', target: null })).toBeNull()
  expect(refusal({ from, rows: many(1_234) }, { operation: 'copy', target: null })).toBe('These are in 1,234 folders, and second copies can be made in 100 at a time. Select fewer.')
  expect(refusal({ from, rows: many(1_234) }, { operation: 'copy', target })).toBeNull()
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

test('nothing foreign goes anywhere, and no move names it to prove that the disk is there', () => {
  const foreign = entry('home/notes.txt', { kind: 'foreign' })
  expect(requestsFor({ from, rows: toRows([foreign, entry('home/a.txt')]) }, copy).requests).toMatchObject([{ sources: [{ path: 'home/a.txt' }] }])
  expect(targetHas([foreign])).toBeUndefined()
  expect(targetHas([foreign, entry('home/a.txt')])).toBe('a.txt')
})
