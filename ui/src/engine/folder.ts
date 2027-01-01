import { useCallback, useEffect, useRef, useState } from 'react'
import type { EngineClient } from './client'
import { type EngineError, toEngineError } from './errors'
import { useEngine } from './hooks'
import type { Entry } from './types'

/** A folder as far as it has been read. */
export interface Folder {
  entries: Entry[]
  /** True only when every page was read and the engine called each of them complete. */
  complete: boolean
  warnings: string[]
}

/**
 * Reads a whole folder and follows the cursor to the last page. `onPage` gets what is there so
 * far, for folders that take long. If a page fails, the error is thrown: a folder that was read
 * in part must not look like a whole one.
 */
export async function readFolder(
  client: EngineClient,
  connection: string,
  path: string,
  options: { signal?: AbortSignal; onPage?: (soFar: Folder) => void } = {},
): Promise<Folder> {
  let entries: Entry[] = []
  const warnings = new Set<string>()
  let complete = true
  let cursor: string | null = null
  do {
    const page = await client.files(connection, path, cursor, options.signal)
    entries = entries.concat(page.entries)
    for (const warning of page.warnings) warnings.add(warning)
    complete &&= page.complete
    cursor = page.next
    if (cursor !== null) options.onPage?.({ entries, complete: false, warnings: [...warnings] })
  } while (cursor !== null)
  return { entries, complete, warnings: [...warnings] }
}

export interface FolderView {
  /**
   * What has been read. While `loading` is true, it is a part of the folder or an older state.
   * Null means that nothing is known, which is not the same as an empty folder.
   */
  folder: Folder | null
  loading: boolean
  /** True while `folder` has only the first pages of a large folder, and the rest is on its way. */
  partial: boolean
  /** Set when the last attempt failed. `folder` can still hold what was read before, unless the folder has gone. */
  error: EngineError | null
}

/** How the folder was read the last time, also by a `look`: when that has ended, and how long it took, in milliseconds. */
export interface Reading {
  ended: number
  took: number
}

interface Held extends Omit<FolderView, 'partial'> {
  place: string | null
  /** False while `folder` has only the first pages. */
  whole: boolean
}

/** What the engine says if there is no such folder. Nobody may think then that the list of before is only old. */
export const hasGone = ({ code }: EngineError) => code === 'path_not_found' || code === 'not_a_folder'

/** Whether the names of before must go from the screen: there is no such folder, or it is in a vault that somebody has locked. */
const hides = (error: EngineError) => hasGone(error) || error.code === 'locked' || error.code === 'wrong_vault'

/**
 * Reads a folder, and again after `reload`. A `look` reads it too, but nobody sees that: if it fails, the list stays as it is. `reading` is
 * null while one of them is on its way. Another folder starts with nothing, and a late
 * answer for the one before is dropped. With `connection` null it reads nothing. Another number for `moves` says
 * that the same connection and path are another folder by now.
 */
export function useFolder(connection: string | null, path: string, moves = 0): FolderView & { reload: () => void; look: () => void; reading: Reading | null } {
  const { client } = useEngine()
  const place = connection === null ? null : `${moves}:${connection}:${path}`
  const notRead: Held = { place, whole: false, folder: null, loading: place !== null, error: null }
  const [held, setHeld] = useState(notRead)
  const quiet = useRef<string | null>(null)
  const [round, setRound] = useState({ isQuiet: false })
  const reload = useCallback(() => setRound({ isQuiet: false }), [])
  const look = useCallback(() => setRound({ isQuiet: true }), [])
  const [read, setRead] = useState<{ place: string | null; round: object; reading: Reading } | null>(null)

  useEffect(() => {
    if (connection === null) return
    const request = new AbortController()
    const update = (change: (now: Held) => Partial<Held>) => {
      if (request.signal.aborted) return
      setHeld((last) => {
        const now =
          last.place === place ? last : { place, whole: false, folder: null, loading: true, error: null }
        return { ...now, ...change(now) }
      })
    }
    const begun = performance.now()
    // Another folder begins with a round of the one before, and is read for the first time.
    const isQuiet = round.isQuiet && quiet.current === place
    quiet.current = place
    if (!isQuiet) update(() => ({ loading: true }))
    readFolder(client, connection, path, {
      signal: request.signal,
      // A folder that is read again stays whole on the screen until all of it is there.
      onPage: (soFar) => update((now) => (now.whole ? {} : { folder: soFar, error: null })),
    }).then(
      (folder) => update(() => ({ folder, whole: true, loading: false, error: null })),
      (err: unknown) => {
        const error = toEngineError(err)
        if (isQuiet && !hides(error)) return
        update(() => ({ loading: false, error, ...(hides(error) && { folder: null, whole: false }) }))
      },
    ).finally(() => {
      const ended = performance.now()
      if (!request.signal.aborted) setRead({ place, round, reading: { ended, took: ended - begun } })
    })
    return () => request.abort()
  }, [client, connection, path, place, round])

  const { folder, loading, whole, error } = held.place === place ? held : notRead
  const reading = read !== null && read.place === place && read.round === round ? read.reading : null
  return { folder, loading, partial: loading && folder !== null && !whole, error, reload, look, reading }
}
