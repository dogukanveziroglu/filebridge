import type { Tone } from '../../components/Badge'
import { errorTitle } from '../../engine/errors'
import { serverTypes } from '../../engine/lens'
import { canErase } from '../../engine/trash'
import type { Connection, Location, Transfer, TrashEntry, TrashTotals } from '../../engine/types'
import type { IconName } from '../../icons/Icon'
import { formatBytes, formatCount, formatDay, formatTime, plural } from '../../lib/format'
import { folderText, isWithin } from '../../lib/paths'
import { quoted, sentence, visibleName, visibleText } from '../../lib/text'
import { baseName, namesCopy, parentOf, placeName } from '../transfers/words'
import { hasNews } from './news'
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
      'What was deleted, or moved to another connection, is in a folder of filebridge beside its old place, or its bucket keeps it. It takes up space there until it is deleted for good.',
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

/**
 * How a bucket keeps something that it only hides, and until when, or null for what is in a folder of filebridge. The
 * rules of a bucket can delete both.
 */
export function keptBy({ way, until, until_unknown: isUnknown }: TrashEntry): { text: string; rules: string } | null {
  const kept = way === 'versions' ? 'kept by the bucket' : null
  if (until !== null) {
    const time = `until ${formatDay(until)}`
    return { text: kept === null ? time : `${kept} ${time}`, rules: 'After that, the rules of the bucket can delete it for good' }
  }
  if (isUnknown) {
    const rules = 'The rules of the bucket may delete it, and nobody could read them (s3:GetLifecycleConfiguration)'
    return { text: kept ?? 'for an unknown time', rules }
  }
  return kept === null ? null : { text: kept, rules: 'It stays there until it is deleted for good' }
}

/** What the user should know about an entry before anything else, or null. */
export function noteOf(entry: TrashEntry, connections: readonly Connection[] | null): Note | null {
  const { erasing, restoring, incomplete, unclear, unproven, problem, holds, way, moved_to: movedTo } = entry
  if (erasing) return { tone: 'danger', icon: 'trash', text: 'being deleted for good', tip: 'Nobody can bring it back' }
  if (restoring) return { tone: 'neutral', icon: 'waiting', text: 'being put back', tip: 'This is being put back' }
  if (incomplete) {
    const tip = canComeBack(entry) ? 'What is left can still be put back' : 'It cannot be put back any more, only deleted for good'
    return { tone: 'danger', icon: 'warning', text: 'A part of it may be gone', tip }
  }
  if (isMissing({ problem })) {
    const tip = way === 'folder' ? 'Its disk may be away, or another program has deleted it' : 'The rules of the bucket or another program have deleted it, or somebody has brought it back'
    return { tone: 'danger', icon: 'error', text: 'Not found at its place', tip }
  }
  if (unproven) return { tone: 'danger', icon: 'warning', text: lookFirst, tip: whyUnproven(entry).replace(/\.$/, '') }
  if (problem) return { tone: 'danger', icon: 'error', text: errorTitle(problem), tip: 'This is why the last try has failed' }
  if (unclear) {
    return { tone: 'warn', icon: 'warning', text: 'It may not be here', tip: 'Nobody knows whether all of it has got here. Look at its old place, too' }
  }
  const text = `${plural(holds, 'other entry', 'other entries')} inside`
  if (movedTo) {
    const tip = `Its copy went to "${visibleText(placeName(movedTo, connections))}"${holds > 0 ? `. ${text}` : ''}`
    return { tone: 'neutral', icon: 'info', text: 'moved', tip }
  }
  const kept = keptBy(entry)
  if (kept) return { tone: 'neutral', icon: 'waiting', text: kept.text, tip: `${kept.rules}${holds > 0 ? `. ${text}` : ''}` }
  if (holds > 0) {
    return { tone: 'neutral', icon: 'info', text, tip: 'What is inside of this folder and in this list too goes with it' }
  }
  return null
}

/** Stands above the reason if something in the original of a move can be nowhere else. */
export const lookFirst = 'Look at it before you delete it'

/**
 * Whether the question before an entry goes for good has to name it. Something in the original of a move can be nowhere
 * else, or nobody could look at it here: the engine says that, and it says it also of everything around such an original
 * that was taken off the list. In the place of what was only deleted, there can be something else by now. Whoever chooses
 * it a second time deletes it.
 */
export function hasToBeSeen(entry: TrashEntry): boolean {
  return entry.unproven || (entry.moved_to === null && hasNews(entry))
}

/**
 * Whether the user has to read of an entry before it goes for good, also if it is inside of what was chosen. The engine wants to
 * hear of everything that is something else than before.
 */
export const hasToBeRead = (entry: TrashEntry) => hasToBeSeen(entry) || hasNews(entry)

export const whyUnproven = ({ problem }: TrashEntry) =>
  sentence(problem?.message ?? 'nobody knows whether all of it has got here, so look at its old place too')

/** An entry with the reason why somebody has to look at it. */
export function whyToLook(entry: TrashEntry, name = baseName(entry.path)): string {
  return `"${visibleText(name)}": ${whyUnproven(entry)}`
}

/** What the questions say of an entry, as a text to compare. If that is another one, the user has to be asked again. */
export function whatIsSaid(entry: TrashEntry): string {
  const { path, place, kind, size, holds, mark, earlier } = entry
  return JSON.stringify([path, place, kind, size, holds, mark, earlier.count, earlier.bytes, isMissing(entry), hasToBeRead(entry) && whyToLook(entry)])
}

/** What filebridge cannot delete for good on a server, as far as that is known before it tries. */
export type Limits = 'none' | 'folders' | 'everything'

/** `types` are those of the servers that have the files. With several of them, nobody knows here which one it is. */
export function limitsOf(types: readonly string[], hasFolder: boolean): Limits {
  if (!canErase(types)) return 'everything'
  return hasFolder && types.every((type) => type === 'webdav') ? 'folders' : 'none'
}

/** The same for some entries that were chosen together. The text is about the originals of moves, all on one server. */
export function limitsFor(entries: readonly TrashEntry[], connections: readonly Connection[] | null): Limits {
  const [first] = entries
  const types = serverTypes(first?.connection, connections)
  if (types.length === 0 || entries.some(({ connection, moved_to: movedTo }) => connection !== first?.connection || movedTo === null)) return 'none'
  return limitsOf(types, entries.some(({ kind }) => kind !== 'file'))
}

/** Says before a try that filebridge cannot do it, and what the try is good for all the same. */
export function limitsText(limits: Limits): string | undefined {
  if (limits === 'none') return undefined
  const what = limits === 'folders' ? 'folders' : 'anything'
  return `On this server, filebridge cannot delete ${what} for good. It looks at the originals once more, and then says what to delete on the server itself.`
}

/**
 * What stays when copies go for good that an object store has made, or undefined. Nobody has asked for older versions. With
 * `more`, there can be such a copy among those that are not read yet.
 */
export function whatCanStay(entries: readonly TrashEntry[], more = false): string | undefined {
  if (!more && !entries.some(({ way }) => way === 'copy')) return undefined
  return 'If the bucket keeps versions, or has kept some before, older ones can stay in it under the old names.'
}

/** A path as the engine writes it in a text: those of this computer have a slash in front, but not before a drive of Windows. */
const written = ({ connection, path }: Location) => (connection === 'local' ? folderText(`/${path}`) : path)

/** Whether an original was moved out of a folder that was deleted later. Then it is in the trash inside of that folder, and goes with it. */
function goesAlong({ connection, path }: Location, { in_trash: inTrash }: Transfer, entry: TrashEntry): boolean {
  return inTrash > 0 && entry.holds > 0 && entry.connection === connection && entry.path !== path && isWithin(entry.path, path)
}

/** The moves whose originals would go for good with the chosen entries. */
export function movesOf(moves: readonly Transfer[], chosen: readonly TrashEntry[]): Transfer[] {
  return moves.filter((move) =>
    chosen.some((entry) => entry.transfer === move.id || move.sources.some((source) => goesAlong(source, move, entry))),
  )
}

/**
 * What moves to another connection have warned about, for whoever deletes their originals. Something can be in those
 * that was never copied. With `chosen`, what is said about others of their things is left out.
 */
export function warningsOf(moves: readonly Transfer[], chosen?: readonly TrashEntry[]): string[] {
  const all = moves.flatMap((move) => {
    const { sources, warnings } = move
    const others = chosen
      ? sources.filter((source) => !chosen.some((entry) => entry.path === source.path || goesAlong(source, move, entry)))
      : []
    return warnings.filter((warning) => !namesCopy.test(warning) && !others.some((other) => warning.startsWith(`${quoted(written(other))} `)))
  })
  return [...new Set(all)].map(sentence)
}

/** The first few of some sentences, and how many more there are. */
export function shortened(texts: readonly string[], where: string, most = 3): string[] {
  const more = texts.length - most
  return more <= 0 ? [...texts] : [...texts.slice(0, most), `There ${more === 1 ? 'is' : 'are'} ${formatCount(more)} more. ${where}`]
}

/** Whether nothing was found where an entry should be. */
export function isMissing({ problem }: Pick<TrashEntry, 'problem'>): boolean {
  return problem?.code === 'path_not_found'
}

/**
 * Whether something can be put back. After somebody has begun to delete it for good, a part of it can be gone. What a bucket
 * hides comes back file by file, each as it was, and of everything else nobody knows what is left.
 */
export function canComeBack({ incomplete, way }: Pick<TrashEntry, 'incomplete' | 'way'>): boolean {
  return !incomplete || way === 'versions'
}

/** Why something cannot be put back that a deletion has brought here which is not at its end. */
export const tooEarly = 'The rest of this deletion is still on its way to the trash. You can put it back when that has ended. If it is paused, resume it first'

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

/** What a bucket hides is in no folder of the trash. Its `place` is the old one, where other things can have been deleted too. */
const isHidden = ({ way }: TrashEntry) => way === 'versions'

/** The numbers of some entries. What is inside of one of them, and is none of them, goes with it. A link holds nothing. */
export function numbersOf(entries: readonly TrashEntry[]): Numbers {
  const holders = entries.filter((entry) => (entry.kind === null || entry.kind === 'folder') && !isHidden(entry))
  const places = new Set(holders.map((entry) => placeOf(entry, entry.place)))
  const isInside = (entry: TrashEntry) => {
    if (isHidden(entry)) return false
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
    earlier: {
      count: entries.reduce((sum, { earlier }) => sum + earlier.count, 0),
      bytes: entries.reduce((sum, { earlier }) => sum + earlier.bytes, 0),
    },
  }
}

/** Whether only old versions go, and nothing that somebody has deleted. */
const areOld = ({ things, replaced }: Numbers) => replaced === things

/** The question before something goes for good. `only` is the only thing that was chosen. */
export function questionFor(numbers: Numbers, only?: TrashEntry): string {
  if (!only) return `Delete ${plural(numbers.things, areOld(numbers) ? 'old version' : 'thing')} for good?`
  const name = `"${visibleName(baseName(only.path))}"`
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
  const { things, bytes, unsized, left, holds, earlier } = numbers
  const one = things === 1
  return [
    unsized === things
      ? `Nobody has counted how large ${one ? 'it is' : 'they are'}.`
      : `${one ? 'It has' : 'The files have'} ${formatBytes(bytes)}.${unsized > 0 ? ` Nobody has counted the other ${formatCount(unsized)}, such as folders.` : ''}`,
    earlier.count > 0 &&
      `With ${one ? 'it' : 'them'} ${earlier.count === 1 ? 'goes' : 'go'} ${plural(earlier.count, 'earlier version')}, ${formatBytes(earlier.bytes)}.`,
    holds > 0 &&
      // Old versions are among them, which are in the other list.
      `${plural(holds, 'more thing')} of the trash, such as ${holds === 1 ? 'an old version of a file, is' : 'old versions of files, are'} inside of ${one ? 'it' : 'them'} and ${holds === 1 ? 'goes' : 'go'} too. ` +
        `Put ${holds === 1 ? 'it' : 'them'} back first if you want to keep ${holds === 1 ? 'it' : 'them'}.`,
    left > 0 &&
      // Some of them can be on their way to their end already.
      `This does not touch ${plural(left, 'other thing')}, because another transfer works with ${left === 1 ? 'it' : 'them'}, nobody knows whether all of it is there, or you have to look at it first.`,
    // Whether the new files are still there, nobody here knows. These can be the last versions.
    `${areOld(numbers) ? `Only ${one ? 'this old version goes' : 'old versions go'}, and nothing else. ` : ''}Nobody can bring ${one ? 'it' : 'them'} back.`,
  ].filter((text) => text !== false)
}
