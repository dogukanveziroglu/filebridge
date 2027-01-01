import { formatTime, plural } from '../../lib/format'
import { visibleLine, visibleName } from '../../lib/text'
import { fieldText, parentOf } from './place'
import type { Row } from './rows'
import { isCounted, whyNotAll } from './walkWords'

/** A list as text: one name or one whole path in each line, or a table for a spreadsheet. */
export type ListForm = 'names' | 'paths' | 'table'

/**
 * The rows as text, in their order. Names and paths are written in full, with the same codes as on the page, so
 * a line break makes no second line, and no hidden character gets into a terminal. The table has the names as they are. With
 * `areHits`, the rows come from many folders, and the table says from which.
 */
export function listText(rows: readonly Row[], form: ListForm, root = '', areHits = false): string {
  if (form === 'names') return rows.map(({ entry }) => visibleLine(entry.name)).join('\n')
  if (form === 'paths') return rows.map(({ entry }) => visibleLine(fieldText(entry.path, root))).join('\n')
  const lines = rows.map((row) => {
    const { name, path, kind, mtime } = row.entry
    const size = bytesOf(row)
    return [
      cell(name),
      ...(areHits ? [cell(fieldText(parentOf(path), root))] : []),
      kind,
      // What nobody knows is empty, and never a zero.
      size === null ? '' : String(size),
      mtime === null ? '' : formatTime(mtime),
    ]
  })
  return [['Name', ...(areHits ? ['Folder'] : []), 'Kind', 'Size in bytes', 'Changed'], ...lines].map((line) => line.join('\t')).join('\n')
}

/** The size of a file, or that of a folder if somebody has counted all of it. "At least" is no number. */
function bytesOf({ entry: { kind, size }, size: counted }: Row): number | null {
  if (kind === 'file' || kind === 'foreign') return size
  return counted && isCounted(counted) && whyNotAll(counted).length === 0 ? (counted.walk?.bytes ?? null) : null
}

/**
 * A name as the cell of a table. A spreadsheet takes one that begins like a formula for a formula, also after a
 * blank, and would work it out: a file at a server could be called like that on purpose.
 */
function cell(name: string): string {
  const text = /^\s*[=+\-@]/.test(name) ? `'${name}` : name
  return /["\t\r\n]/.test(text) ? `"${text.replaceAll('"', '""')}"` : text
}

/** What some rows are, in a few words: "a.txt" with its quotes, "3 files", or "5 entries". */
export function whatText(rows: readonly Row[]): string {
  const [first] = rows
  if (rows.length === 1 && first) return `"${visibleName(first.entry.name)}"`
  const kind = (['file', 'folder'] as const).find((each) => rows.every(({ entry }) => entry.kind === each))
  return kind ? plural(rows.length, kind) : plural(rows.length, 'entry', 'entries')
}
