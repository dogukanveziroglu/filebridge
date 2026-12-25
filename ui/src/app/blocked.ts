import type { EngineError } from '../engine/errors'
import { navigate } from './router'

/** The button of a message about something that another transfer still works with: it leads there. */
export function showBlocking(error: EngineError): { action?: { label: string; onSelect: () => void } } {
  const id = error.details?.transfer
  return id === undefined ? {} : { action: { label: 'Show it', onSelect: () => navigate('transfers', { id }) } }
}
