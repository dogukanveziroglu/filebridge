import type { Code, Details, ErrorPayload } from '../engine/types'

// Both follow internal/wire/error.go.
const statuses: Record<number, Code[]> = {
  400: ['bad_request'],
  401: ['unauthorized'],
  403: ['bad_origin'],
  404: ['not_found', 'path_not_found'],
  409: ['trust_required', 'code_required', 'not_a_folder', 'store_uninitialised', 'in_use', 'exists', 'changed', 'not_copied', 'needs_answer'],
  421: ['bad_host'],
  422: ['option_invalid', 'option_denied', 'setup_required', 'secrets_required', 'cannot_move', 'cannot_erase', 'password_required', 'file_invalid', 'cannot_write', 'not_supported', 'wrong_password', 'locked', 'wrong_vault'],
  423: ['store_locked', 'store_wrong_key'],
  502: ['remote_auth_failed', 'remote_denied', 'remote_error'],
  503: ['remote_unreachable', 'engine_stopping', 'mount_unavailable', 'paused'],
  504: ['remote_timeout'],
  507: ['no_room'],
}
const retryable: Code[] = ['remote_unreachable', 'remote_timeout', 'engine_stopping', 'paused']

export function payload(code: Code, message: string, details?: Details, canHelp = retryable.includes(code)): ErrorPayload {
  return { code, message, retryable: canHelp, ...(details && { details }) }
}

/** An error that the fake engine sends as an answer. */
export class Failure extends Error {
  readonly payload: ErrorPayload

  /** `canHelp` says whether another try can help. For most errors the code tells it. */
  constructor(code: Code, message: string, details?: Details, canHelp?: boolean) {
    super(message)
    this.payload = payload(code, message, details, canHelp)
  }

  get status(): number {
    const entry = Object.entries(statuses).find(([, codes]) => codes.includes(this.payload.code))
    return entry ? Number(entry[0]) : 500
  }
}
