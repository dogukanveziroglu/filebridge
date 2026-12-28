import { useEffect, useState } from 'react'
import { linkTo } from '../../app/router'
import { Button, IconButton } from '../../components/Button'
import { ProgressBar } from '../../components/Progress'
import { failureOf } from '../../engine/ended'
import { errorTitle } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import { needsUser } from '../../engine/store'
import type { Code, ErrorPayload, Transfer } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatCount, formatPercent, formatSpeed, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import {
  countOf,
  doingOf,
  hasEnded,
  needsALook,
  oldVersionsOf,
  placeName,
  statusOf,
  unclearOf,
  upToDate,
  waitsForTarget,
  wordsFor,
} from '../transfers/words'
import styles from './Files.module.css'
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
  onHide,
}: {
  lines: readonly Started[]
  /** The way back of these transfers is being asked for. */
  isPuttingBack: (ids: readonly string[]) => boolean
  onPutBack: (ids: readonly string[]) => void
  onHide: (line: Started) => void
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
  const failures = useFailures(shown.map(({ whole }) => whole))

  // Without the changing numbers, which would never let a screen reader finish.
  const newsOf = (whole: Transfer): string => {
    if (whole.state !== 'active') return describeTransfer(whole, failures[whole.id]).text
    const { running } = wordsFor(whole)
    const [first] = whole.sources
    if (doingOf(whole) === 'rename' && first) return `${running} "${visibleText(nameOf(first.path))}"`
    const what = `${running} ${plural(whole.sources.length, 'entry', 'entries')}`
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
      {shown.map(({ line, whole, parts }, index) => (
        <Line
          key={whole.id}
          transfer={whole}
          failure={failures[whole.id]}
          parts={parts}
          leftOut={line.leftOut}
          isLast={index === 0}
          restoring={isPuttingBack(parts.map(({ id }) => id))}
          onPutBack={() => onPutBack(parts.map(({ id }) => id))}
          onHide={() => onHide(line)}
        />
      ))}
    </div>
  )
}

const nameOf = (path: string) => path.slice(path.lastIndexOf('/') + 1)

const kinds: Partial<Record<string, string>> = { copy: 'copy', move: 'move', rename: 'rename', delete: 'deletion', restore: 'restore' }

function Line({
  transfer,
  failure,
  parts,
  leftOut,
  isLast,
  restoring,
  onPutBack,
  onHide,
}: {
  transfer: Transfer
  failure: ErrorPayload | undefined
  parts: readonly Transfer[]
  leftOut: string
  isLast: boolean
  restoring: boolean
  onPutBack: () => void
  onHide: () => void
}) {
  const { text, tone: own } = describeTransfer(transfer, failure)
  const tone = own === 'ok' && leftOut !== '' ? 'warn' : own
  const { bytes, files, scanned, state, speed, operation, in_trash: inTrash } = transfer
  const isCopy = operation === 'copy'
  const [done, total] = isCopy ? [bytes.done, bytes.total] : [files.done, files.total]
  const part = scanned && total > 0 ? done / total : null
  const ended = hasEnded(transfer)
  return (
    <>
      <div role="group" aria-label={`${isLast ? 'Last' : 'Earlier'} ${kinds[doingOf(transfer)] ?? 'transfer'}`} className={styles['last']}>
        {tone && (
          <span className={styles[tone]}>
            <Icon name={tone === 'ok' ? 'ok' : tone === 'warn' ? 'warning' : 'error'} />
          </span>
        )}
        {/* A single step of a server is over before a bar could say anything. */}
        {!ended && (isCopy || files.total > 1) && (
          <span className={styles['progress']}>
            <ProgressBar label="Progress" value={state === 'active' ? part : (part ?? 0)} tone={state === 'active' ? 'accent' : 'quiet'} />
          </span>
        )}
        <span className={styles['lastText']}>
          {[
            text,
            // All bytes can be there before the files have been verified.
            isCopy && !ended && part !== null && (part < 1 ? formatPercent(part) : 'verifying'),
            state === 'active' && speed > 0 && formatSpeed(speed),
          ]
            .filter(Boolean)
            .join(' · ')}
        </span>
        {operation === 'delete' && ended && inTrash > 0 && (
          <Button icon="putBack" busy={restoring} data-tip="Ctrl+Z" onClick={onPutBack}>
            Put back
          </Button>
        )}
        {ended && files.replaced > 0 && <a {...linkTo('trash', oldVersionsOf(transfer))}>Old versions</a>}
        {parts.length === 1 ? (
          <a {...linkTo('transfers', { id: transfer.id })}>Show details</a>
        ) : (
          <a {...linkTo('transfers', {})}>Show the transfers</a>
        )}
        <IconButton icon="close" label="Hide this line" onClick={onHide} />
      </div>
      {leftOut !== '' && (
        <p className={styles['leftOut']}>
          <Icon name="warning" />
          {leftOut}
        </p>
      )}
    </>
  )
}

/**
 * Why single things have failed, by the transfer. A transfer only counts what has failed, and "Not
 * renamed" without a reason would send the user to another screen for one sentence. A copy has
 * many files with many reasons, and those are in its details.
 */
function useFailures(transfers: readonly Transfer[]): Partial<Record<string, ErrorPayload>> {
  const engine = useEngine()
  const [found, setFound] = useState<Partial<Record<string, ErrorPayload>>>({})
  const wanted = transfers
    .filter(({ id, operation, state, files }) => operation !== 'copy' && state === 'finished' && files.failed === 1 && !id.includes(','))
    .map(({ id }) => id)
    .join()
  useEffect(() => {
    const request = new AbortController()
    const read = async (id: string) => {
      const failure = await failureOf(engine, id, request.signal)
      if (failure && !request.signal.aborted) setFound((all) => ({ ...all, [id]: failure }))
    }
    for (const id of wanted === '' ? [] : wanted.split(',')) read(id).catch(() => {}) // the details have it too
    return () => request.abort()
  }, [engine, wanted])
  return found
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
    speed: sum(({ speed }) => speed),
    warnings: parts.flatMap(({ warnings }) => warnings),
  }
}

type Tone = 'ok' | 'warn' | 'danger'

const join = (...parts: (string | false)[]) => parts.filter(Boolean).join(', ')

/**
 * A transfer in a few words. "Finished" alone would hide that files have failed. `failure` is why
 * the only thing that has failed did so, if that is known.
 */
export function describeTransfer(transfer: Transfer, failure?: ErrorPayload): { text: string; tone: Tone | null } {
  const { state, reason, scanned, files, operation } = transfer
  const { subject, running, counted } = wordsFor(transfer)
  const isRename = doingOf(transfer) === 'rename'
  const failed = files.failed > 0 && `${formatCount(files.failed)} failed`
  const skipped = files.skipped > 0 && `${formatCount(files.skipped)} skipped`
  const beside = besidesOf(transfer)
  const tone = files.failed > 0 ? 'danger' : null
  switch (state) {
    case 'active':
      if (isRename) return { text: running, tone }
      return {
        text:
          scanned || operation !== 'copy'
            ? join(`${formatCount(files.done)} of ${countOf(transfer, files.total)} ${counted}`, ...beside, skipped, failed)
            : join(`Reading the folders: ${countOf(transfer, files.total)} so far`, ...beside, failed),
        tone,
      }
    case 'waiting': {
      // What is missing in the target can be the folder or something in it. Only the message says which.
      const why = reason ? `: ${waitsForTarget(transfer) ? sentence(reason.message) : errorTitle(reason)}` : ''
      return needsUser(transfer)
        ? { text: `${subject} needs you${why}`, tone: 'danger' }
        : { text: `${subject} is waiting${why}`, tone: tone ?? 'warn' }
    }
    case 'paused':
      return { text: join(`${subject} is paused`, failed), tone }
    case 'cancelled':
      return { text: join(`Cancelled: ${countOf(transfer, files.done)} ${counted}`, ...beside, failed), tone: tone ?? 'warn' }
    case 'finished':
      return describeFinished(transfer, failure)
    default:
      // A newer engine can have states that this page does not know.
      return { text: `${subject} is in the list of transfers`, tone }
  }
}

/** What a copy that replaces says beside the number of its files. */
function besidesOf({ files: { replaced, unchanged } }: Transfer): (string | false)[] {
  return [replaced > 0 && `${formatCount(replaced)} replaced`, unchanged > 0 && `${formatCount(unchanged)} unchanged`]
}

// After one of these, nothing has happened. Other errors can also mean that the answer of the server was lost.
const refusals: readonly Code[] = ['exists', 'changed', 'cannot_move', 'path_not_found', 'not_a_folder', 'remote_denied', 'bad_request', 'in_use']

function describeFinished(transfer: Transfer, failure: ErrorPayload | undefined): { text: string; tone: Tone | null } {
  const { files, operation, name, in_trash: inTrash } = transfer
  const { subject, counted, nothingDone, nothingToDo } = wordsFor(transfer)
  // The screen of the transfers must not say anything else about the same transfer.
  const status = statusOf(transfer)
  const isCopy = operation === 'copy'
  const isRename = doingOf(transfer) === 'rename'
  const why = failure ? `: ${reasonText(transfer, failure)}` : ''
  const unclear = unclearOf(transfer)
  if (!isCopy && files.failed === files.total && files.failed > 0) {
    // The reason names both places, which is too long for a line. The details have it.
    if (unclear === files.failed) return { text: `Not certain: ${countOf(transfer, unclear)} may be in the trash`, tone: 'danger' }
    const isRefused = operation === 'delete' || (failure !== undefined && refusals.includes(failure.code))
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

function reasonText(transfer: Transfer, { code, message }: ErrorPayload): string {
  if (code === 'exists' && doingOf(transfer) === 'rename') return `there is already something called "${visibleText(transfer.name)}" here.`
  return sentence(message)
}
