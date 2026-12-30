import { createContext, type ReactNode, use, useSyncExternalStore } from 'react'
import type { EngineStore, Loaded, State } from './store'
import type { Change, Connection, Transfer, Volume } from './types'

const EngineContext = createContext<EngineStore | null>(null)

export function EngineProvider({ store, children }: { store: EngineStore; children: ReactNode }) {
  return <EngineContext value={store}>{children}</EngineContext>
}

/** The store, for its methods and for the client. Read values with the hooks below. */
export function useEngine(): EngineStore {
  const store = use(EngineContext)
  if (!store) throw new Error('useEngine needs an EngineProvider above it')
  return store
}

/** A part of the state, kept up to date. `select` must return a part and not a new object. */
export function useEngineState<T>(select: (state: State) => T): T {
  const store = useEngine()
  return useSyncExternalStore(store.subscribe, () => select(store.getState()))
}

export function useConnections(): Loaded<Connection[]> {
  return useEngineState((state) => state.connections)
}

export function useTransfers(): Loaded<Transfer[]> {
  return useEngineState((state) => state.transfers)
}

/** The folders of connections that this computer shows. */
export function useVolumes(): Loaded<Volume[]> {
  return useEngineState((state) => state.volumes)
}

/** What programs have saved in these folders and what is not at the servers yet. */
export function useChanges(): Loaded<Change[]> {
  return useEngineState((state) => state.changes)
}
