import type { EntryKind, ObjectPhase, ObjectProgress, Operation, Size, TransferItem, Way } from '../engine/types'
import { payload } from './fail'
import { whyItStays } from './originals'
import { type FakeNode, find } from './tree'
import type { FakeConnection } from './world'

// An object store has no rename, so a new place takes time there: everything is counted, copied and compared, and then
// the originals go. A bucket that keeps versions only hides what is deleted.

/** How many objects are counted, copied and removed in a second. */
const countedInASecond = 10_000
const copiedInASecond = 2_000
const removedInASecond = 10_000
/** Copies are taken back as slowly as they were made, so that a slow browser sees that too. */
const takenBackInASecond = copiedInASecond
/** A thing with fewer objects is through in one step. Of all others one can see each phase. */
const many = 1_000

/** How a connection takes something from its place. */
export function wayOf({ type, versions }: FakeConnection, operation: Operation): 'folder' | 'versions' | 'copy' {
  if (type !== 's3') return 'folder'
  return operation === 'delete' && versions ? 'versions' : 'copy'
}

/** Why a folder is not there. */
export const noFolder = (path: string) => `there is no folder "${path}"; in an object store, a folder goes with the last thing in it`

/** The objects in something, with their size, and the earlier versions that the bucket has of them. The marker of a folder is one too. */
export function contents(node: FakeNode): { objects: number; bytes: number; earlier: { count: number; bytes: number } } {
  if (node.kind !== 'folder') {
    const [bytes, count] = [node.size ?? 0, node.kind === 'file' ? (node.earlier ?? 0) : 0]
    return { objects: 1, bytes, earlier: { count, bytes: count * bytes } }
  }
  const sum = { objects: node.marker ? 1 : 0, bytes: 0, earlier: { count: 0, bytes: 0 } }
  for (const child of node.children.values()) {
    const { objects, bytes, earlier } = contents(child)
    sum.objects += objects
    sum.bytes += bytes
    sum.earlier.count += earlier.count
    sum.earlier.bytes += earlier.bytes
  }
  return sum
}

/** The answer before something is deleted or moved. Counting ends at `most`, as the engine ends it after ten seconds. */
export function sizeOf(connection: FakeConnection, path: string, kind: EntryKind | '', operation: Operation, most: number): Size {
  const way: Way = wayOf(connection, operation)
  const size: Size = { way, objects: 0, bytes: 0, complete: true, requests: 0, refused: null }
  if (way !== 'copy') return size
  const node = find(connection.tree, path)
  if (!node || (kind !== '' && node.kind !== kind)) return { ...size, refused: payload('path_not_found', `there is no "${path}"`) }
  const stays = whyItStays(node)
  if (stays) return { ...size, refused: payload(...stays) }
  const { objects, bytes } = contents(node)
  const part = Math.min(1, most / objects)
  // The lists before and after, and the large deletions, are for up to 1,000 objects each. The rest is for each thing.
  const requests = objects + 7 * Math.ceil(objects / 1_000) + 7
  return { ...size, objects: Math.min(objects, most), bytes: Math.round(bytes * part), complete: part === 1, requests: Math.round(requests * part) }
}

/** How far one thing has come on its way to another place. */
export interface Run {
  way: 'versions' | 'copy'
  phase: ObjectPhase
  total: number
  done: number
  bytes: number
  /** All copies that were made. A cancellation takes them away again. */
  copied: number
}

export const newRun = (way: Run['way'], node: FakeNode): Run => {
  const { objects, bytes } = contents(node)
  return { way, phase: 'counting', total: objects, done: 0, bytes, copied: 0 }
}

/** Goes on with one thing. True if it is at its new place then, or if the copies are gone. */
export function goOn(run: Run, seconds: number): boolean {
  const isLarge = run.total >= many
  for (;;) {
    const { phase, total } = run
    const speed = { counting: countedInASecond, copying: copiedInASecond, checking: Infinity, removing: removedInASecond, undoing: takenBackInASecond }[phase]
    run.done = Math.min(total, isLarge ? run.done + speed * seconds : total)
    if (phase === 'copying') run.copied = run.done
    if (run.done < total) return false
    if (phase === 'removing' || phase === 'undoing') return true
    run.phase = phase === 'counting' && run.way === 'copy' ? 'copying' : phase === 'copying' ? 'checking' : 'removing'
    // What was copied before a pause is still there.
    run.done = run.phase === 'copying' ? run.copied : 0
    if (isLarge) return false
  }
}

/** Whether all copies are there and proven, or a first object is hidden. Nobody can go back from there. */
export const isSealed = ({ phase }: Run) => phase === 'removing'

/** What a client sees of all things that are on their way: the numbers of those that are least far. */
export function progressIn(runs: readonly (Run | null)[]): ObjectProgress | null {
  const order: ObjectPhase[] = ['counting', 'copying', 'checking', 'removing', 'undoing']
  const phaseOf = (run: Run | null) => run?.phase ?? 'counting'
  const phase = order.find((each) => runs.some((run) => phaseOf(run) === each))
  if (phase === undefined) return null
  const sum: ObjectProgress = { phase, total: 0, done: 0, bytes_total: 0, bytes_done: 0 }
  for (const run of runs) {
    if (run === null || run.phase !== phase) continue
    const isCounting = phase === 'counting'
    // While counting, nobody knows yet how many there are.
    sum.total += isCounting ? run.done : run.total
    sum.done += isCounting ? 0 : run.done
    sum.bytes_total += Math.round(run.bytes * (isCounting ? run.done / run.total : 1))
    sum.bytes_done += isCounting ? 0 : Math.round((run.bytes * run.done) / run.total)
  }
  return sum
}

/** What a transfer that was cancelled or paused says about a thing that is between its two places. */
export function pendingText({ way, phase }: Run, item: Pick<TransferItem, 'source' | 'target'>, isPaused: boolean): string {
  const name = `"${item.source.path}"`
  const target = item.target ? `"${item.target.path}"` : 'the trash'
  if (way === 'versions') return `${name} is on its way ${item.target ? 'back from' : 'to'} the trash.`
  if (phase === 'removing') {
    return `All of ${name} is at its new place, and ${isPaused ? 'originals can still be at the old one' : 'the originals are being removed'}.`
  }
  return isPaused ? `Copies of ${name} can be at ${target} already. The originals are all there.` : `The copies of ${name} are being removed. The originals are all there.`
}
