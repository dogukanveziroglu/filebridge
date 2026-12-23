import { useEffect, useEffectEvent, useState } from 'react'
import type { EngineClient } from '../../engine/client'
import { toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Loaded } from '../../engine/store'

/**
 * Reads something that does not change while the engine runs. What has arrived stays, also when
 * the screen is hidden and shown again.
 */
export function useRead<T>(read: (client: EngineClient, signal: AbortSignal) => Promise<T>): [Loaded<T>, () => void] {
  const { client } = useEngine()
  const [loaded, setLoaded] = useState<Loaded<T>>({ data: null, error: null })
  const ask = useEffectEvent(read)
  const wanted = loaded.data === null && loaded.error === null

  useEffect(() => {
    if (!wanted) return
    const attempt = new AbortController()
    const settle = (result: Loaded<T>) => {
      if (!attempt.signal.aborted) setLoaded(result)
    }
    ask(client, attempt.signal).then(
      (data) => settle({ data, error: null }),
      (err: unknown) => settle({ data: null, error: toEngineError(err) }),
    )
    return () => attempt.abort()
  }, [client, wanted])

  return [loaded, () => setLoaded({ data: null, error: null })]
}
