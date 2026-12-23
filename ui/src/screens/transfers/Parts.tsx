import { type ReactNode, Fragment } from 'react'
import { Button } from '../../components/Button'
import { ProgressBar } from '../../components/Progress'
import type { EngineError } from '../../engine/errors'
import type { Transfer } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { sentence } from '../../lib/text'
import styles from './Parts.module.css'
import { hasEnded, problemsOf, progressOf, type Status } from './words'

/** The state in words with its icon, in the colour of the state. */
export function StatusText({ status: { tone, icon, text } }: { status: Status }) {
  return (
    <span className={cx(styles['status'], styles[tone])}>
      <Icon name={icon} />
      {text}
    </span>
  )
}

/** Stands above a list that is still shown although it could not be read again. */
export function OldNote({ error, onRetry }: { error: EngineError; onRetry: () => void }) {
  return (
    <div role="alert" className={styles['old']}>
      <Icon name="warning" />
      <p className="server-text">This list could not be read again and may be old. {sentence(error.message)}</p>
      <Button onClick={onRetry}>Try again</Button>
    </div>
  )
}

/** Failed and skipped files and warnings, in short. */
export function problemTexts(transfer: Transfer): ReactNode[] {
  return problemsOf(transfer).map(({ tone, text }) => (
    <strong key={tone} className={cx(styles['problem'], styles[tone])}>
      {text}
    </strong>
  ))
}

/** Short pieces of text on one line, with dots between them. */
export function Dotted({ children }: { children: readonly ReactNode[] }) {
  return children.map((part, index) => (
    // The pieces have no other identity than their place.
    <Fragment key={index}>
      {index > 0 && ' · '}
      {part}
    </Fragment>
  ))
}

/**
 * The bar of a transfer that has not ended. An ended one has none, because a full or almost
 * full bar would look like success. Its place stays, so that the rows below do not move.
 */
export function TransferBar({ transfer }: { transfer: Transfer }) {
  const progress = progressOf(transfer)
  // Without a number the bar moves, which is only right while something is going on.
  const shown = !hasEnded(transfer) && (progress !== null || transfer.state === 'active')
  return (
    <span className={styles['bar']}>
      {shown && <ProgressBar label="Progress" value={progress} tone={transfer.state === 'active' ? 'accent' : 'quiet'} />}
    </span>
  )
}
