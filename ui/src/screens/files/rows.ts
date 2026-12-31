import type { Sort } from '../../components/VirtualList'
import { pathsIn } from '../../engine/lens'
import { isTemporary, isTrash } from '../../engine/trash'
import type { Connection, Entry, Location, Transfer } from '../../engine/types'
import type { Followed } from '../../engine/walks'
import { fitting } from '../../lib/match'
import { doingOf } from '../transfers/words'
import { parentOf } from './place'

export interface Row {
  key: string
  entry: Entry
  /**
   * Why the engine cannot be asked for exactly this entry: its name is not valid text, or another entry has the same name,
   * which Google Drive and object stores allow. What is `foreign` in an encrypted folder can only be looked at.
   */
  problem: 'bytes' | 'twice' | 'foreign' | null
  /** The encrypted folder that is at this place, by the name of its connection. */
  lock?: string
  /** What a transfer is doing with it, such as "being deleted". Soon it will not be here any more. */
  leaving?: string
  /** It was cut, and moves as soon as somebody pastes it. */
  isCut?: boolean
  /** What is known of the size of a folder, if somebody wants to know it. */
  size?: Followed
}

/** Gives every entry a key of its own, also if two of them have the same name. */
export function toRows(entries: readonly Entry[]): Row[] {
  const names = new Map<string, number>()
  for (const entry of entries) names.set(nameOf(entry), (names.get(nameOf(entry)) ?? 0) + 1)
  const seen = new Map<string, number>()
  return entries.map((entry) => {
    const twice = (names.get(nameOf(entry)) ?? 0) > 1
    let key = keyFor(entry)
    if (twice) {
      const count = (seen.get(key) ?? 0) + 1
      seen.set(key, count)
      if (count > 1) key += `#${count}`
    }
    return { key, entry, problem: entry.kind === 'foreign' ? 'foreign' : entry.path_b64 !== undefined ? 'bytes' : twice ? 'twice' : null }
  })
}

/** One of our own can have the name that something foreign has at the server, and is still the only one that can be asked for. */
const nameOf = ({ kind, path }: Entry) => (kind === 'foreign' ? `\0${path}` : path)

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
 * always last, so that an unknown size does not look like the smallest one. `counted` are the sizes of folders, by path.
 */
export function sortRows(
  rows: readonly Row[],
  sort: Sort,
  compare: (a: string, b: string) => number,
  counted?: ReadonlyMap<string, number>,
): Row[] {
  const sign = sort.descending ? -1 : 1
  const valueOf = ({ entry }: Row): number | null => {
    if (sort.column === 'size') return entry.kind === 'folder' ? (counted?.get(entry.path) ?? null) : entry.size
    const time = sort.column === 'mtime' && entry.mtime !== null ? Date.parse(entry.mtime) : Number.NaN
    return Number.isNaN(time) ? null : time
  }
  const byName = (a: Row, b: Row) => compare(a.entry.name, b.entry.name) || (a.key < b.key ? -1 : 1)
  return rows
    .map((row) => ({ row, folder: row.entry.kind === 'folder', value: valueOf(row) }))
    .toSorted((a, b) => {
      if (a.folder !== b.folder) return a.folder ? -1 : 1
      if (sort.column === 'name') return sign * byName(a.row, b.row)
      if (sort.column === 'folder') return sign * compare(parentOf(a.row.entry.path), parentOf(b.row.entry.path)) || byName(a.row, b.row)
      if (a.value === b.value) return byName(a.row, b.row)
      if (a.value === null) return 1
      if (b.value === null) return -1
      return sign * (a.value - b.value)
    })
    .map(({ row }) => row)
}

export interface Visible {
  rows: readonly Row[]
  /** How many are left out because they are hidden files. A trash is not counted. */
  hidden: number
  /** True if a trash of filebridge is here and left out. */
  trash: boolean
  /** How many are left out because the filter does not match. */
  filtered: number
}

/**
 * The rows to show. Hidden files are those whose name begins with a dot, and a trash of filebridge
 * under each of its names. The user has not made it, so it does not count as something of his. Neither do files that are
 * just being copied into this folder (`isFilling`). Without that, a file with such a name was left behind, and somebody has to see it.
 */
export function visibleRows(rows: readonly Row[], filter: string, showHidden: boolean, isFilling = false): Visible {
  const others = showHidden || !isFilling ? rows : rows.filter(({ entry }) => entry.kind === 'folder' || !isTemporary(entry.name))
  const own = showHidden ? rows : others.filter(({ entry }) => !isTrashFolder(entry))
  const all = showHidden ? rows : own.filter(({ entry }) => !entry.name.startsWith('.'))
  const fits = fitting(filter)
  const matching = filter === '' ? all : all.filter(({ entry }) => fits(entry.name))
  return {
    rows: matching,
    hidden: own.length - all.length,
    trash: own.length < others.length,
    filtered: all.length - matching.length,
  }
}

export function isTrashFolder({ kind, name }: Entry): boolean {
  return kind === 'folder' && isTrash(name)
}

export type Leaving = ReadonlyMap<string, string>

const doing: Partial<Record<string, string>> = {
  delete: 'being deleted',
  move: 'being moved',
  rename: 'being renamed',
}

/**
 * The paths in a folder that a transfer takes away, and what it does with them. A restore and an erase take
 * nothing away: their sources are old places, and what is there now has only the same name. Somebody can also do that through another one of
 * the `connections` that shows the folder.
 */
export function leavingFrom(place: Location | null, transfers: readonly Transfer[] | null, connections: readonly Connection[] | null): Leaving {
  const paths = new Map<string, string>()
  if (!place) return paths
  const pathsHere = pathsIn(place, connections ?? [])
  for (const transfer of transfers ?? []) {
    const word = doing[doingOf(transfer)]
    if (word === undefined || transfer.finished_at !== null) continue
    for (const path of transfer.sources.flatMap(pathsHere)) if (path !== '' && parentOf(path) === place.path) paths.set(path, word)
  }
  return paths
}

/** The same rows, with a note at those that go away. */
export function markLeaving(rows: readonly Row[], leaving: Leaving): readonly Row[] {
  if (leaving.size === 0) return rows
  return rows.map((row) => {
    const word = row.problem === 'foreign' ? undefined : leaving.get(row.entry.path)
    return word === undefined ? row : { ...row, leaving: word }
  })
}

/** The same rows, with a lock at the folders in which an encrypted one is, see `encryptedIn`. */
export function markLocks(rows: readonly Row[], locks: ReadonlyMap<string, Connection>): readonly Row[] {
  if (locks.size === 0) return rows
  return rows.map((row) => {
    const lock = row.entry.kind === 'folder' && row.problem === null ? locks.get(row.entry.path) : undefined
    return lock === undefined ? row : { ...row, lock: lock.label }
  })
}

/** The same rows, with what is known of the sizes of folders. */
export function markSizes(rows: readonly Row[], sizes: ReadonlyMap<string, Followed>): readonly Row[] {
  if (sizes.size === 0) return rows
  return rows.map((row) => {
    const size = row.entry.kind === 'folder' && row.problem === null ? sizes.get(row.entry.path) : undefined
    return size === undefined ? row : { ...row, size }
  })
}
