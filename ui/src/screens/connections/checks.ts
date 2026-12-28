import { useCallback, useRef, useState } from 'react'
import { type EngineError, givesNoFiles, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Ways } from '../../engine/jump'
import { hasKey } from '../../engine/signin'
import type { Connection } from '../../engine/types'

/** The outcome of the last check of a connection. The engine keeps none, so it lasts as long as the page. */
export type Checked =
  | { state: 'checking' }
  | { state: 'works'; at: string; complete: boolean; warnings: string[] }
  | { state: 'failed'; at: string; error: EngineError }

export interface Checks {
  /** A connection without an entry has not been checked. */
  last: Readonly<Record<string, Checked>>
  /**
   * Asks the engine to open the connection and to list its root. It never throws. With `anew`, something about the connection
   * has changed, so a check that is on its way says nothing any more.
   */
  run: (id: string, anew?: boolean) => Promise<Checked>
  /** How the check ends that is on its way, or how the last one has ended, also if the page does not show it yet. */
  outcome: (id: string) => Promise<Checked | undefined>
}

export function useChecks(): Checks {
  const engine = useEngine()
  const [last, setLast] = useState<Checks['last']>({})
  const running = useRef(new Map<string, Promise<Checked>>())
  const ended = useRef(new Map<string, Checked>())

  const run = useCallback(
    (id: string, anew = false) => {
      const known = running.current.get(id)
      if (known && !anew) return known
      const check = async (): Promise<Checked> => {
        const result = await engine.client.check(id).then(
          ({ complete, warnings }): Checked => ({ state: 'works', at: now(), complete, warnings }),
          (err: unknown): Checked => ({ state: 'failed', at: now(), error: toEngineError(err) }),
        )
        if (running.current.get(id) !== promise) return result
        running.current.delete(id)
        ended.current.set(id, result)
        setLast((all) => ({ ...all, [id]: result }))
        // Another program has deleted it, so the list is old.
        if (result.state === 'failed' && result.error.code === 'not_found') engine.refresh()
        return result
      }
      setLast((all) => ({ ...all, [id]: { state: 'checking' } }))
      const promise = check()
      running.current.set(id, promise)
      return promise
    },
    [engine],
  )
  const outcome = useCallback(async (id: string) => running.current.get(id) ?? ended.current.get(id), [])
  return { last, run, outcome }
}

/**
 * Lets only so many work at the same time, whoever has sent them, and the others wait for their turn. One that is `urgent`,
 * because somebody waits for it, begins at once and counts all the same.
 */
export function inTurn(most: number): (work: () => Promise<unknown>, urgent?: boolean) => Promise<unknown> {
  const waiting: (() => void)[] = []
  let running = 0
  return async (work, urgent = false) => {
    if (running < most || urgent) running++
    else await new Promise<void>((resolve) => waiting.push(resolve))
    try {
      return await work()
    } finally {
      const next = running <= most ? waiting.shift() : undefined
      if (next) next() // in the place of this one
      else running--
    }
  }
}

const now = () => new Date().toISOString()

/** The server key that a check has stumbled over, or null. */
export function challengeIn(checked: Checked | undefined) {
  if (checked?.state !== 'failed' || checked.error.code !== 'trust_required') return null
  return checked.error.details?.challenge ?? null
}

/** Whether a server that others are reached through only has no files to give. That can be as it should, so it must not look broken. */
export function isStillAWay(checked: Checked | undefined, ways: Ways | undefined): boolean {
  return checked?.state === 'failed' && Boolean(ways?.dependents.length) && givesNoFiles(checked.error)
}

/**
 * Those that are known to be reached through a server. Its own check signs in there and goes no further, so only theirs show it: one
 * that works, or that has failed because of what the server at its end has said. Without the right passphrase or the file of a
 * key, no server was asked, and the error has the same code as one of the server.
 */
export function reachedOf(ways: Ways | undefined, last: Checks['last']): Connection[] {
  return (ways?.dependents ?? []).filter((each) => {
    const checked = last[each.id]
    if (checked?.state !== 'failed') return checked?.state === 'works'
    const { code, details } = checked.error
    if (details?.connection !== undefined) return false // it came only as far as that one
    return challengeIn(checked) !== null || givesNoFiles(checked.error) || (code === 'remote_auth_failed' && !hasKey(each))
  })
}
