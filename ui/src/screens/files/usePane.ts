import { useDeferredValue, useEffect, useEffectEvent, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { navigate, useQuery, useScreen } from '../../app/router'
import type { Sort } from '../../components/VirtualList'
import { type Folder, type FolderView, hasGone, useFolder } from '../../engine/folder'
import { useConnections, useEngineState, useTransfers } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import { workedText } from '../../engine/jobs'
import { canChange, isBuilt, stepsBelow } from '../../engine/lens'
import type { Connection, Job, Location, Transfer } from '../../engine/types'
import { cancelledInStore, copiesFiles, isLeaving, unsettledOf } from '../transfers/words'
import { useFolderSizes } from './folderSizes'
import { useMoved } from './moved'
import { cameFrom, follow, parentOf, placeAt, placeText, readPlace, samePlace, type Side, startOf, step, type Trail, visit, without } from './place'
import { keyFor, type Leaving, leavingFrom, markLeaving, markSizes, nameOrder, type Row, sortRows, toRows, type Visible, visibleRows } from './rows'
import type { SavedPane } from './saved'
import { markTaken, type Search, useSearch } from './useSearch'

/** One of the two panes: where it is, what is in it, and what is selected. */
export interface PaneState {
  side: Side
  /** Null while nobody knows which connections there are. */
  place: Location | null
  connection: Connection | undefined
  /** The connection in words, also when it is not in the list. */
  server: string
  /** The folder itself, also while the list shows what a search has found below it. */
  view: FolderView & { reload: () => void }
  /** Things come into the folder while somebody looks at it, or have done so, and no row may move under the pointer. */
  fills: boolean
  /** The folder that the connection should show first, if it does not exist. Then the pane has the one where the connection begins. */
  lostStart: string | null
  /** What the list shows in place of the folder, or null. */
  search: Search | null
  /** Looks for a text in all folders below, and shows what it finds. */
  startSearch: (text: string) => void
  searchAgain: () => void
  stopSearch: () => void
  goOnSearching: () => void
  closeSearch: () => void
  /** The sizes of folders that the user wants to know, by path. */
  sizes: ReturnType<typeof useFolderSizes>
  /** The key of the list: another one for each folder and for each search. */
  listKey: string | null
  /** What is visible, sorted. */
  list: Visible
  selected: ReadonlySet<string>
  select: (selected: ReadonlySet<string>) => void
  selectAll: () => void
  /** True while everything is selected and more of it is still being read, or "search" if it is still being found. */
  growing: boolean | 'search'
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
  /** The text of the field. During a search it hides nothing. */
  filter: string
  setFilter: (text: string) => void
  /** The row that the list begins at: the folder that the user comes back from. */
  initialKey: string | undefined
  /** Somebody who comes back to the hits of a search finds the row there from which he has gone. */
  go: (place: Location, from?: Row) => void
  /** Opens a folder only while something is dragged. The back button of the browser does not lead through it. */
  peek: (place: Location, from?: Row) => void
  /** The end of a drag that has opened this folder: the pane stays here, or goes back to a trail. Then the caller changes the address too. */
  settle: (back?: Trail) => void
  /** Goes to the folder of a hit, and selects it there. */
  goToFolderOf: (row: Row) => void
  back: (() => void) | null
  forward: (() => void) | null
  /** Goes to the folder that the pane has shown before this one. After "Back", that is the one ahead. */
  leave: (() => void) | null
  saved: SavedPane
}

const compareNames = nameOrder(navigator.languages)
const nothing: ReadonlySet<string> = new Set()
const nobody = { place: '', key: '' }
/** What is foreign in an encrypted folder can be looked at, and nothing else. */
const isOurs = ({ problem }: Row) => problem !== 'foreign'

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
  // Where the last window was, also before a restart of the engine. A connection of that time can be gone.
  const last = useEngineState((state) => state.shown)
  const kept = last?.[side] ?? null
  const isKept = kept !== null && (connections?.some((each) => each.id === kept.connection && !isOnlyAWay(each)) ?? false)
  const beginning = last === undefined ? null : isKept ? kept : first ? startOf(first) : null
  const asked = readPlace(query.get(side)) ?? placeAt(trail) ?? beginning
  const here = asked && placeText(asked)
  // The same object as long as it is the same place.
  const place = useMemo(() => readPlace(here), [here])
  if (place) {
    const next = follow(trail, place)
    if (placeAt(trail) !== placeAt(next)) setTrail(next)
  }

  /** The place of the last window as long as this one has gone nowhere else. */
  const [begun, setBegun] = useState<string | null>(null)
  /** The next step to a folder that is still there. */
  const [climb, setClimb] = useState<{ from: string; to: string } | null>(null)
  if (isKept && asked === kept && begun !== here) setBegun(here)

  const [moves, setMoves] = useState(0)
  /** The first folder of the connection, if it does not exist. */
  const [lost, setLost] = useState<(Location & { unlisted?: true }) | null>(null)
  const [expected, setExpected] = useState(nobody)
  const [arrived, setArrived] = useState<{ key: string; place: string }>()
  useMoved([place, readPlace(selection.place), readPlace(expected.place)].map((each) => each?.connection), () => {
    setMoves(moves + 1)
    setSelection({ place: '', keys: nothing, all: false })
    setLost(null)
    setExpected(nobody)
    setArrived(undefined)
  })

  // A vault that somebody locks or unlocks shows nothing of what was there before.
  const isLocked = place !== null && stepsBelow(place, connections ?? []).some(({ connection: id }) => connections?.find((each) => each.id === id)?.vault?.locked)
  const view = useFolder(place?.connection ?? null, place?.path ?? '', isLocked ? -1 - moves : moves)
  const searching = useSearch(place)
  const { search } = searching
  const listKey = search?.key ?? here
  const sizes = useFolderSizes(listKey && `${moves} ${listKey}`, search ? null : view.folder, view.partial, searching.isLook)
  const entries = search?.hits ?? view.folder?.entries
  const rows = useMemo(() => toRows(entries ?? []), [entries])
  const counted = sort.column === 'size' ? sizes.counted : undefined
  const sorted = useMemo(() => sortRows(rows, sort, compareNames, counted), [rows, sort, counted])
  // Another folder begins without a filter and without a selection.
  const text = filter.place === here ? filter.text : ''
  const wanted = useDeferredValue(search ? '' : text)
  const leaving = useLeaving(place, view.folder, view.error !== null)
  const isSearch = search !== null
  const connection = connections?.find((each) => each.id === place?.connection)
  const fills = useFilling(place, connection?.counts ?? false, view, connections, isSearch)
  const isArriving = useEngineState((state) => arriving(place, connection?.counts ?? false, state.transfers.data, connections).length > 0)
  // The last list from before the end still has what was being copied, until the next one is there.
  const [halfway, setHalfway] = useState<typeof view.folder>(null)
  if (isArriving && halfway !== view.folder) setHalfway(view.folder)
  const isFilling = isArriving || (halfway !== null && halfway === view.folder)
  const visible = useMemo(() => visibleRows(sorted, wanted, showHidden, isFilling), [sorted, wanted, showHidden, isFilling])
  const takenAway = searching.taken
  const marked = useMemo(
    () => (isSearch ? markTaken(visible.rows, takenAway) : markLeaving(visible.rows, leaving)),
    [visible, isSearch, takenAway, leaving],
  )
  const list = useMemo(() => ({ ...visible, rows: markSizes(marked, sizes.all) }), [visible, marked, sizes.all])
  // "Select all" in a folder that is still being read means the rest of it too.
  const all = selection.place === listKey && selection.all
  const everything = useMemo(() => (all ? new Set(list.rows.filter(isOurs).map((row) => row.key)) : nothing), [all, list])
  const selected = all ? everything : selection.place === listKey ? selection.keys : nothing
  const isGrowing = all && (search ? search.end === null && 'search' : view.partial)
  if (all && !isGrowing) setSelection({ place: selection.place, keys: everything, all: false })
  const chosen = useMemo(
    () => list.rows.filter(({ key, leaving: gone }) => gone === undefined && selected.has(key)),
    [list, selected],
  )

  if (expected.key !== '' && expected.place === listKey && list.rows.some(({ key }) => key === expected.key)) {
    setExpected(nobody)
    setArrived(expected)
    setSelection({ place: expected.place, keys: new Set([expected.key]), all: false })
  }

  // The hits stay as long as somebody looks at them. The folder itself is only the way back then.
  const isLost = !isSearch && place !== null && place.path !== '' && place.path === connection?.start && view.error !== null && hasGone(view.error)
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
  // The folder of the last window can be gone by now. Then the one above it is the closest.
  const isBeginning = here !== null && (here === begun || here === climb?.to)
  if (isBeginning && !isSearch && !isLost && place && place.path !== '' && view.error && hasGone(view.error) && climb?.from !== here) {
    setClimb({ from: here, to: placeText({ ...place, path: parentOf(place.path) }) })
  }
  const goAbove = useEffectEvent((to: string) => {
    const present = Object.fromEntries(new URLSearchParams(window.location.search)) // as in leaveLost
    navigate('files', { ...present, [side]: to }, { replace: true })
  })
  useEffect(() => {
    if (climb) goAbove(climb.to)
  }, [climb])
  const left = readPlace(climb?.from ?? null)
  if (left && place && here === climb?.to && trail.places.some((each) => samePlace(each, left))) setTrail(without(trail, left, place))
  const isAtBeginning = lost !== null && place !== null && samePlace(place, { ...lost, path: '' })
  if (isAtBeginning && trail.places.some((each) => samePlace(each, lost))) setTrail(without(trail, lost, place))
  // It can come back, for example because the user makes it. A server that lists it but does not open it has it no more than before.
  const own = view.folder?.entries // and not what a search has found
  const isListed = isAtBeginning && own?.some(({ kind, path }) => kind === 'folder' && path === lost.path) === true
  if (isAtBeginning && own && !view.partial && !isListed && !lost.unlisted) setLost({ ...lost, unlisted: true })
  const isBack = lost !== null && (samePlace(place, lost) ? own !== undefined && view.error === null : isListed && lost.unlisted)
  if (lost !== null && (isBack || (!isAtBeginning && !samePlace(place, lost)))) setLost(null)

  useReloads(here, place, connection?.counts ?? false, view, connections)

  const go = (to: Location, from?: Row, options?: { replace: boolean }) => {
    searching.leave(to, from?.key, options?.replace)
    setArrived(undefined)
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
    const foreign = new Set(list.rows.filter((row) => !isOurs(row)).map((row) => row.key))
    setSelection({ place: listKey ?? '', keys: foreign.size === 0 ? keys : new Set([...keys].filter((key) => !foreign.has(key))), all: everyRow })
  }
  // What another filter shows was not there when everything was selected.
  const keepSelection = () => {
    if (all) select(everything)
  }

  // The field belongs to the search then, and the folder is whole again after it.
  const startSearch = (what: string, hidden = showHidden) => {
    searching.begin(what, hidden)
    setFilter({ place: '', text: '' })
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
    fills,
    // The user can have chosen another one meanwhile.
    lostStart: isAtBeginning && connection?.start === lost.path ? lost.path : null,
    search,
    startSearch: (what) => startSearch(what),
    searchAgain: () => search && startSearch(search.text),
    stopSearch: searching.stop,
    goOnSearching: searching.goOn,
    closeSearch: searching.close,
    sizes,
    listKey,
    list,
    selected,
    select: (keys) => select(keys),
    selectAll: () => select(nothing, true),
    growing: isGrowing,
    deselect: (from, taken) => {
      const gone = new Set(taken.map(({ key }) => key))
      const at = [placeText(from), searching.keyAt(from)]
      setSelection((now) => (at.includes(now.place) ? { ...now, keys: new Set([...now.keys].filter((key) => !gone.has(key))) } : now))
    },
    chosen,
    leaving,
    expect: () => {
      const wish = { place: listKey ?? '', key: '' }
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
      if (search && search.hidden !== next) startSearch(search.text, next)
    },
    filter: search?.typed ?? text,
    setFilter: (next) => {
      if (search) {
        searching.type(next)
        return
      }
      keepSelection()
      setFilter({ place: here ?? '', text: next })
    },
    // What has arrived in the moment in which the list appears is there from its start.
    initialKey: search ? search.left : arrived && arrived.place === here ? arrived.key : child === null ? undefined : keyFor({ kind: 'folder', path: child }),
    go: (to, from) => go(to, from),
    peek: (to, from) => go(to, from, { replace: true }),
    settle: (back) => {
      searching.settle(back !== undefined)
      if (back) setTrail(back)
      else sizes.settle()
    },
    goToFolderOf: (row) => {
      if (!place) return
      const folder = { ...place, path: parentOf(row.entry.path) }
      go(folder, row)
      setExpected({ place: placeText(folder), key: keyFor(row.entry) })
    },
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
  const { data: connections } = useConnections()
  const now = useMemo(() => leavingFrom(place, data, connections), [place, data, connections])
  const [last, setLast] = useState({ folder, leaving: none })
  const same = last.folder === folder
  const missing = same && [...now].some(([path, word]) => last.leaving.get(path) !== word)
  const leaving = !same ? now : missing ? new Map([...last.leaving, ...now]) : last.leaving
  if (!same || missing) setLast({ folder, leaving })
  return isOld ? now : leaving
}

/** Reads the folder again when a transfer or a run of a job has ended that changes it, and when the engine is back. */
function useReloads(here: string | null, place: Location | null, isInStore: boolean, { error, reload }: FolderView & { reload: () => void }, connections: readonly Connection[] | null) {
  const ended = useEngineState((state) => endedIn(place, isInStore, state.transfers.data, connections))
  const open = useEngineState((state) => openIn(place, isInStore, state.transfers.data, connections))
  const worked = useEngineState((state) => workedIn(place, state.jobs.data, connections))
  const seen = useRef({ here, isInStore, ended, open, worked })
  useEffect(() => {
    const before = seen.current
    seen.current = { here, isInStore, ended, open, worked }
    // What kind of connection it is can be known only after a moment.
    if (before.here !== here || before.isInStore !== isInStore || before.ended === null) return
    // One that is not in the list any more has ended too, only that nobody here has seen it.
    const still = new Set(open.split(','))
    const isGone = before.open.split(',').some((id) => id !== '' && !still.has(id))
    if (before.ended !== ended || isGone || (before.worked !== null && worked !== '' && before.worked !== worked)) reload()
  }, [here, isInStore, ended, open, worked, reload])

  const online = useEngineState((state) => state.link.state === 'online')
  const readAgain = useEffectEvent(() => {
    if (error?.code === 'engine_unreachable') reload()
  })
  useEffect(() => {
    if (online) readAgain()
  }, [online])
}

/** How long the list of a folder is left alone while things come into it, in milliseconds. In an object store, each look costs requests. */
const pauses = { usual: 3000, inStore: 30_000 }
/** And at least so many times as long as the last look has taken, for slow servers and very large folders. */
const pauseFor = 5

/**
 * Looks into the folder now and then while a transfer brings something there, as long as somebody looks at the page. The end of the transfer
 * reads it once more, see `useReloads`. Returns whether that is so, or was so since the folder was opened.
 */
function useFilling(
  place: Location | null,
  isInStore: boolean,
  { loading, reading, look }: ReturnType<typeof useFolder>,
  connections: readonly Connection[] | null,
  isSearch: boolean,
): boolean {
  const arrived = useEngineState((state) => arrivedIn(place, isInStore, state.transfers.data, connections))
  const isSeen = useIsSeen() && !isSearch
  const known = useRef(arrived) // what had come by the last look
  const [filled, setFilled] = useState<Location | null>(null)
  if (arrived !== '' && filled !== place) setFilled(place)
  useEffect(() => {
    if (!isSeen || loading || reading === null || arrived === '' || arrived === known.current) return
    const pause = Math.max(isInStore ? pauses.inStore : pauses.usual, pauseFor * reading.took)
    const timer = setTimeout(() => {
      known.current = arrived
      look()
    }, reading.ended + pause - performance.now())
    return () => clearTimeout(timer)
  }, [arrived, isInStore, isSeen, loading, look, reading])
  return place !== null && filled === place
}

/** How many files each transfer has brought into a place or a folder below which it is, as one text. Without any, it is empty. */
function arrivedIn(place: Location | null, isInStore: boolean, transfers: readonly Transfer[] | null, connections: readonly Connection[] | null): string {
  return arriving(place, isInStore, transfers, connections)
    .filter(({ state, files }) => state === 'active' && files.done > 0)
    .map(({ id, files }) => `${id} ${files.done}`)
    .join()
}

/** The transfers that are bringing files into a place, or into a folder below which it is. */
function arriving(place: Location | null, isInStore: boolean, transfers: readonly Transfer[] | null, connections: readonly Connection[] | null): readonly Transfer[] {
  if (!place) return []
  const all = connections?.some(isBuilt) ? connections : []
  return changing(place, isInStore, transfers, connections).filter(
    (transfer) => (transfer.state === 'active' || transfer.state === 'waiting') && transfer.target !== null && copiesFiles(transfer) && canChange(transfer.target, place, all),
  )
}

/** Whether somebody can see the files: neither another screen nor another tab is in front of them. */
function useIsSeen(): boolean {
  const isHidden = useSyncExternalStore(
    (listener) => {
      document.addEventListener('visibilitychange', listener)
      return () => document.removeEventListener('visibilitychange', listener)
    },
    () => document.visibilityState === 'hidden',
  )
  return useScreen() === 'files' && !isHidden
}

/**
 * The transfers that change a place or a folder above it, also through another connection that is built on the same server. A
 * restore can also make a folder below it again, and in an object store a folder below it goes with the last thing in it. That can
 * also be in the trash, and an erase names no folders.
 */
function changing(place: Location | null, isInStore: boolean, transfers: readonly Transfer[] | null, connections: readonly Connection[] | null): readonly Transfer[] {
  if (!place) return []
  // Only these can show the folder of another one, and there is news of a transfer several times in a second.
  const all = connections?.some(isBuilt) ? connections : []
  const isAnywhere = (changed: Location) => canChange(changed, place, all) || canChange(place, changed, all)
  return (transfers ?? []).filter(
    ({ folders, operation, sources }) =>
      (isInStore && operation === 'erase' && sources.some(({ connection }) => isAnywhere({ connection, path: '' }))) ||
      folders.some((folder) => (operation === 'restore' || isInStore ? isAnywhere(folder) : canChange(folder, place, all))),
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
function endedIn(place: Location | null, isInStore: boolean, transfers: readonly Transfer[] | null, connections: readonly Connection[] | null): string | null {
  if (!place || !transfers) return null
  return changing(place, isInStore, transfers, connections)
    .filter((transfer) => transfer.finished_at !== null || (transfer.state !== 'active' && hasTaken(transfer)))
    .map((transfer) => {
      const { id, finished_at, files, originals } = transfer
      return `${id} ${finished_at} ${files.done} ${(originals?.done ?? 0) + (originals?.failed ?? 0)} ${cancelledInStore(transfer)}`
    })
    .join()
}

/** The runs of jobs that have changed something there, and have ended or were paused after that. No list has the transfers that they are made of. */
function workedIn(place: Location | null, jobs: readonly Job[] | null, connections: readonly Connection[] | null): string | null {
  if (!place || !jobs) return null
  const all = connections?.some(isBuilt) ? connections : []
  return workedText(jobs.filter(({ b }) => canChange(b, place, all)))
}

/** The ids of those that have not ended. */
function openIn(place: Location | null, isInStore: boolean, transfers: readonly Transfer[] | null, connections: readonly Connection[] | null): string {
  return changing(place, isInStore, transfers, connections)
    .filter(({ finished_at }) => finished_at === null)
    .map(({ id }) => id)
    .join()
}
