import type { EngineClient } from '../../engine/client'
import { toEngineError } from '../../engine/errors'
import type { Size } from '../../engine/types'
import { formatBytes, formatCount, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import type { Picked } from './requests'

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
 * Adds up what a deletion or a move would mean, by asking the engine for each folder. Of the files it asks for one only,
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
  const good = rows.filter(({ problem }) => problem === null).map(({ entry }) => entry)
  const files = good.filter(({ kind }) => kind === 'file')
  const folders = good.filter(({ kind }) => kind === 'folder')
  let sum: Size | null = null
  let refused: Size | null = null
  const began = performance.now()
  for (const { path, kind } of [...files, ...folders]) {
    const isFile = kind === 'file'
    if (isFile && sum !== null) continue // the first one stands for all
    if (performance.now() - began > patience) {
      // What was refused so far says nothing about the others, for which nobody has asked yet.
      if (sum === null) return { ...nothing, complete: false, unknown: 'counting it takes too long' }
      sum = { ...sum, complete: false }
      break
    }
    let size: Size
    try {
      size = await client.size(from.connection, { path, kind, for: wish === 'delete' ? 'delete' : 'move' }, signal)
    } catch (err) {
      const { code, message } = toEngineError(err)
      if (signal.aborted || nothingBegins.has(code)) throw err
      if (code !== 'path_not_found') return { ...(sum ?? nothing), complete: false, unknown: message }
      size = { ...nothing, refused: { code, message, retryable: false } }
    }
    if (size.refused !== null) {
      refused ??= size
      continue
    }
    if (size.way !== 'copy') return size
    const before: Size = sum ?? { ...size, objects: 0, bytes: 0, requests: 0 }
    sum = {
      ...size,
      objects: before.objects + (isFile ? files.length : size.objects),
      bytes: before.bytes + (isFile ? files.reduce((all, each) => all + (each.size ?? 0), 0) : size.bytes),
      requests: before.requests + size.requests * (isFile ? files.length : 1),
      complete: before.complete && size.complete,
    }
    onCounted(sum)
  }
  return sum ?? refused ?? nothing
}

/** Before anything was counted. */
export const nothing: Size = { way: 'copy', objects: 0, bytes: 0, complete: true, requests: 0, refused: null }

/** Whether the user has to say yes first. What nobody could count to the end can be as large as anything. */
export function isMuch({ way, objects, requests, complete }: Size): boolean {
  return way === 'copy' && (objects >= many || requests >= manyRequests || !complete)
}

const nameOf = ({ rows }: Picked) => (rows.length === 1 && rows[0] ? `"${visibleText(rows[0].entry.name)}"` : plural(rows.length, 'entry', 'entries'))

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
