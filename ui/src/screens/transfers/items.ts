import type { EngineClient } from '../../engine/client'
import { PagedList, type Waits } from '../../engine/pages'
import type { ItemState, TransferItem } from '../../engine/types'

/** The files of one transfer. `states` are the ones to show, and undefined stands for all of them. */
export class ItemList extends PagedList<TransferItem> {
  constructor(client: EngineClient, transfer: string, states: readonly (ItemState | undefined)[], waits?: Waits) {
    super(
      states.map((state) => (cursor, signal) => client.transferItems(transfer, { ...(state && { state }), cursor }, signal)),
      undefined,
      waits,
    )
  }
}
