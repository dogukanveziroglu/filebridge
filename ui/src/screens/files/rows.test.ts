import { describe, expect, test } from 'vitest'
import type { Connection, Entry } from '../../engine/types'
import { aDelete, anErase } from '../transfers/samples'
import { keyFor, leavingFrom, markLeaving, markLocks, nameOrder, sortRows, toRows, visibleRows } from './rows'

const file = (name: string, more: Partial<Entry> = {}): Entry => ({
  name,
  path: name,
  kind: 'file',
  size: 1,
  mtime: '2026-01-01T00:00:00Z',
  ...more,
})
const folder = (name: string, more: Partial<Entry> = {}) => file(name, { kind: 'folder', size: null, ...more })

function sorted(entries: Entry[], column: string, descending = false, languages = ['en']) {
  return sortRows(toRows(entries), { column, descending }, nameOrder(languages)).map(({ entry }) => entry.name)
}

describe('sorting', () => {
  test('numbers in names count as numbers', () => {
    const names = ['img10.jpg', 'img9.jpg', 'img1.jpg', 'img010.jpg', '2', '10', '1']
    expect(sorted(names.map((name) => file(name)), 'name')).toEqual([
      '1', '2', '10', 'img1.jpg', 'img9.jpg', 'img010.jpg', 'img10.jpg',
    ])
  })

  test('Turkish letters are where the Turkish alphabet has them', () => {
    const alphabet = 'a b c ç d e f g ğ h ı i j k l m n o ö p r s ş t u ü v y z'.split(' ')
    const shuffled = alphabet.toReversed().map((letter) => file(`${letter}a`))
    expect(sorted(shuffled, 'name', false, ['tr'])).toEqual(alphabet.map((letter) => `${letter}a`))
    const words = ['zil', 'şeker', 'su', 'ığdır', 'incir', 'Çalışma', 'cam', 'dal', 'ÖLÇÜM', 'oda']
    expect(sorted(words.map((name) => file(name)), 'name', false, ['tr'])).toEqual([
      'cam', 'Çalışma', 'dal', 'ığdır', 'incir', 'oda', 'ÖLÇÜM', 'su', 'şeker', 'zil',
    ])
  })

  test('in another language, these letters are next to the ones they look like', () => {
    const names = ['zil', 'çay', 'dal', 'cam', 'şeker', 'su']
    expect(sorted(names.map((name) => file(name)), 'name')).toEqual(['cam', 'çay', 'dal', 'şeker', 'su', 'zil'])
  })

  test('folders are first in both directions', () => {
    const entries = [file('b'), folder('z'), file('a'), folder('y')]
    expect(sorted(entries, 'name')).toEqual(['y', 'z', 'a', 'b'])
    expect(sorted(entries, 'name', true)).toEqual(['z', 'y', 'b', 'a'])
    expect(sorted(entries, 'size', true).slice(0, 2)).toEqual(['y', 'z'])
  })

  test('an unknown size or time is last in both directions, and not a zero', () => {
    const nothing = { size: null, mtime: null }
    const entries = [file('x', nothing), file('empty', { size: 0 }), file('y', nothing), file('big', { size: 9 }), file('z', nothing)]
    for (const list of [entries, entries.toReversed()]) {
      expect(sorted(list, 'size')).toEqual(['empty', 'big', 'x', 'y', 'z'])
      expect(sorted(list, 'size', true)).toEqual(['big', 'empty', 'x', 'y', 'z'])
      expect(sorted(list, 'mtime', true)).toEqual(['big', 'empty', 'x', 'y', 'z'])
    }
  })

  test('folders whose size is known are in its order, and before the others', () => {
    const rows = toRows([folder('a'), folder('b'), folder('c'), file('d', { size: 5 })])
    const counted = new Map([['b', 3], ['c', 7]])
    const names = (descending: boolean) => sortRows(rows, { column: 'size', descending }, nameOrder(['en']), counted).map(({ entry }) => entry.name)
    expect(names(false)).toEqual(['b', 'c', 'a', 'd'])
    expect(names(true)).toEqual(['c', 'b', 'a', 'd'])
  })

  test('hits are sorted by the folder that they are in', () => {
    const entries = [file('z', { path: 'z' }), file('b', { path: 'x10/b' }), file('c', { path: 'x9/c' }), file('a', { path: 'x9/a' })]
    expect(sorted(entries, 'folder')).toEqual(['z', 'a', 'c', 'b'])
    expect(sorted(entries, 'folder', true)).toEqual(['b', 'a', 'c', 'z'])
  })

  test('times are compared as times, whatever their time zone', () => {
    const entries = [
      file('later', { mtime: '2026-03-01T10:30:00.5Z' }),
      file('first', { mtime: '2026-03-01T12:00:00+03:00' }),
      file('second', { mtime: '2026-03-01T10:30:00Z' }),
    ]
    expect(sorted(entries, 'mtime')).toEqual(['first', 'second', 'later'])
  })

  test('the same size is sorted by name, and the list that came in stays as it was', () => {
    const rows = toRows([file('b'), file('a')])
    expect(sortRows(rows, { column: 'size', descending: true }, nameOrder(['en'])).map((row) => row.entry.name)).toEqual(['a', 'b'])
    expect(rows.map((row) => row.entry.name)).toEqual(['b', 'a'])
  })
})

describe('rows', () => {
  test('entries with the same name have their own keys and are marked', () => {
    const rows = toRows([file('a'), file('a'), folder('a'), file('b')])
    expect(new Set(rows.map((row) => row.key)).size).toBe(4)
    expect(rows.map((row) => row.problem)).toEqual(['twice', 'twice', 'twice', null])
  })

  test('names that are not valid text are different although they look the same', () => {
    const rows = toRows([file('a\ufffd', { path_b64: 'Yf8' }), file('a\ufffd', { path_b64: 'Yf4' })])
    expect(rows.map((row) => row.problem)).toEqual(['bytes', 'bytes'])
    expect(rows[0]?.key).not.toBe(rows[1]?.key)
  })

  test('the key of an ordinary folder follows from its path', () => {
    expect(toRows([folder('a/b')])[0]?.key).toBe(keyFor({ kind: 'folder', path: 'a/b' }))
  })
})

test('what is deleted for good is not what has the same name now', () => {
  const place = { connection: 'c_1', path: 'photos' }
  const now = { state: 'active' as const, finished_at: null }
  expect([...leavingFrom(place, [aDelete(now)], null).values()]).toEqual(['being deleted', 'being deleted'])
  expect(leavingFrom(place, [anErase(now)], null).size).toBe(0)
})

describe('what is visible', () => {
  test('the filter takes letters for the same that people type for each other', () => {
    const rows = toRows([file('Çalışma.txt'), file('Budget.xlsx')])
    expect(visibleRows(rows, 'calis', false).rows).toHaveLength(1)
    expect(visibleRows(rows, 'ÇALIŞ', false).rows).toHaveLength(1)
    // As a search in the folders below does.
    expect(visibleRows(rows, '*.txt', false).rows).toHaveLength(1)
  })

  test('it counts what it leaves out', () => {
    const rows = toRows([file('.env'), file('.a'), file('a'), file('b'), file('c')])
    expect(visibleRows(rows, 'a', false)).toMatchObject({ hidden: 2, filtered: 2 })
    expect(visibleRows(rows, 'a', false).rows).toHaveLength(1)
    expect(visibleRows(rows, 'a', true)).toMatchObject({ hidden: 0, filtered: 3 })
    expect(visibleRows(rows, '', true).rows).toHaveLength(5)
  })

  test('what is just being copied into a folder is not there yet, but what was left behind is', () => {
    const rows = toRows([file('fb-x.partial'), file('.fb-y.partial'), folder('fb-z.partial'), file('a')])
    expect(visibleRows(rows, '', false, true)).toMatchObject({ rows: [{ entry: { name: 'fb-z.partial' } }, { entry: { name: 'a' } }], hidden: 0, trash: false })
    expect(visibleRows(rows, '', false).rows).toHaveLength(3)
    expect(visibleRows(rows, '', true, true).rows).toHaveLength(4)
  })
})

describe('what is foreign in an encrypted folder', () => {
  const foreign = (name: string, more: Partial<Entry> = {}) => file(name, { kind: 'foreign', ...more })

  test('takes nothing away from the one of our own that has the same name', () => {
    const rows = toRows([file('a.txt'), foreign('a.txt'), foreign('b'), foreign('b')])
    expect(rows.map(({ problem }) => problem)).toEqual([null, 'foreign', 'foreign', 'foreign'])
    expect(new Set(rows.map(({ key }) => key)).size).toBe(4)
    // Only ours is on its way out.
    expect(markLeaving(rows, new Map([['a.txt', 'being deleted']])).map(({ leaving }) => leaving)).toEqual(['being deleted', undefined, undefined, undefined])
  })

  test('is sorted by the size that it has at the server', () => {
    expect(sorted([foreign('small', { size: 2 }), file('large', { size: 9 }), foreign('folder', { size: null }), foreign('middle', { size: 5 })], 'size')).toEqual(['small', 'middle', 'large', 'folder'])
  })
})

test('a lock is only at a folder that can be opened', () => {
  const vault = { label: 'Vault' } as Connection
  const rows = markLocks(toRows([folder('old'), file('new'), folder('twice'), folder('twice')]), new Map([['old', vault], ['new', vault], ['twice', vault]]))
  expect(rows.map(({ lock }) => lock)).toEqual(['Vault', undefined, undefined, undefined])
})
