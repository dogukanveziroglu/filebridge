import { useState } from 'react'
import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { toast, toastError } from '../../components/Toast'
import { isAbort, toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import type { Connection, Transfer } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { visibleText } from '../../lib/text'
import { cancelText, connectionsOf, countOf, hasEnded, numbersOf, reasonOf, titleOf } from '../transfers/words'
import styles from './Trash.module.css'

/**
 * What is being deleted for good from the trash of a connection, or with null from all of them, and the way to
 * stop it. The lines are below the list, so that no row moves away from the pointer when they come and go.
 */
export function Erasures({ connection }: { connection: string | null }) {
  const { data } = useTransfers()
  const { data: connections } = useConnections()
  const running =
    data?.filter(
      (each) => each.operation === 'erase' && !hasEnded(each) && (connection === null || connectionsOf(each).has(connection)),
    ) ?? []
  return (
    <div className={styles['erasures']}>
      {/* Always there, because screen readers only follow a region that they know already. Without the changing
          numbers, which would never let them finish. */}
      <div role="status" className="visually-hidden">
        {running.map((each) => (
          <p key={each.id}>{`${stateText(each, connections)}: ${countOf(each, each.files.total)}.`}</p>
        ))}
      </div>
      {running.map((each) => (
        <Erasure key={each.id} transfer={each} />
      ))}
    </div>
  )
}

function stateText(transfer: Transfer, connections: readonly Connection[] | null): string {
  if (transfer.state === 'paused') return 'Deleting for good is paused'
  if (transfer.state !== 'waiting') return 'Deleting for good'
  return `Deleting for good has to wait (${reasonOf(transfer, connections)?.title})`
}

function Erasure({ transfer }: { transfer: Transfer }) {
  const engine = useEngine()
  const { data: connections } = useConnections()
  const [busy, setBusy] = useState(false)
  const stop = async () => {
    setBusy(true)
    try {
      const ended = await engine.cancelTransfer(transfer.id)
      toast({ text: ended.state === 'cancelled' ? `Stopped. ${cancelText(ended)}` : 'It had ended already, so nothing was stopped.' })
    } catch (err) {
      setBusy(false)
      if (!isAbort(err)) toastError(toEngineError(err))
    }
  }
  return (
    <div role="group" aria-label="Deleting for good" className={styles['erasure']}>
      <Icon name="trash" />
      {/* The name comes last, because the end can be cut off. */}
      <p>
        {stateText(transfer, connections)}: {numbersOf(transfer).join(' · ')} · <bdi>{visibleText(titleOf(transfer, connections))}</bdi>
      </p>
      <Button icon="stop" busy={busy} onClick={() => void stop()}>
        Stop
      </Button>
      <a {...linkTo('transfers', { id: transfer.id })}>Show details</a>
    </div>
  )
}
