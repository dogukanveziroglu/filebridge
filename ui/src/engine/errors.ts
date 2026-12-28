import { visibleText } from '../lib/text'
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
  remote_denied: 'Access was refused',
  wrong_password: 'This is not the password of the encrypted folder',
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
  engine_unreachable: 'The engine cannot be reached',
  bad_answer: 'The answer could not be read',
  not_the_engine: 'Another program answers in place of the engine',
}

/** How the engine begins when it only waits for a request that can still arrive. A test compares it with internal/rcl/transfer/relocate.go. */
export const waitsText = 'filebridge waits for about '
/** What it says of a folder in an object store that waits until others give their place in the memory back, see internal/queue/room.go. */
export const roomText = ' waits until other large folders are done, because '

/**
 * A short headline for an error. The engine adds codes over time, so an unknown one is normal. With the connections, it has
 * the name of a server on the way that the error is about.
 */
export function errorTitle(error: { code: string; message?: string; details?: Details | undefined }, connections?: readonly Connection[] | null): string {
  // A server that is new to filebridge is normal. One with another key than before is not.
  const isChanged = error.details?.challenge?.old_fingerprint !== undefined
  const between = error.details?.connection
  if (between !== undefined) {
    const label = connections?.find(({ id }) => id === between)?.label
    const server = `jump server${label === undefined ? '' : ` “${visibleText(label)}”`}`
    if (isChanged) return `The key of the ${server} has changed`
    if (error.code === 'trust_required') return `The key of the ${server} needs your approval`
    if (error.code === 'remote_auth_failed') return `The ${server} refused the sign-in`
    // It can be away, forbid it, or not reach the next one. The message says which.
    if (error.code.startsWith('remote_')) return `The way through the ${server} does not work`
  }
  if (isChanged) return 'The key of this server has changed'
  // The server can have answered everything else, for example when the engine has begun anew.
  if (error.message?.startsWith(waitsText)) return 'Waiting for the last request'
  if (error.code === 'in_use' && error.message?.includes(roomText)) return 'Waiting for other large folders'
  if (refusesClient(error)) return 'The service does not accept the client id'
  return (titles as Record<string, string>)[error.code] ?? 'Something went wrong'
}
