import type { Tone } from '../../components/Badge'
import { errorTitle } from '../../engine/errors'
import type { Connection, TrashEntry, TrashTotals } from '../../engine/types'
import type { IconName } from '../../icons/Icon'
import { formatBytes, formatCount, formatTime, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { baseName, parentOf, placeName } from '../transfers/words'
import type { Tab } from './useTrash'

// The sentences about the trash: its two lists, single entries, and what goes for good.

interface TabWords {
  label: string
  /** Counts the entries. */
  count: (n: number) => string
  /** What the button at the top does. Behind it stands the connection, if only one is shown. */
  empty: string
  /** Why there is nothing to do for that button. */
  nothing: string
  /** Where these things come from, below the tabs. */
  about: string
  /** What stands in an empty list. */
  source: string
}

export const tabWords: Record<Tab, TabWords> = {
  deleted: {
    label: 'Deleted',
    count: (n) => plural(n, 'entry', 'entries'),
    empty: 'Empty the trash',
    nothing: 'Nothing that was deleted is in the trash',
    about:
      'What was deleted is in a folder of filebridge beside its old place, and takes up space there until it is deleted for good.',
    source: 'What you delete in Files comes here first, and can be put back.',
  },
  replaced: {
    label: 'Replaced',
    count: (n) => plural(n, 'old version'),
    empty: 'Delete all old versions',
    nothing: 'No old versions are in the trash',
    about:
      'When a copy replaces a file, the old version goes to a folder of filebridge beside it. It takes up space there until it is deleted for good, and a web server that shows the folder shows it too.',
    source: 'When a copy replaces a file, the old version comes here, and can be put back. If its name is taken by then, it gets another one.',
  },
}

/** What stands in the place of the rows. `place` is a connection, and `others` what the other list has. */
export function emptyTitle(tab: Tab, place: string | null, others: number | null): string {
  const from = place === null ? '' : ` from "${visibleText(place)}"`
  if (tab === 'replaced') return `No old versions${from} are in the trash`
  if (others !== 0) return `Nothing that was deleted${from} is in the trash`
  return place === null ? 'The trash is empty' : `Nothing${from} is in the trash`
}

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

/**
 * Whether a warning of a restore only says that something has got another name, or how many more warnings there are:
 * the engine shows ten of these and fifty in all. A warning has no code. If the engine ever says this in other
 * words, the user sees it like every other warning.
 */
export function isAboutName(warning: string): boolean {
  return /^".*" exists already there, so it is called ".*" now\.$/.test(warning) || warning.startsWith('Warnings that are not shown here: ')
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

/** Whether only old versions go, and nothing that somebody has deleted. */
const areOld = ({ things, replaced }: Numbers) => replaced === things

/** The question before something goes for good. `only` is the only thing that was chosen. */
export function questionFor(numbers: Numbers, only?: TrashEntry): string {
  if (!only) return `Delete ${plural(numbers.things, areOld(numbers) ? 'old version' : 'thing')} for good?`
  const name = `"${visibleText(baseName(only.path))}"`
  // All old versions of a file have its name, and only the time tells them apart.
  return `Delete ${only.replaced ? `the old version of ${name} from ${formatTime(only.deleted_at)}` : name} for good?`
}

/** Where the chosen things were, and until when, so that nobody says yes to others than those that he means. */
export function whereTheyWere(entries: readonly TrashEntry[], connections: readonly Connection[] | null): string {
  const folders = new Map(
    entries.map(({ connection, path }) => {
      const folder = { connection, path: parentOf(path) }
      return [`${connection}:${folder.path}`, `"${placeName(folder, connections)}"`]
    }),
  )
  const [folder] = folders.values()
  const place = folders.size === 1 ? folder : `${formatCount(folders.size)} folders`
  const times = entries.map(({ deleted_at: time }) => time).toSorted((a, b) => Date.parse(a) - Date.parse(b))
  const [first, last] = [times[0], times.at(-1)].map((time) => formatTime(time ?? null))
  if (entries.length === 1) return `It was in ${place} until ${first}.`
  return `They were in ${place}${first === last ? '' : `, the first one until ${first} and the last one`} until ${last}.`
}

/**
 * What one of the buttons at the top deletes, and what it leaves. `others` is what the other list has, and `holds`
 * how much of that goes too, because it is inside of a folder.
 */
export function whatIsEmptied(tab: Tab, place: string, others: number | null, holds: number): string {
  if (tab === 'replaced') return `These are all old versions from ${place}.${others === 0 ? '' : ' What was deleted stays in the trash.'}`
  const but = holds === 0 ? '' : ', except for those inside of a folder that goes'
  return `This empties the trash of ${place}.${others === 0 ? '' : ` Old versions of files that were replaced stay there${but}.`}`
}

/** What goes and what stays, for the question before it. Nothing is said to be known that nobody has counted. */
export function whatGoes(numbers: Numbers): string[] {
  const { things, bytes, unsized, left, holds } = numbers
  const one = things === 1
  return [
    unsized === things
      ? `Nobody has counted how large ${one ? 'it is' : 'they are'}.`
      : `${one ? 'It has' : 'The files have'} ${formatBytes(bytes)}.${unsized > 0 ? ` Nobody has counted the other ${formatCount(unsized)}, such as folders.` : ''}`,
    holds > 0 &&
      // Old versions are among them, which are in the other list.
      `${plural(holds, 'more thing')} of the trash, such as ${holds === 1 ? 'an old version of a file, is' : 'old versions of files, are'} inside of ${one ? 'it' : 'them'} and ${holds === 1 ? 'goes' : 'go'} too. ` +
        `Put ${holds === 1 ? 'it' : 'them'} back first if you want to keep ${holds === 1 ? 'it' : 'them'}.`,
    left > 0 &&
      // Some of them can be on their way to their end already.
      `This does not touch ${plural(left, 'other thing')}, because another transfer works with ${left === 1 ? 'it' : 'them'} or nobody knows whether all of it is there.`,
    // Whether the new files are still there, nobody here knows. These can be the last versions.
    `${areOld(numbers) ? `Only ${one ? 'this old version goes' : 'old versions go'}, and nothing else. ` : ''}Nobody can bring ${one ? 'it' : 'them'} back.`,
  ].filter((text) => text !== false)
}
