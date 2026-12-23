import { useDeferredValue, useEffect, useEffectEvent, useMemo, useRef, useState } from 'react'
import { navigate, useQuery } from '../../app/router'
import type { Sort } from '../../components/VirtualList'
import { type FolderView, useFolder } from '../../engine/folder'
import { useConnections, useEngineState } from '../../engine/hooks'
import type { Connection, Location, Transfer } from '../../engine/types'
import { cameFrom, follow, isWithin, placeAt, placeText, readPlace, type Side, step, visit } from './place'
import { keyFor, nameOrder, type Row, sortRows, toRows, type Visible, visibleRows } from './rows'
import type { SavedPane } from './saved'

/** One of the two panes: where it is, what is in it, and what is selected. */
export interface PaneState {
  side: Side
  /** Null while nobody knows which connections there are. */
  place: Location | null
  connection: Connection | undefined
  /** The connection in words, also when it is not in the list. */
  server: string
  view: FolderView & { reload: () => void }
  /** What is visible, sorted. */
  list: Visible
  selected: ReadonlySet<string>
  select: (selected: ReadonlySet<string>) => void
  selectAll: () => void
  /** True while everything is selected and more of it is still being read. */
  growing: boolean
  /** Ends the selection, unless the user has gone to another folder meanwhile. */
  deselect: () => void
  /** The selected rows that are visible. Only these are copied, never something out of sight. */
  chosen: readonly Row[]
  sort: Sort
  setSort: (sort: Sort) => void
  showHidden: boolean
  setShowHidden: (show: boolean) => void
  filter: string
  setFilter: (text: string) => void
  /** The row that the list begins at: the folder that the user comes back from. */
  initialKey: string | undefined
  go: (place: Location) => void
  back: (() => void) | null
  forward: (() => void) | null
  saved: SavedPane
}

const compareNames = nameOrder(navigator.languages)
const nothing: ReadonlySet<string> = new Set()

export function usePane(side: Side, begin: SavedPane): PaneState {
  const query = useQuery('files')
  const { data: connections } = useConnections()
  const [trail, setTrail] = useState(begin.trail)
  const [sort, setSort] = useState(begin.sort)
  const [showHidden, setShowHidden] = useState(begin.showHidden)
  const [filter, setFilter] = useState(begin.filter)
  const [selection, setSelection] = useState({ place: '', keys: nothing, all: false })

  // The address says where the pane is. Without it, the pane is where it was before.
  const first = side === 'left' ? connections?.[0] : (connections?.find((each) => !each.built_in) ?? connections?.[0])
  const asked = readPlace(query.get(side)) ?? placeAt(trail) ?? (first ? { connection: first.id, path: '' } : null)
  const here = asked && placeText(asked)
  // The same object as long as it is the same place.
  const place = useMemo(() => readPlace(here), [here])
  if (place) {
    const next = follow(trail, place)
    if (placeAt(trail) !== placeAt(next)) setTrail(next)
  }

  const view = useFolder(place?.connection ?? null, place?.path ?? '')
  const entries = view.folder?.entries
  const rows = useMemo(() => toRows(entries ?? []), [entries])
  const sorted = useMemo(() => sortRows(rows, sort, compareNames), [rows, sort])
  // Another folder begins without a filter and without a selection.
  const text = filter.place === here ? filter.text : ''
  const wanted = useDeferredValue(text)
  const list = useMemo(() => visibleRows(sorted, wanted, showHidden), [sorted, wanted, showHidden])
  // "Select all" in a folder that is still being read means the rest of it too.
  const all = selection.place === here && selection.all
  const everything = useMemo(() => (all ? new Set(list.rows.map((row) => row.key)) : nothing), [all, list])
  const selected = all ? everything : selection.place === here ? selection.keys : nothing
  if (all && !view.partial) setSelection({ place: here, keys: everything, all: false })
  const chosen = useMemo(() => list.rows.filter((row) => selected.has(row.key)), [list, selected])

  useReloads(here, place, view)

  const go = (to: Location) => {
    setTrail((now) => visit(now, to))
    show(to)
  }
  const show = (to: Location) =>
    navigate('files', { left: query.get('left'), right: query.get('right'), [side]: placeText(to) })
  const along = (by: -1 | 1) => {
    const next = step(trail, by)
    const to = placeAt(next)
    if (next === trail || !to) return null
    return () => {
      setTrail(next)
      show(to)
    }
  }

  const select = (keys: ReadonlySet<string>) => setSelection({ place: here ?? '', keys, all: false })
  // What another filter shows was not there when everything was selected.
  const keepSelection = () => {
    if (all) select(everything)
  }

  const connection = connections?.find((each) => each.id === place?.connection)
  const server = connection?.label ?? (connections ? 'Unknown connection' : 'Connection')
  const child = cameFrom(trail)
  return {
    side,
    place,
    connection,
    server,
    view,
    list,
    selected,
    select,
    selectAll: () => setSelection({ place: here ?? '', keys: nothing, all: true }),
    growing: all && view.partial,
    deselect: () => setSelection((now) => (now.place === here ? { ...now, keys: nothing, all: false } : now)),
    chosen,
    sort,
    setSort,
    showHidden,
    setShowHidden: (next) => {
      keepSelection()
      setShowHidden(next)
    },
    filter: text,
    setFilter: (next) => {
      keepSelection()
      setFilter({ place: here ?? '', text: next })
    },
    initialKey: child === null ? undefined : keyFor({ kind: 'folder', path: child }),
    go,
    back: along(-1),
    forward: along(1),
    saved: { trail, sort, showHidden, filter: { place: here ?? '', text } },
  }
}

/** Reads the folder again when a transfer into it has ended, and when the engine is back. */
function useReloads(here: string | null, place: Location | null, { error, reload }: FolderView & { reload: () => void }) {
  const ended = useEngineState((state) => endedIn(place, state.transfers.data))
  const seen = useRef({ here, ended })
  useEffect(() => {
    const before = seen.current
    seen.current = { here, ended }
    if (before.here === here && before.ended !== null && before.ended !== ended) reload()
  }, [here, ended, reload])

  const online = useEngineState((state) => state.link.state === 'online')
  const readAgain = useEffectEvent(() => {
    if (error?.code === 'engine_unreachable') reload()
  })
  useEffect(() => {
    if (online) readAgain()
  }, [online])
}

/** The ended transfers that have brought files to a place or a folder above it, as one text. */
function endedIn(place: Location | null, transfers: readonly Transfer[] | null): string | null {
  if (!place || !transfers) return null
  return transfers
    .filter(
      ({ finished_at, target }) =>
        finished_at !== null && target.connection === place.connection && isWithin(target.path, place.path),
    )
    .map(({ id, finished_at }) => `${id} ${finished_at}`)
    .join()
}
