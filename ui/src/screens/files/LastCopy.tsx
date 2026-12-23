import { linkTo } from '../../app/router'
import { IconButton } from '../../components/Button'
import { ProgressBar } from '../../components/Progress'
import { errorTitle } from '../../engine/errors'
import { useConnections, useTransfers } from '../../engine/hooks'
import { needsUser } from '../../engine/store'
import type { Transfer } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatCount, formatPercent, formatSpeed, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { needsALook, placeName, statusOf } from '../transfers/words'
import styles from './Files.module.css'

/**
 * What has become of the copy that was started here last. A very large one has several
 * transfers. All others are on their own screen. What was `leftOut` is in none of them, so only
 * this line knows of it.
 */
export function LastCopy({
  started,
  leftOut,
  onClose,
}: {
  started: readonly Transfer[]
  leftOut: string
  onClose: () => void
}) {
  const { data } = useTransfers()
  const { data: connections } = useConnections()
  // Without the list, the answers to the requests are all that is known.
  const parts = data ? data.filter(({ id }) => started.some((each) => each.id === id)) : started
  // If one was taken off the list, nobody can say any more how the whole copy went.
  const copy = parts.length === started.length ? together(parts) : null
  // Without the changing numbers, which would never let a screen reader finish.
  const news =
    copy?.state === 'active'
      ? `Copying ${plural(copy.sources.length, 'entry', 'entries')} to ${visibleText(placeName(copy.target, connections))}`
      : copy && describeTransfer(copy).text
  return (
    <>
      {/* Always there, because screen readers only follow a region that they know already. */}
      <p role="status" className="visually-hidden">
        {copy && <span key={copy.id}>{news}</span>}
      </p>
      {copy && <Line copy={copy} parts={parts.length} complete={leftOut === ''} onClose={onClose} />}
      {copy && leftOut !== '' && (
        <p className={styles['leftOut']}>
          <Icon name="warning" />
          {leftOut}
        </p>
      )}
    </>
  )
}

function Line({
  copy,
  parts,
  complete,
  onClose,
}: {
  copy: Transfer
  parts: number
  complete: boolean
  onClose: () => void
}) {
  const { text, tone: own } = describeTransfer(copy)
  const tone = own === 'ok' && !complete ? 'warn' : own
  const { bytes, scanned, state, speed } = copy
  const running = state === 'active' || state === 'waiting' || state === 'paused'
  const part = scanned && bytes.total > 0 ? bytes.done / bytes.total : null
  return (
    <div role="group" aria-label="Last copy" className={styles['last']}>
      {tone && (
        <span className={styles[tone]}>
          <Icon name={tone === 'ok' ? 'ok' : tone === 'warn' ? 'warning' : 'error'} />
        </span>
      )}
      {running && (
        <span className={styles['progress']}>
          <ProgressBar label="This copy" value={state === 'active' ? part : (part ?? 0)} tone={state === 'active' ? 'accent' : 'quiet'} />
        </span>
      )}
      <span className={styles['lastText']}>
        {[
          text,
          // All bytes can be there before the files have been verified.
          running && part !== null && (part < 1 ? formatPercent(part) : 'verifying'),
          state === 'active' && speed > 0 && formatSpeed(speed),
        ]
          .filter(Boolean)
          .join(' · ')}
      </span>
      {parts === 1 ? (
        <a {...linkTo('transfers', { id: copy.id })}>Show details</a>
      ) : (
        <a {...linkTo('transfers', {})}>Show the transfers</a>
      )}
      <IconButton icon="close" label="Hide this copy" onClick={onClose} />
    </div>
  )
}

// What the user has to know first. A state that this page does not know comes before these.
const order = ['waiting', 'paused', 'active', 'cancelled', 'finished']
const rank = (transfer: Transfer) => (needsUser(transfer) ? -2 : order.indexOf(transfer.state))

/** The transfers of one copy as a single one: all numbers added up, in the worst of their states. */
export function together(parts: readonly Transfer[]): Transfer | null {
  const [worst] = parts.toSorted((a, b) => rank(a) - rank(b))
  if (!worst) return null
  const sum = (value: (part: Transfer) => number) => parts.reduce((total, part) => total + value(part), 0)
  return {
    ...worst,
    id: parts.map(({ id }) => id).join(),
    sources: parts.flatMap(({ sources }) => sources),
    scanned: parts.every(({ scanned }) => scanned),
    files: {
      total: sum(({ files }) => files.total),
      done: sum(({ files }) => files.done),
      skipped: sum(({ files }) => files.skipped),
      failed: sum(({ files }) => files.failed),
    },
    bytes: { total: sum(({ bytes }) => bytes.total), done: sum(({ bytes }) => bytes.done) },
    speed: sum(({ speed }) => speed),
    warnings: parts.flatMap(({ warnings }) => warnings),
  }
}

type Tone = 'ok' | 'warn' | 'danger'

const join = (...parts: (string | false)[]) => parts.filter(Boolean).join(', ')

/** A transfer in a few words. "Finished" alone would hide that files have failed. */
export function describeTransfer(transfer: Transfer): { text: string; tone: Tone | null } {
  const { state, reason, scanned, files } = transfer
  const failed = files.failed > 0 && `${formatCount(files.failed)} failed`
  const skipped = files.skipped > 0 && `${formatCount(files.skipped)} skipped`
  const tone = files.failed > 0 ? 'danger' : null
  switch (state) {
    case 'active':
      return {
        text: scanned
          ? join(`${formatCount(files.done)} of ${plural(files.total, 'file')} copied`, skipped, failed)
          : join(`Reading the folders: ${plural(files.total, 'file')} so far`, failed),
        tone,
      }
    case 'waiting': {
      const why = reason ? `: ${errorTitle(reason)}` : ''
      return needsUser(transfer)
        ? { text: `The copy needs you${why}`, tone: 'danger' }
        : { text: `The copy is waiting${why}`, tone: tone ?? 'warn' }
    }
    case 'paused':
      return { text: join('The copy is paused', failed), tone }
    case 'cancelled':
      return { text: join(`Cancelled: ${plural(files.done, 'file')} copied`, failed), tone: tone ?? 'warn' }
    case 'finished': {
      // The screen of the transfers must not say anything else about the same transfer.
      const status = statusOf(transfer)
      const text = join(`${plural(files.done, 'file')} copied`, skipped, failed)
      if (tone === null && needsALook(transfer)) {
        if (status.tone === 'danger') return { text: `${status.text}: ${text}`, tone: 'danger' }
        return { text: `${text}, with warnings`, tone: 'warn' }
      }
      if (files.total === 0) return { text: 'There were no files to copy', tone: 'warn' }
      return { text, tone: tone ?? (status.tone === 'ok' ? 'ok' : 'warn') }
    }
    default:
      // A newer engine can have states that this page does not know.
      return { text: 'The copy is in the list of transfers', tone }
  }
}
