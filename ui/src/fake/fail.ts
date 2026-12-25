import type { Code, Details, ErrorPayload } from '../engine/types'

// Both follow internal/wire/error.go.
const statuses: Record<number, Code[]> = {
  400: ['bad_request'],
  401: ['unauthorized'],
  403: ['bad_origin'],
  404: ['not_found', 'path_not_found'],
  409: ['trust_required', 'not_a_folder', 'store_uninitialised', 'in_use', 'exists', 'changed'],
  421: ['bad_host'],
  422: ['option_invalid', 'option_denied', 'setup_required', 'cannot_move', 'cannot_erase'],
  423: ['store_locked', 'store_wrong_key'],
  502: ['remote_auth_failed', 'remote_denied', 'remote_error'],
  503: ['remote_unreachable', 'engine_stopping'],
  504: ['remote_timeout'],
}
const retryable: Code[] = ['remote_unreachable', 'remote_timeout', 'engine_stopping']

export function payload(code: Code, message: string, details?: Details): ErrorPayload {
  return { code, message, retryable: retryable.includes(code), ...(details && { details }) }
}

/** An error that the fake engine sends as an answer. */
export class Failure extends Error {
  readonly payload: ErrorPayload

  constructor(code: Code, message: string, details?: Details) {
    super(message)
    this.payload = payload(code, message, details)
  }

  get status(): number {
    const entry = Object.entries(statuses).find(([, codes]) => codes.includes(this.payload.code))
    return entry ? Number(entry[0]) : 500
  }
}
