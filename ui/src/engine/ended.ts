import type { EngineStore } from './store'
import type { ErrorPayload, Transfer } from './types'

/**
 * A transfer when it has ended. Null if that takes longer than `ms`, or if it has to wait for
 * something, which nobody can say the length of. With `onWait`, that is told once, and does not end it.
 */
export function whenEnded(store: EngineStore, id: string, ms: number, onWait?: () => void): Promise<Transfer | null> {
  return new Promise((resolve) => {
    let hasWaited = false
    const finish = (result: Transfer | null) => {
      clearTimeout(timer)
      unsubscribe()
      resolve(result)
    }
    const look = () => {
      const transfer = store.getState().transfers.data?.find((each) => each.id === id)
      if (transfer === undefined || transfer.state === 'active') return
      if (transfer.finished_at !== null || onWait === undefined) {
        finish(transfer.finished_at === null ? null : transfer)
      } else if (!hasWaited) {
        hasWaited = true
        onWait()
      }
    }
    const timer = setTimeout(() => finish(null), ms)
    const unsubscribe = store.subscribe(look)
    look()
  })
}

/** Why the first of the failed things in a transfer has failed. */
export async function failureOf(store: EngineStore, id: string, signal?: AbortSignal): Promise<ErrorPayload | null> {
  const { items } = await store.client.transferItems(id, { state: 'failed' }, signal)
  return items[0]?.error ?? null
}
