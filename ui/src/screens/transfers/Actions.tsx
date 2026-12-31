import { useEffect, useState } from 'react'
import { showBlocking } from '../../app/blocked'
import { navigate, stay } from '../../app/router'
import { TransferSpeedDialog } from '../../app/Speed'
import { Button, IconButton } from '../../components/Button'
import { CodeDialog } from '../../components/CodeDialog'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { toast, toastError } from '../../components/Toast'
import { TrustDialog } from '../../components/TrustDialog'
import type { EngineClient } from '../../engine/client'
import { isAbort, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { readItems } from '../../engine/items'
import { readUntilAnswered } from '../../engine/reading'
import { needsUser } from '../../engine/store'
import type { Challenge, Transfer, TransferItem, Trash } from '../../engine/types'
import type { IconName } from '../../icons/Icon'
import { formatCount, plural } from '../../lib/format'
import { useMediaQuery } from '../../lib/media'
import { stepsTo } from '../files/place'
import { openQuestion } from './question'
import { cancelText, connectionsOf, copiesFiles, countOf, failedOf, hasEnded, isBeingFinished, isFromPage, isOnlyLate, isTooEarly, needsALook, oldVersionsOf, pauseNote, unsettledOf } from './words'

type ActionName = 'pause' | 'resume' | 'cancel' | 'retry' | 'open' | 'remove' | 'solve' | 'restore' | 'speed'

/** How long the way to the trash waits for the engine to say which list it leads to. */
const patience = 3_000

const oldVersionsTip = 'The files that were replaced went to the trash. What is still there can be put back one by one, or deleted for good.'

const deletedTip = (n: number) => `Everything that programs have deleted in this folder within the hour: ${plural(n, 'thing')}`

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
  const [asking, setAsking] = useState<'cancel' | 'remove' | 'speed' | null>(null)
  const [question, setQuestion] = useState<Challenge | null>(null)
  const [seen, setSeen] = useState<string | null>(null)
  const [signingIn, setSigningIn] = useState<string | null>(null)
  const { id, operation, state, reason, files, in_trash: inTrash } = transfer
  const ended = hasEnded(transfer)
  const failed = failedOf(transfer)
  const isLate = useIsLate(transfer)
  const narrow = useMediaQuery('(max-width: 719px)')
  const isTooLate = isBeingFinished(transfer)
  // Programs have asked for it one by one, and their answers were given long ago.
  const isOfPrograms = operation === 'volume'
  // The engine still has them, and nobody else has to: they can be from a stick or another computer.
  const isKept = isFromPage(transfer) && state === 'finished' && failed > 0
  // The transfer can end while the question is open, or get so far that nothing goes back, and then there is nothing to
  // cancel. The question must not come back by itself either, when failed files are tried again.
  if (asking !== null && ((asking === 'remove') !== ended || (asking === 'cancel' && isTooLate))) setAsking(null)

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
    const isStillHere = stay()
    const unsettled = unsettledOf(transfer)
    const back = await store.restoreTransfer(id)
    // The new transfer does not have what is still on its way into the trash.
    if (unsettled !== null) toast({ text: `Not everything can be put back yet. ${unsettled}`, tone: 'danger' })
    if (isStillHere()) onRestoring?.(back)
  }
  const remove = async () => {
    const isStillHere = stay()
    await store.removeTransfer(id)
    if (isStillHere()) onRemoved?.()
  }
  // What has failed can be something else by now than what the user has agreed to, and nobody can undo it.
  // So it is chosen again there, and the question has the present numbers.
  const openTrash = async () => {
    if (operation !== 'erase') {
      navigate('trash', { connection: transfer.sources[0]?.connection })
      return
    }
    const [connection, ...others] = connectionsOf(transfer)
    const only = others.length === 0 ? connection : undefined
    const isHere = stay()
    // If there is no answer, the trash says why.
    const show = await listWithFailed(store.client, id, only).catch(() => undefined)
    if (isHere()) navigate('trash', { connection: only, show })
  }
  const goOn = async () => {
    if (!isOfPrograms) await store.resumeTransfer(id) // what programs do goes on by itself
  }
  const review = async () => {
    const found = await openQuestion(store.client, transfer, seen)
    setQuestion(found)
    if (found === null) await goOn()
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
          ? button('solve', 'key', reason.details?.challenge?.certificate ? 'Review the certificate' : 'Review the server key', () => run('solve', review))
          : reason?.code === 'code_required' && reason.details?.sign_in !== undefined
            ? button('solve', 'key', 'Sign in', () => setSigningIn(reason.details?.sign_in ?? null))
            : !isOfPrograms && button('solve', 'refresh', 'Try again', () => run('solve', goOn)))}
      {failed > 0 &&
        !isOfPrograms &&
        state !== 'cancelled' &&
        (!compact || ended) &&
        (operation === 'erase' || isLate
          ? button('open', 'right', 'Open the trash', () => run('open', openTrash))
          : button('retry', 'refresh', `Retry the ${failed === 1 ? 'one' : formatCount(failed)} that failed`, () =>
              run('retry', () => store.retryTransfer(id)),
            ))}
      {/* A copy cannot be undone as a whole: the old files would come back beside the new ones. One file of programs can wait for
          days, and until then their work has not ended. */}
      {(ended || isOfPrograms) && files.replaced > 0 && button('open', 'right', 'Old versions', () => navigate('trash', oldVersionsOf(transfer)), oldVersionsTip)}
      {(ended || isOfPrograms) &&
        inTrash > 0 &&
        !isTooEarly(transfer) &&
        button('restore', 'putBack', transfer.originals === null ? 'Put back' : 'Put the originals back', () => run('restore', putBack), isOfPrograms ? deletedTip(inTrash) : undefined)}
      {!ended &&
        !isOfPrograms &&
        (state === 'paused'
          ? button('resume', 'play', 'Resume', () => run('resume', () => store.resumeTransfer(id)))
          : button('pause', 'pause', 'Pause', () => run('pause', () => store.pauseTransfer(id)), pauseNote(transfer)))}
      {/* A list has no room for it, and there the limit for everything is next to it. */}
      {!compact && !ended && !isOfPrograms && copiesFiles(transfer) && button('speed', 'settings', 'Limit the speed…', () => setAsking('speed'))}
      {ended
        ? button('remove', 'close', 'Remove from the list', () => {
            if (failed > 0 || needsALook(transfer)) setAsking('remove')
            else run('remove', remove)
          })
        : !isTooLate && !isOfPrograms && button('cancel', 'stop', 'Cancel', () => setAsking('cancel'))}

      {asking === 'speed' && <TransferSpeedDialog transfer={transfer} onClose={() => setAsking(null)} />}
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
            {failed > 0
              ? `${whatFailed(transfer)} failed. ` +
                (operation === 'erase'
                  ? 'The page “Trash” has the reasons too.'
                  : 'Only this list says which ones, and that goes away with it.')
              : 'There is something that you should know about this transfer. Only this list says what, and that goes away with it.'}
          </p>
          {isKept && <p>filebridge has kept what failed for another try, and deletes that with the transfer. To copy it later, you have to upload it again.</p>}
          {inTrash > 0 || files.replaced > 0 || operation === 'erase' ? (
            <p>What is in the trash stays there, and you find it under “Trash”.</p>
          ) : (
            !isKept && <p>No file is deleted.</p>
          )}
        </ConfirmDialog>
      )}
      {/* The engine goes on by itself with everything that waits for this server. */}
      {signingIn !== null && <CodeDialog connection={signingIn} onSignedIn={() => setSigningIn(null)} onClose={() => setSigningIn(null)} />}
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
            goOn().catch(() => {})
          }}
        />
      )}
    </>
  )
}

const hasOther = (items: readonly TransferItem[]) => items.some(({ error }) => error?.code !== 'changed')

/**
 * Whether another try would do nothing, because all that has failed are originals in the trash that somebody has to
 * look at first. One of them can also be there without anybody having seen it, and then a try looks again.
 */
function useIsLate(transfer: Transfer): boolean {
  const { client } = useEngine()
  const { id, originals, finished_at: end } = transfer
  const [open, setOpen] = useState<string | null>(null)
  // After another try it can be another original, or the same one for another reason.
  const which = isOnlyLate(transfer) ? `${id} ${originals?.failed} ${end}` : null
  useEffect(() => {
    if (which === null) return
    return readUntilAnswered(async (signal) => {
      const items = await readItems(client, id, 'failed', signal, hasOther)
      if (!signal.aborted && hasOther(items)) setOpen(which)
    })
  }, [client, id, which])
  return which !== null && which !== open
}

/** "2 of 40 files", "1 of 3 originals", or both. */
function whatFailed(transfer: Transfer): string {
  const { files, originals } = transfer
  return [
    files.failed > 0 && `${formatCount(files.failed)} of ${countOf(transfer, files.total)}`,
    originals !== null && originals.failed > 0 && `${formatCount(originals.failed)} of ${plural(originals.total, 'original')}`,
  ]
    .filter(Boolean)
    .join(' and ')
}

/**
 * Which list of the trash has what an erase could not delete, as the address says it: that of the old versions, or
 * undefined for the first one, which has all folders. Both are read at once until one of them has the thing itself.
 */
async function listWithFailed(client: EngineClient, transfer: string, connection: string | undefined): Promise<'replaced' | undefined> {
  const end = new AbortController()
  const signal = AbortSignal.any([AbortSignal.timeout(patience), end.signal])
  const { items } = await client.transferItems(transfer, { state: 'failed' }, signal)
  const failed = new Set(items.map(({ source }) => `${source.connection}:${source.path}`))
  const around = new Set(items.flatMap(({ source }) => stepsTo(source.path).map((path) => `${source.connection}:${path}`)))
  /** The first list was read to its end, and has neither the thing nor a folder around it. */
  let isElsewhere = false
  const find = async (show: 'replaced' | undefined) => {
    let hasFolder = false
    let cursor: string | null = null
    do {
      const page: Trash = await client.trash({ connection: connection ?? null, replaced: show !== undefined, cursor }, signal)
      const places = page.entries.map((entry) => `${entry.connection}:${entry.place}`)
      if (places.some((place) => failed.has(place))) return show
      hasFolder ||= places.some((place) => around.has(place))
      cursor = page.next
    } while (cursor !== null)
    if (show === undefined) isElsewhere = !hasFolder
    throw new Error('it is not in this list')
  }
  try {
    return await Promise.any([find('replaced'), find(undefined)])
  } catch (err) {
    if (isElsewhere && signal.aborted) return 'replaced' // there was no time for the end of that one
    throw err
  } finally {
    end.abort()
  }
}
