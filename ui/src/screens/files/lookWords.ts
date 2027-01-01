import { type Glance, textOf } from '../../engine/preview'
import type { Entry, EntryKind, Info } from '../../engine/types'
import { formatBytes, formatCount, formatSecond, plural, unknown } from '../../lib/format'
import { visibleText } from '../../lib/text'
import type { Row } from './rows'

// What the preview and the details say.

const formats: Partial<Record<string, string>> = { png: 'PNG', jpeg: 'JPEG', gif: 'GIF', webp: 'WebP' }

/** What stands below a picture or a text. */
export function glanceText(glance: Glance): string {
  const { kind, format, width, height, moves, whole, bytes, size } = glance
  if (kind === 'picture') {
    const what = `${formats[format] ?? ''} picture, ${formatCount(width)} × ${formatCount(height)} pixels.`
    const read = `The whole file was read for it, ${formatBytes(bytes)}.`
    return [what, moves && 'It has more than one picture, and this is the first one.', read].filter(Boolean).join(' ')
  }
  if (whole) return `All of the text, in ${format}.`
  // The engine sends UTF-8, which can have more bytes than all of a file in UTF-16. In that, each unit of a string has two of them, and the mark too.
  const shown = format === 'UTF-16' ? 2 * textOf(glance).length + 2 : bytes
  return `The beginning of the text, in ${format}: ${formatBytes(shown)} of ${size === null ? 'more' : formatBytes(size)}.`
}

/** Why a row has no preview, as far as nobody has to ask for that. Null if somebody has to. */
export function whyNoPreview(rows: readonly Row[]): string | null {
  const [row] = rows
  if (!row) return 'Choose a file in the list to see what is in it.'
  if (rows.length > 1) return 'Several things are selected. Choose one file to see what is in it.'
  if (row.problem === 'foreign' && row.entry.why) return `This ${visibleText(row.entry.why)}.`
  if (row.problem === 'foreign') return 'This is not encrypted with the password of this folder, so nobody can open it here.'
  return cannotAsk(row) ?? noFile[row.entry.kind] ?? null
}

const noFile: Partial<Record<EntryKind, string>> = {
  folder: 'This is a folder. Open it to see what is in it.',
  link: 'This is a symbolic link. filebridge does not follow it here.',
  special: 'This is a pipe, a socket or a device, and has no content that could be shown.',
}

function cannotAsk({ problem }: Row): string | null {
  if (problem === 'bytes') return 'The name of this file is not valid text, so filebridge cannot open it yet.'
  if (problem === 'twice') return 'Another entry has the same name, and filebridge cannot tell them apart.'
  return null
}

/** Why nobody can ask the server about a row. */
export function whyNoDetails(row: Row): string | null {
  if (row.problem !== 'foreign') return cannotAsk(row)
  const what = row.entry.why ? visibleText(row.entry.why) : 'is not encrypted with the password of this folder'
  return `This ${what}. The list shows all that is known of it.`
}

export type Line = readonly [name: string, value: string]

/** Groups of lines. What can be changed one day stands together. */
export interface Part {
  title: string
  lines: readonly Line[]
}

const kindNames: Record<EntryKind, string> = {
  file: 'File',
  folder: 'Folder',
  link: 'Symbolic link',
  special: 'Pipe, socket or device',
  foreign: 'Not encrypted',
}

const sizeOf = ({ size }: Pick<Entry, 'size'>) => (size === null ? unknown : size < 1000 ? formatBytes(size) : `${formatBytes(size)} (${formatCount(size)} bytes)`)

const said = (...all: readonly (Line | false)[]): Line[] => all.filter((line) => line !== false).filter(([, value]) => value !== '')
const at = (time: string | null) => (time === null ? '' : formatSecond(time))

/** Everything about one thing, and at the end what the server does not say. The command line has the same names. */
export function infoParts(info: Info, sha256: string | null): Part[] {
  const isFile = info.kind === 'file'
  const hashes = { ...info.hashes, ...(sha256 !== null && { 'SHA-256': sha256 }) }
  const missing = [
    isFile && info.size === null && 'size',
    info.mtime === null && 'changed',
    info.created === null && 'created',
    info.mode === '' && 'permissions',
    info.owner === '' && 'owner',
  ].filter((each) => each !== false)
  const parts: Part[] = [
    {
      title: 'General',
      lines: said(
        ['Place', info.shown],
        ['Kind', kindNames[info.kind]],
        ['Type', info.type],
        isFile && info.size !== null && ['Size', sizeOf(info)],
        ['Changed', at(info.mtime)],
        ['Created', at(info.created)],
        ['Last read', at(info.read)],
        ['Leads to', info.leads_to],
        info.encrypted && ['Encrypted', 'Yes, the server has it only in an encrypted form'],
      ),
    },
    { title: 'Permissions', lines: said(['Permissions', info.mode], ['Owner', info.owner], ['Group', info.group]) },
    { title: 'Checksums', lines: Object.entries(hashes) },
    { title: 'What the service says', lines: Object.entries(info.more) },
    { title: 'Not known', lines: missing.length === 0 ? [] : [['The server does not say', missing.join(', ')]] },
  ]
  return parts.filter((part) => part.lines.length > 0)
}

/** What is known of several things without a question to the server. */
export function manyLines(rows: readonly Row[]): Line[] {
  const files = rows.filter(({ entry }) => entry.kind === 'file').map(({ entry }) => entry)
  const folders = rows.filter(({ entry }) => entry.kind === 'folder').length
  const others = rows.length - files.length - folders
  const what = [files.length > 0 && plural(files.length, 'file'), folders > 0 && plural(folders, 'folder'), others > 0 && plural(others, 'other thing')].filter(Boolean)
  const known = files.flatMap(({ size }) => (size === null ? [] : [size]))
  const bytes = known.reduce((sum, size) => sum + size, 0)
  const times = files.flatMap(({ mtime }) => (mtime === null ? [] : [Date.parse(mtime)])).filter((time) => !Number.isNaN(time))
  const lines: Line[] = [['Number', what.length > 1 ? `${formatCount(rows.length)}: ${what.join(', ')}` : what.join('')]]
  if (known.length > 0) {
    lines.push(['Size', `${known.length < files.length ? 'At least ' : ''}${sizeOf({ size: bytes })}${folders > 0 ? ', without what is in the folders' : ''}`])
  }
  if (known.length < files.length) lines.push(['Without a size', plural(files.length - known.length, 'file')])
  if (times.length > 0) {
    const [first, last] = [times.reduce((a, b) => Math.min(a, b)), times.reduce((a, b) => Math.max(a, b))].map((time) => formatSecond(new Date(time).toISOString()))
    lines.push(['Changed', first === last ? String(first) : `From ${first} to ${last}`])
  }
  if (times.length < files.length) lines.push(['Without a time', plural(files.length - times.length, 'file')])
  return lines
}
