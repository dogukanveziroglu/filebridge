import { visibleText } from '../lib/text'
import { isAnother } from './jump'
import { refusesClient } from './signin'
import type { Code, Connection, Details, ErrorPayload } from './types'

/** Codes that this page makes up itself, when no engine has answered. */
export type LocalCode = 'engine_unreachable' | 'bad_answer' | 'not_the_engine'

/** Every failed request ends in one of these. Act on `code`, never on the text. */
export class EngineError extends Error {
  readonly code: Code | LocalCode
  readonly retryable: boolean
  readonly details: Details | undefined

  constructor(error: Omit<ErrorPayload, 'code'> & { code: Code | LocalCode }) {
    super(error.message)
    this.name = 'EngineError'
    this.code = error.code
    this.retryable = error.retryable
    this.details = error.details
  }
}

/** True if the user or the program has given up the request. That is not worth a message. */
export function isAbort(err: unknown): boolean {
  return err instanceof Error && err.name === 'AbortError'
}

/** True if the engine can have done it all the same, because only its answer is missing. */
export function isUnsure({ code }: EngineError): boolean {
  return code === 'engine_unreachable' || code === 'bad_answer'
}

/** Words of internal/rcl/errors.go, which a test compares. */
export const noFilesText = 'gives no files over SFTP'

/**
 * Whether a server has taken the sign-in, but has no SFTP. Many that only lead to others are like that, and still do. The engine
 * has no code for it, so this is the one place that goes by the text. With another text, it is shown like any other error.
 */
export function givesNoFiles({ code, message, details }: { code: string; message: string; details?: Details | undefined }): boolean {
  return code === 'remote_error' && details?.connection === undefined && message.includes(noFilesText)
}

/** Any thrown value as an EngineError, so that a screen has one kind of error to show. */
export function toEngineError(err: unknown): EngineError {
  if (err instanceof EngineError) return err
  const message = err instanceof Error ? err.message : String(err)
  return new EngineError({ code: 'internal', message, retryable: false })
}

/** The error inside a transfer or an item, in the form that ErrorPanel takes. */
export function fromPayload(payload: ErrorPayload): EngineError {
  return new EngineError(payload)
}

// Those of "remote_" and "path_not_found" also stand for the disk of this computer.
const titles: Record<Code | LocalCode, string> = {
  bad_request: 'The engine did not accept the request',
  unauthorized: 'This page is not signed in',
  bad_origin: 'The engine refused this page',
  bad_host: 'The engine refused this address',
  not_found: 'It no longer exists in filebridge',
  path_not_found: 'It does not exist',
  trust_required: 'The server key needs your approval',
  not_a_folder: 'This is a file, not a folder',
  store_uninitialised: 'There is no store for connections yet',
  in_use: 'It is still in use',
  exists: 'The name is taken',
  changed: 'It is not the same any more',
  not_copied: 'Not everything was copied',
  cannot_move: 'It cannot be moved',
  cannot_erase: 'It cannot be deleted for good here',
  option_invalid: 'A setting is not valid',
  option_denied: 'A setting is not allowed',
  setup_required: 'This provider needs a sign-in first',
  secrets_required: 'A password or another secret is needed again',
  store_locked: 'The connections are locked',
  store_wrong_key: 'The key does not open the connections',
  store_damaged: 'The file with the connections is damaged',
  store_save_failed: 'The change was not saved',
  internal: 'Something went wrong inside filebridge',
  remote_auth_failed: 'The server refused the sign-in',
  code_required: 'The server wants an answer from you',
  remote_denied: 'Access was refused',
  wrong_password: 'The encrypted folder cannot be used with this password', // also if nothing there shows that it is right
  locked: 'The vault is locked',
  wrong_vault: 'This is another vault now, or none',
  remote_error: 'The connection reported an error',
  remote_unreachable: 'The server cannot be reached',
  engine_stopping: 'The engine is stopping',
  remote_timeout: 'There was no answer in time', // of a server, a disk of this computer, or the user
  password_required: 'The file needs a password',
  file_invalid: 'The file cannot be read',
  cannot_write: 'Nothing can be written there',
  mount_unavailable: 'This computer cannot show servers as folders',
  not_supported: 'That is not possible here',
  no_room: 'There is not enough room on this computer',
  cannot_open: 'This file is not opened',
  needs_answer: 'Somebody has to decide something first',
  paused: 'Everything is paused',
  engine_unreachable: 'The engine cannot be reached',
  bad_answer: 'The answer could not be read',
  not_the_engine: 'Another program answers in place of the engine',
}

/** How the engine begins when it only waits for a request that can still arrive. A test compares it with internal/rcl/transfer/relocate.go. */
export const waitsText = 'filebridge waits for about '
/** What it says of a folder in an object store that waits until others give their place in the memory back, see internal/queue/room.go. */
export const roomText = ' waits until other large folders are done, because '

/** Whether other connections are built on this one. Then an error about it is not always one of a server on the way. */
function isBase(id: string | undefined, connections: readonly Connection[] | null | undefined): boolean {
  return connections?.some(({ builds_on: bases }) => bases.some(({ connection }) => connection === id)) ?? false
}

/**
 * A short headline for an error. The engine adds codes over time, so an unknown one is normal. With the connections, it has
 * the name of a server on the way that the error is about, or of the one below a connection that is built on it.
 */
export function errorTitle(error: { code: string; message?: string; details?: Details | undefined }, connections?: readonly Connection[] | null): string {
  // A server that is new to filebridge is normal. One with another key than before is not.
  const challenge = error.details?.challenge
  const isChanged = challenge !== undefined && isAnother(challenge)
  const change = challenge?.certificate && challenge.old_fingerprint === undefined ? 'is not trusted any more' : 'has changed'
  const thing = error.details?.challenge?.certificate === undefined ? 'key' : 'certificate'
  const between = error.details?.connection
  const label = connections?.find(({ id }) => id === between)?.label
  if (error.code === 'locked' && label !== undefined) return `“${visibleText(label)}” is locked`
  if (error.code === 'wrong_password' && label !== undefined) return `“${visibleText(label)}” cannot be used with its password`
  if (label !== undefined && isBase(between, connections)) {
    const name = `“${visibleText(label)}”`
    if (isChanged) return `The ${thing} of ${name} ${change}`
    if (error.code === 'trust_required') return `The ${thing} of ${name} needs your approval`
    if (error.code === 'remote_auth_failed') return refusesClient(error) ? `${name} does not accept the client id` : `${name} refused the sign-in`
    if (error.code === 'code_required') return `${name} wants an answer from you`
    if (error.code === 'remote_unreachable') return `${name} cannot be reached`
    if (error.code === 'remote_timeout') return `${name} did not answer in time`
  } else if (between !== undefined) {
    // Without the list, it can also be the one below a connection that is built on it.
    const server = label === undefined ? 'server on the way' : `jump server “${visibleText(label)}”`
    if (isChanged) return `The ${thing} of the ${server} ${change}`
    if (error.code === 'trust_required') return `The ${thing} of the ${server} needs your approval`
    if (error.code === 'remote_auth_failed') return `The ${server} refused the sign-in`
    if (error.code === 'code_required') return `The ${server} wants an answer from you`
    // It can be away, forbid it, or not reach the next one. The message says which.
    if (error.code.startsWith('remote_')) return `The way through the ${server} does not work`
  }
  if (isChanged) return `The ${thing} of this server ${change}`
  if (error.code === 'trust_required' && thing === 'certificate') return 'The certificate of the server needs your approval'
  // The server can have answered everything else, for example when the engine has begun anew.
  if (error.message?.startsWith(waitsText)) return 'Waiting for the last request'
  if (error.code === 'in_use' && error.message?.includes(roomText)) return 'Waiting for other large folders'
  if (refusesClient(error)) return 'The service does not accept the client id'
  return (titles as Record<string, string>)[error.code] ?? 'Something went wrong'
}
