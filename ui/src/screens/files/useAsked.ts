import { useEffect, useEffectEvent, useRef, useState } from 'react'
import type { EngineClient } from '../../engine/client'
import { type EngineError, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'

/** How long a row has to stay the selected one until the engine is asked about it. */
export const rest = 300

export interface Asked<T> {
  data: T | null
  error: EngineError | null
  /** When the engine was asked, or null before that and after its answer. */
  since: number | null
  /** Ends the question. Nothing more comes until `again`. */
  stop: () => void
  isStopped: boolean
  again: () => void
}

/**
 * Asks the engine about something that changes with the selection. `of` says which thing that is, and an answer about another one is never
 * shown. The first question goes out at once. Whoever goes through a list quickly asks only where they stop, and what is still on its way
 * ends as soon as nobody wants it any more.
 */
export function useAsked<T>(of: string | null, ask: (client: EngineClient, signal: AbortSignal) => Promise<T>): Asked<T> {
  const { client } = useEngine()
  const [round, setRound] = useState(0)
  const key = of === null ? null : `${round} ${of}`
  const [state, setState] = useState<{ key: string | null; data: T | null; error: EngineError | null; since: number | null; isStopped: boolean }>(nobody)
  const last = useRef(0)
  const request = useRef<AbortController | null>(null)
  const send = useEffectEvent(ask)

  useEffect(() => {
    if (key === null) return
    const attempt = new AbortController()
    request.current = attempt
    const settle = (result: Partial<typeof state>) => {
      if (!attempt.signal.aborted) setState({ ...nobody, key, ...result })
    }
    const begin = () => {
      last.current = Date.now()
      settle({ since: Date.now() })
      send(client, attempt.signal).then(
        (data) => settle({ data }),
        (err: unknown) => settle({ error: toEngineError(err) }),
      )
    }
    const wait = last.current + rest - Date.now()
    last.current = Date.now()
    const timer = setTimeout(begin, Math.max(0, wait > 0 ? rest : 0))
    return () => {
      clearTimeout(timer)
      attempt.abort()
    }
  }, [client, key])

  const { data, error, since, isStopped } = state.key === key ? state : nobody
  return {
    data,
    error,
    since,
    isStopped,
    stop: () => {
      request.current?.abort()
      setState({ ...nobody, key, isStopped: true })
    },
    again: () => setRound((n) => n + 1),
  }
}

const nobody = { key: null, data: null, error: null, since: null, isStopped: false }
