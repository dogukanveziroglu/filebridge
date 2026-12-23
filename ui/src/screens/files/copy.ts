import type { Location, NewTransfer, OnConflict } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { isWithin, samePlace } from './place'
import type { Row } from './rows'

/** The rows of one folder that somebody wants to copy. */
export interface Picked {
  from: Location
  rows: readonly Row[]
  /** True if everything was selected, but not everything has been read yet. */
  partial?: boolean
}

/** Why these rows cannot go there, or null if they can. */
export function refusal({ from, rows, partial }: Picked, target: Location): string | null {
  if (samePlace(from, target)) return 'The files are in this folder already.'
  if (partial) return 'You have selected everything, but this folder is still being read. Copy it when the list is complete.'
  const itself =
    from.connection === target.connection &&
    rows.find(({ entry }) => entry.kind === 'folder' && isWithin(entry.path, target.path))
  return itself ? `The folder "${visibleText(itself.entry.name)}" cannot be copied into itself.` : null
}

// The engine takes bodies up to 1 MiB, and 20,000 files with long names are more than that.
const mostBytes = 1_000_000

/**
 * The requests for a copy: one, or a few if there are very many files. Rows that the engine
 * cannot be asked for exactly are not in them. Copying another file with the same name instead,
 * and calling that done, would be worse than not copying it.
 */
export function copyRequests(
  { from, rows }: Picked,
  target: Location,
  onConflict: OnConflict,
  limit = mostBytes,
): { requests: NewTransfer[]; leftOut: Row[] } {
  const encoder = new TextEncoder()
  const requests: NewTransfer[] = []
  let room = 0
  for (const { entry, problem } of rows) {
    if (problem !== null) continue
    const source = { connection: from.connection, path: entry.path }
    const bytes = encoder.encode(JSON.stringify(source)).length + 1
    let request = requests.at(-1)
    if (!request || bytes > room) {
      request = { sources: [], target, on_conflict: onConflict }
      requests.push(request)
      room = limit
    }
    request.sources.push(source)
    room -= bytes
  }
  return { requests, leftOut: rows.filter(({ problem }) => problem !== null) }
}

/** What to tell the user about rows that were not copied. */
export function leftOutText(rows: readonly Row[]): string {
  const [first] = rows
  if (!first) return ''
  const name = `"${visibleText(first.entry.name)}"`
  const what = rows.length === 1 ? `${name} was not copied` : `${name} and ${rows.length - 1} more were not copied`
  const why = [
    rows.some(({ problem }) => problem === 'bytes') &&
      'filebridge can copy names that are not valid text only with the folder that they are in',
    rows.some(({ problem }) => problem === 'twice') &&
      'filebridge cannot tell entries with the same name in one folder apart',
  ].filter((part) => part !== false)
  return `${what}: ${why.join(', and ')}.`
}
