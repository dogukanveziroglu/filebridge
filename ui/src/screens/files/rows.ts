import type { Sort } from '../../components/VirtualList'
import type { Entry } from '../../engine/types'

export interface Row {
  key: string
  entry: Entry
  /**
   * Why the engine cannot be asked for exactly this entry: its name is not valid text, or
   * another entry has the same name, which Google Drive and object stores allow.
   */
  problem: 'bytes' | 'twice' | null
}

/** Gives every entry a key of its own, also if two of them have the same name. */
export function toRows(entries: readonly Entry[]): Row[] {
  const names = new Map<string, number>()
  for (const { path } of entries) names.set(path, (names.get(path) ?? 0) + 1)
  const seen = new Map<string, number>()
  return entries.map((entry) => {
    const twice = (names.get(entry.path) ?? 0) > 1
    let key = keyFor(entry)
    if (twice) {
      const count = (seen.get(key) ?? 0) + 1
      seen.set(key, count)
      if (count > 1) key += `#${count}`
    }
    return { key, entry, problem: entry.path_b64 !== undefined ? 'bytes' : twice ? 'twice' : null }
  })
}

export function keyFor({ kind, path, path_b64 }: Pick<Entry, 'kind' | 'path' | 'path_b64'>): string {
  // NUL cannot be in a path, so this key never meets one of the others.
  return path_b64 === undefined ? `${kind}:${path}` : `${kind}:\0${path_b64}`
}

/**
 * Compares names like the desktop does: "file 9" is before "file 10", and letters such as ç, ğ
 * and ı are where the alphabet of the user has them.
 */
export function nameOrder(languages: readonly string[]): (a: string, b: string) => number {
  return new Intl.Collator([...languages], { numeric: true }).compare
}

/**
 * Sorts a copy of the rows. Folders are always first, and what the engine does not know is
 * always last, so that an unknown size does not look like the smallest one.
 */
export function sortRows(rows: readonly Row[], sort: Sort, compare: (a: string, b: string) => number): Row[] {
  const sign = sort.descending ? -1 : 1
  const valueOf = ({ entry }: Row): number | null => {
    if (sort.column === 'size') return entry.kind === 'file' ? entry.size : null
    const time = sort.column === 'mtime' && entry.mtime !== null ? Date.parse(entry.mtime) : Number.NaN
    return Number.isNaN(time) ? null : time
  }
  const byName = (a: Row, b: Row) => compare(a.entry.name, b.entry.name) || (a.key < b.key ? -1 : 1)
  return rows
    .map((row) => ({ row, folder: row.entry.kind === 'folder', value: valueOf(row) }))
    .toSorted((a, b) => {
      if (a.folder !== b.folder) return a.folder ? -1 : 1
      if (sort.column === 'name') return sign * byName(a.row, b.row)
      if (a.value === b.value) return byName(a.row, b.row)
      if (a.value === null) return 1
      if (b.value === null) return -1
      return sign * (a.value - b.value)
    })
    .map(({ row }) => row)
}

const marks = /[\u0300-\u036f]/g

/** A text for searching: "Çalışma" and "calisma" are the same, and so are I, İ, ı and i. */
export function fold(text: string): string {
  return text.normalize('NFKD').replace(marks, '').toLowerCase().replaceAll('ı', 'i')
}

export interface Visible {
  rows: readonly Row[]
  /** How many are left out because they are hidden files. */
  hidden: number
  /** How many are left out because the filter does not match. */
  filtered: number
}

/** The rows to show. Hidden files are those whose name begins with a dot. */
export function visibleRows(rows: readonly Row[], filter: string, showHidden: boolean): Visible {
  const all = showHidden ? rows : rows.filter(({ entry }) => !entry.name.startsWith('.'))
  const wanted = fold(filter)
  const matching = wanted === '' ? all : all.filter(({ entry }) => fold(entry.name).includes(wanted))
  return { rows: matching, hidden: rows.length - all.length, filtered: all.length - matching.length }
}
