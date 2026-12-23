import type { EngineClient } from '../../engine/client'
import { type EngineError, toEngineError } from '../../engine/errors'
import type { ItemState, TransferItem } from '../../engine/types'

/** The files of a transfer, as far as they have been read. */
export interface ItemsView {
  /** Null until something has been read: unknown, which is not the same as no files. */
  items: readonly TransferItem[] | null
  /** How many full pages `items` has. */
  pages: number
  /** There are more files than `items` has. */
  more: boolean
  /** The last attempt failed, so `items` can be older than the transfer. */
  error: EngineError | null
}

/** Where a page begins: the engine lists one state after the other. */
interface Position {
  state: number
  cursor: string | null
}

const start: Position = { state: 0, cursor: null }

/**
 * Puts fresh rows in the place of the ones that are shown. A row that stays keeps its place and
 * new ones come at the end, so that nothing moves away below the pointer. No file is there
 * twice, although one can change its state between two pages.
 */
export function inPlace(shown: readonly TransferItem[], fresh: readonly TransferItem[]): TransferItem[] {
  const left = new Map(fresh.map((item) => [item.id, item]))
  const rows: TransferItem[] = []
  for (const { id } of shown) {
    const item = left.get(id)
    if (item) rows.push(item)
    left.delete(id)
  }
  return [...rows, ...left.values()]
}

/**
 * Reads the files of one transfer, page by page as they are needed, and again when the transfer
 * has changed. There are no events for single files, so every event of the transfer means that
 * any of them can be different now. A reading that begins after the last event is the final one.
 */
export class ItemList {
  private view: ItemsView = { items: null, pages: 0, more: false, error: null }
  private readonly listeners = new Set<() => void>()
  private readonly client: EngineClient
  private readonly transfer: string
  private readonly states: readonly (ItemState | undefined)[]
  private readonly waits: { every: number; retry: number }

  private next: Position | null = start
  private wanted = 1
  /** Something has changed since the last reading began. */
  private old = true
  /** The time before which nothing is read again. */
  private earliest = 0
  private wake: () => void = () => {}

  /** `states` are the ones to show, and undefined stands for all of them. */
  constructor(
    client: EngineClient,
    transfer: string,
    states: readonly (ItemState | undefined)[],
    waits: { every: number; retry: number } = { every: 1000, retry: 5000 },
  ) {
    this.client = client
    this.transfer = transfer
    this.states = states
    this.waits = waits
  }

  getView = (): ItemsView => this.view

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

  /** The transfer has changed. */
  touch = (): void => {
    this.old = true
    this.wake()
  }

  loadMore = (): void => {
    this.wanted = this.view.pages + 1
    this.wake()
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
    const fresh: TransferItem[] = again ? [] : [...shown]
    let pages = again ? 0 : this.view.pages
    let next = again ? start : this.next
    while (next !== null && pages < this.wanted) {
      const state = this.states[next.state]
      const page = await this.client.transferItems(this.transfer, { ...(state && { state }), cursor: next.cursor }, signal)
      for (const item of page.items) fresh.push(item)
      if (page.next !== null) {
        next = { state: next.state, cursor: page.next }
        // Only full ones count, or a state with three files would need a page of its own.
        pages++
      } else {
        next = next.state + 1 < this.states.length ? { state: next.state + 1, cursor: null } : null
      }
    }
    // Another round can run by now, if the view was closed and opened again.
    if (signal.aborted) return
    this.next = next
    this.set({ items: inPlace(shown, fresh), pages, more: next !== null, error: null })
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

  private set(view: ItemsView): void {
    this.view = view
    for (const listener of this.listeners) listener()
  }
}
