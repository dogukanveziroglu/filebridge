import type { EngineClient } from '../../engine/client'
import { type EngineError, toEngineError } from '../../engine/errors'
import type { Challenge, Transfer } from '../../engine/types'

/**
 * The question about a server key that a transfer waits for, or null if no server asks any more.
 *
 * A question is valid for some minutes only, but a transfer can wait for days. So an old one, and
 * the one with the id `seen`, are asked again: a check of a connection gives a new one. Which
 * connection it is does not stand in the transfer, so all of them are tried.
 */
export async function openQuestion(client: EngineClient, transfer: Transfer, seen: string | null): Promise<Challenge | null> {
  const given = transfer.reason?.details?.challenge
  if (given && given.id !== seen && Date.parse(given.expires_at) > Date.now()) return given

  let other: EngineError | null = null
  for (const id of new Set([transfer.target, ...transfer.sources].map(({ connection }) => connection))) {
    try {
      await client.check(id)
    } catch (err) {
      const error = toEngineError(err)
      if (error.code === 'trust_required' && error.details?.challenge) return error.details.challenge
      other = error
    }
  }
  if (other) throw other
  return null
}
