import { useState } from 'react'
import { showBlocking } from '../../app/blocked'
import { navigate } from '../../app/router'
import { Button, IconButton } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { toastError } from '../../components/Toast'
import { TrustDialog } from '../../components/TrustDialog'
import { isAbort, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { needsUser } from '../../engine/store'
import type { Challenge, Transfer } from '../../engine/types'
import type { IconName } from '../../icons/Icon'
import { formatCount } from '../../lib/format'
import { useMediaQuery } from '../../lib/media'
import { openQuestion } from './question'
import { cancelText, connectionsOf, countOf, hasEnded, needsALook, pauseNote } from './words'

type ActionName = 'pause' | 'resume' | 'cancel' | 'retry' | 'open' | 'remove' | 'solve' | 'restore'

/**
 * What the user can do with a transfer in its present state. In the list, `compact` leaves only
 * the icons where it can, and `describedBy` is the id of the name of the transfer.
 */
export function Actions({
  transfer,
  compact = false,
  describedBy,
  onRemoved,
  onRestoring,
}: {
  transfer: Transfer
  compact?: boolean
  describedBy?: string
  onRemoved?: () => void
  /** Its things are on their way back from the trash, with another transfer. */
  onRestoring?: (transfer: Transfer) => void
}) {
  const store = useEngine()
  const [busy, setBusy] = useState<ActionName | null>(null)
  const [asking, setAsking] = useState<'cancel' | 'remove' | null>(null)
  const [question, setQuestion] = useState<Challenge | null>(null)
  const [seen, setSeen] = useState<string | null>(null)
  const { id, operation, state, reason, files, in_trash: inTrash } = transfer
  const ended = hasEnded(transfer)
  const narrow = useMediaQuery('(max-width: 719px)')
  // The transfer can end while the question is open, and then there is nothing to cancel. The
  // question must not come back by itself either, when failed files are tried again.
  if (asking !== null && (asking === 'remove') !== ended) setAsking(null)

  const run = (name: ActionName, action: () => Promise<unknown>) => {
    setBusy(name)
    action()
      .catch((err: unknown) => {
        const error = toEngineError(err)
        if (!isAbort(err)) toastError(error, showBlocking(error))
      })
      .finally(() => setBusy(null))
  }
  const putBack = async () => {
    const back = await store.restoreTransfer(id)
    onRestoring?.(back)
  }
  const remove = async () => {
    await store.removeTransfer(id)
    onRemoved?.()
  }
  // What has failed can be something else by now than what the user has agreed to, and nobody can undo it.
  // So it is chosen again there, and the question has the present numbers.
  const openTrash = () => {
    const [connection, ...others] = connectionsOf(transfer)
    navigate('trash', { connection: others.length === 0 ? connection : null })
  }
  const review = async () => {
    const found = await openQuestion(store.client, transfer, seen)
    setQuestion(found)
    if (found === null) await store.resumeTransfer(id)
  }

  const button = (name: ActionName, icon: IconName, label: string, onClick: () => void, tip?: string) => {
    // Pause and resume are one button, which keeps the focus. The others must not take the
    // place of each other: a click on "Cancel" could hit "Remove from the list" otherwise.
    const key = name === 'resume' ? 'pause' : name
    const common = { icon, onClick, busy: busy === name, disabled: busy !== null && busy !== name, 'aria-describedby': describedBy }
    if (compact && (name !== 'solve' || narrow)) return <IconButton key={key} {...common} label={label} tip={tip && `${label}. ${tip}`} />
    return (
      <Button key={key} {...common} data-tip={tip} aria-description={tip} {...(name === 'solve' && !compact && { variant: 'primary' })}>
        {label}
      </Button>
    )
  }

  return (
    <>
      {needsUser(transfer) &&
        (reason?.code === 'trust_required'
          ? button('solve', 'key', 'Review the server key', () => run('solve', review))
          : button('solve', 'refresh', 'Try again', () => run('solve', () => store.resumeTransfer(id))))}
      {files.failed > 0 &&
        state !== 'cancelled' &&
        (!compact || ended) &&
        (operation === 'erase'
          ? button('open', 'right', 'Open the trash', openTrash)
          : button('retry', 'refresh', `Retry the ${files.failed === 1 ? 'one' : formatCount(files.failed)} that failed`, () =>
              run('retry', () => store.retryTransfer(id)),
            ))}
      {ended && inTrash > 0 && button('restore', 'putBack', 'Put back', () => run('restore', putBack))}
      {!ended &&
        (state === 'paused'
          ? button('resume', 'play', 'Resume', () => run('resume', () => store.resumeTransfer(id)))
          : button('pause', 'pause', 'Pause', () => run('pause', () => store.pauseTransfer(id)), pauseNote(transfer)))}
      {ended
        ? button('remove', 'close', 'Remove from the list', () => {
            if (files.failed > 0 || needsALook(transfer)) setAsking('remove')
            else run('remove', remove)
          })
        : button('cancel', 'stop', 'Cancel', () => setAsking('cancel'))}

      {asking === 'cancel' && (
        <ConfirmDialog
          title="Cancel this transfer?"
          confirm="Cancel the transfer"
          dismiss="Keep the transfer"
          danger
          onConfirm={() => store.cancelTransfer(id)}
          onClose={() => setAsking(null)}
        >
          <p>{cancelText(transfer)}</p>
          {/* What an erase leaves can be chosen again, and must not go later without a question. */}
          {state !== 'paused' && operation !== 'erase' && <p>A cancelled transfer cannot go on later. If you want that, pause it instead.</p>}
        </ConfirmDialog>
      )}
      {asking === 'remove' && (
        <ConfirmDialog
          title="Remove this transfer from the list?"
          confirm="Remove from the list"
          danger
          onConfirm={remove}
          onClose={() => setAsking(null)}
        >
          <p>
            {files.failed > 0
              ? `${formatCount(files.failed)} of ${countOf(transfer, files.total)} failed. ` +
                (operation === 'erase'
                  ? 'The page “Trash” has the reasons too.'
                  : 'Only this list says which ones, and that goes away with it.')
              : 'There is something that you should know about this transfer. Only this list says what, and that goes away with it.'}
          </p>
          <p>{inTrash > 0 || operation === 'erase' ? 'What is in the trash stays there, and you find it under “Trash”.' : 'No file is deleted.'}</p>
        </ConfirmDialog>
      )}
      {question && (
        <TrustDialog
          key={question.id}
          challenge={question}
          onClose={() => {
            setSeen(question.id)
            setQuestion(null)
          }}
          onAnswered={() => {
            setSeen(question.id)
            setQuestion(null)
            // The engine tries again, and the transfer says what comes out of it.
            store.resumeTransfer(id).catch(() => {})
          }}
        />
      )}
    </>
  )
}
