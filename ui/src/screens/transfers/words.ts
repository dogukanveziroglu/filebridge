import { limitText } from '../../app/limits'
import type { Tone } from '../../components/Badge'
import { errorTitle } from '../../engine/errors'
import { needsPage, refusesClient } from '../../engine/signin'
import { needsUser } from '../../engine/store'
import { folderBefore, isInTrash } from '../../engine/trash'
import type { Connection, ErrorPayload, Location, ObjectPhase, Operation, Transfer, TransferItem } from '../../engine/types'
import type { IconName } from '../../icons/Icon'
import { formatBytes, formatCount, formatDuration, formatPercent, formatSpeed, formatTime, plural, unknown } from '../../lib/format'
import { quoted, sentence, visibleText } from '../../lib/text'

// All sentences about transfers and their files. One rule stands above the others: only
// something that has arrived completely may sound like it. The engine can add states and codes,
// so an unknown one is shown as unknown and never as a success.

export interface Status {
  tone: Tone
  icon: IconName
  text: string
}

/** What a transfer does for the user. A rename is a move that stays in its folder. */
type Doing = Operation | 'rename'

export function doingOf({ operation, sources, target, name }: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name'>): Doing {
  const [first] = sources
  const stays = first !== undefined && target !== null && parentOf(first.path) === target.path
  return operation === 'move' && name !== '' && stays ? 'rename' : operation
}

interface Words {
  /** The transfer as a subject: "The copy is waiting". */
  subject: string
  running: string
  done: string
  nothingDone: string
  nothingToDo: string
  /** Behind a number: "3 entries moved". */
  counted: string
  /** What stands for a thing that a cancelled transfer has not reached. */
  left: string
}

const words: Record<Doing, Words> = {
  copy: {
    subject: 'The copy',
    running: 'Copying',
    done: 'Copied',
    nothingDone: 'Nothing was copied',
    nothingToDo: 'Nothing to copy',
    counted: 'copied',
    left: 'Not copied',
  },
  move: {
    subject: 'The move',
    running: 'Moving',
    done: 'Moved',
    nothingDone: 'Nothing was moved',
    nothingToDo: 'Nothing to move',
    counted: 'moved',
    left: 'Not moved',
  },
  rename: {
    subject: 'The renaming',
    running: 'Renaming',
    done: 'Renamed',
    nothingDone: 'Not renamed',
    nothingToDo: 'Nothing to rename',
    counted: 'renamed',
    left: 'Not renamed',
  },
  delete: {
    subject: 'The deletion',
    running: 'Deleting',
    done: 'In the trash',
    nothingDone: 'Nothing was deleted',
    nothingToDo: 'Nothing to delete',
    counted: 'moved to the trash',
    left: 'Not deleted',
  },
  restore: {
    subject: 'Putting back',
    running: 'Putting back',
    done: 'Put back',
    nothingDone: 'Nothing was put back',
    nothingToDo: 'Nothing to put back',
    counted: 'put back',
    left: 'Not put back',
  },
  erase: {
    subject: 'Deleting for good',
    running: 'Deleting for good',
    done: 'Deleted for good',
    nothingDone: 'Nothing was deleted for good',
    nothingToDo: 'Nothing to delete',
    counted: 'deleted for good',
    left: 'Still in the trash',
  },
  // What programs do in a folder of this computer, together for each hour. It waits for nothing but the next one of them.
  volume: {
    subject: 'The work of the programs',
    running: 'Working',
    done: 'Done',
    nothingDone: 'Nothing was done',
    nothingToDo: 'Nothing to do',
    counted: 'done',
    left: 'Not done',
  },
}

// A newer engine can do more than this page knows.
const otherWords: Words = {
  subject: 'The transfer',
  running: 'Working',
  done: 'Finished',
  nothingDone: 'Nothing was done',
  nothingToDo: 'Nothing to do',
  counted: 'done',
  left: 'Not done',
}

export function wordsFor(transfer: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name'>): Words {
  return (words as Partial<Record<string, Words>>)[doingOf(transfer)] ?? otherWords
}

/** The words for what the numbers and the list of a transfer are about. Those of a move to another connection are its copies. */
export function fileWordsFor(transfer: Transfer): Words {
  return copiesFiles(transfer) ? words.copy : wordsFor(transfer)
}

/**
 * Whether the engine copies files for a transfer, so that it has numbers of files and bytes, and proofs. A move to
 * another connection does. Everything else is done by the server itself.
 */
export function copiesFiles({ operation, originals }: Pick<Transfer, 'operation' | 'originals'>): boolean {
  return operation === 'copy' || originals !== null
}

/**
 * "3 files" where files are copied. Everything else counts what the user has chosen, and a folder with all
 * that is in it is one of them. To call that a file would be wrong.
 */
export function countOf(transfer: Pick<Transfer, 'operation' | 'originals'>, n: number): string {
  return copiesFiles(transfer) ? plural(n, 'file') : entryCount(n)
}

/** "3 entries", for what the user has chosen. */
export const entryCount = (n: number): string => plural(n, 'entry', 'entries')

/** Everything that the list of a transfer shows as failed: files, and originals that have stayed or have to be looked at. */
export function failedOf({ files, originals }: Pick<Transfer, 'files' | 'originals'>): number {
  return files.failed + (originals?.failed ?? 0)
}

/** Whether a move to another connection has nothing left to copy, and goes on with the originals. It does not mean that all was copied. */
export function isAtOriginals({ originals, scanned, files }: Transfer): boolean {
  return originals !== null && scanned && files.done + files.skipped + files.failed === files.total
}

// In an object store, a new place takes time: everything is counted, copied and checked, and then the originals go. A
// bucket that keeps versions only hides what is deleted.

const phases: Record<ObjectPhase, string> = {
  counting: 'Counting',
  copying: 'Copying on the server',
  checking: 'Checking',
  removing: 'Removing the originals',
  undoing: 'Taking the copies back',
}

/** What a transfer does in an object store right now, or null if it does nothing there. */
function phaseOf(transfer: Transfer): string | null {
  const { objects, operation } = transfer
  if (objects === null) return null
  // Where the bucket keeps versions, nothing was copied, and the transfer does not say that. So these are true for both.
  if (objects.phase === 'removing' && operation === 'delete') return 'Moving to the trash'
  if (objects.phase === 'removing' && operation === 'restore') return 'Taking it out of the trash'
  return (phases as Partial<Record<string, string>>)[objects.phase] ?? wordsFor(transfer).running
}

/** How far that is: "Copying on the server: 42,000 of 100,000". */
export function objectsText(transfer: Transfer): string | null {
  const { objects } = transfer
  const phase = phaseOf(transfer)
  if (objects === null || phase === null) return null
  const { phase: name, total, done } = objects
  if (total === 0 || name === 'checking') return phase
  return name === 'counting' ? `${phase}… ${plural(total, 'file')}` : `${phase}: ${formatCount(done)} of ${formatCount(total)}`
}

// What the engine says of something that is between its two places. A warning has no code, so this goes by its words.
const goesBack = /^(?:The copies|Copies) of "/
const goesOn = /^(?:All of ".*" is at its new place\b|".*" is on its way (?:to|back from) the trash\b)/s
const comesBack = /^".*" is on its way back from the trash\b/s
const waitsForRoom = / go as soon as other large folders are done\. The originals are all there\.$/
const isCounted = /^".*" is being counted, and nothing has happened to it yet\.$/s

/** What is said of a copy whose name was taken. Nothing is missing then. */
export const namesCopy = /^".*" exists already at the target, so the copy is called ".*"\.$/

/** What the user has to know about a transfer. Of one that is active, its state says already what it works on. */
export function shownWarnings(transfer: Transfer): readonly string[] {
  const { state, warnings, volume } = transfer
  if (volume && volume.conflicts > 0) return [conflictsText(volume.conflicts), ...warnings]
  return state === 'active' ? warnings.filter((warning) => ![goesBack, goesOn, isCounted].some((what) => what.test(warning))) : warnings
}

/**
 * A program has saved a file of which the server has another version than the program has opened. After a crash of filebridge nobody
 * knows what programs have opened, and then it can also be the same one.
 */
function conflictsText(n: number): string {
  const [these, have, them] = n === 1 ? ['1 file', 'has', 'it'] : [`${formatCount(n)} files`, 'have', 'them']
  return `${these} can have been changed at the server too, so nothing was replaced: what was saved here ${have} a name with “conflict” in it, beside the other version. Compare ${them} and keep what you need.`
}

/** Whether there is something of which copies go back after a cancellation, and something that is finished all the same. */
function halfwayIn({ objects, state, warnings }: Transfer): { back: boolean; on: boolean } {
  // Only the warnings are about each thing with which it has begun. The numbers are about those that are least far, and
  // these can still be counted, so that nothing of them was copied. They can also be about something that has just ended.
  const says = (what: RegExp) => state !== 'finished' && warnings.some((warning) => what.test(warning))
  const on = says(goesOn)
  return { back: (objects !== null && objects.phase !== 'removing' && !on) || says(goesBack), on }
}

/** Whether all that a transfer still has to do in an object store happens in any case. Then resuming and cancelling do the same. */
export function isBeingFinished(transfer: Transfer): boolean {
  const { originals, files, warnings } = transfer
  if (originals !== null || transfer.state === 'finished' || !halfwayIn(transfer).on) return false
  const open = files.total - files.done - files.skipped - files.failed
  return open <= warnings.filter((warning) => goesOn.test(warning)).length
}

/** Stands beside the state of a transfer that nobody can stop any more, and in the place of "Not deleted" for its things. */
export const beingFinished = 'Being finished'

/** Whether a transfer works on something that gets to its end whatever the user does. Of a paused one, nothing goes on. */
export function goesOnAnyway(transfer: Transfer): boolean {
  if (transfer.state === 'paused') return false
  return isBeingFinished(transfer) || (transfer.state === 'cancelled' && halfwayIn(transfer).on)
}

/**
 * Whether something of a transfer has begun to leave its old place in an object store, and nobody can take that back. A
 * paused one stops in the middle of it.
 */
export function isLeaving(transfer: Transfer): boolean {
  return halfwayIn(transfer).on
}

/**
 * Whether nothing of a deletion can be put back yet, because something of it gets to the trash whatever anybody does. The
 * engine refuses it, or only a part would come back. That is so also if somebody can still stop the others.
 */
export function isTooEarly(transfer: Transfer): boolean {
  return transfer.operation === 'delete' && isLeaving(transfer)
}

/** Why there is no button to cancel a transfer, and what the user can do instead, or null. */
export function tooLateText(transfer: Transfer): string | null {
  if (hasEnded(transfer) || !isBeingFinished(transfer)) return null
  const back = { delete: 'put it back', restore: 'delete it again', rename: 'give it its old name again' }[doingOf(transfer) as string] ?? 'move it back'
  return `This cannot be cancelled any more${transfer.state === 'paused' ? ', so resume it' : ''}. When it has ended, you can ${back}.`
}

/** What a cancelled transfer still does in an object store, or null. */
export function cancelledInStore(transfer: Transfer): string | null {
  const { state, files, warnings } = transfer
  const { back, on } = halfwayIn(transfer)
  if (state !== 'cancelled' || (!back && !on)) return null
  if (!back) return finishes(transfer)
  const theirs = warnings.filter((warning) => goesBack.test(warning))
  const go = theirs.length > 0 && theirs.every((warning) => waitsForRoom.test(warning)) ? 'go as soon as other large folders are done' : 'are being removed'
  if (on) return `What has all of its copies already is finished. The other copies ${go}, and their originals were not touched.`
  return files.done === 0 ? `The copies ${go}. The originals were not touched.` : `The copies of the others ${go}. Their originals were not touched.`
}

/** From the seal on, nothing goes back. But of many things, only some have begun, and a cancellation stops the others. */
function finishes(transfer: Transfer): string {
  const { operation } = transfer
  const isAll = isBeingFinished(transfer)
  if (operation === 'delete') return isAll ? 'The rest goes to the trash too.' : `What is on its way still goes to the trash. ${staysThere(operation)}`
  if (operation === 'restore') return isAll ? 'The rest comes back too.' : `What is on its way still comes back. ${staysThere(operation)}`
  return isAll ? 'All copies are there already, so filebridge finishes.' : `Where all copies are there already, filebridge finishes. ${staysThere(operation)}`
}

const staysThere = (operation: Operation) => `What has not begun stays ${operation === 'restore' ? 'in the trash' : 'where it is'}.`

/** Whether no original of a move to another connection has left its place, or all are back again. */
export function nothingLeft({ originals, in_trash: inTrash }: Transfer): boolean {
  return originals !== null && originals.done === 0 && inTrash === 0
}

/** How many originals of a move to another connection are certainly in the trash. */
export function certainOf({ originals, in_trash: inTrash }: Transfer): number {
  return Math.max(0, inTrash - (originals?.unclear ?? 0))
}

/**
 * Whether originals can have been in the trash and have left it, back to their places or for good. The numbers do not tell
 * these from those that have always stayed, so nobody may say then that all of them are where they were.
 */
export function canHaveLeft({ originals, in_trash: inTrash }: Transfer): boolean {
  return originals !== null && originals.done + originals.failed > inTrash
}

/**
 * Where the originals are, as far as they have gone, or null. `known` is about those that are in the trash, and
 * `perhaps` about those of which nobody knows it. Nobody may look for these in the trash alone.
 */
function whereTheyAre(transfer: Transfer): { known: string | null; perhaps: string | null } | null {
  const { originals, in_trash: inTrash } = transfer
  if (originals === null || inTrash === 0) return null
  const certain = certainOf(transfer)
  const unclear = inTrash - certain
  const of = (n: number) => (originals.total === 1 ? 'the original is' : `${formatCount(n)} of ${formatCount(originals.total)} originals ${n === 1 ? 'is' : 'are'}`)
  const which = certain > 0 ? `${formatCount(unclear)} more ${unclear === 1 ? 'is' : 'are'}` : `${of(unclear)} in the trash`
  return {
    known: certain > 0 ? asStart(`${of(certain)} in the trash`) : null,
    perhaps: unclear > 0 ? `nobody knows whether ${which}. Look for ${unclear === 1 ? 'it at its' : 'them at their'} old place too` : null,
  }
}

const asStart = (text: string) => text.slice(0, 1).toUpperCase() + text.slice(1)

/** "1 of 3 originals is in the trash", or null if none has gone. A `size` is that of those that are certainly there. */
export function originalsText(transfer: Transfer, size = ''): string | null {
  const where = whereTheyAre(transfer)
  if (where === null) return null
  const { known, perhaps } = where
  if (known === null) return perhaps && asStart(perhaps)
  return [`${known}${size}`, perhaps].filter((part) => part !== null).join(', and ')
}

/**
 * What the engine says about originals of which nobody knows yet whether they are in the trash, or null. As long as it
 * says that, nothing here may say that the originals are where they were. A warning has no code, so this goes by its words.
 * What a cancelled deletion still takes away in an object store is such a thing too.
 */
export function unsettledOf(transfer: Transfer): string | null {
  const { originals, warnings, operation } = transfer
  if (operation === 'delete' && halfwayIn(transfer).on) return cancelledInStore(transfer)
  const [first, ...others] = originals === null ? [] : warnings.filter((warning) => warning.startsWith('It is not known yet whether '))
  if (first === undefined) return null
  return others.length === 0 ? sentence(first) : `${sentence(first)} The same is true of ${formatCount(others.length)} more.`
}

/**
 * Whether all that has failed are originals in the trash that somebody has to look at first, as far as the numbers
 * say it. Another try does nothing with them then.
 */
export function isOnlyLate({ files, originals, in_trash: inTrash }: Transfer): boolean {
  return originals !== null && originals.failed > 0 && files.failed === 0 && inTrash - originals.done === originals.failed
}

/** What is at the target when nothing is left to copy, in a sentence. */
export function copiedText({ files }: Transfer): string {
  if (files.total === 0) return 'There were no files to copy.'
  if (files.done === files.total) return files.total === 1 ? 'The file is copied.' : 'All files are copied.'
  const rest = files.total - files.done
  return `${formatCount(files.done)} of ${plural(files.total, 'file')} ${files.done === 1 ? 'is' : 'are'} copied, ${formatCount(rest)} ${rest === 1 ? 'was' : 'were'} not.`
}

/** What stands in the place of all numbers if an update had nothing to do, or null. Nobody knows that before all folders are read. */
export function upToDate({ scanned, files: { total, unchanged } }: Transfer): string | null {
  return scanned && total === 0 && unchanged > 0 ? `Everything was up to date: ${plural(unchanged, 'file')}` : null
}

/** Whether a copy may give new files the names of old ones. The old ones go to the trash. */
export function isReplacing({ operation, on_conflict: rule }: Pick<Transfer, 'operation' | 'on_conflict'>): boolean {
  return operation === 'copy' && (rule === 'replace' || rule === 'update')
}

/** The address of the old versions that a copy has put into the trash. Those of other copies are there too. */
export function oldVersionsOf({ target }: Pick<Transfer, 'target'>) {
  return { connection: target?.connection, show: 'replaced' }
}

export function hasEnded(transfer: Transfer): boolean {
  return transfer.state === 'finished' || transfer.state === 'cancelled'
}

/** True if a transfer is finished without having looked at everything. That should not happen. */
function leftOver({ state, scanned, files, originals }: Transfer): boolean {
  if (state !== 'finished') return false
  if (!scanned || files.done + files.skipped + files.failed < files.total) return true
  // For every original that has stayed, something stands in the list.
  return originals !== null && originals.done + originals.failed < originals.total && files.skipped + files.failed === 0
}

/** True if the user should know something about a transfer that no failed file stands for. */
export function needsALook(transfer: Transfer): boolean {
  return shownWarnings(transfer).length > 0 || leftOver(transfer)
}

/**
 * How many things of a deletion may be in the trash although they count as failed, because the server
 * has not said what has become of them. For everything else, the numbers of a transfer do not tell.
 */
export function unclearOf({ operation, files, in_trash: inTrash }: Transfer): number {
  return operation === 'delete' ? Math.min(files.failed, Math.max(0, inTrash - files.done)) : 0
}

/** What to call a transfer of which nothing was done. It says "nothing" only if that is certain. */
function failedText(transfer: Transfer): string {
  if (unclearOf(transfer) > 0) return 'Not certain'
  const { operation } = transfer
  // Of a move that has failed, nobody knows here whether the server has refused it or has not answered. Of
  // a folder that could not be deleted for good, the largest part can be gone.
  return operation === 'copy' || operation === 'delete' ? wordsFor(transfer).nothingDone : 'Failed'
}

/** The state of a transfer in two or three words. */
export function statusOf(transfer: Transfer): Status {
  const { state, scanned, files, reason, operation, originals } = transfer
  const { running, done, nothingToDo } = wordsFor(transfer)
  switch (state) {
    case 'active':
      // Of such a move, nothing is copied before all folders are read.
      if (originals !== null && !scanned) return { tone: 'accent', icon: 'transfers', text: 'Reading folders' }
      if (isAtOriginals(transfer)) return { tone: 'accent', icon: 'trash', text: 'Moving the originals to the trash' }
      if (transfer.objects !== null) return { tone: 'accent', icon: 'transfers', text: phaseOf(transfer) ?? running }
      return { tone: 'accent', icon: 'transfers', text: scanned || files.total > 0 || operation !== 'copy' ? running : 'Reading folders' }
    case 'waiting':
      if (reason?.code === 'paused') return { tone: 'neutral', icon: 'pause', text: 'Everything is paused' }
      if (!needsUser(transfer)) return { tone: 'warn', icon: 'waiting', text: 'Waiting' }
      return { tone: 'danger', icon: reason?.code === 'trust_required' || reason?.code === 'code_required' ? 'key' : 'error', text: 'Needs you' }
    case 'paused':
      return { tone: 'neutral', icon: 'pause', text: 'Paused' }
    case 'cancelled':
      return { tone: 'neutral', icon: 'stop', text: 'Cancelled' }
    case 'finished':
      if (originals !== null) return movedStatus(transfer)
      if (files.failed > 0) {
        return { tone: 'danger', icon: 'error', text: files.done > 0 ? 'Not complete' : failedText(transfer) }
      }
      if (leftOver(transfer)) return { tone: 'danger', icon: 'error', text: 'Not complete' }
      // For example, that something is left at the target. A new name that somebody has chosen is only a note.
      if (shownWarnings(transfer).length > 0) {
        return { tone: 'warn', icon: 'warning', text: files.done > 0 ? `${done}, with warnings` : 'Ended with warnings' }
      }
      if (upToDate(transfer) !== null) return { tone: 'ok', icon: 'ok', text: 'Everything was up to date' }
      if (files.total === 0) return { tone: 'neutral', icon: 'info', text: nothingToDo }
      if (files.done === 0) return { tone: 'neutral', icon: 'info', text: files.unchanged > 0 ? 'Up to date, some skipped' : 'All skipped' }
      // It was put back, or somebody has moved it or deleted it for good, perhaps only a part of it.
      if (operation === 'delete' && transfer.in_trash === 0) return { tone: 'neutral', icon: 'info', text: 'Nothing left to put back' }
      if (files.skipped > 0) return { tone: 'neutral', icon: 'info', text: `${done}, some skipped` }
      return { tone: 'ok', icon: 'ok', text: done }
    default:
      return { tone: 'warn', icon: 'info', text: unknownState(state) }
  }
}

/** How a move to another connection has ended. It goes by the originals: that all was copied is not enough. */
function movedStatus(transfer: Transfer): Status {
  const { files, warnings } = transfer
  const { done, nothingDone } = words.move
  const isBad = failedOf(transfer) > 0 || leftOver(transfer)
  if (nothingLeft(transfer)) return { tone: isBad ? 'danger' : 'neutral', icon: isBad ? 'error' : 'info', text: nothingDone }
  if (isBad) return { tone: 'danger', icon: 'error', text: 'Not complete' }
  if (warnings.length > 0) return { tone: 'warn', icon: 'warning', text: `${done}, with warnings` }
  if (files.skipped > 0) return { tone: 'neutral', icon: 'info', text: `${done}, some skipped` }
  return { tone: 'ok', icon: 'ok', text: done }
}

function unknownState(state: string): string {
  return `Unknown state "${visibleText(state)}"`
}

/**
 * How much of a transfer is done, from 0 to 1, or null while nobody knows how much there is.
 * It is 1 only when no file is left, because the bytes are there before the last file is
 * verified, and because a size can be unknown. Of an erase nobody knows it: a folder counts as one, and
 * can take longer than all the rest.
 */
export function progressOf(transfer: Transfer): number | null {
  const { operation, scanned, files, bytes, originals, objects } = transfer
  // Of one large thing, the bar is that of the present phase, which the words beside it name.
  if (objects !== null && files.total === 1) {
    if (objects.phase === 'counting' || objects.phase === 'checking' || objects.total === 0) return null
    const [done, total] = objects.phase === 'copying' && objects.bytes_total > 0 ? [objects.bytes_done, objects.bytes_total] : [objects.done, objects.total]
    return Math.min(0.99, done / total)
  }
  // A full bar would look like the end as long as an original is where it was.
  if (isAtOriginals(transfer)) return originals?.done === originals?.total ? 1 : 0.99
  if (!scanned || files.total === 0 || operation === 'erase') return null
  if (files.done === files.total) return 1
  const part = bytes.total > 0 ? bytes.done / bytes.total : files.done / files.total
  return Math.min(0.99, part)
}

/** What did not go well so far, the worst first. */
export function problemsOf(transfer: Transfer): { tone: Tone; text: string }[] {
  const { files } = transfer
  const warnings = shownWarnings(transfer)
  const failed = failedOf(transfer)
  const problems: { tone: Tone; text: string }[] = []
  if (failed > 0) problems.push({ tone: 'danger', text: `${formatCount(failed)} failed` })
  if (warnings.length > 0) problems.push({ tone: 'warn', text: plural(warnings.length, 'warning') })
  if (files.skipped > 0) problems.push({ tone: 'neutral', text: `${formatCount(files.skipped)} skipped` })
  return problems
}

/** The numbers of a transfer: files, bytes and, while it runs, percent, speed and time left. */
export function numbersOf(transfer: Transfer): string[] {
  const { state, scanned, files, bytes, speed, eta, operation, erased, in_trash: inTrash, originals, objects, volume, speed_limit: limit } = transfer
  if (volume) {
    const { sent, deleted, moved } = volume
    return ([[sent, 'sent'], [deleted, 'deleted'], [moved, 'renamed or moved']] as const).filter(([n]) => n > 0).map(([n, what]) => `${formatCount(n)} ${what}`)
  }
  const progress = progressOf(transfer)
  const active = state === 'active'
  const all = state === 'finished' && files.done === files.total
  const count = all ? countOf(transfer, files.total) : `${formatCount(files.done)} of ${countOf(transfer, files.total)}`
  const [arrived, size] = [formatBytes(bytes.done), formatBytes(bytes.total)]
  const unclear = hasEnded(transfer) ? unclearOf(transfer) : 0
  return [
    !hasEnded(transfer) && progress !== null && !isAtOriginals(transfer) && formatPercent(progress),
    ...inStore(transfer),
    // "0 of 1 entry" says less than how many of its files are copied.
    files.total > 0 && !(objects !== null && files.total === 1) && (scanned ? count : `${count} found${hasEnded(transfer) ? '' : ' so far'}`),
    files.replaced > 0 && `${formatCount(files.replaced)} replaced`,
    files.unchanged > 0 && `${files.total > 0 ? formatCount(files.unchanged) : countOf(transfer, files.unchanged)} unchanged`,
    // With all that was inside of the folders. After a pause or a break it begins at 0 again.
    erased > 0 && goneText(erased),
    operation === 'delete' && hasEnded(transfer) && inTrash > 0 && inTrash < files.done && `${formatCount(inTrash)} still in the trash`,
    unclear > 0 && `${formatCount(unclear)} may be in the trash`,
    // "11.6 GB of 11.6 GB" would hide that a small file is missing.
    bytes.total > 0 && (all || !hasEnded(transfer) || arrived !== size) && (all ? size : `${arrived} of ${size}`),
    originals !== null && certainOf(transfer) > 0 && `${plural(certainOf(transfer), 'original')} in the trash`,
    originals !== null && originals.unclear > 0 && `${plural(originals.unclear, 'original')} may be in the trash`,
    active && speed > 0 && formatSpeed(speed),
    limit > 0 && !hasEnded(transfer) && `limit ${limitText(limit)}`,
    // While folders are still being read, the rest is not known yet.
    active && scanned && eta !== null && timeLeft(eta),
  ].filter((part) => part !== false)
}

/** The files of what a transfer works on in an object store. A cancelled one has no other place that says what it still does. */
function inStore(transfer: Transfer): string[] {
  const { objects, state } = transfer
  if (objects === null) return []
  const { phase, total, done, bytes_total: size, bytes_done: arrived } = objects
  if (state !== 'active') return [objectsText(transfer) ?? '']
  if (total === 0) return []
  if (phase === 'counting') return [`${plural(total, 'file')} so far`]
  if (phase === 'checking') return [plural(total, 'file')]
  return [`${formatCount(done)} of ${plural(total, 'file')}`, ...(phase === 'copying' && size > 0 ? [`${formatBytes(arrived)} of ${formatBytes(size)}`] : [])]
}

const goneText = (n: number) =>
  `${n === 1 ? '1 file or folder' : `${formatCount(n)} files and folders`} gone since it last started`

function timeLeft(seconds: number): string {
  return seconds < 5 ? 'a few seconds left' : `about ${formatDuration(seconds)} left`
}

/** What a pause costs. For a large file, that can be hours. */
export function pauseNote(transfer: Transfer): string | undefined {
  const { operation } = transfer
  if (copiesFiles(transfer) && !isAtOriginals(transfer)) return 'Files that are only half copied go on where they were, or begin anew if the server cannot do that.'
  if (operation === 'erase') return 'What is left cannot be put back before this is cancelled.'
  return undefined
}

// Of a rename or a deletion that has begun, nobody can say how it ends.
const cancelled = (soFar: string | false, rest: string) =>
  [soFar, 'What the server is doing now may still be finished.', rest].filter(Boolean).join(' ')

/** What a cancelled transfer leaves behind. */
export function cancelText(transfer: Transfer): string {
  const { operation, files } = transfer
  const some = files.done > 0
  const [stay, are] = files.done === 1 ? ['stays', 'is'] : ['stay', 'are']
  const count = countOf(transfer, files.done)
  if (transfer.originals !== null) return cancelledMove(transfer)
  const { back, on } = halfwayIn(transfer)
  if (back || on) return cancelInStore(transfer, back)
  switch (operation) {
    case 'copy': {
      // Of a file that is being replaced, both steps are done, or nothing would have its name.
      if (!isReplacing(transfer)) {
        return cancelled(some && `${count} copied so far ${stay} at the target.`, 'Nothing else will be copied.')
      }
      // They can be back by now, or gone for good.
      const old = `the old ${files.replaced === 1 ? 'version' : 'versions'} of ${formatCount(files.replaced)} went to the trash`
      return cancelled(
        some && `${count} copied so far ${stay} at the target${files.replaced > 0 ? `, and ${old}` : ''}.`,
        'Nothing else will be copied or replaced.',
      )
    }
    case 'delete':
      return cancelled(
        some && `${count} ${are} in the trash already and ${stay} there. You can put ${files.done === 1 ? 'it' : 'them'} back.`,
        'Nothing else will be deleted.',
      )
    case 'restore':
      return cancelled(some && `${count} ${are} back already.`, 'Everything else stays in the trash.')
    case 'erase':
      return cancelled(
        some && `${count} ${are} gone for good.`,
        'Everything else stays in the trash; of a folder that is just being deleted, a part can be gone.',
      )
    default:
      return cancelled(some && `${count} moved so far ${stay} at the target.`, 'Everything else stays where it is.')
  }
}

/**
 * The same for something that is on its way in an object store. Until all of its copies are there and proven, everything
 * can be taken back, and after that nothing is.
 */
function cancelInStore(transfer: Transfer, isGoingBack: boolean): string {
  const { operation, files } = transfer
  const count = countOf(transfer, files.done)
  const [stay, are] = files.done === 1 ? ['stays', 'is'] : ['stay', 'are']
  const soFar = {
    delete: `${count} ${are} in the trash already and ${stay} there.`,
    restore: `${count} ${are} back already.`,
  }[operation as string]
  // Of several things, the numbers are about those that are least far.
  const isOne = files.total - files.done - files.failed - files.skipped <= 1
  const back = isOne
    ? 'The copies that were made so far are removed again. The originals are not touched.'
    : `Copies are removed again, and their originals are not touched. Where all copies are there already, filebridge finishes. ${staysThere(operation)}`
  return [files.done > 0 && (soFar ?? `${count} moved so far ${stay} at the target.`), isGoingBack ? back : finishes(transfer)].filter(Boolean).join(' ')
}

/** What a move to another connection leaves behind: the copies, and the originals, most of them where they were. */
function cancelledMove(transfer: Transfer): string {
  const { files, on_conflict: rule, in_trash: inTrash, originals } = transfer
  const isOver = isAtOriginals(transfer)
  // Which name that is depends on whether it is a folder, and a transfer does not say that.
  const again =
    rule === 'skip'
      ? 'If you move them again later, what has a name that is taken by then is skipped.'
      : 'If you move them again later, everything is copied again and gets another name, such as one with "(2)" in it.'
  const copies = isOver
    ? files.done === files.total && files.total > 0
      ? 'All files are copied, and the copies stay.'
      : `${formatCount(files.done)} of ${plural(files.total, 'file')} ${files.done === 1 ? 'is' : 'are'} copied, and the copies stay.`
    : files.done > 0
      ? cancelled(`${plural(files.done, 'file')} copied so far ${files.done === 1 ? 'stays' : 'stay'} at the target.`, again)
      : cancelled(false, 'Nothing else will be copied.')
  const { known, perhaps } = whereTheyAre(transfer) ?? { known: null, perhaps: null }
  const rest = inTrash === 0 ? 'All originals stay where they are.' : originals !== null && inTrash < originals.total && 'The others stay where they are.'
  const others = unsettledOf(transfer) ?? (canHaveLeft(transfer) ? 'What has not gone yet stays where it is.' : rest)
  const them = [
    known !== null && `${known} already, and you can put ${certainOf(transfer) === 1 ? 'it' : 'them'} back.`,
    perhaps !== null && `${asStart(perhaps)}.`,
    others,
  ]
    .filter(Boolean)
    .join(' ')
  return [copies, them, isOver && 'What the server is doing now may still be finished.'].filter(Boolean).join(' ')
}

export interface Reason {
  title: string
  /** The message of the engine about this case. */
  message: string
  /** Whether it goes on by itself, and what the user can do otherwise. */
  next: string
}

/**
 * Whether a transfer waits because its target does not look as before. The disk may be away, or
 * somebody has taken something out of the folder.
 */
export function waitsForTarget({ state, reason, target }: Transfer): boolean {
  return state === 'waiting' && reason?.code === 'path_not_found' && target !== null
}

/** Why a transfer waits. Null if it does not wait. */
export function reasonOf(transfer: Transfer, connections: Connections = null): Reason | null {
  const { state, reason } = transfer
  if (state !== 'waiting') return null
  if (reason === null) return { title: 'The engine gave no reason', message: '', next: '' }
  if (reason.code === 'paused') return { title: errorTitle(reason), message: '', next: 'It goes on by itself after that, where it was.' }
  const message = sentence(reason.message)
  if (transfer.volume) {
    // Nobody can pause, cancel or repeat what programs do. What waits has a list of its own.
    const isMissing = reason.code === 'path_not_found'
    const next = isMissing
      ? 'What was saved there is sent when the folder is back. Under “Not sent” you can choose another place for it, or send it all the same.'
      : reason.retryable || isAboutSignIn(reason)
        ? nextStep(reason, connections, true)
        : 'Solve the problem, and then it goes on by itself. Under “Not sent” you can see what waits.'
    return { title: isMissing ? 'A folder is missing at the server' : errorTitle(reason, connections), message, next }
  }
  const title = 'Something is missing at the target'
  if (waitsForTarget(transfer)) {
    const back = 'It goes on by itself when that is back.'
    if (transfer.originals === null) return { title, message, next: `${back} If you have taken it away yourself, pause the transfer and resume it.` }
    // An original that is on its way is not where it was. The warning beside this names both of its places.
    const stay = unsettledOf(transfer) === null ? ': originals that have not gone yet stay where they are.' : '. The warning says where to look for an original that is on its way.'
    return { title, message, next: `${back} If it does not come back, do what the reason says, or cancel the move${stay}` }
  }
  return { title: errorTitle(reason, connections), message, next: nextStep(reason, connections) }
}

const isAboutSignIn = ({ code }: ErrorPayload) => ['trust_required', 'code_required', 'remote_auth_failed', 'wrong_password'].includes(code)

function nextStep(reason: ErrorPayload, connections: Connections, isOfPrograms = false): string {
  const { code, retryable } = reason
  if (retryable) return 'It goes on by itself when this is over.'
  if (refusesClient(reason)) return 'Sign in again with another client id, or with a new secret. Then the transfer goes on by itself.'
  switch (code) {
    case 'trust_required':
      return `Look at the ${reason.details?.challenge?.certificate ? 'certificate of the server' : 'server key'} and decide whether you trust it.`
    case 'code_required':
      return 'Sign in to the server and answer what it asks. Then the transfer goes on by itself, and so does everything else that waits for this server.'
    case 'remote_auth_failed':
      if (reason.details?.connection !== undefined) {
        const between = connections?.find(({ id }) => id === reason.details?.connection)
        const what = between && needsPage(between) ? 'Sign in again there' : 'Correct its sign-in, for example if its password was changed or its key has a passphrase'
        return `${what}. Then the transfer goes on by itself, and so does everything else that goes through this server.`
      }
      return 'If the password was changed at the server, enter the new one under Connections. If a service has ended the sign-in, sign in again there. Then the transfer goes on by itself.'
    case 'wrong_password':
      return (
        'The reason says what to do. The transfer goes on by itself as soon as a check of the connection finds nothing against it.' +
        (isOfPrograms ? ' Under “Not sent” you can see what waits.' : ' To remove the connection, cancel the transfer first.')
      )
    case 'locked':
      return 'Unlock it with its passphrase. Then the transfer goes on by itself, and so does everything else that waits for this vault.'
    case 'wrong_vault':
      return 'Put the right vault back into its folder, and unlock it once more. Then the transfer goes on by itself. To remove the connection, cancel the transfer first.'
    case 'store_locked':
    case 'store_wrong_key':
      return 'Unlock the connections, then try again.'
    default:
      return 'It does not go on by itself. Solve the problem, then try again.'
  }
}

/** What happens to something whose name exists already at the target. */
export function conflictText(onConflict: string): string {
  if (onConflict === 'keep_both') return 'Keep both: the new one gets a number'
  if (onConflict === 'skip') return 'Skip it'
  if (onConflict === 'fail') return 'Do nothing'
  if (onConflict === 'replace') return 'Replace it; the old one goes to the trash'
  if (onConflict === 'update') return 'Replace it if the new one is newer, or has another size at the same time; the old one goes to the trash'
  return `Unknown rule "${visibleText(onConflict)}"`
}

// Names. The results are raw text from outside: show them through <Name> or visibleText().

type Connections = readonly Connection[] | null

/** The ids of all connections that a transfer uses, each once. */
export function connectionsOf({ sources, target }: Transfer): Set<string> {
  return new Set([...(target ? [target] : []), ...sources].map(({ connection }) => connection))
}

/** The label of a connection. One that is not in the list may be deleted, or not be read yet. */
export function connectionName(id: string, connections: Connections): string {
  return connections?.find((connection) => connection.id === id)?.label ?? 'Unknown connection'
}

export function baseName(path: string): string {
  return path.slice(path.lastIndexOf('/') + 1)
}

export function parentOf(path: string): string {
  return path.slice(0, Math.max(0, path.lastIndexOf('/')))
}

/** "Backup server: photos/2024". */
export function placeName({ connection, path }: Location, connections: Connections): string {
  const label = connectionName(connection, connections)
  return path === '' ? label : `${label}: ${path}`
}

/** Whether a page has handed over the files of a transfer. Then its sources are in a folder of the engine, which nobody has chosen. */
export const isFromPage = ({ origin }: Transfer): boolean => origin.startsWith('drop:')
/** What stands in the place of that folder. The command line says the same. */
export const aBrowser = 'a browser'

/** What it is about: "report.pdf", "report.pdf and notes.txt" or "report.pdf and 5 others". */
export function titleOf(transfer: Transfer, connections: Connections): string {
  const { sources, operation, files, volume } = transfer
  if (volume?.id === 'edits') return 'In files that are open in programs'
  if (volume) return volume.name ? `In the folder ${volume.name}` : 'In a folder that is not in the list any more'
  // Only the first 100 are here.
  if (isFromPage(transfer) && sources.length > 1 && files.total > 0) return plural(files.total, 'file')
  // An empty path is the whole connection.
  const names = sources.map(({ connection, path }) => baseName(path) || connectionName(connection, connections))
  const [first = 'Nothing', second] = names
  if (second === undefined) return first
  // An erase does not have all of its sources here.
  const all = operation === 'erase' ? files.total : names.length
  return all === 2 ? `${first} and ${second}` : `${first} and ${formatCount(all - 1)} others`
}

/** What stands in the place of a folder that nobody has chosen. */
export const theTrash = 'the trash'

/** Where the sources of a transfer are: the deepest folder that has all of them. */
export function originOf(transfer: Transfer, connections: Connections): string {
  const { sources, operation } = transfer
  const [first] = sources
  if (isFromPage(transfer)) return aBrowser
  if (operation === 'restore' || operation === 'erase') return theTrash
  if (!first) return unknown
  if (sources.some(({ connection }) => connection !== first.connection)) {
    return plural(new Set(sources.map(({ connection }) => connection)).size, 'connection')
  }
  let folder = parentOf(first.path)
  while (folder !== '' && !sources.every(({ path }) => path.startsWith(`${folder}/`))) folder = parentOf(folder)
  return placeName({ connection: first.connection, path: folder }, connections)
}

/** Where a transfer brings its things. */
export function targetOf({ target, operation, folders }: Transfer, connections: Connections): string {
  if (target !== null) return placeName(target, connections)
  if (operation === 'delete') return theTrash
  const [first] = folders
  if (!first) return unknown
  return folders.length === 1 ? placeName(first, connections) : `${formatCount(folders.length)} folders`
}

/** The places of a transfer with the words before them: "From" a folder "to" another one. */
export function routeOf(transfer: Transfer, connections: Connections): { word: string; place: string }[] {
  if (transfer.operation === 'volume') return transfer.target ? [{ word: 'on', place: placeName(transfer.target, connections) }] : []
  const origin = originOf(transfer, connections)
  if (doingOf(transfer) === 'rename') return [{ word: 'In', place: origin }, { word: 'new name', place: transfer.name }]
  if (transfer.operation === 'erase') return [{ word: 'From', place: origin }]
  return [{ word: 'From', place: origin }, { word: 'to', place: targetOf(transfer, connections) }]
}

/** The folder of a file as the user knows it: from the chosen folder downwards. */
export function folderOf({ source, target }: TransferItem, transfer: Transfer): string {
  const { sources, operation, origin } = transfer
  // And not where it is in the trash.
  if (operation === 'restore' && target) return parentOf(target.path)
  if (operation === 'erase') return folderBefore(source.path)
  const folder = parentOf(source.path)
  if (isFromPage(transfer)) return folder.split(`/${origin.slice('drop:'.length)}`, 2)[1]?.slice(1) ?? ''
  for (const { connection, path } of sources) {
    if (connection !== source.connection || !`${source.path}/`.startsWith(`${path}/`)) continue
    const above = parentOf(path)
    return above === '' ? folder : folder.slice(above.length + 1)
  }
  return folder
}

// Files.

/**
 * Whether an original that has failed was in the trash and has left it, back to its place or for good. It has no place
 * there any more, so only the words of the engine tell it from one that has always stayed.
 */
export function hasLeftTrash({ trashed, error }: TransferItem): boolean {
  return trashed === null && error !== null && error.message.endsWith('(it is not in the trash any more)')
}

/** Whether an item is the original of something that was moved to another connection, and not a file of its copy. */
export function isOriginal({ target }: TransferItem, { originals }: Transfer): boolean {
  return originals !== null && target === null
}

/** The state of one file, or of something that is moved as a whole. */
export function itemStatus(item: TransferItem, transfer: Transfer): Status {
  const { running, done, left } = fileWordsFor(transfer)
  switch (item.state) {
    case 'queued':
      return { tone: 'neutral', icon: 'waiting', text: item.resumed_at ? `Goes on at ${formatBytes(item.resumed_at)}` : 'Queued' }
    case 'copying': {
      const percent = item.size ? ` ${formatPercent(Math.min(0.99, item.bytes / item.size))}` : ''
      return { tone: 'accent', icon: 'transfers', text: `Copying${percent}${item.resumed_at ? `, went on at ${formatBytes(item.resumed_at)}` : ''}` }
    }
    case 'verifying':
      return { tone: 'accent', icon: 'search', text: 'Checking the copy' }
    case 'committing':
      return { tone: 'accent', icon: 'transfers', text: 'Putting it in place' }
    case 'moving':
      // Until the last copies have ended that were sent, it is not called cancelled.
      return afterCancellation(item, transfer) ?? { tone: 'accent', icon: 'transfers', text: movingText[doingOf(transfer)] ?? running }
    case 'erasing':
      return { tone: 'accent', icon: 'trash', text: running }
    case 'done': {
      if (!isVerified(item, transfer)) return { tone: 'warn', icon: 'warning', text: `${done}, not verified` }
      if (transfer.operation === 'delete' && item.trashed === null) return { tone: 'neutral', icon: 'info', text: 'Not in the trash any more' }
      const name = item.target && baseName(item.target.path)
      if (doingOf(transfer) === 'rename') return { tone: 'ok', icon: 'ok', text: `${done} to "${name}"` }
      const renamed = name !== null && name !== baseName(item.source.path)
      return { tone: 'ok', icon: 'ok', text: renamed ? `${done} as "${name}"` : done }
    }
    case 'skipped':
      return { tone: 'neutral', icon: 'info', text: 'Skipped' }
    case 'failed':
      return { tone: 'danger', icon: 'error', text: 'Failed' }
    case 'cancelled':
      return afterCancellation(item, transfer) ?? { tone: 'neutral', icon: 'stop', text: left }
    default:
      return { tone: 'warn', icon: 'info', text: unknownState(item.state) }
  }
}

/** What becomes of a thing of a cancelled transfer in an object store, or null if no warning is about it. */
function afterCancellation(item: TransferItem, transfer: Transfer): Status | null {
  if (transfer.state !== 'cancelled') return null
  const finishing: Status = { tone: 'accent', icon: 'transfers', text: beingFinished }
  if (isBeingFinished(transfer)) return finishing
  const [on, back] = [goesOn, goesBack].map((kind) => isNamed(item, transfer, kind))
  if (!on && !back) return null
  // A warning has only the path. If two things have the same one, because they are in two connections or were deleted one
  // after the other, nobody can tell which of the two it is about.
  const isShared = transfer.sources.filter(({ path }) => path === item.source.path).length > 1
  if (isShared && (on || item.state === 'moving')) return { tone: 'neutral', icon: 'stop', text: 'Cancelled' }
  return on ? finishing : { tone: 'neutral', icon: 'stop', text: fileWordsFor(transfer).left }
}

/** Whether a warning of this kind is about an item. */
function isNamed({ source, target }: TransferItem, { warnings }: Transfer, kind: RegExp): boolean {
  return warnings.some((warning) => {
    // Only what a bucket has hidden has the place in the warning to which it comes back. It has never been in a folder for the trash.
    const place = !comesBack.test(warning) ? source : isInTrash(source.path) ? null : target
    return kind.test(warning) && place !== null && warning.includes(quoted(place.path))
  })
}

const movingText: Partial<Record<string, string>> = { delete: 'Moving to the trash', restore: 'Putting it back' }

/**
 * Why a file was skipped, has failed or has to wait, in full sentences, or only with the message
 * of the engine in a `short` form. Null for all other files.
 */
export function itemReason({ state, error }: TransferItem, { on_conflict, operation }: Transfer, short = false): string | null {
  // To skip a file is no error, so the headline of one would be wrong.
  if (error && error.message !== '' && (short || state === 'skipped')) return sentence(error.message)
  if (error) return `${errorTitle(error)}. ${sentence(error.message)}`
  if (state === 'skipped' && on_conflict === 'skip') {
    return `${operation === 'copy' ? 'A file' : 'Something'} with this name is there already.`
  }
  return state === 'skipped' || state === 'failed' ? 'The engine gave no reason.' : null
}

function isVerified({ verified }: TransferItem, transfer: Transfer): boolean {
  // The server has given it another place, and nobody has made a second one that could differ.
  if (!copiesFiles(transfer)) return true
  return verified === 'readback' || /^hash:./.test(verified)
}

const hashes: Record<string, string> = {
  md5: 'MD5',
  sha1: 'SHA-1',
  sha256: 'SHA-256',
  sha512: 'SHA-512',
  crc32: 'CRC-32',
  blake3: 'BLAKE3',
}

/** How the copy of a file was compared with the original. */
export function verifiedText({ state, verified }: TransferItem): string {
  if (state !== 'done') return unknown
  if (verified === 'readback') return 'Read back and compared'
  if (verified === 'moved') return 'Moved by the server itself, so there was nothing to compare'
  // It has copied each file, or it has hidden it. Before an original went, somebody has looked at what is in its place.
  if (verified === 'server') return 'Done by the server itself, and checked before anything was removed'
  if (verified === 'size_only') return 'Only the size was compared'
  if (verified === '') return 'Not verified'
  const hash = /^hash:(.+)$/.exec(verified)?.[1]
  if (hash === undefined) return `Unknown check "${visibleText(verified)}"`
  return `Same checksum (${hashes[hash] ?? visibleText(hash)})`
}

/** When a transfer has ended, or else when it began. */
export function timeOf({ created_at, finished_at }: Transfer): string {
  return finished_at === null ? `started ${formatTime(created_at)}` : formatTime(finished_at)
}
