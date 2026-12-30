import type { EngineError } from '../engine/errors'
import { navigate } from './router'

/** The button of a message about something that a transfer or an unsent file is in the way of: it leads there. */
export function showBlocking(error: EngineError): { action?: { label: string; to: string; onSelect: () => void } } {
  if (error.details?.changes) return { action: { label: 'Show the files', to: 'unsent', onSelect: () => navigate('unsent') } }
  const id = error.details?.transfer
  return id === undefined ? {} : { action: { label: 'Show it', to: id, onSelect: () => navigate('transfers', { id }) } }
}
