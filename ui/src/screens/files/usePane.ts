import { useDeferredValue, useEffect, useEffectEvent, useMemo, useRef, useState } from 'react'
import { navigate, useQuery } from '../../app/router'
import type { Sort } from '../../components/VirtualList'
import { type Folder, type FolderView, hasGone, useFolder } from '../../engine/folder'
import { useConnections, useEngineState, useTransfers } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import type { Connection, Location, Transfer } from '../../engine/types'
import { isWithin } from '../../lib/paths'
import { cancelledInStore, copiesFiles, isLeaving, unsettledOf } from '../transfers/words'
import { useMoved } from './moved'
import { cameFrom, follow, placeAt, placeText, readPlace, samePlace, type Side, startOf, step, type Trail, visit, without } from './place'
import { keyFor, type Leaving, leavingFrom, markLeaving, nameOrder, type Row, sortRows, toRows, type Visible, visibleRows } from './rows'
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
  /** The folder that the connection should show first, if it does not exist. Then the pane has the one where the connection begins. */
  lostStart: string | null
  /** What is visible, sorted. */
  list: Visible
  selected: ReadonlySet<string>
  select: (selected: ReadonlySet<string>) => void
  selectAll: () => void
  /** True while everything is selected and more of it is still being read. */
  growing: boolean
  /**
   * Takes these rows of a folder out of its selection, also if the pane has another one open by then. What the user has
   * selected since stays.
   */
  deselect: (from: Location, rows: readonly Row[]) => void
  /**
   * The selected rows that are visible and stay. Only these are copied, moved or deleted, never
   * something out of sight, and nothing that is on its way already.
   */
  chosen: readonly Row[]
  /** The paths that a transfer takes away from here, until the folder has been read again. */
  leaving: Leaving
  /**
   * For something that will have a new row here. Call the result with its key when it is done. The row is
   * selected as soon as it is there, unless the user has selected something since `expect`.
   */
  expect: () => (key: string) => void
  /** The row that has appeared like this. */
  arrived: { key: string } | undefined
  sort: Sort
  setSort: (sort: Sort) => void
  showHidden: boolean
  setShowHidden: (show: boolean) => void
  filter: string
  setFilter: (text: string) => void
  /** The row that the list begins at: the folder that the user comes back from. */
  initialKey: string | undefined
  go: (place: Location) => void
  /** Opens a folder only while something is dragged. The back button of the browser does not lead through it. */
  peek: (place: Location) => void
  /** Goes back to where the pane was with this trail. The caller changes the address too. */
  setTrail: (trail: Trail) => void
  back: (() => void) | null
  forward: (() => void) | null
  /** Goes to the folder that the pane has shown before this one. After "Back", that is the one ahead. */
  leave: (() => void) | null
  saved: SavedPane
}

const compareNames = nameOrder(navigator.languages)
const nothing: ReadonlySet<string> = new Set()
const nobody = { place: '', key: '' }

export function usePane(side: Side, begin: SavedPane): PaneState {
  const query = useQuery('files')
  const { data: connections } = useConnections()
  const [trail, setTrail] = useState(begin.trail)
  const [sort, setSort] = useState(begin.sort)
  const [showHidden, setShowHidden] = useState(begin.showHidden)
  const [filter, setFilter] = useState(begin.filter)
  const [selection, setSelection] = useState({ place: '', keys: nothing, all: false })

  // The address says where the pane is. Without it, the pane is where it was before.
  const first = side === 'left' ? connections?.[0] : (connections?.find((each) => !each.built_in && !isOnlyAWay(each)) ?? connections?.[0])
  const asked = readPlace(query.get(side)) ?? placeAt(trail) ?? (first ? startOf(first) : null)
  const here = asked && placeText(asked)
  // The same object as long as it is the same place.
  const place = useMemo(() => readPlace(here), [here])
  if (place) {
    const next = follow(trail, place)
    if (placeAt(trail) !== placeAt(next)) setTrail(next)
  }

  const [moves, setMoves] = useState(0)
  useMoved([place?.connection, readPlace(selection.place)?.connection], () => {
    setMoves(moves + 1)
    setSelection({ place: '', keys: nothing, all: false })
  })

  const view = useFolder(place?.connection ?? null, place?.path ?? '', moves)
  const entries = view.folder?.entries
  const rows = useMemo(() => toRows(entries ?? []), [entries])
  const sorted = useMemo(() => sortRows(rows, sort, compareNames), [rows, sort])
  // Another folder begins without a filter and without a selection.
  const text = filter.place === here ? filter.text : ''
  const wanted = useDeferredValue(text)
  const leaving = useLeaving(place, view.folder, view.error !== null)
  const visible = useMemo(() => visibleRows(sorted, wanted, showHidden), [sorted, wanted, showHidden])
  const list = useMemo(() => ({ ...visible, rows: markLeaving(visible.rows, leaving) }), [visible, leaving])
  // "Select all" in a folder that is still being read means the rest of it too.
  const all = selection.place === here && selection.all
  const everything = useMemo(() => (all ? new Set(list.rows.map((row) => row.key)) : nothing), [all, list])
  const selected = all ? everything : selection.place === here ? selection.keys : nothing
  if (all && !view.partial) setSelection({ place: here, keys: everything, all: false })
  const chosen = useMemo(
    () => list.rows.filter(({ key, leaving: gone }) => gone === undefined && selected.has(key)),
    [list, selected],
  )

  const [expected, setExpected] = useState(nobody)
  const [arrived, setArrived] = useState<{ key: string }>()
  if (expected.key !== '' && expected.place === here && list.rows.some(({ key }) => key === expected.key)) {
    setExpected(nobody)
    setArrived({ key: expected.key })
    setSelection({ place: here, keys: new Set([expected.key]), all: false })
  }

  const connection = connections?.find((each) => each.id === place?.connection)
  const isLost = place !== null && place.path !== '' && place.path === connection?.start && view.error !== null && hasGone(view.error)
  const [lost, setLost] = useState<(Location & { unlisted?: true }) | null>(null)
  if (isLost && !samePlace(lost, place)) setLost(place)
  const leaveLost = useEffectEvent(() => {
    if (!place) return
    // The other pane can have gone on in the same moment.
    const present = Object.fromEntries(new URLSearchParams(window.location.search))
    navigate('files', { ...present, [side]: placeText({ ...place, path: '' }) }, { replace: true })
  })
  useEffect(() => {
    if (isLost) leaveLost()
  }, [isLost])
  const isAtBeginning = lost !== null && place !== null && samePlace(place, { ...lost, path: '' })
  if (isAtBeginning && trail.places.some((each) => samePlace(each, lost))) setTrail(without(trail, lost, place))
  // It can come back, for example because the user makes it. A server that lists it but does not open it has it no more than before.
  const isListed = isAtBeginning && entries?.some(({ kind, path }) => kind === 'folder' && path === lost.path) === true
  if (isAtBeginning && entries && !view.partial && !isListed && !lost.unlisted) setLost({ ...lost, unlisted: true })
  const isBack = lost !== null && (samePlace(place, lost) ? entries !== undefined && view.error === null : isListed && lost.unlisted)
  if (lost !== null && (isBack || (!isAtBeginning && !samePlace(place, lost)))) setLost(null)

  useReloads(here, place, connection?.counts ?? false, view)

  const go = (to: Location, options?: { replace: boolean }) => {
    setTrail((now) => visit(now, to))
    show(to, options)
  }
  const show = (to: Location, options?: { replace: boolean }) =>
    navigate('files', { left: query.get('left'), right: query.get('right'), [side]: placeText(to) }, options)
  const along = (by: -1 | 1) => {
    const next = step(trail, by)
    const to = placeAt(next)
    if (next === trail || !to) return null
    return () => {
      setTrail(next)
      show(to)
    }
  }

  const select = (keys: ReadonlySet<string>, everyRow = false) => {
    setExpected(nobody)
    setSelection({ place: here ?? '', keys, all: everyRow })
  }
  // What another filter shows was not there when everything was selected.
  const keepSelection = () => {
    if (all) select(everything)
  }

  const server = connection?.label ?? (connections ? 'Unknown connection' : 'Connection')
  const child = cameFrom(trail)
  const before = ([-1, 1] as const).find((by) => samePlace(placeAt(step(trail, by)), trail.from))
  return {
    side,
    place,
    connection,
    server,
    view,
    // The user can have chosen another one meanwhile.
    lostStart: isAtBeginning && connection?.start === lost.path ? lost.path : null,
    list,
    selected,
    select: (keys) => select(keys),
    selectAll: () => select(nothing, true),
    growing: all && view.partial,
    deselect: (from, taken) => {
      const gone = new Set(taken.map(({ key }) => key))
      setSelection((now) => (now.place === placeText(from) ? { ...now, keys: new Set([...now.keys].filter((key) => !gone.has(key))) } : now))
    },
    chosen,
    leaving,
    expect: () => {
      const wish = { place: here ?? '', key: '' }
      setExpected(wish)
      return (key) => setExpected((now) => (now === wish ? { ...wish, key } : now))
    },
    arrived,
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
    go: (to) => go(to),
    peek: (to) => go(to, { replace: true }),
    setTrail,
    back: along(-1),
    forward: along(1),
    leave: along(before ?? -1),
    saved: { trail, sort, showHidden, filter: { place: here ?? '', text } },
  }
}

const none: Leaving = new Map()

/**
 * What transfers take away from a folder. When they have ended, the list on the screen is still the
 * old one for a moment, so its rows stay marked until the folder has been read again. If it `isOld`
 * because that has failed, nobody knows what is there.
 */
function useLeaving(place: Location | null, folder: Folder | null, isOld: boolean): Leaving {
  const { data } = useTransfers()
  const now = useMemo(() => leavingFrom(place, data), [place, data])
  const [last, setLast] = useState({ folder, leaving: none })
  const same = last.folder === folder
  const missing = same && [...now].some(([path, word]) => last.leaving.get(path) !== word)
  const leaving = !same ? now : missing ? new Map([...last.leaving, ...now]) : last.leaving
  if (!same || missing) setLast({ folder, leaving })
  return isOld ? now : leaving
}

/** Reads the folder again when a transfer has ended that changes it, and when the engine is back. */
function useReloads(here: string | null, place: Location | null, isInStore: boolean, { error, reload }: FolderView & { reload: () => void }) {
  const ended = useEngineState((state) => endedIn(place, isInStore, state.transfers.data))
  const open = useEngineState((state) => openIn(place, isInStore, state.transfers.data))
  const seen = useRef({ here, isInStore, ended, open })
  useEffect(() => {
    const before = seen.current
    seen.current = { here, isInStore, ended, open }
    // What kind of connection it is can be known only after a moment.
    if (before.here !== here || before.isInStore !== isInStore || before.ended === null) return
    // One that is not in the list any more has ended too, only that nobody here has seen it.
    const still = new Set(open.split(','))
    const isGone = before.open.split(',').some((id) => id !== '' && !still.has(id))
    if (before.ended !== ended || isGone) reload()
  }, [here, isInStore, ended, open, reload])

  const online = useEngineState((state) => state.link.state === 'online')
  const readAgain = useEffectEvent(() => {
    if (error?.code === 'engine_unreachable') reload()
  })
  useEffect(() => {
    if (online) readAgain()
  }, [online])
}

/**
 * The transfers that change a place or a folder above it. A restore can also make a folder below it again, and in an
 * object store a folder below it goes with the last thing in it. That can also be in the trash, and an erase names no folders.
 */
function changing(place: Location | null, isInStore: boolean, transfers: readonly Transfer[] | null): readonly Transfer[] {
  if (!place) return []
  return (transfers ?? []).filter(
    ({ folders, operation, sources }) =>
      (isInStore && operation === 'erase' && sources.some(({ connection }) => connection === place.connection)) ||
      folders.some(
        ({ connection, path }) =>
          connection === place.connection &&
          (isWithin(path, place.path) || ((operation === 'restore' || isInStore) && isWithin(place.path, path))),
      ),
  )
}

/** Whether something has left its place already, or can have left it. */
const hasTaken = (transfer: Transfer) =>
  transfer.in_trash > 0 || isLeaving(transfer) || unsettledOf(transfer) !== null || (['move', 'erase'].includes(transfer.operation) && !copiesFiles(transfer) && transfer.files.done > 0)

/**
 * Those that have ended, as one text. A step can still be finished after its transfer was cancelled. One that is paused or
 * waits, perhaps for days, is like that too if it has taken something away. In an object store, the copies of a cancelled
 * one go again, and no number says so.
 */
function endedIn(place: Location | null, isInStore: boolean, transfers: readonly Transfer[] | null): string | null {
  if (!place || !transfers) return null
  return changing(place, isInStore, transfers)
    .filter((transfer) => transfer.finished_at !== null || (transfer.state !== 'active' && hasTaken(transfer)))
    .map((transfer) => {
      const { id, finished_at, files, originals } = transfer
      return `${id} ${finished_at} ${files.done} ${(originals?.done ?? 0) + (originals?.failed ?? 0)} ${cancelledInStore(transfer)}`
    })
    .join()
}

/** The ids of those that have not ended. */
function openIn(place: Location | null, isInStore: boolean, transfers: readonly Transfer[] | null): string {
  return changing(place, isInStore, transfers)
    .filter(({ finished_at }) => finished_at === null)
    .map(({ id }) => id)
    .join()
}
