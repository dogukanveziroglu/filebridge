import { type ReactNode, useEffect, useRef, useState } from 'react'
import { type EngineError, isAbort, isUnsure, toEngineError } from '../engine/errors'
import { Button } from './Button'
import { Dialog } from './Dialog'
import { ErrorPanel } from './ErrorPanel'
import { useOwnClick } from './ownClick'

/**
 * Asks before something that cannot be undone. Name in the title what will happen, and use the
 * same verb on the button. It stays open while `onConfirm` runs and shows its error. If the result is
 * `false`, it stays open too, because there is something else to ask by now. The button takes no click of
 * the pointer that comes before anybody can have read the question.
 */
export function ConfirmDialog({
  title,
  confirm,
  dismiss = 'Cancel',
  danger = false,
  off,
  onConfirm,
  onClose,
  children,
}: {
  title: string
  confirm: string
  /** The other button, for a question where "Cancel" could mean both. */
  dismiss?: string
  danger?: boolean
  /** Why nobody can say yes yet: what the question needs is still on its way. */
  off?: string | undefined
  onConfirm: () => Promise<unknown> | void
  onClose: () => void
  children?: ReactNode
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const isOwnClick = useOwnClick(!busy && off === undefined)
  const first = useRef<HTMLButtonElement>(null)
  // Enter must not delete anything by accident, also when there is another question after an error.
  useEffect(() => {
    if (danger && !busy) first.current?.focus()
  }, [danger, busy])

  const run = async () => {
    setBusy(true)
    setError(null)
    try {
      if ((await onConfirm()) === false) setBusy(false)
      else onClose()
    } catch (err) {
      setBusy(false)
      if (!isAbort(err)) setError(toEngineError(err))
    }
  }

  // Then nobody knows whether the other button still keeps anything.
  const isLost = error !== null && isUnsure(error)
  return (
    <Dialog
      title={title}
      described
      onClose={busy ? wait : onClose}
      footer={
        <>
          <Button ref={first} onClick={onClose} disabled={busy} data-autofocus={danger || undefined}>
            {isLost ? 'Close' : dismiss}
          </Button>
          <Button
            variant={danger ? 'danger' : 'primary'}
            busy={busy}
            off={off}
            data-autofocus={!danger || undefined}
            onClick={(event) => {
              if (isOwnClick(event)) void run()
            }}
          >
            {confirm}
          </Button>
        </>
      }
    >
      {children}
      {error && <ErrorPanel error={error} />}
      {isLost && <p role="alert">It may have happened all the same, so look at the list before you try again.</p>}
    </Dialog>
  )
}

function wait() {
  // The dialog cannot be closed while its action is running.
}
