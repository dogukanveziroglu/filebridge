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
      const { engine, connections, transfers, volumes, changes } = store.getState()
      if (engine.data && connections.data && transfers.data && volumes.data && changes.data) resolve()
    }
    store.subscribe(check)
    check()
  })
  return { fake, store }
}
