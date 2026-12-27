import type { Tone } from '../../components/Badge'
import { errorTitle } from '../../engine/errors'
import type { TrashEntry, TrashTotals } from '../../engine/types'
import type { IconName } from '../../icons/Icon'
import { formatBytes, formatCount, plural } from '../../lib/format'

// The sentences about single entries of the trash, and about what goes for good.

export interface Note {
  tone: Tone
  icon: IconName
  text: string
  tip: string
}

/** What the user should know about an entry before anything else, or null. */
export function noteOf({ erasing, restoring, incomplete, unclear, problem, holds }: TrashEntry): Note | null {
  if (erasing) return { tone: 'danger', icon: 'trash', text: 'being deleted for good', tip: 'Nobody can bring it back' }
  if (restoring) return { tone: 'neutral', icon: 'waiting', text: 'being put back', tip: 'This is being put back' }
  if (incomplete) {
    return { tone: 'danger', icon: 'warning', text: 'A part of it may be gone', tip: 'It cannot be put back any more, only deleted for good' }
  }
  if (isMissing({ problem })) {
    return { tone: 'danger', icon: 'error', text: 'Not found at its place', tip: 'Its disk may be away, or another program has deleted it' }
  }
  if (problem) return { tone: 'danger', icon: 'error', text: errorTitle(problem), tip: 'This is why the last try has failed' }
  if (unclear) {
    return { tone: 'warn', icon: 'warning', text: 'It may not be here', tip: 'Nobody knows whether all of it has got here. Look at its old place, too' }
  }
  if (holds > 0) {
    const text = `${plural(holds, 'other entry', 'other entries')} inside`
    return { tone: 'neutral', icon: 'info', text, tip: 'What is inside of this folder and in this list too goes with it' }
  }
  return null
}

/** Whether nothing was found where an entry should be. */
export function isMissing({ problem }: Pick<TrashEntry, 'problem'>): boolean {
  return problem?.code === 'path_not_found'
}

/** Whether a transfer works with it already, so that nobody can ask for anything else. */
export function isBusy({ restoring, erasing }: TrashEntry): boolean {
  return restoring || erasing
}

/** What an erase takes. It is a part of the totals of the engine. */
export type Numbers = Omit<TrashTotals, 'seen'>

const placeOf = ({ connection }: TrashEntry, path: string) => `${connection}:${path}`

/** The numbers of some entries. What is inside of one of them, and is none of them, goes with it. A link holds nothing. */
export function numbersOf(entries: readonly TrashEntry[]): Numbers {
  const holders = entries.filter(({ kind }) => kind === null || kind === 'folder')
  const places = new Set(holders.map((entry) => placeOf(entry, entry.place)))
  const isInside = (entry: TrashEntry) => {
    const parts = entry.place.split('/')
    return parts.some((_, n) => n > 0 && places.has(placeOf(entry, parts.slice(0, n).join('/'))))
  }
  const outer = entries.filter((entry) => !isInside(entry))
  return {
    things: entries.length,
    replaced: entries.filter(({ replaced }) => replaced).length,
    bytes: entries.reduce((sum, { size }) => sum + (size ?? 0), 0),
    unsized: entries.filter(({ size }) => size === null).length,
    left: 0,
    holds: outer.reduce((sum, { holds }) => sum + holds, 0) - (entries.length - outer.length),
  }
}

/** What goes and what stays, for the question before it. Nothing is said to be known that nobody has counted. */
export function whatGoes({ things, bytes, unsized, left, holds }: Numbers): string[] {
  const one = things === 1
  return [
    unsized === things
      ? `Nobody has counted how large ${one ? 'it is' : 'they are'}.`
      : `${one ? 'It has' : 'The files have'} ${formatBytes(bytes)}.${unsized > 0 ? ` Nobody has counted the other ${formatCount(unsized)}, such as folders.` : ''}`,
    holds > 0 &&
      `${plural(holds, 'more thing')} of this list ${holds === 1 ? 'is' : 'are'} inside of ${one ? 'it' : 'them'} and ${holds === 1 ? 'goes' : 'go'} too. ` +
        `Put ${holds === 1 ? 'it' : 'them'} back first if you want to keep ${holds === 1 ? 'it' : 'them'}.`,
    left > 0 &&
      // Some of them can be on their way to their end already.
      `This does not touch ${plural(left, 'other thing')}, because another transfer works with ${left === 1 ? 'it' : 'them'} or nobody knows whether all of it is there.`,
    `Nobody can bring ${one ? 'it' : 'them'} back.`,
  ].filter((text) => text !== false)
}
