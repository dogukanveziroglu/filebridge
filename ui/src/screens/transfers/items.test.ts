import { afterEach, expect, test, vi } from 'vitest'
import { EngineClient } from '../../engine/client'
import { inPlace, PagedList } from '../../engine/pages'
import type { ItemState, TransferItem } from '../../engine/types'
import { ItemList } from './items'
import { anItem } from './samples'

const row = (id: string, state: ItemState = 'queued', bytes = 0) => anItem({ id, state, bytes })
const ids = (items: readonly TransferItem[] | null) => items?.map(({ id }) => id).join(' ')

const closing: (() => void)[] = []
afterEach(() => {
  vi.useRealTimers()
  for (const close of closing.splice(0)) close()
})

/** An engine that has `rows` and serves them two by two, with the next id as the cursor. */
function engine(rows: TransferItem[]) {
  const asked: string[] = []
  const state = {
    rows,
    asked,
    /** Set it to make the next answers fail. */
    broken: false,
    /** Answers wait for it. */
    hold: Promise.resolve(),
  }
  const client = new EngineClient({
    token: () => 'token',
    prove: async () => {},
    onRefused: () => {},
    fetch: async (url, init) => {
      const { searchParams } = new URL(url, 'http://127.0.0.1')
      const cursor = searchParams.get('cursor')
      asked.push(`${searchParams.get('state') ?? 'all'} ${cursor ?? 'start'}`)
      const matching = state.rows.filter((item) => searchParams.get('state') === null || item.state === searchParams.get('state'))
      const from = cursor === null ? 0 : matching.findIndex((item) => item.id >= cursor)
      const page = from < 0 ? [] : matching.slice(from, from + 2)
      const body = JSON.stringify({ items: page, next: (from >= 0 && matching[from + 2]?.id) || null })
      await state.hold
      init.signal?.throwIfAborted()
      if (state.broken) throw new TypeError('Failed to fetch')
      return new Response(body)
    },
  })
  const list = (states: (ItemState | undefined)[] = [undefined], waits = { every: 5, retry: 5 }) => {
    const made = new ItemList(client, 't_1', states, waits)
    closing.push(made.open())
    return made
  }
  return { state, list }
}

const until = (check: () => void) => vi.waitFor(check, { interval: 1 })
const rest = () => new Promise((resolve) => setTimeout(resolve, 25))
/** Lets a list read itself again, and waits until it has. */
const again = async (list: Pick<ItemList, 'getView' | 'touch'>) => {
  const before = list.getView()
  list.touch()
  await until(() => expect(list.getView()).not.toBe(before))
}

test('rows keep their places, whatever order the engine has them in', () => {
  const shown = [row('a'), row('b'), row('c')]
  expect(ids(inPlace(shown, [row('c'), row('new'), row('a'), row('b')]))).toBe('a b c new')
  expect(ids(inPlace(shown, [row('c'), row('a')]))).toBe('a c')
  expect(ids(inPlace([], [row('b'), row('a')]))).toBe('b a')
})

test('a file that comes twice is there once, in its later state', () => {
  const [only, ...others] = inPlace([row('a')], [row('a', 'copying'), row('a', 'verifying')])
  expect(others).toEqual([])
  expect(only?.state).toBe('verifying')
})

test('pages are read only as they are needed', async () => {
  const { state, list } = engine(['a', 'b', 'c', 'd', 'e'].map((id) => row(id)))
  const files = list()
  expect(files.getView()).toEqual({ items: null, head: null, pages: 0, more: false, since: 0, error: null })
  await until(() => expect(ids(files.getView().items)).toBe('a b'))
  expect(files.getView().more).toBe(true)
  await rest()
  expect(state.asked).toEqual(['all start'])
  files.loadMore()
  await until(() => expect(ids(files.getView().items)).toBe('a b c d'))
  files.loadMore()
  await until(() => expect(ids(files.getView().items)).toBe('a b c d e'))
  expect(files.getView().more).toBe(false)
  expect(state.asked).toEqual(['all start', 'all c', 'all e'])
})

test('what the first page says about the whole list stays while more is read', async () => {
  let total = 3
  const page = async (cursor: string | null) =>
    cursor === null ? { items: [row('a'), row('b')], next: 'c', head: { total } } : { items: [row('c')], next: null, head: null }
  const list = new PagedList([page], undefined, { every: 0, retry: 0 })
  const close = list.open()
  await until(() => expect(list.getView().head).toEqual({ total: 3 }))
  list.loadMore()
  await until(() => expect(list.getView().items).toHaveLength(3))
  expect(list.getView().head).toEqual({ total: 3 })
  total = 4
  list.touch()
  await until(() => expect(list.getView().head).toEqual({ total: 4 }))
  close()
})

test('a change of the transfer reads all shown pages again, and only those', async () => {
  const { state, list } = engine(['a', 'b', 'c', 'd', 'e'].map((id) => row(id)))
  const files = list()
  await until(() => expect(files.getView().pages).toBe(1))
  const { since } = files.getView()
  files.loadMore()
  await until(() => expect(files.getView().pages).toBe(2))
  // The first rows are as old as they were.
  expect(files.getView().since).toBe(since)
  state.asked.length = 0
  const changed = performance.now()
  state.rows = state.rows.map((item) => ({ ...item, state: 'done' as const }))
  files.touch()
  await until(() => expect(files.getView().items?.map((item) => item.state)).toEqual(['done', 'done', 'done', 'done']))
  expect(state.asked).toEqual(['all start', 'all c'])
  expect(files.getView().since).toBeGreaterThanOrEqual(changed)
})

test('a list that nobody looks at is read up to its first page, and one that is used again as a whole', async () => {
  const { state, list } = engine(['a', 'b', 'c', 'd', 'e'].map((id) => row(id)))
  const files = list()
  const reads = async (action: () => void) => {
    state.asked.length = 0
    action()
    await again(files)
    return state.asked.join()
  }
  await until(() => expect(files.getView().pages).toBe(1))
  files.loadMore()
  await until(() => expect(files.getView().pages).toBe(2))
  // The rows stay, although nobody reads them again.
  files.rest()
  files.use()
  expect(await reads(() => {})).toBe('all start,all c')
  // The last page is not a full one.
  files.loadMore()
  await until(() => expect(files.getView().items).toHaveLength(5))
  files.rest()
  files.use()
  expect(await reads(() => {})).toBe('all start,all c,all e')
  expect(files.getView().items).toHaveLength(5)
  expect(await reads(files.rest)).toBe('all start')
  expect(files.getView().items).toHaveLength(2)
})

test('a row that is held is read again, however far new ones have pushed it down', async () => {
  const { state, list } = engine(['m', 'n', 'o'].map((id) => row(id)))
  const files = list()
  await until(() => expect(ids(files.getView().items)).toBe('m n'))
  files.hold('n')
  state.asked.length = 0
  state.rows = [...['e', 'f', 'g', 'h'].map((id) => row(id)), ...state.rows]
  files.touch()
  await until(() => expect(files.getView().items).toHaveLength(6))
  expect(state.asked).toEqual(['all start', 'all g', 'all m'])

  // One that has gone is not looked for in the whole list.
  state.asked.length = 0
  state.rows = Array.from({ length: 200 }, (_, n) => row(`x${n + 100}`))
  await again(files)
  expect(files.getView().items?.[0]?.id).toBe('x100')
  expect(state.asked).toHaveLength(53)
  state.asked.length = 0
  await again(files)
  expect(state.asked).toEqual(['all start'])

  files.hold('x101')
  files.rest()
  state.asked.length = 0
  state.rows = [row('a'), row('b'), ...state.rows]
  await again(files)
  expect(state.asked).toEqual(['all start'])
})

test('the rows below a held one stay too, or the end of the list would come up to it and move it', async () => {
  const { state, list } = engine(['m', 'n', 'o', 'p', 'q', 'r', 's'].map((id) => row(id)))
  const files = list()
  await until(() => expect(ids(files.getView().items)).toBe('m n'))
  files.loadMore()
  await until(() => expect(ids(files.getView().items)).toBe('m n o p'))
  files.hold('n')
  state.asked.length = 0
  state.rows = [row('l'), ...state.rows]
  files.touch()
  await until(() => expect(files.getView().items).toHaveLength(6))
  expect(state.asked).toEqual(['all start', 'all n', 'all p'])
})

/** A list of very many rows, 200 in a page, whose first row is held. `reads` changes the rows and counts the requests. */
async function manyRows() {
  const state = { rows: Array.from({ length: 10_000 }, (_, n) => row(`r${n}`)), asked: 0 }
  const page = async (cursor: string | null) => {
    state.asked++
    const from = state.rows.findIndex(({ id }) => id === cursor) + 1
    const items = state.rows.slice(from, from + 200)
    return { items, next: from + 200 < state.rows.length ? (items.at(-1)?.id ?? null) : null }
  }
  const list = new PagedList([page], (_, fresh) => [...fresh], { every: 0, retry: 0 })
  closing.push(list.open())
  await until(() => expect(list.getView().items).toHaveLength(200))
  const reads = async (rows: TransferItem[]) => {
    state.rows = rows
    state.asked = 0
    list.touch()
    await until(() => expect(list.getView().items?.[0]?.id).toBe(rows[0]?.id))
    return state.asked
  }
  return { state, list, reads }
}

test('rows that go while they are held do not make the list longer and longer', async () => {
  const { state, list, reads } = await manyRows()
  const asked: number[] = []
  for (let n = 0; n < 6; n++) {
    list.hold(state.rows[0]?.id ?? null)
    asked.push(await reads(state.rows.slice(1)))
  }
  expect(Math.max(...asked)).toBeLessThanOrEqual(2)
})

test('single new rows above a held one do not make the list longer and longer', async () => {
  const { state, list, reads } = await manyRows()
  list.hold('r0')
  const asked: number[] = []
  for (let n = 0; n < 12; n++) asked.push(await reads([row(`new ${n}`), ...state.rows]))
  expect(Math.max(...asked)).toBeLessThanOrEqual(2)
  expect(list.getView().items?.some(({ id }) => id === 'r199')).toBe(true)
})

test('a held row stays also if thousands of new ones have come since the last reading', async () => {
  const { state, list, reads } = await manyRows()
  list.hold('r5')
  const asked = await reads([...Array.from({ length: 9000 }, (_, n) => row(`new ${n}`)), ...state.rows])
  expect(list.getView().items?.some(({ id }) => id === 'r5')).toBe(true)
  expect(asked).toBeLessThanOrEqual(47)
})

test('if the held row goes while new ones come, those around it stay', async () => {
  const { state, list, reads } = await manyRows()
  list.hold('r150')
  await reads([...Array.from({ length: 120 }, (_, n) => row(`new ${n}`)), ...state.rows.filter(({ id }) => id !== 'r150')])
  const items = list.getView().items?.map(({ id }) => id)
  expect(items).toContain('r149')
  expect(items).toContain('r199')
})

test('a row that is held only while the list is read stays too', async () => {
  const { state, list } = engine(['m', 'n'].map((id) => row(id)))
  const files = list()
  await until(() => expect(ids(files.getView().items)).toBe('m n'))
  let release = () => {}
  state.hold = new Promise((resolve) => {
    release = resolve
  })
  state.asked.length = 0
  state.rows = [...['i', 'j', 'k', 'l'].map((id) => row(id)), ...state.rows]
  files.touch()
  await until(() => expect(state.asked).toHaveLength(1)) // its answer has no old row
  files.hold('m')
  release()
  await until(() => expect(files.getView().items).toHaveLength(6))
})

test('many changes are read together, and the last one is never missed', async () => {
  vi.useFakeTimers()
  const { state, list } = engine([row('a')])
  const files = list([undefined], { every: 1000, retry: 1000 })
  await vi.advanceTimersByTimeAsync(1)
  expect(files.getView().items).not.toBeNull()
  for (let n = 1; n <= 9; n++) {
    state.rows = [row('a', n < 9 ? 'copying' : 'done', n)]
    files.touch()
    await vi.advanceTimersByTimeAsync(100)
  }
  expect(state.asked).toHaveLength(1)
  await vi.advanceTimersByTimeAsync(200)
  expect(files.getView().items?.[0]).toMatchObject({ state: 'done', bytes: 9 })
  await vi.advanceTimersByTimeAsync(60_000)
  expect(state.asked).toHaveLength(2)
})

test('a change during a reading makes another one', async () => {
  const { state, list } = engine([row('a', 'copying')])
  let release = () => {}
  state.hold = new Promise((resolve) => {
    release = resolve
  })
  const files = list()
  await until(() => expect(state.asked).toHaveLength(1)) // the old state is on its way
  state.rows = [row('a', 'done')]
  files.touch()
  release()
  await until(() => expect(files.getView().items?.[0]?.state).toBe('done'))
})

test('several states are one list, without a page for each', async () => {
  const { state, list } = engine([row('a', 'verifying'), row('b', 'copying'), row('c'), row('d', 'committing')])
  const files = list(['copying', 'verifying', 'committing'])
  await until(() => expect(ids(files.getView().items)).toBe('b a d'))
  expect(files.getView()).toMatchObject({ more: false, error: null })
  // "b" goes on to the next state and keeps its place, "a" is done, "c" begins.
  state.rows = [row('a', 'done'), row('b', 'verifying'), row('c', 'copying'), row('d', 'committing')]
  files.touch()
  await until(() => expect(ids(files.getView().items)).toBe('b d c'))
})

test('files that are found later come at the end', async () => {
  const { state, list } = engine([row('b')])
  const files = list()
  await until(() => expect(ids(files.getView().items)).toBe('b'))
  state.rows = [row('a'), row('b'), row('c')]
  files.touch()
  await until(() => expect(files.getView().more).toBe(true))
  files.loadMore()
  await until(() => expect(ids(files.getView().items)).toBe('b a c'))
})

test('a failed reading says so, keeps the rows and is repeated by itself', async () => {
  const { state, list } = engine([row('a')])
  const files = list()
  await until(() => expect(ids(files.getView().items)).toBe('a'))
  state.broken = true
  state.rows = [row('a', 'done')]
  files.touch()
  await until(() => expect(files.getView().error?.code).toBe('engine_unreachable'))
  expect(files.getView().items?.[0]?.state).toBe('queued')
  state.broken = false // and no further change of the transfer
  await until(() => expect(files.getView()).toMatchObject({ error: null, items: [{ state: 'done' }] }))
})

test('a list that was never read is unknown and not empty', async () => {
  const { state, list } = engine([])
  state.broken = true
  const files = list([undefined], { every: 5, retry: 60_000 })
  await until(() => expect(files.getView().error).not.toBeNull())
  expect(files.getView().items).toBeNull()
  state.broken = false
  files.retry()
  await until(() => expect(files.getView()).toMatchObject({ items: [], error: null }))
})

test('a page that cannot be read does not end the list', async () => {
  const { state, list } = engine(['a', 'b', 'c'].map((id) => row(id)))
  const files = list()
  await until(() => expect(ids(files.getView().items)).toBe('a b'))
  state.broken = true
  files.loadMore()
  await until(() => expect(files.getView().error).not.toBeNull())
  expect(files.getView()).toMatchObject({ more: true, pages: 1 })
  state.broken = false
  await until(() => expect(ids(files.getView().items)).toBe('a b c'))
})

test('a closed list asks nothing, and an opened one reads again what it had', async () => {
  const { state, list } = engine(['a', 'b', 'c'].map((id) => row(id)))
  const files = list()
  await until(() => expect(files.getView().pages).toBe(1))
  files.loadMore()
  await until(() => expect(ids(files.getView().items)).toBe('a b c'))
  for (const close of closing.splice(0)) close()
  state.asked.length = 0
  state.rows = state.rows.map((item) => ({ ...item, state: 'done' as const }))
  files.touch()
  await rest()
  expect(state.asked).toEqual([])
  closing.push(files.open())
  await until(() => expect(files.getView().items?.map((item) => item.state)).toEqual(['done', 'done', 'done']))
})
