import { useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react'
import type { EngineClient } from '../../engine/client'
import type { Folder } from '../../engine/folder'
import { useEngine } from '../../engine/hooks'
import type { Location } from '../../engine/types'
import { type Followed, WalkFollower } from '../../engine/walks'
import { isCounted } from './walkWords'

/** As many as the engine works on at the same time. */
const mostAtOnce = 4

/** What is known of the size of some folders, by path. */
export interface Sizes {
  all: ReadonlyMap<string, Followed>
  /** Only those that were counted, in bytes. For sorting: an order that changes with every number would be of no use. */
  counted: ReadonlyMap<string, number>
}

const waits: Followed = { walk: null, hits: [], end: null, error: null, isAnswered: false }

/** Works out how much is in some folders, each with a walk of its own. It goes on while another screen is open. */
export class FolderSizes {
  private readonly client: EngineClient
  /** Without a follower, a folder waits for its turn. */
  private readonly folders = new Map<string, { at: Location; follower: WalkFollower | null }>()
  private readonly listeners = new Set<() => void>()
  private now: Sizes = { all: new Map(), counted: new Map() }

  constructor(client: EngineClient) {
    this.client = client
  }

  get = (): Sizes => this.now

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => void this.listeners.delete(listener)
  }

  /** Counts some folders, also again. What is being counted goes on. */
  count(places: readonly Location[]): void {
    for (const at of places) if (!this.isOnItsWay(at.path)) this.folders.set(at.path, { at, follower: null })
    this.changed()
  }

  /** One that has not begun yet has no size. */
  stop(paths: readonly string[]): void {
    const waiting = paths.filter((path) => this.folders.get(path)?.follower === null)
    for (const path of waiting) this.folders.delete(path)
    for (const path of paths) this.folders.get(path)?.follower?.stop()
    this.changed()
  }

  goOn(path: string): void {
    void this.folders.get(path)?.follower?.goOn()
  }

  /** The list was read again, so what was counted before can be old. */
  forgetCounted(): void {
    for (const path of this.folders.keys()) if (!this.isOnItsWay(path)) this.folders.delete(path)
    this.changed()
  }

  /** The list is that of another folder. */
  clear(): void {
    const before = [...this.folders.values()]
    this.folders.clear() // first, or those that wait would begin
    for (const { follower } of before) follower?.stop()
    this.changed()
  }

  private isOnItsWay(path: string): boolean {
    const folder = this.folders.get(path)
    return folder !== undefined && (folder.follower === null || folder.follower.get().end === null)
  }

  private changed = (): void => {
    let atWork = [...this.folders.values()].filter(({ follower }) => follower?.get().end === null).length
    for (const folder of this.folders.values()) {
      if (folder.follower !== null || atWork >= mostAtOnce) continue
      folder.follower = new WalkFollower(this.client, { at: [folder.at], count: true })
      folder.follower.subscribe(this.changed)
      atWork++
    }
    const all = new Map([...this.folders].map(([path, { follower }]) => [path, follower?.get() ?? waits]))
    const sizes = [...all].flatMap(([path, size]) => (isCounted(size) ? [[path, size.walk?.bytes ?? 0] as const] : []))
    const isSame = sizes.length === this.now.counted.size && sizes.every(([path, bytes]) => this.now.counted.get(path) === bytes)
    this.now = { all, counted: isSame ? this.now.counted : new Map(sizes) }
    for (const listener of this.listeners) listener()
  }
}

/**
 * The sizes of folders in a list. `list` says which one it is, and `folder` is what was read of it, `partial` as long as pages of it
 * are missing. A size counts until the list is read again. `isLook` tells whether only a drag has opened this list. Then those of the
 * list before go on, for the way back, or until `settle` says that there is none.
 */
export function useFolderSizes(
  list: string | null,
  folder: Folder | null,
  partial: boolean,
  isLook: () => boolean,
): Sizes & Pick<FolderSizes, 'count' | 'stop' | 'goOn'> & { settle: () => void } {
  const { client } = useEngine()
  const [sizes] = useState(() => new FolderSizes(client))
  const last = useRef({ list, folder, partial })
  // Before anybody sees the new list with the old sizes.
  useLayoutEffect(() => {
    const before = last.current
    if (before.list !== list && isLook()) return
    last.current = { list, folder, partial }
    if (before.list !== list) sizes.clear()
    else if (before.folder !== folder && !before.partial) sizes.forgetCounted()
  }, [sizes, list, folder, partial, isLook])
  const now = useSyncExternalStore(sizes.subscribe, sizes.get)
  return {
    ...now,
    count: (places) => sizes.count(places),
    stop: (paths) => sizes.stop(paths),
    goOn: (path) => sizes.goOn(path),
    settle: () => {
      if (last.current.list === list) return
      last.current = { list, folder, partial }
      sizes.clear()
    },
  }
}
