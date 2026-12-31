import { errorTitle } from '../../engine/errors'
import { useEngineState } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import type { Change, Connection, ErrorPayload, Volume } from '../../engine/types'
import { isWithin } from '../../lib/paths'
import { sentence } from '../../lib/text'
import { someOf } from './importWords'

export const atStartLabel = 'Mount it whenever filebridge starts'
export const writeLabel = 'Programs can save, rename and delete there'

/** What a volume is on this computer: a folder, or a drive with a letter on Windows. */
export const useThing = (): 'drive' | 'folder' => useEngineState(({ engine: { data } }) => (data?.volumes.drives ? 'drive' : 'folder'))

const isDrive = (place: string) => /^[A-Z]:$/u.test(place)

/** What a new volume is and what programs can do there. */
export function madeText({ name, place, read_only: readOnly }: Pick<Volume, 'name' | 'place' | 'read_only'>): string {
  return `“${name}” is ${isDrive(place) ? 'the drive' : 'in'} ${place}. Programs can ${readOnly ? 'only read' : 'read and save'} there.`
}

/** Whether this computer can show the files of a connection as a folder. Some are here already, and some have none. */
export function canBeFolder(connection: Pick<Connection, 'built_in' | 'type'>): boolean {
  return !connection.built_in && connection.type !== 'local' && !isOnlyAWay(connection)
}

/** The volumes of a connection, by name. */
export function volumesOf(id: string, all: readonly Volume[] | null): Volume[] {
  return (all ?? []).filter(({ connection }) => connection === id).toSorted((a, b) => a.name.localeCompare(b.name, 'en'))
}

const states = { off: 'Off', starting: 'Starting…', on: 'On', waiting: 'Waiting', stopping: 'Stopping…' } as const

/** What a volume does, and why, if there is a reason: "Waiting: the server does not answer". */
export function stateText({ state, reason }: Pick<Volume, 'state' | 'reason'>, connections: readonly Connection[]): string {
  const text = states[state]
  if (reason === null) return text
  if (state === 'off') return `${text}: ${sentence(reason.message)}`
  return state === 'waiting' ? `${text}: ${waitsFor(reason, connections)}` : text
}

/** Whether what a volume waits for is that the server of its own connection answers. */
const isAway = ({ code, details }: ErrorPayload) => ['remote_unreachable', 'remote_timeout'].includes(code) && details?.connection === undefined

/** Whether the server of some volumes does not answer now. */
export const isSilent = (volumes: readonly Volume[]) => volumes.some(({ state, reason }) => state === 'waiting' && reason !== null && isAway(reason))

/** The end of "Waiting: the server does not answer". */
export function waitsFor(reason: ErrorPayload, connections: readonly Connection[]): string {
  if (isAway(reason)) return 'the server does not answer'
  const title = errorTitle(reason, connections)
  return title.charAt(0).toLowerCase() + title.slice(1)
}

/**
 * Whether a file is only on this computer because of its name, and goes with its folder. An empty lock file says nothing to anybody, and
 * what a program still writes to stays in the list.
 */
export const isOnlyHere = ({ state, size, is_written: isWritten }: Change) => state === 'kept' && size > 0 && !isWritten

/** The files that go with a volume, because no server gets them and no other volume shows them. */
export function keptIn(volume: Volume, volumes: readonly Volume[], changes: readonly Change[]): Change[] {
  return changes.filter(
    (change) => isOnlyHere(change) && shows(volume, change) && !volumes.some((other) => other.id !== volume.id && shows(other, change)),
  )
}

const shows = (volume: Volume, { connection, path }: Change) => volume.connection === connection && isWithin(volume.path, path)

/** The first one that waits for something that only the user can do, such as a new password. */
export function blockedOf(volumes: readonly Volume[]): ErrorPayload | null {
  return volumes.find(({ state, reason }) => state === 'waiting' && reason?.retryable === false)?.reason ?? null
}

/** Why a folder cannot be unmounted, and what helps. Without a program, only the engine knows the reason. */
export function inUseText({ message, details }: Pick<ErrorPayload, 'message' | 'details'>, thing: 'drive' | 'folder' = 'folder'): string {
  const names = [...new Set((details?.programs ?? []).map(({ name }) => name))]
  if (names.length === 0) return sentence(message)
  return `${someOf(names)} ${names.length === 1 ? 'uses' : 'use'} this ${thing}. Close ${names.length === 1 ? 'it' : 'them'} and try again.`
}

/**
 * A name for a new volume, by the rules of the engine: that of the folder or of the connection, with a hyphen for each
 * character that cannot be there, and a number if another one has it already.
 */
export function newName(path: string, label: string, volumes: readonly Volume[]): string {
  const from = path.slice(path.lastIndexOf('/') + 1) || label
  const name = from.trim().replaceAll(/[/\p{Cc}]|^\./gu, '-') || '-'
  const taken = new Set(volumes.map((each) => sameName(each.name)))
  let free = withEnd(name, '')
  for (let n = 2; taken.has(sameName(free)); n++) free = withEnd(name, ` ${n}`)
  return free
}

/** Two names count as one if only the case or the way in which their letters are written is different. */
const sameName = (name: string) => name.normalize('NFC').toLowerCase()

/** As much of a name as there is room for in front of its end: 100 characters, and the 255 bytes that a folder can have. */
export function withEnd(name: string, end: string): string {
  const letters = Array.from(name).slice(0, 100 - end.length)
  const bytes = new TextEncoder()
  while (bytes.encode(letters.join('') + end).length > 255) letters.pop()
  return letters.join('') + end
}
