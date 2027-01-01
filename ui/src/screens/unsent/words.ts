import type { Tone } from '../../components/Badge'
import type { Change, Connection, ErrorPayload } from '../../engine/types'
import type { IconName } from '../../icons/Icon'
import { formatTime } from '../../lib/format'
import { sentence } from '../../lib/text'
import { waitsFor } from '../connections/volumeWords'

// What is said about files that programs have saved in a volume and that no server has. One rule stands above the others: nothing here
// may sound as if a file were at the server.

/** Whether a file goes on by itself as soon as its server lets it. */
const isWaiting = ({ state }: Change) => state === 'settling' || state === 'queued' || state === 'sending'

/** Whether a file waits because its folder is not there, or looks like another one. That stays so during each new try. */
export const hasNoFolder = (change: Change) => isWaiting(change) && change.reason?.code === 'path_not_found'

/** Whether a file was not sent because of its content on this computer: a part of it can be missing. */
export const canBePart = ({ state }: Change) => state === 'incomplete' || state === 'interrupted'

/** Whether nothing becomes of a file before the user has done something. After every other reason, the engine tries again by itself. */
export function needsYou(change: Change): boolean {
  const { state } = change
  return state === 'failed' || canBePart(change) || hasNoFolder(change) || ((state === 'settling' || state === 'queued') && isAboutConnection(change))
}

/** Whether a file still has to get to its server. What was deleted and what stays on this computer has not. */
export const isUnsent = ({ state }: Change) => state !== 'deleted' && state !== 'kept'

export type Group = 'yours' | 'waiting' | 'deleted'

/** The files as the screen shows them. Lock files of office programs are not among them. */
export function groupsOf(changes: readonly Change[]): Record<Group, Change[]> {
  const groups: Record<Group, Change[]> = { yours: [], waiting: [], deleted: [] }
  for (const change of changes) {
    // What becomes of a save in a file that is open in a program is decided below the panes.
    if (change.state !== 'kept' && !change.edit) groups[change.state === 'deleted' ? 'deleted' : needsYou(change) ? 'yours' : 'waiting'].push(change)
  }
  return groups
}

export const groupTitles: Record<Group, string> = {
  yours: 'These need you',
  waiting: 'These are sent by themselves',
  deleted: 'Deleted before they were sent',
}

/** What has to be known about all files of a group. */
export const groupNotes: Partial<Record<Group, string>> = {
  deleted: 'They are only on this computer, and are deleted for good after seven days, or earlier if the room is needed.',
}

interface Status {
  tone: Tone
  icon: IconName
  text: string
}

/** What is said when a file has gone while somebody was asked about it. Nobody knows how. */
export const goneText = (name: string) =>
  `“${name}” is not in this list any more: it was sent, given up, or deleted by a program. Look into its folder if you are not sure.`

/** What is said when a program has deleted a file while somebody was asked how to send it. */
export const deletedText = (name: string) =>
  `A program has deleted “${name}” meanwhile, so it is not sent. It is still on this computer, and you can put it back from this list.`

/** The state of a file in a few words. */
export function statusOf(change: Change, connections: readonly Connection[]): Status {
  const { state, reason } = change
  if (hasNoFolder(change)) return { tone: 'danger', icon: 'folder', text: 'Its folder is missing' }
  switch (state) {
    case 'open':
      return { tone: 'neutral', icon: 'edit', text: 'Being written' }
    case 'settling':
    case 'queued':
      if (reason === null) return { tone: 'accent', icon: 'waiting', text: 'Waits to be sent' }
      if (reason.code === 'paused') return { tone: 'neutral', icon: 'pause', text: 'Everything is paused' }
      return { tone: needsYou(change) ? 'danger' : 'warn', icon: 'waiting', text: `Waiting: ${waitsFor(reason, connections)}` }
    case 'sending':
      return { tone: 'accent', icon: 'transfers', text: 'Being sent' }
    case 'failed':
      return { tone: 'danger', icon: 'error', text: 'Not sent' }
    case 'incomplete':
      return { tone: 'danger', icon: 'error', text: 'Not complete' }
    case 'interrupted':
      return { tone: 'danger', icon: 'warning', text: 'Cut off' }
    case 'deleted':
      return { tone: 'neutral', icon: 'trash', text: 'Deleted' }
    default: // a newer engine can know more
      return { tone: 'warn', icon: 'info', text: 'Not at the server' }
  }
}

/** What there is to know about a file beside its state: why it was not sent, and how much of it is there. */
export function explain(change: Change): string[] {
  const { state, reason, closed_at: closedAt, is_written: isWritten } = change
  const why = reason === null ? [] : [sentence(reason.message)]
  const more = isWritten && state !== 'open' ? ['A program goes on writing to it.'] : []
  if (state === 'open') return ['It is sent when the program has closed it.']
  if (state === 'incomplete') return ['Not all of it could be written on this computer.', ...why]
  if (state === 'interrupted') {
    // Without a reason, it was the end of filebridge itself. PartQuestion shows only the first text.
    const who = why[0] ?? `filebridge has ended while a program ${closedAt === null ? 'was writing it' : 'had it open'}.`
    return [
      `${who} ${closedAt === null ? 'A part can be missing.' : `The program had closed it before, at ${formatTime(closedAt)}, and nothing was written after that.`}`,
    ]
  }
  if (!isWaiting(change)) return why
  // The state says already that a server is away, and the question about a key says it itself. Of a new try, nobody knows yet how it ends.
  const isKnown = isOutage(reason) || reason?.code === 'paused' || reason?.details?.challenge !== undefined || (state === 'sending' && !hasNoFolder(change))
  return isKnown ? more : [...why, ...more]
}

const isOutage = (reason: ErrorPayload | null) => reason !== null && ['remote_unreachable', 'remote_timeout'].includes(reason.code)

/** Whether the user can solve the reason with the connection: a password, a key. */
export function isAboutConnection({ reason }: Change): boolean {
  return reason !== null && ['remote_auth_failed', 'code_required', 'wrong_password', 'trust_required', 'store_locked', 'store_wrong_key', 'store_uninitialised', 'store_damaged'].includes(reason.code)
}
