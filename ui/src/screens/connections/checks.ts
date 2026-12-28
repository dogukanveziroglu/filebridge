import { useCallback, useRef, useState } from 'react'
import { type EngineError, givesNoFiles, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Ways } from '../../engine/jump'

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
}

export function useChecks(): Checks {
  const engine = useEngine()
  const [last, setLast] = useState<Checks['last']>({})
  const running = useRef(new Map<string, Promise<Checked>>())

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
  return { last, run }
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

/** Whether a server only has no files to give. It works as the way to the others, so it must not look broken. */
export function isStillAWay(checked: Checked | undefined, ways: Ways | undefined): boolean {
  return checked?.state === 'failed' && Boolean(ways?.dependents.length) && givesNoFiles(checked.error)
}
