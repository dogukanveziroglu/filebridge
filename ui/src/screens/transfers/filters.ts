import type { ItemState, Transfer } from '../../engine/types'
import { beingFinished, copiesFiles, failedOf, fileWordsFor, goesOnAnyway, hasEnded, isBeingFinished, upToDate } from './words'

export type FilterName = 'all' | 'failed' | 'skipped' | 'copied' | 'running' | 'queued' | 'cancelled'

interface Filter {
  label: (transfer: Transfer) => string
  /** The states that the engine is asked for; undefined means all of them. */
  states: readonly (ItemState | undefined)[]
  /** What the engine has counted. It has no numbers for the other filters. */
  count?: (transfer: Transfer) => number
}

export const filters: Record<FilterName, Filter> = {
  all: { label: () => 'All', states: [undefined], count: ({ files, originals }) => files.total + (originals?.failed ?? 0) },
  failed: { label: () => 'Failed', states: ['failed'], count: failedOf },
  skipped: { label: () => 'Skipped', states: ['skipped'], count: ({ files }) => files.skipped },
  // "copied" is what the address says for everything that is done, whatever the transfer does.
  copied: { label: (transfer) => fileWordsFor(transfer).done, states: ['done'], count: ({ files }) => files.done },
  running: { label: () => 'Running', states: ['copying', 'verifying', 'committing', 'moving', 'erasing'] },
  queued: { label: () => 'Queued', states: ['queued'] },
  // What the server was asked for before the cancellation can take a while, and there is no other filter for it then.
  cancelled: { label: whatIsLeft, states: ['cancelled', 'moving', 'erasing'] },
}

/** The engine calls everything cancelled that is not done, also what it is still finishing. */
function whatIsLeft(transfer: Transfer): string {
  if (!goesOnAnyway(transfer)) return fileWordsFor(transfer).left
  return isBeingFinished(transfer) ? beingFinished : 'Cancelled'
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
    // Only a rule for names, or something that cannot be copied, makes a transfer skip anything.
    if (name === 'skipped') return transfer.operation === 'copy' || transfer.on_conflict === 'skip' || transfer.files.skipped > 0
    if (name === 'running' || name === 'queued') return !hasEnded(transfer)
    return name !== 'cancelled' || transfer.state === 'cancelled'
  })
}

/** What stands in the place of the files when a filter has none. */
export function emptyText(filter: FilterName, transfer: Transfer): string {
  const soFar = hasEnded(transfer) ? '' : ' so far'
  const one = copiesFiles(transfer) ? 'file' : 'entry'
  const { counted } = fileWordsFor(transfer)
  switch (filter) {
    case 'all':
      // The files are not in the list, because nothing was to do with them.
      if (transfer.files.total === 0 && transfer.files.unchanged > 0) {
        if (transfer.state === 'finished') return upToDate(transfer) ?? 'No file to copy was found, but the folders were not read to the end'
        return `No file to copy was found${transfer.state === 'cancelled' ? ' before it was cancelled' : soFar}`
      }
      if (transfer.scanned) return copiesFiles(transfer) ? 'There are no files in this transfer' : 'There is nothing in this transfer'
      return hasEnded(transfer) ? 'The folders were not read, so no files are known' : 'No files found so far'
    case 'failed':
      return `No ${one} has failed${soFar}`
    case 'skipped':
      return `No ${one} was skipped${soFar}`
    case 'copied':
      return `No ${one} was ${counted}${soFar}`
    case 'running':
      if (transfer.operation === 'erase') return 'Nothing is being deleted now'
      return copiesFiles(transfer) ? 'No file is being copied now' : 'Nothing is being moved now'
    case 'queued':
      return `No ${one} is waiting for its turn`
    case 'cancelled':
      return transfer.scanned
        ? `No ${one} was left when it was cancelled`
        : 'The folders were not read to the end, so nobody knows which files were left'
  }
}
