import { useState } from 'react'
import { EngineError } from '../../engine/errors'
import { useConnections } from '../../engine/hooks'
import { wayTo } from '../../engine/jump'
import type { Connection } from '../../engine/types'

/**
 * Forgets what Files has of a connection once that leads somewhere else: it is about other files with the same names.
 * `held` are the ids of the connections of which there is something.
 */
export function useMoved(held: readonly (string | undefined)[], forget: () => void): void {
  const { data: connections } = useConnections()
  const [known, setKnown] = useState(connections)
  // While rendering, so that nobody can use the old for a moment.
  if (!connections || connections === known) return
  setKnown(connections)
  if (held.some((id) => hasMoved(id, known, connections))) forget()
}

/** How often a connection has led somewhere else since this is on the screen, for useFolder. */
export function useMoves(id: string): number {
  const [moves, setMoves] = useState(0)
  useMoved([id], () => setMoves(moves + 1))
  return moves
}

/** Whether a connection has other files than before. Behind another jump server, the same address can be another server. */
export function hasMoved(id: string | undefined, before: readonly Connection[] | null, now: readonly Connection[]): boolean {
  const old = before?.find((each) => each.id === id)
  if (!old || !before) return false
  return [old, ...wayTo(old, before)].some((each) => leadsElsewhere(each, now.find((one) => one.id === each.id)))
}

/** For what somebody has begun and can end only at the old place, such as the answer to a question. */
export const movedError = new EngineError({
  code: 'changed',
  message: 'this connection leads somewhere else since you have begun. Look at the folder again',
  retryable: false,
})

/** Throws if a connection leads somewhere else than it did when somebody has begun. */
export function mustBeSame(id: string, before: readonly Connection[] | null, now: readonly Connection[] | null): void {
  if (hasMoved(id, before, now ?? [])) throw movedError
}

/**
 * Whether it leads somewhere else itself. The address can be in a secret, of which nobody sees that it has changed, so `where` counts. After a
 * new start of the engine that is another one too, but then the session is over, and nothing of before is on the screen.
 */
function leadsElsewhere(before: Connection, now: Connection | undefined): boolean {
  if (!now) return false
  return before.root !== now.root || before.where !== now.where || before.options['encoding']?.value !== now.options['encoding']?.value
}
