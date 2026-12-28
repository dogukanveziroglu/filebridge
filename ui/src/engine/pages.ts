import { type EngineError, toEngineError } from './errors'

/** A long list of the engine, as far as it has been read. */
export interface PagesView<T, Head = never> {
  /** Null until something has been read: unknown, which is not the same as nothing. */
  items: readonly T[] | null
  /** What the first page says about the whole list. */
  head: Head | null
  /** How many full pages `items` has. */
  pages: number
  /** There is more than `items` has. */
  more: boolean
  /** When the engine was asked for `items`, as performance.now() has it. What has happened since can be missing. */
  since: number
  /** The last attempt failed, so `items` can be old. */
  error: EngineError | null
}

/** Reads one page of a part of the list. Null is the cursor of its first page. */
export type Part<T, Head = never> = (
  cursor: string | null,
  signal: AbortSignal,
) => Promise<{ items: readonly T[]; next: string | null; head?: Head | null }>

/** Where a page begins: the list shows one part after the other. */
interface Position {
  part: number
  cursor: string | null
}

const start: Position = { part: 0, cursor: null }

/**
 * How many pages more than before are read at once to find a row again that has moved down. The trash has 200 rows in each, and so
 * many new ones do not come between two readings, also in a tab that the browser lets work only once a minute.
 */
const furtherAtOnce = 50

/** More rows than any screen has. */
const aScreen = 200

export interface Waits {
  every: number
  retry: number
}

/**
 * Puts fresh rows in the place of the ones that are shown. A row that stays keeps its place and
 * new ones come at the end, so that nothing moves away below the pointer. Nothing is there twice,
 * although a file can change its state between two pages.
 */
export function inPlace<T extends { id: string }>(shown: readonly T[], fresh: readonly T[]): T[] {
  const left = new Map(fresh.map((item) => [item.id, item]))
  const rows: T[] = []
  for (const { id } of shown) {
    const item = left.get(id)
    if (item) rows.push(item)
    left.delete(id)
  }
  return [...rows, ...left.values()]
}

/**
 * Whether a list that was read again has not come as far as a row that was held, or as what the screen had below it. Without
 * that, the end of the list would come up to the row and move it. If the row has gone, the next one below it that is still
 * there has its place.
 */
function lacks<T extends { id: string }>(fresh: readonly T[], shown: readonly T[], held: string | null): boolean {
  const from = shown.findIndex(({ id }) => id === held)
  if (from < 0) return false
  const places = new Map(fresh.map(({ id }, n) => [id, n]))
  const before = shown.findIndex(({ id }, n) => n >= from && places.has(id))
  const now = places.get(shown[before]?.id ?? '')
  return now === undefined || fresh.length - now < Math.min(shown.length - before, aScreen)
}

/**
 * Reads a long list page by page as it is needed, and again after `touch`. That is for a sign
 * that something in it has changed, because there are no events for single rows. A reading that
 * begins after the last sign is the final one.
 */
export class PagedList<T extends { id: string }, Head = never> {
  private view: PagesView<T, Head> = { items: null, head: null, pages: 0, more: false, since: 0, error: null }
  private readonly listeners = new Set<() => void>()
  private readonly parts: readonly Part<T, Head>[]
  private readonly order: typeof inPlace<T>
  private readonly waits: Waits

  private next: Position | null = start
  private wanted = 1
  private held: string | null = null
  /** Something has changed since the last reading began. */
  private old = true
  /** The time before which nothing is read again. */
  private earliest = 0
  private wake: () => void = () => {}

  /** `order` puts fresh rows together with the ones that are shown. */
  constructor(parts: readonly Part<T, Head>[], order: typeof inPlace<T> = inPlace, waits: Waits = { every: 1000, retry: 5000 }) {
    this.parts = parts
    this.order = order
    this.waits = waits
  }

  getView = (): PagesView<T, Head> => this.view

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  /** Reads until the result is called. What was read before stays visible meanwhile. */
  open = (): (() => void) => {
    const end = new AbortController()
    this.old = true
    this.earliest = 0
    void this.follow(end.signal)
    return () => end.abort()
  }

  /** Something in the list can have changed. */
  touch = (): void => {
    this.old = true
    this.wake()
  }

  loadMore = (): void => {
    this.wanted = this.view.pages + 1
    this.wake()
  }

  /** Somebody looks at the rows. All that are there are read again from now on. */
  use = (): void => {
    const { pages, more } = this.view
    this.wanted = more ? pages : pages + 1
  }

  /** Nobody looks at the rows any more. From now on, only the first page is read again. */
  rest = (): void => {
    this.wanted = 1
    this.held = null
  }

  /**
   * Reads as far as this row from now on, also if new ones above it have pushed it out of the pages. This is for a
   * list that is shown in the order of the engine.
   */
  hold = (id: string | null): void => {
    this.held = id
  }

  retry = (): void => {
    this.earliest = 0
    this.touch()
  }

  private async follow(signal: AbortSignal): Promise<void> {
    while (!signal.aborted) {
      const { pages, more, error } = this.view
      if (more && pages < this.wanted && error === null) await this.attempt(false, signal)
      else if (this.old && Date.now() >= this.earliest) await this.attempt(true, signal)
      else await this.pause(this.old ? this.earliest - Date.now() : null, signal)
    }
  }

  private async attempt(again: boolean, signal: AbortSignal): Promise<void> {
    if (again) this.old = false
    try {
      await this.readPages(again, signal)
      if (again) this.earliest = Date.now() + this.waits.every
    } catch (err) {
      if (signal.aborted) return
      this.old = true
      this.earliest = Date.now() + this.waits.retry
      this.set({ ...this.view, error: toEngineError(err) })
    }
  }

  /** Reads as many pages as are wanted, from the beginning or after the last one. */
  private async readPages(again: boolean, signal: AbortSignal): Promise<void> {
    const shown = this.view.items ?? []
    const fresh: T[] = again ? [] : [...shown]
    let pages = again ? 0 : this.view.pages
    let next = again ? start : this.next
    let head = this.view.head
    const since = again ? performance.now() : this.view.since
    // The row can have gone, so this does not go on to the end of a very long list. Somebody can hold it in the middle of this.
    const isShort = () => again && pages < this.view.pages + furtherAtOnce && lacks(fresh, shown, this.held)
    while (next !== null && (pages < this.wanted || isShort())) {
      const page = await this.parts[next.part]?.(next.cursor, signal)
      for (const item of page?.items ?? []) fresh.push(item)
      if (page?.head) head = page.head
      if (page && page.next !== null) {
        next = { part: next.part, cursor: page.next }
        // Only full ones count, or a part with three rows would need a page of its own.
        pages++
      } else {
        next = next.part + 1 < this.parts.length ? { part: next.part + 1, cursor: null } : null
      }
    }
    // Another round can run by now, if the view was closed and opened again.
    if (signal.aborted) return
    this.next = next
    this.set({ items: this.order(shown, fresh), head, pages, more: next !== null, since, error: null })
  }

  private pause(ms: number | null, signal: AbortSignal): Promise<void> {
    return new Promise((resolve) => {
      const go = () => {
        clearTimeout(timer)
        signal.removeEventListener('abort', go)
        resolve()
      }
      const timer = ms === null ? undefined : setTimeout(go, ms)
      signal.addEventListener('abort', go)
      this.wake = go
    })
  }

  private set(view: PagesView<T, Head>): void {
    this.view = view
    for (const listener of this.listeners) listener()
  }
}
