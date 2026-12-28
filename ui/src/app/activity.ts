import { needsUser } from '../engine/store'
import type { Transfer } from '../engine/types'
import { failedOf, needsALook } from '../screens/transfers/words'

/** What all transfers together are doing. */
export interface Activity {
  /** Transfers that do something now. */
  active: number
  /** Waiting for something that comes back by itself, such as a server. */
  waiting: number
  /** Waiting until the user does something. */
  stuck: number
  paused: number
  /** Files and other entries that have failed, in transfers that are still in the list. */
  failed: number
  /** Transfers without failed files that have a warning, or that did not look at everything. */
  warned: number
  /**
   * The part of the active transfers that is done, never 1 because they still run. Null while a
   * folder is still being read. Only copies count: what the server does by itself has no bytes.
   */
  progress: number | null
  /** Bytes per second. */
  speed: number
}

export function summarise(transfers: readonly Transfer[]): Activity {
  const active = transfers.filter((t) => t.state === 'active')
  const waiting = transfers.filter((t) => t.state === 'waiting')
  const total = sum(active, (t) => t.bytes.total)
  const known = active.length > 0 && active.every((t) => t.scanned) && total > 0
  return {
    active: active.length,
    waiting: waiting.filter((t) => !needsUser(t)).length,
    stuck: waiting.filter(needsUser).length,
    paused: transfers.filter((t) => t.state === 'paused').length,
    failed: sum(transfers, (t) => (t.state === 'cancelled' ? 0 : failedOf(t))),
    warned: transfers.filter((t) => t.state !== 'cancelled' && failedOf(t) === 0 && needsALook(t)).length,
    progress: known ? Math.min(0.99, sum(active, (t) => t.bytes.done) / total) : null,
    speed: sum(active, (t) => t.speed),
  }
}

function sum(transfers: readonly Transfer[], value: (transfer: Transfer) => number): number {
  return transfers.reduce((total, transfer) => total + value(transfer), 0)
}
