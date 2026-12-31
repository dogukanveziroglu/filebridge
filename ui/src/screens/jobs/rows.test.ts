import { expect, test } from 'vitest'
import type { RunEntry } from '../../engine/types'
import { hasBox, isEntryRow, isFolderRow, isStopped, outOf, treeOf, withChoice } from './rows'

const entry = (path: string, more: Partial<RunEntry> = {}): RunEntry => ({
  id: path, path, kind: 'file', group: 'new', step: 'copy', to: 'b', from: '', a: null, b: null, files: 0, bytes: 0, along: 0, choices: ['do', 'leave', 'never'], choice: 'do', state: 'open', error: null, trash: '', ...more,
})

test('the rows get a line for each folder on the way to them, with the ticks below it', () => {
  const out = { choice: 'leave', step: 'none' } as const
  const rows = treeOf([entry('a.txt'), entry('photos/x.jpg'), entry('photos/2019/y.jpg', out), entry('photos/2019/z.jpg'), entry('texts/2019/z.txt', out)])
  expect(rows.map((row) => (isFolderRow(row) ? `${'  '.repeat(row.depth)}${row.name}/ ${row.ticks}/${row.boxes}` : isEntryRow(row) ? `${'  '.repeat(row.depth)}${row.entry.path}` : ''))).toEqual([
    'a.txt',
    'photos/ 2/3',
    '  photos/x.jpg',
    '  2019/ 1/2',
    '    photos/2019/y.jpg',
    '    photos/2019/z.jpg',
    'texts/ 0/1',
    '  2019/ 0/1',
    '    texts/2019/z.txt',
  ])
  expect(new Set(rows.map(({ id }) => id)).size).toBe(rows.length)
})

test('without its tick, a file that stays anyway is asked about again', () => {
  expect(outOf(entry('a'))).toBe('leave')
  expect(outOf(entry('a', { group: 'older', choices: ['nothing', 'do', 'leave'] }))).toBe('nothing')
  expect(hasBox(entry('a', { group: 'unclear', choices: ['nothing', 'same', 'leave', 'do'] }))).toBe(false)
  expect(hasBox(entry('a', { group: 'left', choices: [] }))).toBe(false)
  expect(isStopped(entry('a', { group: 'gone', choices: ['do', 'leave'], choice: 'nothing', step: 'none' }))).toBe(true)
})

test('a choice shows at once what it does to the row itself', () => {
  expect(withChoice(entry('a'), 'leave')).toMatchObject({ choice: 'leave', step: 'none' })
  expect(withChoice(entry('a', { group: 'gone', choices: ['do', 'leave'], choice: 'leave', step: 'none' }), 'do')).toMatchObject({ choice: 'do', step: 'delete' })
  expect(withChoice(entry('a', { group: 'gone', choices: ['do', 'leave'] }), 'never')).toMatchObject({ choice: 'do' })
})
