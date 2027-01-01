import { useEffect, useMemo, useSyncExternalStore } from 'react'
import { useEngine, useEngineState } from '../../engine/hooks'
import { workedText } from '../../engine/jobs'
import { PagedList, type PagesView } from '../../engine/pages'
import type { Transfer, TrashEntry, TrashTotals } from '../../engine/types'
import { cancelledInStore, isReplacing } from '../transfers/words'

/** The two lists of the trash: what somebody has deleted, and the old versions of files that a copy has replaced. */
export const tabs = ['deleted', 'replaced'] as const
export type Tab = (typeof tabs)[number]

/** The tab with a name from the address, which can be anything. */
export const tabNamed = (name: string | null): Tab => tabs.find((each) => each === name) ?? 'deleted'
export const otherTab = (tab: Tab): Tab => (tab === 'deleted' ? 'replaced' : 'deleted')

/** `head` has the numbers of everything that matches, and not only of the rows that were read. */
export interface TrashView extends PagesView<TrashEntry, TrashTotals> {
  /** How many entries each of the two lists has. Null means that nobody knows it yet. */
  counts: Record<Tab, number | null>
  loadMore: () => void
  /** Keeps a row in the list, however many new ones come above it. Null ends that. */
  hold: (id: string | null) => void
  retry: () => void
}

/**
 * One tab of the trash of a connection, or with null of all of them, page by page and always up to date. The
 * other one is only counted.
 */
export function useTrash(connection: string | null, tab: Tab): TrashView {
  const { client } = useEngine()
  const lists = useMemo(() => {
    const listOf = (replaced: boolean) =>
      new PagedList<TrashEntry, TrashTotals>(
        [
          async (cursor, signal) => {
            const { entries, next, totals } = await client.trash({ connection, replaced, cursor }, signal)
            return { items: entries, next, head: totals }
          },
        ],
        newestFirst,
      )
    return { deleted: listOf(false), replaced: listOf(true) }
  }, [client, connection])
  const views = {
    deleted: useSyncExternalStore(lists.deleted.subscribe, lists.deleted.getView),
    replaced: useSyncExternalStore(lists.replaced.subscribe, lists.replaced.getView),
  }

  // Every change of a transfer that does more than copying can put something in or take it out. These
  // effects are before the next ones, so that the first reading of a list is only one.
  const signs = {
    deleted: useEngineState((state) => signsOf(state.transfers.data, 'deleted')),
    replaced: useEngineState((state) => signsOf(state.transfers.data, 'replaced')),
    runs: useEngineState((state) => workedText(state.jobs.data ?? [])),
  }
  // oxlint-disable-next-line react/exhaustive-effect-dependencies
  useEffect(() => lists.deleted.touch(), [lists, signs.deleted, signs.runs])
  // oxlint-disable-next-line react/exhaustive-effect-dependencies
  useEffect(() => lists.replaced.touch(), [lists, signs.replaced, signs.runs])
  useEffect(() => lists.deleted.open(), [lists])
  useEffect(() => lists.replaced.open(), [lists])
  useEffect(() => {
    lists[otherTab(tab)].rest()
    lists[tab].use()
  }, [lists, tab])
  // Another tab of the browser or another program can take entries off the list, and no transfer tells it.
  // Whoever comes back to this one sees what there is by then.
  useEffect(() => {
    const look = () => {
      if (document.visibilityState === 'visible') for (const each of tabs) lists[each].touch()
    }
    document.addEventListener('visibilitychange', look)
    return () => document.removeEventListener('visibilitychange', look)
  }, [lists])
  return {
    ...views[tab],
    counts: { deleted: countOf(views.deleted.head), replaced: countOf(views.replaced.head) },
    loadMore: lists[tab].loadMore,
    hold: lists[tab].hold,
    retry: () => {
      for (const each of tabs) lists[each].retry()
    },
  }
}

const countOf = (totals: TrashTotals | null) => totals && totals.things + totals.left

/** As the engine has them. Something can be there twice if a page was read before it changed. */
function newestFirst(_: readonly TrashEntry[], fresh: readonly TrashEntry[]): TrashEntry[] {
  return [...new Map(fresh.map((entry) => [entry.id, entry])).values()]
}

/**
 * What changes when a transfer has put something into one of the lists or has taken it out. The engine looks at the
 * whole trash for each reading, and a copy that replaces files puts nothing among what was deleted.
 */
export function signsOf(transfers: readonly Transfer[] | null, tab: Tab): string {
  return (transfers ?? [])
    .filter((transfer) => transfer.operation !== 'copy' || (tab === 'replaced' && isReplacing(transfer)))
    .map((transfer) => {
      const { id, operation, state, files, in_trash: inTrash, originals } = transfer
      // The new files alone would make the list read itself again as long as the copy runs.
      const done = operation === 'copy' ? files.replaced : (originals?.done ?? files.done)
      // What a cancelled deletion has copied in an object store goes out of the trash again, and no number says so.
      return `${id} ${state} ${done} ${originals?.failed ?? files.failed} ${inTrash} ${state === 'cancelled' && cancelledInStore(transfer) !== null}`
    })
    .join()
}
