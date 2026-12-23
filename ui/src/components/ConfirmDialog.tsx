import { type ReactNode, useState } from 'react'
import { type EngineError, isAbort, toEngineError } from '../engine/errors'
import { Button } from './Button'
import { Dialog } from './Dialog'
import { ErrorPanel } from './ErrorPanel'

/**
 * Asks before something that cannot be undone. Name in the title what will happen, and use the
 * same verb on the button. It stays open while `onConfirm` runs and shows its error.
 */
export function ConfirmDialog({
  title,
  confirm,
  dismiss = 'Cancel',
  danger = false,
  onConfirm,
  onClose,
  children,
}: {
  title: string
  confirm: string
  /** The other button, for a question where "Cancel" could mean both. */
  dismiss?: string
  danger?: boolean
  onConfirm: () => Promise<unknown> | void
  onClose: () => void
  children?: ReactNode
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)

  const run = async () => {
    setBusy(true)
    setError(null)
    try {
      await onConfirm()
      onClose()
    } catch (err) {
      setBusy(false)
      if (!isAbort(err)) setError(toEngineError(err))
    }
  }

  return (
    <Dialog
      title={title}
      onClose={busy ? wait : onClose}
      footer={
        <>
          {/* Enter must not delete anything by accident. */}
          <Button onClick={onClose} disabled={busy} data-autofocus={danger || undefined}>
            {dismiss}
          </Button>
          <Button
            variant={danger ? 'danger' : 'primary'}
            busy={busy}
            data-autofocus={!danger || undefined}
            onClick={() => void run()}
          >
            {confirm}
          </Button>
        </>
      }
    >
      {children}
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}

function wait() {
  // The dialog cannot be closed while its action is running.
}
