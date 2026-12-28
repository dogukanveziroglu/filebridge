import { expect, test } from 'vitest'
import type { Code, TrashEntry } from '../../engine/types'
import { noteOf, numbersOf, whatGoes } from './words'

const entry = (place: string, change: Partial<TrashEntry> = {}): TrashEntry => ({
  id: place,
  connection: 'c_1',
  path: place,
  place,
  kind: 'file',
  size: 1000,
  deleted_at: '2026-01-02T03:04:05Z',
  transfer: '',
  holds: 0,
  restoring: false,
  erasing: false,
  replaced: false,
  incomplete: false,
  unclear: false,
  problem: null,
  mark: '',
  ...change,
})
const folder = (place: string, holds = 0) => entry(place, { kind: 'folder', size: null, holds })
const problem = (code: Code) => ({ code, message: 'why', retryable: false })

test('the most important note of an entry comes first', () => {
  const text = (change: Partial<TrashEntry>) => noteOf(entry('a', change))?.text
  const all = { holds: 2, unclear: true, problem: problem('remote_denied'), incomplete: true, restoring: true }
  expect(text({ ...all, restoring: false, erasing: true })).toBe('being deleted for good')
  expect(text(all)).toBe('being put back')
  expect(text({ ...all, restoring: false })).toBe('A part of it may be gone')
  expect(text({ ...all, restoring: false, incomplete: false })).toBe('Access was refused')
  expect(text({ problem: problem('path_not_found') })).toBe('Not found at its place')
  expect(text({ problem: problem('cannot_erase') })).toBe('It cannot be deleted for good here')
  expect(text({ holds: 2, unclear: true })).toBe('It may not be here')
  expect(text({ holds: 2 })).toBe('2 other entries inside')
  expect(text({ holds: 1 })).toBe('1 other entry inside')
  expect(noteOf(entry('a'))).toBeNull()
})

test('the numbers of some entries count what goes with them once, and only if it was not chosen', () => {
  const [outer, inner, inmost] = [folder('t/1/a', 3), folder('t/1/a/t/2/b', 1), entry('t/1/a/t/2/b/t/3/c')]
  expect(numbersOf([entry('t/1/x'), folder('t/1/y')])).toEqual({ things: 2, bytes: 1000, unsized: 1, left: 0, holds: 0, replaced: 0 })
  expect(numbersOf([entry('t/1/x', { replaced: true }), folder('t/1/y')]).replaced).toBe(1)
  expect(numbersOf([entry('t/1/link', { kind: 'link', size: null }), folder('t/1/link/t/2/b', 5)]).holds).toBe(5)
  expect(numbersOf([outer]).holds).toBe(3)
  expect(numbersOf([inner]).holds).toBe(1)
  expect(numbersOf([outer, inner]).holds).toBe(2)
  expect(numbersOf([inmost, outer, inner]).holds).toBe(1)
  // The same place on another server, and a name that only begins in the same way.
  expect(numbersOf([outer, { ...inner, connection: 'c_2' }]).holds).toBe(4)
  expect(numbersOf([outer, entry('t/1/ab')]).holds).toBe(3)
})

test('the question says what goes, what stays, and what nobody knows', () => {
  const numbers = { things: 50_003, bytes: 48_200_000_000, unsized: 0, left: 0, holds: 0, replaced: 0 }
  expect(whatGoes(numbers)).toEqual(['The files have 48.2 GB.', 'Nobody can bring them back.'])
  expect(whatGoes({ ...numbers, unsized: 2, left: 5, holds: 12 })).toEqual([
    'The files have 48.2 GB. Nobody has counted the other 2, such as folders.',
    '12 more things of this list are inside of them and go too. Put them back first if you want to keep them.',
    'This does not touch 5 other things, because another transfer works with them or nobody knows whether all of it is there.',
    'Nobody can bring them back.',
  ])
  expect(whatGoes({ things: 1, bytes: 0, unsized: 1, left: 1, holds: 1, replaced: 0 })).toEqual([
    'Nobody has counted how large it is.',
    '1 more thing of this list is inside of it and goes too. Put it back first if you want to keep it.',
    'This does not touch 1 other thing, because another transfer works with it or nobody knows whether all of it is there.',
    'Nobody can bring it back.',
  ])
  expect(whatGoes({ ...numbers, things: 2, bytes: 0, unsized: 2 })[0]).toBe('Nobody has counted how large they are.')
  expect(whatGoes({ ...numbers, things: 1, bytes: 0 })[0]).toBe('It has 0 B.')
})
