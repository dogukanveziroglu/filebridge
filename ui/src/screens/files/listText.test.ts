import { expect, test } from 'vitest'
import type { Entry } from '../../engine/types'
import { formatTime } from '../../lib/format'
import { listText, whatText } from './listText'
import { toRows } from './rows'

const entry = (name: string, more: Partial<Entry> = {}): Entry => ({ name, path: `web/${name}`, kind: 'file', size: 7, mtime: null, ...more })
const nameIn = (name: string) => listText(toRows([entry(name)]), 'table').slice('Name\tKind\tSize in bytes\tChanged\n'.length)

test('a spreadsheet gets no formula and no other rows from a name', () => {
  const cells = {
    'a.txt': 'a.txt',
    'Çalışma-1 = 2.txt': 'Çalışma-1 = 2.txt',
    '=1+1': "'=1+1",
    '+49 30.txt': "'+49 30.txt",
    '-draft': "'-draft",
    '@SUM(A1)': "'@SUM(A1)",
    ' =1+1': "' =1+1",
    '\t=1+1': `"'\t=1+1"`,
    '\n@a': `"'\n@a"`,
    '=HYPERLINK("http://x","y")': `"'=HYPERLINK(""http://x"",""y"")"`,
    'a\tb': '"a\tb"',
    'a\r\nb': '"a\r\nb"',
    'say "hi"': '"say ""hi"""',
    "'quoted'": "'quoted'",
  }
  expect(Object.fromEntries(Object.keys(cells).map((name) => [name, nameIn(name)]))).toEqual(
    Object.fromEntries(Object.entries(cells).map(([name, cell]) => [name, `${cell}\tfile\t7\t`])),
  )
})

test('the table has exact sizes, and nothing where nobody knows', () => {
  const mtime = '2026-01-02T03:04:05Z'
  const rows = toRows([entry('photos', { kind: 'folder', size: null, mtime }), entry('a', { size: 1_234_567 }), entry('b', { size: null }), entry('c', { size: 0 })])
  expect(listText(rows, 'table').split('\n')).toEqual([
    'Name\tKind\tSize in bytes\tChanged',
    `photos\tfolder\t\t${formatTime(mtime)}`,
    'a\tfile\t1234567\t',
    'b\tfile\t\t',
    'c\tfile\t0\t',
  ])
})

test('names and paths have one line each, in the order of the list', () => {
  const rows = toRows([entry('b.txt'), entry('a\nrm -rf x'), entry('\u202egpj.exe')])
  expect(listText(rows, 'names')).toBe('b.txt\na\\x0arm -rf x\n\\u202egpj.exe')
  expect(listText(rows.slice(0, 2), 'paths', '/srv')).toBe('/srv/web/b.txt\n/srv/web/a\\x0arm -rf x')
  expect(listText(rows.slice(0, 1), 'paths', 'my-bucket')).toBe('web/b.txt')
})

test('a few words say what some rows are', () => {
  const folder = entry('photos', { kind: 'folder' })
  expect(whatText(toRows([entry('a\nb')]))).toBe(String.raw`"a\x0ab"`)
  expect(whatText(toRows([entry('a'), entry('b')]))).toBe('2 files')
  expect(whatText(toRows([folder, entry('b', { kind: 'folder' })]))).toBe('2 folders')
  expect(whatText(toRows([folder, entry('b')]))).toBe('2 entries')
})
