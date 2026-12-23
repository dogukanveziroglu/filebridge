import type { Tone } from '../../components/Badge'
import { errorTitle } from '../../engine/errors'
import { needsUser } from '../../engine/store'
import type { Connection, ErrorPayload, Location, Transfer, TransferItem } from '../../engine/types'
import type { IconName } from '../../icons/Icon'
import { formatBytes, formatCount, formatDuration, formatPercent, formatSpeed, formatTime, plural, unknown } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'

// All sentences about transfers and their files. One rule stands above the others: only
// something that has arrived completely may sound like it. The engine can add states and codes,
// so an unknown one is shown as unknown and never as a success.

export interface Status {
  tone: Tone
  icon: IconName
  text: string
}

export function hasEnded(transfer: Transfer): boolean {
  return transfer.state === 'finished' || transfer.state === 'cancelled'
}

/** True if a transfer is finished without having looked at everything. That should not happen. */
function leftOver({ state, scanned, files }: Transfer): boolean {
  return state === 'finished' && (!scanned || files.done + files.skipped + files.failed < files.total)
}

/** True if the user should know something about a transfer that no failed file stands for. */
export function needsALook(transfer: Transfer): boolean {
  return transfer.warnings.length > 0 || leftOver(transfer)
}

/** The state of a transfer in two or three words. */
export function statusOf(transfer: Transfer): Status {
  const { state, scanned, files, warnings, reason } = transfer
  switch (state) {
    case 'active':
      return { tone: 'accent', icon: 'transfers', text: scanned || files.total > 0 ? 'Copying' : 'Reading folders' }
    case 'waiting':
      if (!needsUser(transfer)) return { tone: 'warn', icon: 'waiting', text: 'Waiting' }
      return { tone: 'danger', icon: reason?.code === 'trust_required' ? 'key' : 'error', text: 'Needs you' }
    case 'paused':
      return { tone: 'neutral', icon: 'pause', text: 'Paused' }
    case 'cancelled':
      return { tone: 'neutral', icon: 'stop', text: 'Cancelled' }
    case 'finished':
      if (files.failed > 0) {
        return { tone: 'danger', icon: 'error', text: files.done > 0 ? 'Not complete' : 'Nothing was copied' }
      }
      if (leftOver(transfer)) return { tone: 'danger', icon: 'error', text: 'Not complete' }
      // For example, that a copy has another name than the original.
      if (warnings.length > 0) {
        return { tone: 'warn', icon: 'warning', text: files.done > 0 ? 'Copied, with warnings' : 'Ended with warnings' }
      }
      if (files.total === 0) return { tone: 'neutral', icon: 'info', text: 'Nothing to copy' }
      if (files.done === 0) return { tone: 'neutral', icon: 'info', text: 'All skipped' }
      if (files.skipped > 0) return { tone: 'neutral', icon: 'info', text: 'Copied, some skipped' }
      return { tone: 'ok', icon: 'ok', text: 'Copied' }
    default:
      return { tone: 'warn', icon: 'info', text: unknownState(state) }
  }
}

function unknownState(state: string): string {
  return `Unknown state "${visibleText(state)}"`
}

/**
 * How much of a transfer is done, from 0 to 1, or null while nobody knows how much there is.
 * It is 1 only when no file is left, because the bytes are there before the last file is
 * verified, and because a size can be unknown.
 */
export function progressOf({ scanned, files, bytes }: Transfer): number | null {
  if (!scanned || files.total === 0) return null
  if (files.done === files.total) return 1
  const part = bytes.total > 0 ? bytes.done / bytes.total : files.done / files.total
  return Math.min(0.99, part)
}

/** What did not go well so far, the worst first. */
export function problemsOf({ files, warnings }: Transfer): { tone: Tone; text: string }[] {
  const problems: { tone: Tone; text: string }[] = []
  if (files.failed > 0) problems.push({ tone: 'danger', text: `${formatCount(files.failed)} failed` })
  if (warnings.length > 0) problems.push({ tone: 'warn', text: plural(warnings.length, 'warning') })
  if (files.skipped > 0) problems.push({ tone: 'neutral', text: `${formatCount(files.skipped)} skipped` })
  return problems
}

/** The numbers of a transfer: files, bytes and, while it runs, percent, speed and time left. */
export function numbersOf(transfer: Transfer): string[] {
  const { state, scanned, files, bytes, speed, eta } = transfer
  const progress = progressOf(transfer)
  const active = state === 'active'
  const all = state === 'finished' && files.done === files.total
  const count = all ? plural(files.total, 'file') : `${formatCount(files.done)} of ${plural(files.total, 'file')}`
  const [arrived, size] = [formatBytes(bytes.done), formatBytes(bytes.total)]
  return [
    !hasEnded(transfer) && progress !== null && formatPercent(progress),
    files.total > 0 && (scanned ? count : `${count} found${hasEnded(transfer) ? '' : ' so far'}`),
    // "11.6 GB of 11.6 GB" would hide that a small file is missing.
    bytes.total > 0 && (all || !hasEnded(transfer) || arrived !== size) && (all ? size : `${arrived} of ${size}`),
    active && speed > 0 && formatSpeed(speed),
    // While folders are still being read, the rest is not known yet.
    active && scanned && eta !== null && timeLeft(eta),
  ].filter((part) => part !== false)
}

function timeLeft(seconds: number): string {
  return seconds < 5 ? 'a few seconds left' : `about ${formatDuration(seconds)} left`
}

/** What a pause costs. For a large file, that can be hours. */
export const pauseNote = 'Files that are only half copied begin again from the start.'

export interface Reason {
  title: string
  /** The message of the engine about this case. */
  message: string
  /** Whether it goes on by itself, and what the user can do otherwise. */
  next: string
}

/** Why a transfer waits. Null if it does not wait. */
export function reasonOf(transfer: Transfer): Reason | null {
  const { state, reason } = transfer
  if (state !== 'waiting') return null
  if (reason === null) return { title: 'The engine gave no reason', message: '', next: '' }
  return { title: errorTitle(reason), message: sentence(reason.message), next: nextStep(reason) }
}

function nextStep({ code, retryable }: ErrorPayload): string {
  if (retryable) return 'It goes on by itself when this is over.'
  switch (code) {
    case 'trust_required':
      return 'Look at the server key and decide whether you trust it.'
    case 'remote_auth_failed':
      return 'If the password was changed at the server, enter the new one under Connections, with “Change the sign-in”. Then the transfer goes on by itself.'
    case 'store_locked':
    case 'store_wrong_key':
      return 'Unlock the connections, then try again.'
    default:
      return 'It does not go on by itself. Solve the problem, then try again.'
  }
}

/** What happens to a file whose name exists already at the target. */
export function conflictText(onConflict: string): string {
  if (onConflict === 'keep_both') return 'Keep both: the new file gets a number'
  if (onConflict === 'skip') return 'Skip the file'
  return `Unknown rule "${visibleText(onConflict)}"`
}

// Names. The results are raw text from outside: show them through <Name> or visibleText().

type Connections = readonly Connection[] | null

/** The label of a connection. One that is not in the list may be deleted, or not be read yet. */
export function connectionName(id: string, connections: Connections): string {
  return connections?.find((connection) => connection.id === id)?.label ?? 'Unknown connection'
}

export function baseName(path: string): string {
  return path.slice(path.lastIndexOf('/') + 1)
}

function parentOf(path: string): string {
  return path.slice(0, Math.max(0, path.lastIndexOf('/')))
}

/** "Backup server: photos/2024". */
export function placeName({ connection, path }: Location, connections: Connections): string {
  const label = connectionName(connection, connections)
  return path === '' ? label : `${label}: ${path}`
}

/** What is copied: "report.pdf", "report.pdf and notes.txt" or "report.pdf and 5 others". */
export function titleOf({ sources }: Transfer, connections: Connections): string {
  // An empty path is the whole connection.
  const names = sources.map(({ connection, path }) => baseName(path) || connectionName(connection, connections))
  const [first = 'Nothing', second] = names
  if (second === undefined) return first
  return names.length === 2 ? `${first} and ${second}` : `${first} and ${names.length - 1} others`
}

/** Where the sources of a transfer are: the deepest folder that has all of them. */
export function originOf({ sources }: Transfer, connections: Connections): string {
  const [first] = sources
  if (!first) return unknown
  if (sources.some(({ connection }) => connection !== first.connection)) {
    return plural(new Set(sources.map(({ connection }) => connection)).size, 'connection')
  }
  let folder = parentOf(first.path)
  while (folder !== '' && !sources.every(({ path }) => path.startsWith(`${folder}/`))) folder = parentOf(folder)
  return placeName({ connection: first.connection, path: folder }, connections)
}

/** The folder of a file as the user knows it: from the chosen folder downwards. */
export function folderOf({ source }: TransferItem, { sources }: Transfer): string {
  const folder = parentOf(source.path)
  for (const { connection, path } of sources) {
    if (connection !== source.connection || !`${source.path}/`.startsWith(`${path}/`)) continue
    const above = parentOf(path)
    return above === '' ? folder : folder.slice(above.length + 1)
  }
  return folder
}

// Files.

/** The state of one file. */
export function itemStatus(item: TransferItem): Status {
  switch (item.state) {
    case 'queued':
      return { tone: 'neutral', icon: 'waiting', text: 'Queued' }
    case 'copying': {
      const percent = item.size ? ` ${formatPercent(Math.min(0.99, item.bytes / item.size))}` : ''
      return { tone: 'accent', icon: 'transfers', text: `Copying${percent}` }
    }
    case 'verifying':
      return { tone: 'accent', icon: 'search', text: 'Checking the copy' }
    case 'committing':
      return { tone: 'accent', icon: 'transfers', text: 'Putting it in place' }
    case 'done': {
      if (!isVerified(item)) return { tone: 'warn', icon: 'warning', text: 'Copied, not verified' }
      const name = baseName(item.target.path)
      const renamed = name !== baseName(item.source.path)
      return { tone: 'ok', icon: 'ok', text: renamed ? `Copied as "${name}"` : 'Copied' }
    }
    case 'skipped':
      return { tone: 'neutral', icon: 'info', text: 'Skipped' }
    case 'failed':
      return { tone: 'danger', icon: 'error', text: 'Failed' }
    case 'cancelled':
      return { tone: 'neutral', icon: 'stop', text: 'Not copied' }
    default:
      return { tone: 'warn', icon: 'info', text: unknownState(item.state) }
  }
}

/**
 * Why a file was skipped, has failed or has to wait, in full sentences, or only with the message
 * of the engine in a `short` form. Null for all other files.
 */
export function itemReason({ state, error }: TransferItem, { on_conflict }: Transfer, short = false): string | null {
  // To skip a file is no error, so the headline of one would be wrong.
  if (error && error.message !== '' && (short || state === 'skipped')) return sentence(error.message)
  if (error) return `${errorTitle(error)}. ${sentence(error.message)}`
  if (state === 'skipped' && on_conflict === 'skip') return 'A file with this name is there already.'
  return state === 'skipped' || state === 'failed' ? 'The engine gave no reason.' : null
}

function isVerified({ verified }: TransferItem): boolean {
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
