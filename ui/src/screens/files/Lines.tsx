import { type ReactNode, useEffect, useState } from 'react'
import { linkTo } from '../../app/router'
import { Button, IconButton } from '../../components/Button'
import { ProgressBar } from '../../components/Progress'
import { errorTitle } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import { readItems } from '../../engine/items'
import { isSealed } from '../../engine/lens'
import { readUntilAnswered } from '../../engine/reading'
import { needsUser } from '../../engine/store'
import type { Code, Connection, ErrorPayload, Transfer, TransferItem } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { formatBytes, formatCount, formatPercent, formatSpeed, plural } from '../../lib/format'
import { keysText } from '../../lib/keys'
import { sentence, visibleText } from '../../lib/text'
import {
  cancelledInStore,
  canHaveLeft,
  certainOf,
  copiedText,
  copiesFiles,
  countOf,
  doingOf,
  entryCount,
  failedOf,
  fileWordsFor,
  hasEnded,
  hasLeftTrash,
  isAtOriginals,
  isFromPage,
  isOriginal,
  isTooEarly,
  needsALook,
  nothingLeft,
  objectsText,
  oldVersionsOf,
  originalsText,
  placeName,
  progressOf,
  statusOf,
  titleOf,
  unclearOf,
  unsettledOf,
  upToDate,
  waitsForTarget,
  wordsFor,
} from '../transfers/words'
import { shortened, warningsOf } from '../trash/words'
import { DeleteOriginals, freeSpaceText, useOriginals } from './DeleteOriginals'
import styles from './Files.module.css'
import { Leftovers } from './Leftovers'
import { samePlace } from './place'
import type { Started } from './useTasks'

/**
 * What has become of the things that were started here: a line for the last one, which is at the top,
 * and one for each before it that still runs. A very large copy has several transfers in one line. All
 * others are on their own screen. What was `leftOut` is in none of them, so only its line knows of it.
 */
export function Lines({
  lines,
  isPuttingBack,
  onPutBack,
  onAsk,
  onHide,
  children,
}: {
  lines: readonly Started[]
  /** The way back of these transfers is being asked for. */
  isPuttingBack: (ids: readonly string[]) => boolean
  onPutBack: (ids: readonly string[]) => void
  /** The line with a question that is open, or null. */
  onAsk: (line: Started | null) => void
  onHide: (line: Started) => void
  /** Lines for what is no transfer yet. */
  children: ReactNode
}) {
  const { data } = useTransfers()
  const { data: connections } = useConnections()
  const shown = lines.flatMap((line) => {
    const { started } = line
    // Without the list, the answers to the requests are all that is known.
    const parts = data ? data.filter(({ id }) => started.some((each) => each.id === id)) : started
    // If one was taken off the list, nobody can say any more how the whole of it went.
    const whole = parts.length === started.length ? together(parts) : null
    return whole ? [{ line, whole, parts }] : []
  })
  const reasons = useReasons(shown.map(({ whole }) => whole))
  const isInStore = ({ sources }: Transfer) => connections?.some(({ id, counts }) => counts && sources.some(({ connection }) => connection === id)) ?? false
  const say = (whole: Transfer) => {
    const { item, late } = reasons[endOf(whole)] ?? { late: hasToAsk(whole) ? null : 0 }
    return describeTransfer(whole, item?.error ?? undefined, item, late, connections, isInStore(whole))
  }

  // Without the changing numbers, which would never let a screen reader finish.
  const newsOf = (whole: Transfer): string => {
    if (whole.state !== 'active') return say(whole).text
    const { running } = wordsFor(whole)
    if (isAtOriginals(whole)) return `${copiedText(whole)} ${running} the originals to the trash`
    const [first] = whole.sources
    if (doingOf(whole) === 'rename' && first) return `${running} "${visibleText(nameOf(first.path))}"`
    const what = `${running} ${isFromPage(whole) ? visibleText(titleOf(whole, connections)) : plural(whole.sources.length, 'entry', 'entries')}`
    return whole.target ? `${what} to ${visibleText(placeName(whole.target, connections))}` : what
  }

  return (
    <div className={styles['lines']}>
      {/* Always there, because screen readers only follow a region that they know already. */}
      <p role="status" className="visually-hidden">
        {shown.map(({ whole }) => (
          <span key={whole.id}>{newsOf(whole)}</span>
        ))}
      </p>
      {children}
      {shown.map(({ line, whole, parts }, index) => (
        <Line
          key={whole.id}
          transfer={whole}
          about={say(whole)}
          parts={parts}
          leftOut={line.leftOut}
          note={line.note}
          copies={line.copies && placeName(line.copies, connections)}
          isNewlySealed={isNewlySealed(whole, connections ?? [])}
          isLast={index === 0}
          restoring={isPuttingBack(parts.map(({ id }) => id))}
          onPutBack={() => onPutBack(parts.map(({ id }) => id))}
          onAsk={(isAsking) => onAsk(isAsking ? line : null)}
          onHide={() => onHide(line)}
        />
      ))}
      {/* Last, because it can stay for days, and nobody can hide it. Above the others it would push what has just happened out of sight. */}
      <Leftovers />
    </div>
  )
}

const nameOf = (path: string) => path.slice(path.lastIndexOf('/') + 1)

const kinds: Partial<Record<string, string>> = { copy: 'copy', move: 'move', rename: 'rename', delete: 'deletion', restore: 'restore' }

function Line({
  transfer,
  about: { text, tone: own },
  parts,
  leftOut,
  note,
  copies,
  isNewlySealed,
  isLast,
  restoring,
  onPutBack,
  onAsk,
  onHide,
}: {
  transfer: Transfer
  about: { text: string; tone: Tone | null }
  parts: readonly Transfer[]
  leftOut: string
  note: string | undefined
  /** Where the copies of the originals are that this puts back. */
  copies: string | undefined
  /** It has moved something into an encrypted folder that was not encrypted before. */
  isNewlySealed: boolean
  isLast: boolean
  restoring: boolean
  onPutBack: () => void
  onAsk: (isAsking: boolean) => void
  onHide: () => void
}) {
  const tone = own === 'ok' && leftOut !== '' ? 'warn' : own
  const { bytes, files, scanned, state, speed, operation, originals, in_trash: inTrash } = transfer
  const isCopy = copiesFiles(transfer)
  const [done, total] = isCopy ? [bytes.done, bytes.total] : [files.done, files.total]
  // The bar of a move is not full before the last original has gone.
  const part = originals !== null || transfer.objects !== null ? progressOf(transfer) : scanned && total > 0 ? done / total : null
  const ended = hasEnded(transfer)
  // Only what was looked at in the trash goes for good from here. After a cancellation, one can still be on its way into it.
  const areFine = state === 'finished' && inTrash > 0 && originals?.failed === 0
  const theirs = useOriginals(areFine && parts.length === 1 ? transfer : null)
  const isBack = copies !== undefined && state === 'finished' && files.done > 0
  return (
    <>
      <div role="group" aria-label={`${isLast ? 'Last' : 'Earlier'} ${kinds[doingOf(transfer)] ?? 'transfer'}`} className={cx(styles['last'], ((originals !== null && ended) || unsettledOf(transfer) !== null) && styles['roomy'])}>
        <span className={styles['what']}>
          {tone && (
            <span className={styles[tone]}>
              <Icon name={tone === 'ok' ? 'ok' : tone === 'warn' ? 'warning' : 'error'} />
            </span>
          )}
          {/* A single step of a server is over before a bar could say anything. */}
          {!ended && (isCopy || files.total > 1 || transfer.objects !== null) && (
            <span className={styles['progress']}>
              <ProgressBar label="Progress" value={state === 'active' ? part : (part ?? 0)} tone={state === 'active' ? 'accent' : 'quiet'} />
            </span>
          )}
          <span className={styles['lastText']}>
            {[
              isBack ? `${text}. The copies are still in "${visibleText(copies)}".` : text,
              // All bytes can be there before the files have been verified.
              isCopy && !ended && !isAtOriginals(transfer) && part !== null && (part < 1 ? formatPercent(part) : 'verifying'),
              state === 'active' && speed > 0 && formatSpeed(speed),
            ]
              .filter(Boolean)
              .join(' · ')}
          </span>
        </span>
        {(operation === 'delete' || originals !== null) && ended && inTrash > 0 && !parts.some(isTooEarly) && (
          <Button icon="putBack" busy={restoring} data-tip={keysText('Ctrl+Z')} onClick={onPutBack}>
            {originals === null ? 'Put back' : 'Put the originals back'}
          </Button>
        )}
        {theirs?.canTry && <DeleteOriginals transfer={transfer} limits={theirs.limits} onAsk={onAsk} />}
        {ended && files.replaced > 0 && <a {...linkTo('trash', oldVersionsOf(transfer))}>Old versions</a>}
        {parts.length === 1 ? (
          <a {...linkTo('transfers', { id: transfer.id })}>Show details</a>
        ) : (
          <a {...linkTo('transfers', {})}>Show the transfers</a>
        )}
        <IconButton icon="close" label="Hide this line" onClick={onHide} />
      </div>
      {theirs?.state === 'look' ? (
        <p className={styles['leftOut']}>
          <Icon name="warning" />
          <span>
            Look at the originals in the trash before you delete them for good.{' '}
            <a {...linkTo('trash', { connection: transfer.sources[0]?.connection })}>Open the trash</a>
          </span>
        </p>
      ) : (
        // Nobody is told to delete them by hand before filebridge has looked at them once more.
        ((theirs?.state === 'proven' && !theirs.canTry) || (areFine && parts.length > 1)) && (
          <p className={styles['below']}>
            <Icon name="info" />
            {[
              // Where filebridge deletes, the question before that has them.
              ...shortened(warningsOf(parts), 'The details have all of them.'),
              theirs ? freeSpaceText(theirs.places) : 'To free the space, delete the originals for good on the page “Trash”.',
            ].join(' ')}
          </p>
        )
      )}
      {isNewlySealed && ended && certainOf(transfer) > 0 && (
        <p className={styles['leftOut']}>
          <Icon name="warning" />
          {certainOf(transfer) === transfer.originals?.total ? 'The originals are' : 'Some of the originals are'} in the trash and can still be read there. Delete them for good
          when you have looked at the copies.
        </p>
      )}
      {leftOut !== '' && (
        <p className={styles['leftOut']}>
          <Icon name="warning" />
          {leftOut}
        </p>
      )}
      {note && (
        <p className={styles['below']}>
          <Icon name="info" />
          {note}
        </p>
      )}
    </>
  )
}

/** Whether a move leads into an encrypted folder, and its originals were not in one. */
const isNewlySealed = ({ originals, sources, target }: Transfer, connections: readonly Connection[]) =>
  originals !== null && target !== null && isSealed(target, connections) && sources.some((source) => !isSealed(source, connections))

/** How many of the things that were chosen for a move to another connection have not gone as they should. */
const notMoved = ({ originals }: Transfer) => (originals ? originals.total - originals.done : 0)

/** Whether one reason says why a transfer has not done everything. */
function hasOneReason(transfer: Transfer): boolean {
  const { id, state, files, originals } = transfer
  if (state !== 'finished' || id.includes(',')) return false
  if (originals === null) return !copiesFiles(transfer) && files.failed === 1
  return notMoved(transfer) === 1 || (notMoved(transfer) > 0 && nothingLeft(transfer))
}

/** Whether the line needs to know what the list of a transfer says about it. */
function hasToAsk(transfer: Transfer): boolean {
  const { id, state, originals } = transfer
  return hasOneReason(transfer) || (originals !== null && state === 'finished' && !id.includes(',') && notMoved(transfer) > 0)
}

/** What the list of a transfer says about what has failed: the one reason, and how many originals are in the trash all the same. */
interface Reason {
  item: TransferItem | undefined
  late: number
}

/** One end of a transfer. After another try, there is another one, with other reasons. */
const endOf = ({ id, finished_at: end }: Transfer) => `${id} ${end}`

/**
 * Why single things have failed, by the end of the transfer. A transfer only counts what has failed, and "Not
 * renamed" without a reason would send the user to another screen for one sentence. A copy has
 * many files with many reasons, and those are in its details.
 */
function useReasons(transfers: readonly Transfer[]): Partial<Record<string, Reason>> {
  const engine = useEngine()
  const [found, setFound] = useState<Partial<Record<string, Reason>>>({})
  // What it says about an original depends on whether that is still in the trash.
  const wanted = transfers
    .filter(hasToAsk)
    .map((each) => `${endOf(each)} ${each.in_trash}`)
    .join()
  useEffect(() => {
    const read = async (end: string, signal: AbortSignal) => {
      const transfer = engine.getState().transfers.data?.find((each) => endOf(each) === end)
      if (!transfer) return
      // Only the originals of a move are counted and looked for. Otherwise the first item says it.
      const itemsIn = (state: 'failed' | 'skipped') => readItems(engine.client, transfer.id, state, signal, () => transfer.originals === null)
      const failed = await itemsIn('failed')
      const late = failed.filter((item) => isOriginal(item, transfer) && item.trashed !== null).length
      // What was skipped has stayed too, but only a move to another connection asks why.
      const item = whyStayed(failed, transfer) ?? (transfer.originals ? whyStayed(await itemsIn('skipped'), transfer) : undefined)
      if (!signal.aborted) setFound((all) => ({ ...all, [end]: { item: hasOneReason(transfer) ? item : undefined, late } }))
    }
    const ends = (wanted === '' ? [] : wanted.split(',')).map((each) => readUntilAnswered((signal) => read(each.slice(0, each.lastIndexOf(' ')), signal)))
    return () => {
      for (const end of ends) end()
    }
  }, [engine, wanted])
  return found
}

/**
 * The item that says why something has failed. Of a move to another connection that is the line of an original, or
 * else that of the thing itself: a file in it is only a part of the reason. One that is gone from the trash comes first,
 * because nobody may say then that nothing was moved.
 */
export function whyStayed(items: readonly TransferItem[], transfer: Transfer): TransferItem | undefined {
  if (transfer.originals === null) return items[0]
  const isChosen = ({ source }: TransferItem) =>
    transfer.sources.some(({ connection, path }) => connection === source.connection && path === source.path)
  const originals = items.filter((item) => isOriginal(item, transfer))
  return originals.find(hasLeftTrash) ?? originals[0] ?? items.find(isChosen)
}

// What the user has to know first. A state that this page does not know comes before these.
const order = ['waiting', 'paused', 'active', 'cancelled', 'finished']
const rank = (transfer: Transfer) => (needsUser(transfer) ? -2 : order.indexOf(transfer.state))

/** The transfers of one wish as a single one: all numbers added up, in the worst of their states. */
export function together(parts: readonly Transfer[]): Transfer | null {
  const [worst] = parts.toSorted((a, b) => rank(a) - rank(b))
  if (!worst) return null
  const sum = (value: (part: Transfer) => number) => parts.reduce((total, part) => total + value(part), 0)
  return {
    ...worst,
    target: parts.every(({ target }) => samePlace(target, worst.target)) ? worst.target : null,
    id: parts.map(({ id }) => id).join(),
    sources: parts.flatMap(({ sources }) => sources),
    in_trash: sum((part) => part.in_trash),
    scanned: parts.every(({ scanned }) => scanned),
    files: {
      total: sum(({ files }) => files.total),
      done: sum(({ files }) => files.done),
      skipped: sum(({ files }) => files.skipped),
      failed: sum(({ files }) => files.failed),
      replaced: sum(({ files }) => files.replaced),
      unchanged: sum(({ files }) => files.unchanged),
    },
    bytes: { total: sum(({ bytes }) => bytes.total), done: sum(({ bytes }) => bytes.done) },
    originals: parts.every(({ originals }) => originals === null)
      ? null
      : {
          total: sum(({ originals }) => originals?.total ?? 0),
          done: sum(({ originals }) => originals?.done ?? 0),
          failed: sum(({ originals }) => originals?.failed ?? 0),
          unclear: sum(({ originals }) => originals?.unclear ?? 0),
          bytes: sum(({ originals }) => originals?.bytes ?? 0),
        },
    // Of several transfers that work in an object store, the one that is least far says it.
    objects: parts.find((part) => part.objects !== null && part.state === worst.state)?.objects ?? null,
    speed: sum(({ speed }) => speed),
    warnings: parts.flatMap(({ warnings }) => warnings),
    notes: parts.flatMap(({ notes }) => notes),
  }
}

type Tone = 'ok' | 'warn' | 'danger'

const join = (...parts: (string | false)[]) => parts.filter(Boolean).join(', ')

/**
 * A transfer in a few words. "Finished" alone would hide that files have failed. `failure` is why
 * the only thing that has failed did so, if that is known, and `item` is that thing. `late` is how many of the originals
 * that have failed are in the trash, or null if nobody has looked yet. `isInStore` says that it is in an object store, where
 * a move can fail in the middle.
 */
export function describeTransfer(
  transfer: Transfer,
  failure?: ErrorPayload,
  item?: TransferItem,
  late: number | null = 0,
  connections: readonly Connection[] | null = null,
  isInStore = false,
): { text: string; tone: Tone | null } {
  const { state, reason, scanned, files, originals } = transfer
  const { subject, running } = wordsFor(transfer)
  const { counted } = fileWordsFor(transfer)
  const isRename = doingOf(transfer) === 'rename'
  const isOver = isAtOriginals(transfer)
  const failed = files.failed > 0 && `${formatCount(files.failed)} failed`
  const skipped = files.skipped > 0 && `${formatCount(files.skipped)} skipped`
  const beside = besidesOf(transfer)
  const tone = failedOf(transfer) > 0 ? 'danger' : null
  switch (state) {
    case 'active':
      if (isOver) return { text: `${copiedText(transfer)} ${originalsText(transfer) ?? 'Looking at the originals once more'}`, tone }
      if (transfer.objects !== null) {
        const done = files.total > 1 && `${formatCount(files.done)} of ${countOf(transfer, files.total)} ${counted}`
        return { text: join(objectsText(transfer) ?? running, done, skipped, failed), tone }
      }
      if (isRename) return { text: running, tone }
      return {
        text:
          scanned || !copiesFiles(transfer)
            ? join(`${formatCount(files.done)} of ${countOf(transfer, files.total)} ${counted}`, ...beside, skipped, failed)
            : join(`Reading the folders: ${countOf(transfer, files.total)} so far`, ...beside, failed),
        tone,
      }
    case 'waiting': {
      // What is missing in the target can be the folder or something in it. Only the message says which.
      const why = reason ? `: ${waitsForTarget(transfer) ? sentence(reason.message) : errorTitle(reason, connections)}` : ''
      const soFar = isOver ? `${copiedText(transfer)} ` : ''
      const text = withUnsettled(`${soFar}${subject} ${needsUser(transfer) ? 'needs you' : 'is waiting'}${why}`, transfer)
      return needsUser(transfer) ? { text, tone: 'danger' } : { text, tone: tone ?? 'warn' }
    }
    case 'paused': {
      const text = isOver ? `${copiedText(transfer)} ${subject} is paused` : join(`${subject} is paused`, failed)
      return { text: withUnsettled(text, transfer), tone }
    }
    case 'cancelled': {
      const inStore = cancelledInStore(transfer)
      if (originals !== null) {
        const copied = `Cancelled: ${formatCount(files.done)} of ${plural(files.total, 'file')} ${files.done === 1 ? 'is' : 'are'} copied`
        const originalsAre = [originalsText(transfer), unsettledOf(transfer)].filter((part) => part !== null).join('. ')
        return { text: `${copied}. ${originalsAre || (canHaveLeft(transfer) ? 'Nothing is left to put back' : 'The originals are where they were')}`, tone: tone ?? 'warn' }
      }
      const isEmpty = inStore !== null && files.done + files.failed === 0
      const soFar = isEmpty ? 'Cancelled' : join(`Cancelled: ${countOf(transfer, files.done)} ${counted}`, ...beside, failed)
      return { text: inStore === null ? soFar : `${soFar}. ${inStore}`, tone: tone ?? 'warn' }
    }
    case 'finished':
      return originals === null ? describeFinished(transfer, failure, isInStore) : describeMoved(transfer, item, late)
    default:
      // A newer engine can have states that this page does not know.
      return { text: `${subject} is in the list of transfers`, tone }
  }
}

/** A move can wait or be paused while an original is on its way. The line says then where to look for it. */
function withUnsettled(text: string, transfer: Transfer): string {
  const unsettled = unsettledOf(transfer)
  return unsettled === null ? text : `${text.replace(/\.$/, '')}. ${unsettled}`
}

/** What a copy that replaces says beside the number of its files. */
function besidesOf({ files: { replaced, unchanged } }: Transfer): (string | false)[] {
  return [replaced > 0 && `${formatCount(replaced)} replaced`, unchanged > 0 && `${formatCount(unchanged)} unchanged`]
}

// After one of these, nothing has happened. Other errors can also mean that the answer of the server was lost.
const refusals: readonly Code[] = ['exists', 'changed', 'cannot_move', 'path_not_found', 'not_a_folder', 'remote_denied', 'bad_request', 'in_use']
// In an object store, these two can also come when all copies are there and a part of the originals has gone. The reason says it.
const lateRefusals: readonly Code[] = ['changed', 'remote_denied']

function describeFinished(transfer: Transfer, failure: ErrorPayload | undefined, isInStore: boolean): { text: string; tone: Tone | null } {
  const { files, operation, name, in_trash: inTrash } = transfer
  const { subject, counted, nothingDone, nothingToDo } = wordsFor(transfer)
  // The screen of the transfers must not say anything else about the same transfer.
  const status = statusOf(transfer)
  const isCopy = copiesFiles(transfer)
  const isRename = doingOf(transfer) === 'rename'
  const why = failure ? `: ${reasonText(transfer, failure)}` : ''
  const unclear = unclearOf(transfer)
  if (!isCopy && files.failed === files.total && files.failed > 0) {
    // The reason names both places, which is too long for a line. The details have it.
    if (unclear === files.failed) return { text: `Not certain: ${countOf(transfer, unclear)} may be in the trash`, tone: 'danger' }
    const isLate = isInStore && failure !== undefined && lateRefusals.includes(failure.code)
    const isRefused = !isLate && (operation === 'delete' || (failure !== undefined && refusals.includes(failure.code)))
    if (unclear === 0) return { text: `${isRefused ? nothingDone : `${subject} has failed`}${why}`, tone: 'danger' }
  }

  const perhaps = `, but ${unclear < files.failed ? `${formatCount(unclear)} of them ` : ''}may be in the trash`
  const failed = files.failed > 0 && `${formatCount(files.failed)} failed${unclear > 0 ? perhaps : why}`
  const skipped = files.skipped > 0 && `${formatCount(files.skipped)} skipped`
  const text =
    isRename && files.done > 0
      ? `Renamed to "${visibleText(name)}"`
      : (upToDate(transfer) ?? join(`${countOf(transfer, files.done)} ${counted}`, ...besidesOf(transfer), skipped, failed))
  if (files.failed > 0) return { text, tone: 'danger' }
  if (needsALook(transfer)) {
    if (status.tone === 'danger') return { text: `${status.text}: ${text}`, tone: 'danger' }
    return { text: `${text}, with warnings`, tone: 'warn' }
  }
  if (upToDate(transfer) !== null) return { text, tone: 'ok' }
  if (files.total === 0) return { text: isCopy ? 'There were no files to copy' : nothingToDo, tone: 'warn' }
  // Somebody has put it back already, or has moved it or deleted it for good.
  if (operation === 'delete' && inTrash === 0) return { text: `${countOf(transfer, files.done)} deleted, and nothing is left to put back`, tone: null }
  return { text, tone: status.tone === 'ok' ? 'ok' : 'warn' }
}

/** How a move to another connection has ended. It counts what was chosen, because that is what has gone or has stayed. */
function describeMoved(transfer: Transfer, item: TransferItem | undefined, known: number | null): { text: string; tone: Tone } {
  const { originals, in_trash: inTrash } = transfer
  const { total = 0, done = 0, unclear = 0, bytes = 0 } = originals ?? {}
  const { nothingDone } = wordsFor(transfer)
  const { tone: own } = statusOf(transfer)
  const tone = own === 'danger' || own === 'ok' ? own : 'warn'
  const rest = total - done
  const why = item?.error ? sentence(item.error.message) : null
  // Somebody has put it back or has deleted it for good since. Nobody may say that it has stayed.
  if (rest > 0 && why !== null && item && hasLeftTrash(item)) return { text: `${formatCount(done)} of ${entryCount(total)} moved. ${why}`, tone }
  // All of them can be back by now. That something has gone before is still true, so nobody may deny it before the list was read.
  if (rest > 0 && nothingLeft(transfer) && known === null) return { text: `${formatCount(done)} of ${entryCount(total)} moved`, tone }
  if (rest > 0 && nothingLeft(transfer)) return { text: why === null ? nothingDone : `${nothingDone}: ${why}`, tone }
  if (rest > 0) {
    const some = `${formatCount(done)} of ${entryCount(total)} moved`
    if (rest > 1 || !item || why === null) {
      // Of these, nobody knows whether they are in the trash.
      const open = Math.min(rest, unclear)
      // These are in the trash too, so nobody may look for them at their old place. The numbers alone do not tell it if
      // others have left the trash since.
      const late = Math.min(rest - open, Math.max((known ?? 0) - unclear, certainOf(transfer) - done, 0))
      const stayed = rest - open - late
      const [is, it] = late === 1 ? ['is', 'it'] : ['are', 'them']
      const text = [
        stayed > 0 ? `${some}, ${formatCount(stayed)} ${stayed === 1 ? 'was' : 'were'} not` : some,
        late > 0 && `${formatCount(late)} ${is} in the trash too, but you have to look at ${it} first`,
        open > 0 && `Nobody knows whether ${formatCount(open)} more ${open === 1 ? 'is' : 'are'} in the trash. Look for ${open === 1 ? 'it at its' : 'them at their'} old place too`,
      ]
      return { text: text.filter(Boolean).join('. '), tone }
    }
    // Where it is then, the reason says.
    if (isOriginal(item, transfer) && (item.trashed !== null || unclear > 0)) return { text: `${some}. ${why}`, tone }
    return { text: `${some}. "${visibleText(nameOf(item.source.path))}" stays where it is: ${why}`, tone }
  }
  const all = `${entryCount(done)} moved${needsALook(transfer) ? ', with warnings' : ''}`
  const size = `(${formatBytes(bytes)})`
  // A part of one can still be there, if somebody has stopped its erase.
  if (inTrash === 0) return { text: `${all}. Nothing is left to put back`, tone }
  if (inTrash < total || unclear > 0) return { text: `${all}. ${originalsText(transfer, ` ${size}`)}`, tone }
  return { text: `${all}. ${total === 1 ? `The original ${size} is` : `The originals ${size} are`} in the trash`, tone }
}

function reasonText(transfer: Transfer, { code, message }: ErrorPayload): string {
  if (code === 'exists' && doingOf(transfer) === 'rename') return `there is already something called "${visibleText(transfer.name)}" here.`
  return sentence(message)
}
