import { useEffect, useMemo, useSyncExternalStore } from 'react'
import { useEngine, useEngineState } from '../../engine/hooks'
import { PagedList, type PagesView } from '../../engine/pages'
import type { Transfer, TrashEntry, TrashTotals } from '../../engine/types'

/** `head` has the numbers of everything that matches, and not only of the rows that were read. */
export interface TrashView extends PagesView<TrashEntry, TrashTotals> {
  loadMore: () => void
  retry: () => void
}

/** The trash of a connection, or with null of all of them, page by page and always up to date. */
export function useTrash(connection: string | null): TrashView {
  const { client } = useEngine()
  const list = useMemo(
    () =>
      new PagedList<TrashEntry, TrashTotals>(
        [
          async (cursor, signal) => {
            const { entries, next, totals } = await client.trash({ connection, cursor }, signal)
            return { items: entries, next, head: totals }
          },
        ],
        newestFirst,
      ),
    [client, connection],
  )
  const view = useSyncExternalStore(list.subscribe, list.getView)

  // Every change of a transfer that does more than copying can put something in or take it out. This
  // effect is before the next one, so that the first reading is only one.
  const signs = useEngineState((state) => signsOf(state.transfers.data))
  // oxlint-disable-next-line react/exhaustive-effect-dependencies
  useEffect(() => list.touch(), [list, signs])
  useEffect(() => list.open(), [list])
  // Another tab or program can take entries off the list, and no transfer tells it. Whoever comes back to
  // this tab sees what there is by then.
  useEffect(() => {
    const look = () => {
      if (document.visibilityState === 'visible') list.touch()
    }
    document.addEventListener('visibilitychange', look)
    return () => document.removeEventListener('visibilitychange', look)
  }, [list])
  return { ...view, loadMore: list.loadMore, retry: list.retry }
}

/** As the engine has them. Something can be there twice if a page was read before it changed. */
function newestFirst(_: readonly TrashEntry[], fresh: readonly TrashEntry[]): TrashEntry[] {
  return [...new Map(fresh.map((entry) => [entry.id, entry])).values()]
}

function signsOf(transfers: readonly Transfer[] | null): string {
  return (transfers ?? [])
    .filter(({ operation }) => operation !== 'copy')
    .map(({ id, state, files, in_trash: inTrash }) => `${id} ${state} ${files.done} ${files.failed} ${inTrash}`)
    .join()
}
