import { useState } from 'react'
import { EngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { neededBy } from '../../engine/jump'
import { isBuilt } from '../../engine/lens'
import type { Connection } from '../../engine/types'

/**
 * Forgets what Files has of a connection once that leads somewhere else: it is about other files with the same names. So it does when somebody
 * locks a vault, whose names must go from the screen.
 * `held` are the ids of the connections of which there is something.
 */
export function useMoved(held: readonly (string | undefined)[], forget: () => void): void {
  const { data: connections } = useConnections()
  const [known, setKnown] = useState(connections)
  // While rendering, so that nobody can use the old for a moment.
  if (!connections || connections === known) return
  setKnown(connections)
  if (held.some((id) => hasMoved(id, known, connections) || wasLocked(id, known, connections))) forget()
}

/** Whether somebody has locked a vault that a connection shows or needs. */
function wasLocked(id: string | undefined, before: readonly Connection[] | null, now: readonly Connection[]): boolean {
  const old = before?.find((each) => each.id === id)
  if (!old || !before) return false
  return [old, ...neededBy(old, before)].some(({ id: each, vault }) => vault?.locked === false && now.find((one) => one.id === each)?.vault?.locked === true)
}

/** How often a connection has led somewhere else since this is on the screen, for useFolder. */
export function useMoves(id: string): number {
  const [moves, setMoves] = useState(0)
  useMoved([id], () => setMoves(moves + 1))
  return moves
}

/**
 * Whether a connection has other files than before, perhaps because one has them on which it is built. Behind another jump server, the same
 * address can be another server.
 */
export function hasMoved(id: string | undefined, before: readonly Connection[] | null, now: readonly Connection[]): boolean {
  const old = before?.find((each) => each.id === id)
  if (!old || !before) return false
  return [old, ...neededBy(old, before)].some((each) => leadsElsewhere(each, now.find((one) => one.id === each.id)))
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

/** The same for a dialog about a place in a connection. What it returns throws if that leads somewhere else than when the dialog was opened. */
export function useSame(id: string): () => void {
  const engine = useEngine()
  const [before] = useState(() => engine.getState().connections.data)
  return () => mustBeSame(id, before, engine.getState().connections.data)
}

/**
 * Whether it leads somewhere else itself. The address can be in a secret, of which nobody sees that it has changed, so `where` counts. After a
 * new start of the engine that is another one too, but then the session is over, and nothing of before is on the screen. That of a connection
 * which is built on others only follows theirs, and later: the answer to a change has only the one that was changed. So it would tell the same
 * once more, about what somebody has begun since.
 */
function leadsElsewhere(before: Connection, now: Connection | undefined): boolean {
  if (!now) return false
  // But its own options can say which files it shows, such as those that a chunker takes for parts of one.
  const names = Object.keys({ ...before.options, ...now.options })
  const isOther = isBuilt(before) ? names.some((name) => before.options[name]?.value !== now.options[name]?.value) : before.where !== now.where
  return before.root !== now.root || isOther || before.options['encoding']?.value !== now.options['encoding']?.value
}
