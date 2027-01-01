import { expect, test } from 'vitest'
import type { Entry, Walk } from '../../engine/types'
import { formatTime } from '../../lib/format'
import { listText, whatText } from './listText'
import { type Row, toRows } from './rows'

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

test('the table of hits has the folder of each, and the sizes of folders that are known for certain', () => {
  const walk: Walk = { id: 'w_1', state: 'done', reason: null, folders: 1, files: 2, bytes: 70, requests: 0, unsized: 0, unknown: 0, unread: 0, problems: [], is_proven: true, hits: [], next: null }
  const rows = toRows([entry('a', { path: '=x/a' }), entry('b', { path: 'b' }), ...['c', 'd', 'e'].map((name) => entry(name, { kind: 'folder', size: null }))])
  const counted = (more: Partial<Walk>, end: 'done' | null = 'done') => ({ walk: { ...walk, ...more }, hits: [], end, error: null, isAnswered: false })
  const [a, b, c, d, e] = rows as [Row, Row, Row, Row, Row]
  const known = [a, b, { ...c, size: counted({}) }, { ...d, size: counted({ unread: 1 }) }, { ...e, size: counted({}, null) }]
  expect(listText(known, 'table', '', true).split('\n')).toEqual([
    'Name\tFolder\tKind\tSize in bytes\tChanged',
    "a\t'=x\tfile\t7\t",
    'b\t\tfile\t7\t',
    'c\tweb\tfolder\t70\t',
    'd\tweb\tfolder\t\t',
    'e\tweb\tfolder\t\t',
  ])
})

test('names and paths have one line each, in the order of the list', () => {
  const rows = toRows([entry('b.txt'), entry('a\nrm -rf x'), entry('\u202egpj.exe')])
  expect(listText(rows, 'names')).toBe('b.txt\na\\x0arm -rf x\n\\u202egpj.exe')
  expect(listText(rows.slice(0, 2), 'paths', '/srv')).toBe('/srv/web/b.txt\n/srv/web/a\\x0arm -rf x')
  expect(listText(rows.slice(0, 1), 'paths', 'my-bucket')).toBe('web/b.txt')
})

test('the clipboard keeps the ends of names and paths that are too long for the screen', () => {
  const start = 'a'.repeat(4096)
  const rows = toRows([entry(`${start}1.txt`), entry(`${start}2\n\u2066.txt`)])
  const names = [`${start}1.txt`, `${start}2\\x0a\\u2066.txt`]
  expect(listText(rows, 'names')).toBe(names.join('\n'))
  expect(listText(rows, 'paths', '/srv')).toBe(names.map((name) => `/srv/web/${name}`).join('\n'))
})

test('a few words say what some rows are', () => {
  const folder = entry('photos', { kind: 'folder' })
  expect(whatText(toRows([entry('a\nb')]))).toBe(String.raw`"a\x0ab"`)
  expect(whatText(toRows([entry('a'), entry('b')]))).toBe('2 files')
  expect(whatText(toRows([folder, entry('b', { kind: 'folder' })]))).toBe('2 folders')
  expect(whatText(toRows([folder, entry('b')]))).toBe('2 entries')
})
