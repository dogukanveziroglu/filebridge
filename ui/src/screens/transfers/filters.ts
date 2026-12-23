import type { ItemState, Transfer } from '../../engine/types'
import { hasEnded } from './words'

export type FilterName = 'all' | 'failed' | 'skipped' | 'copied' | 'running' | 'queued' | 'cancelled'

interface Filter {
  label: string
  /** The states that the engine is asked for; undefined means all of them. */
  states: readonly (ItemState | undefined)[]
  /** What the engine has counted. It has no numbers for the other filters. */
  count?: (transfer: Transfer) => number
}

export const filters: Record<FilterName, Filter> = {
  all: { label: 'All', states: [undefined], count: ({ files }) => files.total },
  failed: { label: 'Failed', states: ['failed'], count: ({ files }) => files.failed },
  skipped: { label: 'Skipped', states: ['skipped'], count: ({ files }) => files.skipped },
  copied: { label: 'Copied', states: ['done'], count: ({ files }) => files.done },
  running: { label: 'Running', states: ['copying', 'verifying', 'committing'] },
  queued: { label: 'Queued', states: ['queued'] },
  cancelled: { label: 'Not copied', states: ['cancelled'] },
}

const names: readonly FilterName[] = ['all', 'failed', 'skipped', 'copied', 'running', 'queued', 'cancelled']

/** The filter with a name from the address, which can be anything. */
export function filterNamed(name: string | null): FilterName {
  return names.find((each) => each === name) ?? 'all'
}

/** The filters that make sense for a transfer. The present one stays until the user leaves it. */
export function filtersFor(transfer: Transfer, present: FilterName): FilterName[] {
  return names.filter((name) => {
    if (name === present) return true
    if (name === 'running' || name === 'queued') return !hasEnded(transfer)
    return name !== 'cancelled' || transfer.state === 'cancelled'
  })
}

/** What stands in the place of the files when a filter has none. */
export function emptyText(filter: FilterName, transfer: Transfer): string {
  const soFar = hasEnded(transfer) ? '' : ' so far'
  switch (filter) {
    case 'all':
      if (transfer.scanned) return 'There are no files in this transfer'
      return hasEnded(transfer) ? 'The folders were not read, so no files are known' : 'No files found so far'
    case 'failed':
      return `No file has failed${soFar}`
    case 'skipped':
      return `No file was skipped${soFar}`
    case 'copied':
      return `No file was copied${soFar}`
    case 'running':
      return 'No file is being copied now'
    case 'queued':
      return 'No file is waiting for its turn'
    case 'cancelled':
      return transfer.scanned
        ? 'No file was left when it was cancelled'
        : 'The folders were not read to the end, so nobody knows which files were left'
  }
}
