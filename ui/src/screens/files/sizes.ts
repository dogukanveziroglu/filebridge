import type { EngineClient } from '../../engine/client'
import { toEngineError } from '../../engine/errors'
import type { Entry, Size } from '../../engine/types'
import { formatBytes, formatCount, plural } from '../../lib/format'
import { visibleName, visibleText } from '../../lib/text'
import { type Picked, withoutNested } from './requests'

// An object store can neither rename nor move. Where it keeps no versions, it copies every file for that, which takes time
// and can cost money. So the user hears how much it is before a large one begins.

/** From this many files or requests on, the user is asked. A thing that is chosen by itself takes more than one in a folder. */
const many = 1_000
const manyRequests = 10_000
/** The engine counts one folder for at most ten seconds. All of them together must not take much longer. */
const patience = 10_000

/** What the user wants to do with things of an object store. */
export type Wish = 'delete' | 'move' | 'rename'

/** What was counted, and why nobody can say it for the rest. */
export interface Counted extends Size {
  unknown?: string
}

/** After these errors nothing can begin, or not even the engine has answered, so there is nothing to ask. */
const nothingBegins = new Set([
  'engine_unreachable',
  'bad_answer',
  'not_the_engine',
  'engine_stopping',
  'unauthorized',
  'bad_origin',
  'bad_host',
  'bad_request',
  'not_found',
])

/**
 * Adds up what a deletion or a move would mean, by asking the engine for each folder. Of the files it asks for a few only,
 * because the list has their sizes. If nothing is copied, that is the answer for all. What cannot be done is left to the
 * transfer, which says it for each thing. Only if nothing else is chosen, the reason is the answer. If the service does not
 * say how much something is, the user has to know that. The others would only wait for the same service.
 */
export async function sizeOfAll(
  client: EngineClient,
  { from, rows }: Picked,
  wish: Wish,
  signal: AbortSignal,
  onCounted: (soFar: Size) => void,
): Promise<Counted> {
  const good = withoutNested(rows).filter(({ problem }) => problem === null).map(({ entry }) => entry)
  const files = good.filter(({ kind }) => kind === 'file')
  const folders = good.filter(({ kind }) => kind === 'folder')
  const answers: Size[] = [] // for files
  let sum: Size | null = null
  let over = 0 // how many of the requests can be too many
  let refused: Size | null = null
  let unknown: string | undefined
  const began = performance.now()
  for (const { path, kind, size: listed } of [...inOrder(files), ...folders]) {
    const known = kind === 'file' && listed !== null ? askedFor(answers, listed) : null
    if (known !== null && listed !== null) {
      sum = plus(sum, { ...nothing, objects: 1, bytes: listed, requests: known.most })
      over += known.most - known.least
      continue
    }
    if (performance.now() - began > patience) {
      // What was refused so far says nothing about the others, for which nobody has asked yet.
      if (sum === null) unknown = 'counting it takes too long'
      sum = plus(sum, { ...nothing, complete: false })
      break
    }
    let size: Size
    try {
      size = await client.size(from.connection, { path, kind, for: wish === 'delete' ? 'delete' : 'move' }, signal)
    } catch (err) {
      const { code, message } = toEngineError(err)
      if (signal.aborted || nothingBegins.has(code)) throw err
      if (code !== 'path_not_found') {
        unknown = message
        sum = plus(sum, { ...nothing, complete: false })
        break
      }
      size = { ...nothing, refused: { code, message, retryable: false } }
    }
    if (size.refused !== null) {
      refused ??= size
      continue
    }
    if (size.way !== 'copy') return size
    // Otherwise the list is old, or the service leaves out the sizes in it. Then all files have 0 bytes there, also the one
    // that is really empty. So that one stands for others only after a list has said the size of another file.
    if (kind === 'file' && size.bytes === listed && (size.bytes > 0 || answers.length > 0)) answers.push(size)
    sum = plus(sum, size)
    onCounted(sum)
  }
  if (sum === null) return refused ?? nothing
  // What was not counted to the end is "at least" that much, so nothing in it may be too much.
  return { ...sum, requests: sum.complete ? sum.requests : sum.requests - over, ...(unknown !== undefined && { unknown }) }
}

/** Before anything was counted. */
export const nothing: Size = { way: 'copy', objects: 0, bytes: 0, complete: true, requests: 0, refused: null }

const plus = (sum: Size | null, { objects, bytes, complete, requests }: Size): Size => {
  const before = sum ?? nothing
  return {
    ...before,
    objects: before.objects + objects,
    bytes: before.bytes + bytes,
    complete: before.complete && complete,
    requests: before.requests + requests,
  }
}

/** The largest file, the smallest one, and then the others from the largest one on. So the engine is asked about the fewest of them. */
function inOrder(files: readonly Entry[]): Entry[] {
  const sorted = files.toSorted((a, b) => (b.size ?? Infinity) - (a.size ?? Infinity) || 0)
  return [...sorted.slice(0, 1), ...sorted.slice(1).slice(-1), ...sorted.slice(1, -1)]
}

/**
 * How many requests a file takes at most and at least by the answers for others, or null if the engine has to be asked. A
 * large file is copied in parts, and each part is a request. So a larger file never takes fewer of them. Its number is good
 * enough for all with at least half of its size, and if a smaller one takes as many, for all between the two.
 */
function askedFor(answers: readonly Size[], bytes: number): { most: number; least: number } | null {
  let above: Size | null = null
  let below: Size | null = null
  for (const one of answers) {
    if (one.bytes >= bytes && (above === null || one.bytes < above.bytes)) above = one
    if (one.bytes <= bytes && (below === null || one.bytes > below.bytes)) below = one
  }
  const least = below?.requests ?? 0
  if (above === null || (above.bytes / 2 > bytes && above.requests > least)) return null
  return { most: Math.max(above.requests, least), least }
}

/** Whether the user has to say yes first. What nobody could count to the end can be as large as anything. */
export function isMuch({ way, objects, requests, complete }: Size): boolean {
  return way === 'copy' && (objects >= many || requests >= manyRequests || !complete)
}

const nameOf = ({ rows }: Picked) => (rows.length === 1 && rows[0] ? `"${visibleName(rows[0].entry.name)}"` : plural(rows.length, 'entry', 'entries'))

/** The question itself. The button has the same verb. */
export function titleFor(picked: Picked, wish: Wish): string {
  if (wish === 'delete') return `Move ${nameOf(picked)} to the trash?`
  return `${wish === 'rename' ? 'Rename' : 'Move'} ${nameOf(picked)}?`
}

export const confirmFor: Record<Wish, string> = { delete: 'Move to trash', move: 'Move', rename: 'Rename' }

/** Says on another page that the question waits. */
export function waitingText(picked: Picked, wish: Wish): string {
  const done = { delete: 'moved to the trash', move: 'moved', rename: 'renamed' }[wish]
  return `${nameOf(picked)} ${picked.rows.length === 1 ? 'is' : 'are'} not ${done} yet, because filebridge has to ask you something first.`
}

export function countingText(picked: Picked, { objects }: Size): string {
  return `Counting what is in ${nameOf(picked)}…${objects > 0 ? ` ${plural(objects, 'file')} so far.` : ''}`
}

/** What the user has to know before he says yes, in paragraphs. */
export function sizeTexts(picked: Picked, wish: Wish, { objects, bytes, complete, requests, unknown }: Counted): string[] {
  const one = picked.rows.length === 1
  const least = complete ? '' : 'at least '
  const has = `${nameOf(picked)} ${one ? 'has' : 'have'}`
  const isUnknown = unknown !== undefined && objects === 0
  const size = isUnknown
    ? `Nobody knows how much ${one ? has : `these ${has}`}: ${visibleText(unknown.replace(/\.$/, ''))}.`
    : `${one ? has : `These ${has}`} ${least}${plural(objects, 'file')}, ${formatBytes(bytes)}.`
  // The service has not said either whether the bucket only hides what is deleted.
  const unless = unknown !== undefined && wish === 'delete' ? 'unless the bucket keeps versions, ' : ''
  return [
    `${size} This service cannot rename, so ${unless}it copies every file, and then the original goes.`,
    `That ${isUnknown ? 'can be very many' : `is ${complete ? 'about' : 'at least'} ${formatCount(requests)}`} requests, and it can charge for them. ` +
      'If the bucket keeps versions, the old ones stay under the old name and take up space.',
    'Files with an encryption key or rights of their own get those of the bucket. ' +
      'So do files with a storage class that filebridge does not know, such as NEARLINE.',
  ]
}
