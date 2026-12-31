import { useState } from 'react'
import type { EngineClient } from '../../engine/client'
import { toEngineError } from '../../engine/errors'
import { PagedList, type Waits } from '../../engine/pages'
import type { EngineStore } from '../../engine/store'
import type { Run, RunChoice, RunEntries, RunEntry, RunGroup } from '../../engine/types'

/** Which rows of a run a list shows. Without a group, those of all groups. */
export interface Which {
  group?: RunGroup
  state?: RunEntry['state']
}

/** The rows of a plan or a report, folder by folder as the engine has them. A page is read when somebody comes to it, because a plan can have a million rows. */
export class EntryList extends PagedList<RunEntry> {
  constructor(client: EngineClient, run: string, which: Which, waits?: Waits) {
    super(
      [
        async (cursor, signal) => {
          const { entries, next } = await client.runEntries(run, { ...which, cursor }, signal)
          return { items: entries, next }
        },
      ],
      (_, fresh) => [...new Map(fresh.map((entry) => [entry.id, entry])).values()],
      waits,
    )
  }
}

/** A folder above the rows that are in it. */
export interface FolderRow {
  id: string
  /** Its whole path, for a choice. */
  folder: string
  name: string
  depth: number
  /** Of the rows below it that were read, how many have a box, and how many of those have a tick. */
  boxes: number
  ticks: number
}
export interface EntryRow {
  id: string
  entry: RunEntry
  depth: number
}
export interface MoreRow {
  id: string
  more: true
}
export type Row = FolderRow | EntryRow | MoreRow

export const isFolderRow = (row: Row): row is FolderRow => 'folder' in row
export const isEntryRow = (row: Row): row is EntryRow => 'entry' in row

/** Whether somebody can say yes or no to a row with a box. What nobody can tell apart has other answers. */
export const hasBox = ({ choices, group }: RunEntry): boolean => choices.includes('do') && group !== 'unclear'

/** Whether a run does something with it. The engine has other words for a step that only writes something into its memory. */
export const isTicked = ({ step }: RunEntry): boolean => ['copy', 'move', 'delete', 'both'].includes(step)

/** Something around an entry or in it does not let its step happen, whatever somebody says about the entry itself. */
export const isStopped = ({ choice, choices }: RunEntry): boolean => choice === 'nothing' && choices.length > 0 && !choices.includes('nothing')

/** What it means to take the tick away: where the file stays anyway, that nobody has decided yet. */
export const outOf = ({ choices }: RunEntry): RunChoice => (choices[0] === 'do' ? 'leave' : 'nothing')

/** The rows with a line for each folder on the way to them, as a tree. The engine sends them folder by folder. */
export function treeOf(entries: readonly RunEntry[]): (FolderRow | EntryRow)[] {
  const rows: (FolderRow | EntryRow)[] = []
  let open: FolderRow[] = []
  for (const entry of entries) {
    const names = entry.path.split('/').slice(0, -1)
    let same = 0
    while (same < open.length && same < names.length && open[same]?.name === names[same]) same++
    open = open.slice(0, same)
    for (let depth = same; depth < names.length; depth++) {
      const folder = names.slice(0, depth + 1).join('/')
      const row = { id: `${folder}/ ${entry.id}`, folder, name: names[depth] ?? '', depth, boxes: 0, ticks: 0 }
      rows.push(row)
      open.push(row)
    }
    if (hasBox(entry)) {
      for (const each of open) {
        each.boxes++
        if (isTicked(entry)) each.ticks++
      }
    }
    rows.push({ id: entry.id, entry, depth: names.length })
  }
  return rows
}

/** What some rows look like before the engine has answered: their own choice, and what that does to them alone. */
export function withChoice(entry: RunEntry, choice: RunChoice | undefined): RunEntry {
  if (choice === undefined || !entry.choices.includes(choice)) return entry
  const step = choice !== 'do' ? 'none' : entry.group === 'gone' || entry.group === 'only_there' ? 'delete' : entry.group === 'moved' ? 'move' : 'copy'
  return { ...entry, choice, step }
}

/**
 * What it means to take the tick away from a whole group. Its rows can have both kinds of a default: the second choice is only for those that stay
 * anyway, and there it means that nobody has decided yet.
 */
export const withoutTick = (group: RunGroup): RunChoice[] => (['older', 'other_changed', 'kind'].includes(group) ? ['leave', 'nothing'] : ['leave'])

/** Says something about all rows of a group, or about those in a folder. Each choice after the first one is only for the rows that have it. */
export async function chooseIn(engine: EngineStore, run: string, group: RunGroup, folder: string | undefined, choices: readonly RunChoice[]): Promise<void> {
  for (const [n, choice] of choices.entries()) {
    try {
      await engine.choose(run, { group, choice, ...(folder !== undefined && { folder }) })
    } catch (err) {
      if (n === 0 || toEngineError(err).details?.field !== 'choice') throw err
    }
  }
}

/**
 * The run as it was when its plan last changed. A page without an event stream reads all lists again and again, and gets another object each time,
 * so whatever reads rows because of a new plan goes by this one.
 */
export function useSamePlan(run: Run): Run {
  const [held, setHeld] = useState(run)
  const isSame = held.id === run.id && held.seen === run.seen && held.state === run.state
  if (!isSame) setHeld(run)
  return isSame ? held : run
}

/**
 * Asks again after a moment if the engine did not answer. Nothing else would do that for a plan that stays the same: a button would wait for its number for
 * ever, or a warning would be missing.
 */
export async function patiently<T>(ask: () => Promise<T>, signal: AbortSignal, wait = 2000): Promise<T> {
  for (;;) {
    try {
      return await ask()
    } catch (err) {
      if (signal.aborted || !toEngineError(err).retryable) throw err
      await new Promise((resolve) => setTimeout(resolve, wait))
      if (signal.aborted) throw err
    }
  }
}

/** Counts rows, page by page. It is for numbers that only the rows have, and never for a whole plan. */
export async function countRows(client: EngineClient, run: string, which: readonly { group: RunGroup; folder?: string }[], is: (entry: RunEntry) => boolean, signal: AbortSignal): Promise<number> {
  let count = 0
  for (const query of which) {
    let cursor: string | null = null
    do {
      const from: string | null = cursor
      const page: RunEntries = await patiently(() => client.runEntries(run, { ...query, cursor: from }, signal), signal)
      count += page.entries.filter(is).length
      cursor = page.next
    } while (cursor !== null)
  }
  return count
}
