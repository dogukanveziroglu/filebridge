import { type ReactNode, useEffect, useRef } from 'react'
import { linkTo, navigate } from '../../app/router'
import { Name } from '../../components/Name'
import { Tabs } from '../../components/Tabs'
import { wrongPasswordOf } from '../../engine/lens'
import { canSignInAgain, hasPassword, needsOtherClient, repairAt, repairOf } from '../../engine/signin'
import type { Connection, Transfer } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { useKeptFocus } from '../../lib/focus'
import { formatCount, formatTime, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { Actions } from './Actions'
import { Files } from './Files'
import { type FilterName, filters, filtersFor } from './filters'
import { Dotted, problemTexts, StatusText, TransferBar } from './Parts'
import styles from './TransferDetail.module.css'
import {
  beingFinished,
  connectionsOf,
  conflictText,
  copiesFiles,
  goesOnAnyway,
  hasEnded,
  numbersOf,
  pauseNote,
  reasonOf,
  routeOf,
  shownWarnings,
  statusOf,
  theTrash,
  titleOf,
  tooLateText,
} from './words'

/** One transfer with its files. */
export function TransferDetail({
  transfer,
  connections,
  filter,
}: {
  transfer: Transfer
  connections: readonly Connection[] | null
  filter: FilterName
}) {
  const box = useRef<HTMLDivElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  useKeptFocus(box, () => heading.current)
  // The link in the list had the focus and is gone now.
  useEffect(() => heading.current?.focus(), [])

  const { id, scanned, created_at, finished_at, on_conflict, volume } = transfer
  const reason = reasonOf(transfer, connections)
  const encrypted = transfer.reason ? wrongPasswordOf(transfer.reason, connectionsOf(transfer), connections) : []
  const tooLate = tooLateText(transfer)
  const facts = [
    <StatusText key="status" status={statusOf(transfer)} />,
    ...(goesOnAnyway(transfer) ? [beingFinished] : []),
    ...problemTexts(transfer),
    ...numbersOf(transfer),
  ]
  return (
    <div ref={box} className={styles['detail']}>
      <header>
        <a {...linkTo('transfers', {})} className={styles['back']}>
          <Icon name="left" />
          All transfers
        </a>
        <h1 ref={heading} tabIndex={-1}>
          <Name>{titleOf(transfer, connections)}</Name>
        </h1>
        <div className={styles['actions']}>
          <Actions
            transfer={transfer}
            onRemoved={() => navigate('transfers', {}, { replace: true })}
            onRestoring={(back) => navigate('transfers', { id: back.id })}
          />
        </div>
      </header>

      <section aria-label="State" className={styles['state']}>
        <TransferBar transfer={transfer} />
        <p>
          <Dotted>{facts}</Dotted>
        </p>
        {reason && (
          <div role="status" className={styles['reason']}>
            <h2>{reason.title}</h2>
            {reason.message && <p className="server-text">{reason.message}</p>}
            {reason.next && <p>{reason.next}</p>}
            {volume && (
              <p className={styles['links']}>
                <a {...linkTo('unsent', {})}>Show what was not sent</a>
              </p>
            )}
            {encrypted.map((each) => (
              <p key={each.id} className={styles['links']}>
                <a {...linkTo('connections', { password: each.id })}>{repairOf(each)}</a>
              </p>
            ))}
            {transfer.reason?.code === 'remote_auth_failed' && transfer.reason.details?.asked === undefined && <SignInLinks transfer={transfer} connections={connections} />}
          </div>
        )}
        {tooLate && <p>{tooLate}</p>}
        {transfer.state === 'paused' && pauseNote(transfer) && <p>{pauseNote(transfer)}</p>}
        <Warnings>
          {[
            ...(hasEnded(transfer) && !scanned ? ['Not every folder was read, so there can be files that are not in this list.'] : []),
            ...shownWarnings(transfer),
          ]}
        </Warnings>
        <Warnings areNotes>{transfer.notes}</Warnings>
        <dl>
          {routeOf(transfer, connections).map(({ word, place }) => (
            <Fact key={word} name={capital(word)}>
              {place === theTrash ? capital(place) : place}
            </Fact>
          ))}
          <Fact name="Started">{formatTime(created_at)}</Fact>
          {finished_at !== null && <Fact name={transfer.state === 'cancelled' ? 'Cancelled' : 'Ended'}>{formatTime(finished_at)}</Fact>}
          {/* Programs replace files, and if somebody else has changed one, both stay. */}
          {on_conflict !== '' && !volume && <Fact name="If a name exists already">{conflictText(on_conflict)}</Fact>}
        </dl>
      </section>

      <div className={styles['files']}>
        <Tabs
          label={copiesFiles(transfer) ? 'Files by state' : 'Entries by state'}
          tabs={filtersFor(transfer, filter).map((name) => {
            const { label, count } = filters[name]
            return { id: name, label: label(transfer), ...(count && { extra: formatCount(count(transfer)) }) }
          })}
          value={filter}
          onChange={(name) => navigate('transfers', { id, show: name === 'all' ? null : name }, { replace: true })}
        >
          <Files key={filter} transfer={transfer} filter={filter} />
        </Tabs>
      </div>
    </div>
  )
}

/**
 * Where the user can sign in. The reason names only a server on the way to a connection. Otherwise each one that can sign in
 * again has a link, and the page with all of them is for passwords.
 */
function SignInLinks({ transfer, connections }: { transfer: Transfer; connections: readonly Connection[] | null }) {
  const between = connections?.find(({ id }) => id === transfer.reason?.details?.connection)
  if (between && transfer.reason) {
    return (
      <p className={styles['links']}>
        <a {...linkTo('connections', repairAt(between, transfer.reason))}>{repairOf(between)}</a>
      </p>
    )
  }
  const used = connectionsOf(transfer)
  const others = connections?.filter(({ id, built_in: builtIn }) => used.has(id) && !builtIn) ?? []
  const again = others.filter(canSignInAgain)
  const asked = again.filter((connection) => transfer.reason && needsOtherClient(transfer.reason, connection))
  return (
    <p className={styles['links']}>
      {again.map((connection) => {
        const { id, label } = connection
        return asked.length === 1 && asked[0] === connection ? (
          <a key={id} {...linkTo('connections', { sign_in: id, client: 'new' })}>
            Sign in to “{visibleText(label)}” with another client id
          </a>
        ) : (
          <a key={id} {...linkTo('connections', { sign_in: id })}>
            Sign in again to “{visibleText(label)}”
          </a>
        )
      })}
      {(again.length === 0 || again.length < others.length || again.some(hasPassword)) && <a {...linkTo('connections', { at: others[0]?.id })}>Open Connections</a>}
    </p>
  )
}

const capital = (text: string) => text.slice(0, 1).toUpperCase() + text.slice(1)

function Fact({ name, children }: { name: string; children: string }) {
  return (
    <div>
      <dt>{name}</dt>
      <dd>
        <Name>{children}</Name>
      </dd>
    </div>
  )
}

/** What the engine warns about, or only notes. Many of them are folded up, so that they leave room for the files. */
function Warnings({ children: warnings, areNotes = false }: { children: readonly string[]; areNotes?: boolean }) {
  if (warnings.length === 0) return null
  const list: ReactNode = (
    <ul>
      {warnings.map((text, index) => (
        // The same text can be there twice, for two folders.
        <li key={index}>{visibleText(text)}</li>
      ))}
    </ul>
  )
  return (
    <div className={cx(styles['warnings'], areNotes && styles['notes'])}>
      <Icon name={areNotes ? 'info' : 'warning'} />
      {warnings.length < 4 ? (
        list
      ) : (
        <details>
          <summary>{plural(warnings.length, areNotes ? 'note' : 'warning')}</summary>
          {list}
        </details>
      )}
    </div>
  )
}
