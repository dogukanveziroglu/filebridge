import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import { pathsIn, shareAServer } from '../../engine/lens'
import type { Connection, Location, Transfer } from '../../engine/types'
import { type Followed, WalkFollower } from '../../engine/walks'
import { isWithin } from '../../lib/paths'
import { doingOf, failedOf, unsettledOf } from '../transfers/words'
import { useMoved } from './moved'
import { nameOf, pathIn, placeText, readPlace, stepsTo } from './place'
import type { Row } from './rows'

/** A search in all folders below that of a pane. It stands in the place of the list until somebody goes back to the folder. */
export interface Search extends Followed {
  /** Another one for each search. */
  key: string
  text: string
  /** What stands in the field, which can be the text of the next search. */
  typed: string
  /** Whether hidden entries are looked for too. */
  hidden: boolean
  /** The row that the user has left the hits with. */
  left: string | undefined
}

interface Held extends Pick<Search, 'key' | 'text' | 'typed' | 'hidden' | 'left'> {
  /** Empty if its connection leads somewhere else by now: then nobody can come back to the hits. */
  place: string
  follower: WalkFollower
  /** The transfers that had ended before, see endOf. What they have taken away, the search does not find. Null if nobody knew them yet. */
  over: ReadonlySet<string> | null
}

/** Tells the ends of a transfer apart. It has another one after "Try again". */
const endOf = ({ id, finished_at: end }: Transfer) => `${id} ${end}`
const endsOf = (transfers: readonly Transfer[]) => new Set(transfers.filter(({ finished_at: end }) => end !== null).map(endOf))

/** What was taken away, by path. Undefined stands for what is there again although something above it is not. */
type Taken = ReadonlyMap<string, string | undefined>

const nothing: Followed = { walk: null, hits: [], end: null, error: null, isAnswered: false }
let count = 0

/**
 * The search of a pane. It goes on while another screen is open, and stops as soon as the pane shows another folder. Then the
 * hits are still there for whoever comes back with the button for that. A folder that only a drag has opened does not stop it.
 */
export function useSearch(place: Location | null) {
  const engine = useEngine()
  const [held, setHeld] = useState<Held | null>(null)
  const here = place && placeText(place)
  useMoved([held ? readPlace(held.place)?.connection : undefined], () => setHeld((now) => now && { ...now, place: '' }))
  const followed = useSyncExternalStore(held?.follower.subscribe ?? never, held?.follower.get ?? (() => nothing))
  const search: Search | null = held && held.place === here ? { ...held, ...followed } : null
  const taken = useTaken(held)

  /** The folder that a drag has opened, as long as it can still go back. */
  const opened = useRef<string | null>(null)
  const isLook = useCallback(() => opened.current !== null && opened.current === here, [here])
  useEffect(() => {
    if (held && held.place !== here && !isLook()) held.follower.stop('left')
  }, [held, here, isLook])

  const close = () => {
    held?.follower.stop()
    setHeld(null)
  }
  return {
    search,
    taken,
    begin: (text: string, hidden: boolean) => {
      if (!place || here === null || text === '') return
      held?.follower.stop()
      const { data } = engine.getState().transfers
      setHeld({
        key: `search ${++count}`,
        place: here,
        text,
        typed: text,
        hidden,
        left: undefined,
        follower: new WalkFollower(engine.client, { at: [place], find: { name: text, ...(hidden && { hidden }) } }),
        over: data && endsOf(data),
      })
    },
    type: (typed: string) => setHeld((now) => now && { ...now, typed }),
    stop: () => held?.follower.stop(),
    goOn: () => void held?.follower.goOn(),
    close,
    /** The key of the hits, if this folder was searched. The pane can show another one by now. */
    keyAt: (at: Location): string | null => (held?.place === placeText(at) ? held.key : null),
    /**
     * For every way to a folder: whoever chooses that of the search wants to see the folder and not the hits. `byDrag` is
     * for a drag, which can still go back.
     */
    leave: (to: Location, row?: string, byDrag = false) => {
      opened.current = byDrag ? placeText(to) : null
      if (held?.place === placeText(to)) close()
      else if (search && row !== undefined) setHeld((now) => now && { ...now, left: row })
    },
    /** Whether only a drag has opened this folder. */
    isLook,
    /** That drag is over. */
    settle: (goesBack: boolean) => {
      opened.current = null
      if (!goesBack && held && held.place !== here) held.follower.stop('left')
    },
  }
}

const never = () => () => {}

const past: Partial<Record<string, string>> = { delete: 'deleted', move: 'moved', rename: 'renamed' }
const running: Partial<Record<string, string>> = { delete: 'being deleted', move: 'being moved', rename: 'being renamed' }

/** Whether all of it was done, as far as anybody knows. */
const isWhole = (transfer: Transfer) =>
  transfer.state === 'finished' && failedOf(transfer) + transfer.files.skipped === 0 && unsettledOf(transfer) === null

/** What a transfer has done with its sources, or undefined if they are where they were. `isListed` is false if somebody has taken it off the list. */
function wordOf(transfer: Transfer, isListed: boolean): string | undefined {
  const doing = doingOf(transfer)
  const { finished_at: end, files, in_trash: inTrash } = transfer
  if (end === null) return isListed ? running[doing] : `perhaps ${past[doing]}`
  if (isWhole(transfer)) return past[doing]
  return files.done > 0 || inTrash > 0 || unsettledOf(transfer) !== null ? `perhaps ${past[doing]}` : undefined
}

const none: ReadonlyMap<string, Transfer> = new Map()

/**
 * What transfers have taken away since a search has begun, by path. Nobody reads the folders again after them, so this has to
 * remember them, also when they are not in the list any more, or when the pane shows another folder for a while.
 */
function useTaken(held: Held | null): Taken {
  const { data } = useTransfers()
  const connections = useKnown()
  const { key, place: searched = '' } = held ?? {}
  const place = useMemo(() => readPlace(searched), [searched])
  // Only their transfers can be about something here, see `pathsIn`.
  const near = useMemo(
    () => new Set([place?.connection, ...connections.filter(({ id }) => place && shareAServer(id, place.connection, connections)).map(({ id }) => id)]),
    [connections, place],
  )
  const [kept, setKept] = useState<{ key: string | undefined; transfers: ReadonlyMap<string, Transfer>; over: ReadonlySet<string> | null }>({ key, transfers: none, over: null })
  const before = kept.key === key ? kept.transfers : none
  // If the first list of transfers comes after the beginning of the search, what has ended by then had ended before it, as far as anybody knows.
  const over = held?.over ?? (kept.key === key ? kept.over : null) ?? (held && data && endsOf(data))
  const isNews = (transfer: Transfer) => {
    const { id, operation, sources, target } = transfer
    const isAbout = past[operation] !== undefined || operation === 'restore' || (operation === 'copy' && isWhole(transfer))
    const isHere = [...sources, target].some((at) => at && near.has(at.connection))
    return isAbout && isHere && before.get(id) !== transfer && !over?.has(endOf(transfer))
  }
  const news = held && place ? (data ?? []).filter(isNews) : []
  if (kept.key !== key || kept.over !== over || news.length > 0) setKept({ key, over, transfers: new Map([...before, ...news.map((each) => [each.id, each] as const)]) })
  return useMemo(() => takenBy([...before.values()], data, place, connections), [before, data, place, connections])
}

/** The connections, and those that have gone since this is on the screen: what somebody has done through one of them is still done. */
function useKnown(): readonly Connection[] {
  const { data } = useConnections()
  const [known, setKnown] = useState<{ data: typeof data; all: readonly Connection[] }>({ data: null, all: [] })
  if (!data || data === known.data) return known.all
  const ids = new Set(data.map(({ id }) => id))
  const all = [...data, ...known.all.filter(({ id }) => !ids.has(id))]
  setKnown({ data, all })
  return all
}

/**
 * What some transfers have done with things of a connection, by path, also through others of the `connections`. `listed` are all that can still
 * be seen, if that is known.
 */
export function takenBy(
  transfers: readonly Transfer[],
  listed: readonly Transfer[] | null,
  place: Location | null,
  connections: readonly Connection[] | null,
): Taken {
  const words = new Map<string, string>()
  if (!place) return words
  const back = new Set<string>()
  const pathsHere = pathsIn(place, connections ?? [])
  for (const transfer of transfers.toSorted((a, b) => (a.created_at < b.created_at ? -1 : 1))) {
    const { id, operation, sources, target, name } = transfer
    const word = past[operation] && wordOf(transfer, listed === null || listed.some((each) => each.id === id))
    if (word !== undefined) {
      for (const path of sources.flatMap(pathsHere)) {
        words.set(path, word)
        for (const other of back) if (isWithin(path, other)) back.delete(other)
      }
    }
    // What was put back, moved back or copied back is there again. Until it is all there, nobody knows what is.
    if (!isWhole(transfer)) continue
    for (const { connection, path } of sources) {
      const to = target ? { connection: target.connection, path: pathIn(target, name || nameOf(path)) } : { connection, path }
      if (!target && operation !== 'restore') continue
      for (const here of pathsHere(to)) {
        words.delete(here)
        if (allTo(here).some((above) => words.has(above))) back.add(here)
      }
    }
  }
  return back.size === 0 ? words : new Map<string, string | undefined>([...words, ...[...back].map((path) => [path, undefined] as const)])
}

/** What can take a thing with it: all of its connection, see `pathsIn`, each folder above it, and the thing itself. */
const allTo = (path: string) => ['', ...stepsTo(path)]

/** The same rows, with a note at those that were taken away, by themselves or with a folder above them. */
export function markTaken(rows: readonly Row[], taken: Taken): readonly Row[] {
  if (taken.size === 0) return rows
  return rows.map((row) => {
    const above = allTo(row.entry.path).findLast((path) => taken.has(path))
    const word = above === undefined ? undefined : taken.get(above)
    return word === undefined ? row : { ...row, leaving: word }
  })
}
