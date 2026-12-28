import { formatTime, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { fieldText } from './place'
import type { Row } from './rows'

/** A list as text: one name or one whole path in each line, or a table for a spreadsheet. */
export type ListForm = 'names' | 'paths' | 'table'

/**
 * The rows as text, in their order. Names and paths are written as the page shows them, so a line break in one
 * makes no second line, and no hidden character gets into a terminal. The table has the names as they are.
 */
export function listText(rows: readonly Row[], form: ListForm, root = ''): string {
  if (form === 'names') return rows.map(({ entry }) => visibleText(entry.name)).join('\n')
  if (form === 'paths') return rows.map(({ entry }) => visibleText(fieldText(entry.path, root))).join('\n')
  const lines = rows.map(({ entry: { name, kind, size, mtime } }) => [
    cell(name),
    kind,
    // What nobody knows is empty, and never a zero.
    kind === 'file' && size !== null ? String(size) : '',
    mtime === null ? '' : formatTime(mtime),
  ])
  return [['Name', 'Kind', 'Size in bytes', 'Changed'], ...lines].map((line) => line.join('\t')).join('\n')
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
  if (rows.length === 1 && first) return `"${visibleText(first.entry.name)}"`
  const kind = (['file', 'folder'] as const).find((each) => rows.every(({ entry }) => entry.kind === each))
  return kind ? plural(rows.length, kind) : plural(rows.length, 'entry', 'entries')
}
