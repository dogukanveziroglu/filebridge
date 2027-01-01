import { createContext, type ReactNode, use, useEffect, useSyncExternalStore } from 'react'
import type { EngineStore, Loaded, State } from './store'
import type { Change, Connection, Edit, Edits, Job, Pause, Speed, Transfer, Volume } from './types'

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

/**
 * Reads the connections again when something uses one that is not known. Another program can add a connection and use it at
 * once, and there is no event for that.
 */
export function useNewConnections(used: readonly string[] = []): void {
  const { refresh } = useEngine()
  const { data: connections } = useConnections()
  const news = new Set(used)
  for (const { id } of connections ?? []) news.delete(id)
  const unknown = connections === null ? '' : [...news].toSorted().join(' ')
  // Only once for the same ones: the connection can have been deleted, too.
  useEffect(() => {
    if (unknown !== '') refresh()
  }, [unknown, refresh])
}

export function useTransfers(): Loaded<Transfer[]> {
  return useEngineState((state) => state.transfers)
}

/** The limits for the speed. */
export function useSpeed(): Loaded<Speed> {
  return useEngineState((state) => state.speed)
}

/** The pause for everything, or null as long as nobody knows. */
export function usePause(): Pause | null {
  return useEngineState((state) => state.pause.data)
}

/** The folders of connections that this computer shows. */
export function useVolumes(): Loaded<Volume[]> {
  return useEngineState((state) => state.volumes)
}

/** What programs have saved in these folders and what is not at the servers yet. */
export function useChanges(): Loaded<Change[]> {
  return useEngineState((state) => state.changes)
}

/** The files of servers that are open in programs. */
export function useEdits(): Loaded<Edit[]> {
  return useEngineState((state) => state.edits)
}

/** What is still on this computer from files that are not open any more. */
export function useLeftovers(): Omit<Edits, 'edits'> {
  const engine = useEngine()
  const leftovers = useEngineState((state) => state.leftovers)
  const isAny = leftovers.left.length + leftovers.strays.length > 0
  useEffect(() => {
    if (!isAny) return
    const look = () => engine.lookForLeftovers() // somebody can have tidied up there, and no event tells that
    window.addEventListener('focus', look)
    return () => window.removeEventListener('focus', look)
  }, [isAny, engine])
  return leftovers
}

/** The jobs that compare two folders, each with its newest run. */
export function useJobs(): Loaded<Job[]> {
  return useEngineState((state) => state.jobs)
}
