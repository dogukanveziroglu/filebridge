import { Activity, type ReactNode, useEffect, useRef, useState } from 'react'
import { navigate, useQuery } from '../../app/router'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { toastError } from '../../components/Toast'
import { isAbort, toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import type { Transfer } from '../../engine/types'
import { focusTitle } from '../../lib/focus'
import { filterNamed } from './filters'
import styles from './index.module.css'
import { OldNote } from './Parts'
import { TransferDetail } from './TransferDetail'
import { TransferList } from './TransferList'
import { connectionsOf, failedOf, shownWarnings } from './words'

/** The list of all transfers, or with "id" in the address one of them with its files. */
export function TransfersScreen() {
  const query = useQuery('transfers')
  const id = query.get('id')
  const { data: transfers } = useTransfers()
  const { data: connections } = useConnections()
  const box = useRef<HTMLDivElement>(null)
  useNewConnections()

  // Back in the list, the keyboard goes on at the transfer that was open, if it is still there. The other way, the
  // list is hidden with what had the focus, and the title gets it, also if there is no such transfer any more.
  const last = useRef(id)
  useEffect(() => {
    const before = last.current
    last.current = id
    if (id === before) return
    const row = id === null && box.current?.querySelector<HTMLElement>(`[data-transfer="${CSS.escape(before ?? '')}"]`)
    if (row) row.focus()
    else focusTitle(box.current)
  }, [id])

  const transfer = transfers?.find((each) => each.id === id)
  return (
    <div ref={box} className={styles['box']}>
      {/* The list stays below an open transfer, with its place of scrolling. */}
      <Activity mode={id === null ? 'visible' : 'hidden'}>
        <Screen title="Transfers" nextFocus={linkNear} actions={<ClearButton />}>
          <Transfers>
            {transfers?.length === 0 ? (
              <EmptyState icon="transfers" title="No transfers" action={<Button onClick={() => navigate('files')}>Open Files</Button>}>
                To start one, select files or folders in Files and copy, move or delete them. You can follow them here.
              </EmptyState>
            ) : (
              <TransferList transfers={transfers ?? []} connections={connections} />
            )}
          </Transfers>
        </Screen>
      </Activity>
      {transfer && (
        <TransferDetail key={transfer.id} transfer={transfer} connections={connections} filter={filterNamed(query.get('show'))} />
      )}
      {id !== null && !transfer && (
        <Screen title="Transfer">
          <Transfers>
            <EmptyState
              title="This transfer is not in the list"
              action={<Button onClick={() => navigate('transfers', {}, { replace: true })}>Show all transfers</Button>}
            >
              It was removed from the list, or the address is wrong. Removing a transfer deletes nothing that was copied.
            </EmptyState>
          </Transfers>
        </Screen>
      )}
    </div>
  )
}

/** Whether a transfer can leave the list without a question. */
const isFine = (transfer: Transfer) =>
  transfer.state === 'finished' && failedOf(transfer) === 0 && shownWarnings(transfer).length === 0 && !transfer.originals?.unclear

/** Takes everything off the list that needs nobody to look at it. */
function ClearButton() {
  const store = useEngine()
  const { data: transfers } = useTransfers()
  const [busy, setBusy] = useState(false)
  if (!transfers?.some(isFine)) return null
  const removeAll = async () => {
    // The engine leaves everything with a warning in the list, also a second copy, of which this page shows none.
    const others = transfers.filter((each) => isFine(each) && each.warnings.length > 0)
    await store.clearTransfers()
    for (const { id } of others) {
      await store.removeTransfer(id).catch((err: unknown) => {
        if (toEngineError(err).code !== 'not_found') throw err // another window can have been faster
      })
    }
  }
  const clear = () => {
    setBusy(true)
    removeAll()
      .catch((err: unknown) => {
        if (!isAbort(err)) toastError(toEngineError(err))
      })
      .finally(() => setBusy(false))
  }
  const tip =
    'Only from this list: no file is deleted, and what is in the trash stays there. Transfers with failures or warnings stay, and so do cancelled ones.'
  return (
    <Button icon="close" busy={busy} onClick={clear} data-tip={tip} aria-description={tip}>
      Remove finished ones
    </Button>
  )
}

/** The link of the row that something was in, or of the row next to one that is gone. */
function linkNear(near: Element) {
  return near.closest('li')?.querySelector<HTMLElement>('[data-transfer]')
}

/** Its children, once the transfers have been read. Until then nobody knows whether there are any. */
function Transfers({ children }: { children: ReactNode }) {
  const { refresh } = useEngine()
  const { data, error } = useTransfers()
  if (data === null) {
    if (error) return <ErrorPanel title="The transfers could not be read" error={error} onRetry={refresh} />
    return <Loading>Reading the transfers…</Loading>
  }
  return (
    <>
      {error && <OldNote error={error} onRetry={refresh} />}
      {children}
    </>
  )
}

/**
 * Reads the connections again when a transfer uses one that is not known. Another program can
 * add a connection and use it at once, and there is no event for that.
 */
function useNewConnections(): void {
  const { refresh } = useEngine()
  const { data: transfers } = useTransfers()
  const { data: connections } = useConnections()
  const used = new Set(transfers?.flatMap((transfer) => [...connectionsOf(transfer)]))
  for (const { id } of connections ?? []) used.delete(id)
  const unknown = connections === null ? '' : [...used].toSorted().join(' ')
  // Only once for the same ones: the connection can have been deleted, too.
  useEffect(() => {
    if (unknown !== '') refresh()
  }, [unknown, refresh])
}
