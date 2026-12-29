import { memo, useId } from 'react'
import { linkTo } from '../../app/router'
import { Name } from '../../components/Name'
import type { Connection, Transfer } from '../../engine/types'
import { Actions } from './Actions'
import { Dotted, problemTexts, StatusText, TransferBar } from './Parts'
import styles from './TransferList.module.css'
import { beingFinished, failedOf, goesOnAnyway, hasEnded, numbersOf, reasonOf, routeOf, statusOf, timeOf, titleOf } from './words'

type Connections = readonly Connection[] | null

/** All transfers in the order of the engine, the newest first. */
export function TransferList({ transfers, connections }: { transfers: readonly Transfer[]; connections: Connections }) {
  return (
    <ul className={styles['list']}>
      {transfers.map((transfer) => (
        <TransferRow key={transfer.id} transfer={transfer} connections={connections} />
      ))}
    </ul>
  )
}

/** One transfer. The row has the same height in every state, or all rows below would jump. */
const TransferRow = memo(function TransferRow({ transfer, connections }: { transfer: Transfer; connections: Connections }) {
  const title = useId()
  const state = useId()
  const ended = hasEnded(transfer)
  const show = ended && failedOf(transfer) > 0 ? 'failed' : null
  // The most important first, because the end can be cut off.
  const reason = reasonOf(transfer, connections)?.title
  const facts = [
    <StatusText key="status" status={statusOf(transfer)} />,
    ...(reason ? [reason] : []),
    ...(goesOnAnyway(transfer) ? [beingFinished] : []),
    ...problemTexts(transfer),
    ...numbersOf(transfer),
    ...(ended ? [timeOf(transfer)] : []),
  ]
  return (
    <li className={styles['row']}>
      <a
        {...linkTo('transfers', { id: transfer.id, show })}
        aria-labelledby={title}
        aria-describedby={state}
        data-transfer={transfer.id}
        className={styles['link']}
      >
        <span id={title} className={styles['title']}>
          <Name>{titleOf(transfer, connections)}</Name>
        </span>
        <span className={styles['places']}>
          {routeOf(transfer, connections).map(({ word, place }) => (
            <span key={word}>
              {word} <Name>{place}</Name>
            </span>
          ))}
        </span>
        <span id={state} className={styles['facts']}>
          <Dotted>{facts}</Dotted>
        </span>
        <TransferBar transfer={transfer} />
      </a>
      <div className={styles['actions']}>
        <Actions transfer={transfer} compact describedBy={title} />
      </div>
    </li>
  )
})
