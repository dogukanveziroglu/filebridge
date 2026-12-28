import { type Dispatch, type SetStateAction, useDeferredValue, useMemo, useState } from 'react'
import type { Connection } from '../../engine/types'
import { readSetting, writeSetting } from '../../lib/storage'
import { arrange, type Filter, groupKey, groupsOf, noFilter, type Order, orders, withBuilt } from './order'

/** So many rows are drawn at first, and with each click on the button below them. A thousand rows would make every key slow. */
export const step = 200

export interface List {
  /** The rows to show, in their order. */
  rows: readonly Connection[]
  /** The ids of those that stand below the one that has their files. */
  below: ReadonlySet<string>
  /** How many the filter leaves, also those that are not drawn yet. */
  found: number
  showMore: () => void
  filter: Filter
  setFilter: Dispatch<SetStateAction<Filter>>
  /** All groups that there are. */
  groups: readonly string[]
  order: Order
  setOrder: (order: Order) => void
  short: boolean
  setShort: (short: boolean) => void
}

/**
 * What the list of connections shows, and in which order. The browser keeps the order and the short rows, as it keeps the
 * colours, and forgets what was typed. `arrived` is the row that the user is taken to, so it must be there.
 */
export function useList(
  all: readonly Connection[] | null,
  { nameOf, fresh, arrived }: { nameOf: (type: string) => string; fresh: ReadonlySet<string> | undefined; arrived: string | null },
): List {
  const [order, setOrder] = useState(() => orders.find((each) => each === readSetting('connections.order')) ?? 'name')
  const [short, setShort] = useState(() => readSetting('connections.short') === 'true')
  const [chosen, setFilter] = useState(noFilter)
  const [most, setMost] = useState(step)

  const groups = useMemo(() => groupsOf((all ?? []).flatMap((each) => each.groups)), [all])
  // A group is gone with the last connection that leaves it, and then it hides nothing. Its name can also be written in another way.
  const group = groups.find((name) => groupKey(name) === groupKey(chosen.group)) ?? ''
  const text = useDeferredValue(chosen.text)
  const { rows: found, below } = useMemo(() => withBuilt(arrange(all ?? [], { order, filter: { text, group }, fresh, nameOf })), [all, order, text, group, fresh, nameOf])

  if (arrived !== null) {
    const at = found.findIndex(({ id }) => id === arrived)
    if (at >= most) setMost(at + 1)
    const isHidden = at < 0 && all?.some(({ id }) => id === arrived)
    if (isHidden && (chosen.text !== '' || group !== '')) setFilter(noFilter)
  }
  return {
    rows: found.slice(0, most),
    below,
    found: found.length,
    showMore: () => setMost(most + step),
    filter: { text: chosen.text, group },
    setFilter,
    groups,
    order,
    setOrder: (next) => {
      setOrder(next)
      writeSetting('connections.order', next)
    },
    short,
    setShort: (next) => {
      setShort(next)
      writeSetting('connections.short', String(next))
    },
  }
}
