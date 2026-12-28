import type { EngineClient } from './client'
import type { ItemState, TransferItem } from './types'

/** A page has 500 items. Nobody waits for more pages than these to read one sentence. */
const mostPages = 20

/** Reads the items of a transfer page by page, as far as they are needed: until a page is `enough`. */
export async function readItems(
  client: Pick<EngineClient, 'transferItems'>,
  transfer: string,
  state: ItemState,
  signal?: AbortSignal,
  enough: (page: readonly TransferItem[]) => boolean = () => false,
): Promise<TransferItem[]> {
  const all: TransferItem[] = []
  let cursor: string | null = null
  for (let page = 0; page < mostPages; page++) {
    const { items, next } = await client.transferItems(transfer, { state, cursor }, signal)
    all.push(...items)
    if (next === null || enough(items)) break
    cursor = next
  }
  return all
}
