import { act } from '@testing-library/react'
import { vi } from 'vitest'
import { EngineClient } from '../engine/client'
import { EngineError } from '../engine/errors'
import { FakeEngine } from '../fake/engine'
import { EngineStore, type StoreOptions } from '../engine/store'
import type { HeldSession, SessionStore } from '../engine/session'

/** A place for the session that ends with the test. */
export function memorySession(): SessionStore {
  let held: HeldSession | null = null
  return { get: () => held, set: (session) => void (held = session) }
}

/**
 * A signed-in store with a fake engine behind it, whose lists have arrived. Transfers move
 * only with `fake.transfers.step(seconds)`. Call `store.stop()` at the end of the test.
 */
export async function signedIn(options: Partial<StoreOptions> = {}): Promise<{ fake: FakeEngine; store: EngineStore }> {
  const fake = new FakeEngine()
  const store = new EngineStore({
    session: memorySession(),
    fetch: fake.fetch,
    retryFirst: 5,
    retryMost: 20,
    ...options,
  })
  await store.signIn(fake.ticket())
  await new Promise<void>((resolve) => {
    const check = () => {
      const { engine, connections, transfers, volumes, changes, jobs } = store.getState()
      if (engine.data && connections.data && transfers.data && volumes.data && changes.data && jobs.data) resolve()
    }
    store.subscribe(check)
    check()
  })
  return { fake, store }
}

/**
 * The engine takes its time for the next call of this method. The result lets it answer. With `isLost`, it does what it was asked, and
 * the answer does not arrive.
 */
export function hold(client: EngineClient, name: 'address' | 'changeConnection' | 'copyConnection', isLost = false): () => Promise<void> {
  const real = EngineClient.prototype[name] as (...what: unknown[]) => Promise<never>
  let begin = () => {}
  const gate = new Promise<void>((resolve) => (begin = resolve))
  let done: Promise<unknown> = gate
  const answer = (...what: unknown[]): Promise<never> => {
    const result = gate.then(() => real.apply(client, what))
    done = result.catch(() => {})
    const lost = new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
    return isLost ? result.then(() => Promise.reject(lost)) : result
  }
  vi.spyOn(client, name as 'address').mockImplementationOnce(answer)
  return () =>
    act(async () => {
      begin()
      await done
    })
}
