import { useCallback, useEffect, useState } from 'react'
import { linkTo, navigate } from '../../app/router'
import { Button } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { ProgressBar } from '../../components/Progress'
import { Tabs } from '../../components/Tabs'
import { toast, toastError } from '../../components/Toast'
import { errorTitle, fromPayload, isAbort, toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useEngineState } from '../../engine/hooks'
import { isVault } from '../../engine/lens'
import { canSignInAgain, repairOf } from '../../engine/signin'
import type { EngineStore } from '../../engine/store'
import type { Job, Run, RunEntries, RunEntry, Transfer, Trash, TrashEntry } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatBytes, formatCount, formatMoment, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { someOf } from '../connections/importWords'
import { statusOf } from '../transfers/words'
import { canComeBack, isBusy } from '../trash/words'
import { Entries } from './Entries'
import { patiently } from './rows'
import styles from './Jobs.module.css'
import { brakeTexts, endText, type Found, giveUpText, hasCopiedNothing, lastName, linesOf, lookTexts, type Names, nothingText, progressText, reportText, stayTexts, workOf } from './words'

/** What a run waits for, and what helps. */
export function Waits({ job, run }: { job: Job; run: Run }) {
  const { data: connections } = useConnections()
  const { reason } = run
  if (!reason || run.state === 'ended') return null
  const isEnding = run.unanswered !== null
  const isSignIn = !isEnding && ['remote_auth_failed', 'wrong_password'].includes(reason.code)
  const isOfVault = !isEnding && ['locked', 'wrong_vault'].includes(reason.code)
  const between = reason.details?.connection
  const used = connections?.filter(({ id, built_in: isHere }) => !isHere && (between === undefined ? id === job.a.connection || id === job.b.connection : id === between)) ?? []
  const vaults = used.filter(isVault)
  return (
    <div className={styles['waits']}>
      {/* Something else is at work in the same folder, or a server has not answered yet what it was asked before a pause. */}
      <ErrorPanel title={isEnding ? 'It waits for the last answer of a server' : reason.code === 'in_use' ? 'It has to wait for a moment' : errorTitle(reason, connections)} error={fromPayload(reason)} />
      <p>
        {run.waits_since !== null && `It has waited since ${formatMoment(run.waits_since)}. `}
        {isEnding
          ? 'It ends by itself as soon as there is an answer.'
          : isSignIn || reason.code === 'code_required'
            ? 'It goes on by itself as soon as the sign-in works again. Nothing is lost while it waits.'
            : reason.retryable || reason.code === 'in_use'
              ? 'It goes on by itself when this is over.'
              : 'It goes on by itself as soon as this is solved.'}
      </p>
      {isOfVault && vaults.length > 0 && (
        <p className={styles['links']}>
          {vaults.map((vault) => (
            <a key={vault.id} {...linkTo('connections', { password: vault.id })}>
              {repairOf(vault)}
            </a>
          ))}
        </p>
      )}
      {isSignIn && (
        <p className={styles['links']}>
          {used.map((connection) => (
            <a key={connection.id} {...linkTo('connections', canSignInAgain(connection) ? { sign_in: connection.id } : { change: connection.id })}>
              {canSignInAgain(connection) ? 'Sign in again to' : 'Change the sign-in of'} “{visibleText(connection.label)}”
            </a>
          ))}
        </p>
      )}
    </div>
  )
}

/** The time, so that "for 40 seconds" goes on although no news comes. */
function useNow(isRunning: boolean): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!isRunning) return
    const clock = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(clock)
  }, [isRunning])
  return now
}

/** Both folders are being read. There is no per cent, because nobody knows the total. What differs so far can be looked at already. */
export function LookView({ run, names }: { run: Run; names: Names }) {
  const [found, setFound] = useState<Found | null>(null)
  const [isOpen, setOpen] = useState(false)
  const isPaused = run.state === 'paused'
  const now = useNow(run.look.now_since !== null && !isPaused)
  const hear = useCallback((next: Found) => setFound((last) => (last?.count === next.count && last.more === next.more ? last : next)), [])
  return (
    <section aria-label="The comparison" className={styles['look']}>
      {run.reason === null && !isPaused && <ProgressBar label="Comparing" value={null} />}
      <div>
        {isPaused ? <p>Paused while the two folders were read. It goes on where it was.</p> : lookTexts(run, now, found).map((text) => <p key={text}>{text}</p>)}
      </div>
      <p className={styles['muted']}>Nothing is changed while the folders are read.</p>
      <div className={styles['group']}>
        <button type="button" aria-expanded={isOpen} className={styles['open']} onClick={() => setOpen(!isOpen)}>
          <Icon name={isOpen ? 'chevronDown' : 'chevronRight'} />
          <span>What is different so far</span>
        </button>
        {/* Its number is in the text above, also while nobody looks at the rows. */}
        <div hidden={!isOpen} className={styles['rows']}>
          <Entries run={run} which={{}} names={names} label="What is different so far" onFound={hear} />
        </div>
      </div>
    </section>
  )
}

/** The steps are being done. */
export function WorkView({ run, names }: { run: Run; names: Names }) {
  const { steps, bytes, state, brakes } = run
  const parts = useParts(run)
  const missing = useMissing(run)
  // With a brake, the totals can have what waits for its answer, and the bar would never come to its end.
  const value = brakes.length > 0 ? null : bytes.total > 0 && bytes.done < bytes.total ? bytes.done / bytes.total : steps.total > 0 ? (steps.done + steps.failed) / steps.total : null
  return (
    <>
      <section aria-label="The work" className={styles['look']}>
        <ProgressBar label="The work" value={value} tone={state === 'paused' || run.reason ? 'quiet' : 'accent'} />
        <p>
          {state === 'paused' && 'Paused. '}
          {progressText(run)}
          {bytes.total > 0 && `, ${formatBytes(bytes.done)}${brakes.length > 0 ? '' : ` of ${formatBytes(bytes.total)}`} copied`}
          {steps.failed > 0 && `, ${formatCount(steps.failed)} failed`}.
        </p>
        {state === 'paused' && <p className={styles['muted']}>What is done stays done. When it goes on, each file is looked at once more before anything happens with it.</p>}
        {missing.length > 0 && (
          <div className={styles['missing']}>
            <Icon name="warning" />
            <p>
              {missingText(missing, names)} {missing.length === 1 ? 'It is' : 'They are'} copied when this goes on.
            </p>
          </div>
        )}
        {parts.length > 0 && (
          <ul aria-label="What it does now" className={styles['parts']}>
            {parts.map((part) => (
              <Part key={part.id} part={part} names={names} />
            ))}
          </ul>
        )}
      </section>
      <h2 className={styles['title']}>What is done so far</h2>
      <div className={styles['rows']}>
        <Entries key={run.id} run={run} which={{ state: 'done' }} names={names} label="What is done so far" />
      </div>
    </>
  )
}

function Part({ part, names }: { part: Transfer; names: Names }) {
  const { operation, files, bytes, state } = part
  const what = operation === 'copy' ? `Copies to ${names.b}` : operation === 'move' ? `Renames in ${names.b}` : `Deletes in ${names.b}`
  const status = statusOf(part)
  return (
    <li>
      <Icon name={status.icon} />
      <strong>{what}</strong>
      <span className={styles['muted']}>
        {formatCount(files.done)} of {formatCount(files.total)}
        {bytes.total > 0 && `, ${formatBytes(bytes.done)} of ${formatBytes(bytes.total)}`}
        {state === 'waiting' && ', waits'}
      </span>
    </li>
  )
}

/** The parts of a run that are at work. No event tells of them, only that of the run. */
function useParts(run: Run): readonly Transfer[] {
  const { client } = useEngine()
  const [parts, setParts] = useState<{ run: string; all: readonly Transfer[] }>({ run: '', all: [] })
  const isWorking = run.state === 'working'
  useEffect(() => {
    if (!isWorking) return
    const attempt = new AbortController()
    client.runParts(run.id, attempt.signal).then(
      (all) => setParts({ run: run.id, all }),
      () => {},
    )
    return () => attempt.abort()
    // Each event brings another object.
  }, [client, run, isWorking])
  return isWorking && parts.run === run.id ? parts.all : []
}

/** Sentences about the whole run. */
export function Notes({ run: { notes } }: { run: Pick<Run, 'notes'> }) {
  if (notes.length === 0) return null
  return (
    <ul className={styles['notes']}>
      {notes.map((note, n) => (
        <li key={n}>
          <Icon name="info" />
          <span>{visibleText(note)}</span>
        </li>
      ))}
    </ul>
  )
}

const lists = { failed: 'Failed', left: 'Not changed', done: 'Done' } as const
type ListName = keyof typeof lists
const listNames: readonly ListName[] = ['failed', 'left', 'done']

/** What a run has done and what it has left. */
export function Report({ job, run, names, needsYou }: { job: Job; run: Run; names: Names; needsYou: number | null }) {
  const engine = useEngine()
  const { steps, result, reason, brakes } = run
  const [list, setList] = useState<ListName>(steps.failed > 0 ? 'failed' : result === 'done' ? 'done' : 'left')
  const trash = useInTrash(run)
  const isLocal = (side: 'a' | 'b') => job[side].connection === 'local'
  const missing = useMissing(run)
  const { data: connections } = useConnections()
  const { deleted: all, kinds } = workOf(linesOf(run))
  const stay = stayTexts(run, names)
  const isEmpty = hasCopiedNothing(run)
  return (
    <>
      <section aria-label="The end" className={styles['report']}>
        <h2>{endText(run, needsYou)}</h2>
        {(steps.done > 0 || steps.failed > 0) && <p>{reportText(run, names)}</p>}
        {(isEmpty || (result === 'done' && steps.done === 0)) && <p>{nothingText(run, names, job.name === '')}</p>}
        {stay.length > 0 && (
          <ul className={styles['stay']}>
            {stay.map((text) => (
              <li key={text}>{text}</li>
            ))}
          </ul>
        )}
        {result === 'needs_you' && steps.failed === 0 && !isEmpty && <p>“Compare again” shows once more what needs you, with what you can choose.</p>}
        {/* Such as a folder whose list lacks something: no row says that, and it is among what needs somebody. */}
        <Notes run={run} />
        {result === 'stopped' && reason && <ErrorPanel title={errorTitle(reason, connections)} error={fromPayload(reason)} />}
        {result === 'stopped' &&
          brakes.map((brake) => (
            <p key={`${brake.kind} ${brake.folder}`}>{brakeTexts(brake, names, { deleted: 0, isLocal: isLocal(brake.side), lastRun: null, first: [] }).join(' ')}</p>
          ))}
        {missing.length > 0 && (
          <div className={styles['missing']}>
            <Icon name="warning" />
            <p>
              {missingText(missing, names)} The next run copies {missing.length === 1 ? 'it' : 'them'}.
            </p>
            <PutBack ids={missing.map((entry) => entry.trash)} onDone={trash.retry}>
              Put back
            </PutBack>
          </div>
        )}
        {/* The button above is about the same things if there are no others. */}
        {trash.things > missing.length && (
          <>
            <PutBack run={run.id} onDone={trash.retry}>
              {`Put back the ${
                trash.entries && trash.entries.every(({ kind }) => kind !== 'folder')
                  ? plural(trash.things, 'deleted file')
                  : steps.done === steps.total && all > 0 && kinds === 0 // what has made room comes back too, and is not among these
                    ? plural(all, 'deleted file')
                    : plural(trash.things, 'deleted file or folder', 'deleted files and folders')
              } in ${names.b}`}
            </PutBack>
            {/* People who have lost something in the original look for it there. */}
            <p className={styles['muted']}>
              They do not come back in {names.a}. If you want them there too, choose “Get files back from {names.b}…” in the menu above after that.
            </p>
          </>
        )}
        {trash.old > 0 && (
          <p>
            The old versions of replaced files are in the trash of {names.b}. <a {...linkTo('trash', { connection: job.b.connection, show: 'replaced' })}>Look at them</a>
          </p>
        )}
      </section>
      {run.groups.length > 0 && (
        <div className={styles['lists']}>
          <Tabs
            label="What became of it"
            tabs={listNames.map((id) => ({ id, label: lists[id], ...(id === 'failed' && { extra: formatCount(steps.failed) }) }))} // a folder with all in it is one step, so theirs is no number of files
            value={list}
            onChange={setList}
          >
            <Entries
              key={`${run.id} ${list}`}
              run={run}
              which={{ state: list }}
              names={names}
              label={lists[list]}
              onPutBack={(entry) => {
                void bringBack(engine, [entry.trash]).then(trash.retry)
              }}
            />
          </Tabs>
        </div>
      )}
    </>
  )
}

/** So many entries of the trash come back with one transfer. */
const together = 1000

/** Brings things back out of the trash, and says where one can follow that. */
async function bringBack(engine: EngineStore, ids: readonly string[]): Promise<void> {
  try {
    let last: Transfer | null = null
    for (let from = 0; from < ids.length; from += together) last = await engine.restoreTrash(ids.slice(from, from + together))
    const { id } = last ?? { id: undefined }
    if (id !== undefined) toast({ text: `${plural(ids.length, 'thing')} ${ids.length === 1 ? 'is' : 'are'} on the way back.`, tone: 'ok', action: { label: 'Show', onSelect: () => navigate('transfers', { id }), to: id } })
  } catch (err) {
    if (!isAbort(err)) toastError(toEngineError(err))
  }
}

/** The button for all that a run has deleted, or for some of it. */
function PutBack({ run, ids = [], onDone, children }: { run?: string; ids?: readonly string[]; onDone: () => void; children: string }) {
  const engine = useEngine()
  const [busy, setBusy] = useState(false)
  const idsOf = async (): Promise<string[]> => {
    const all = [...ids]
    if (run === undefined) return all
    let cursor: string | null = null
    do {
      const page: Trash = await engine.client.trash({ run, replaced: false, cursor })
      all.push(...page.entries.filter(canReturn).map(({ id }) => id))
      cursor = page.next
    } while (cursor !== null)
    return all
  }
  return (
    <Button
      icon="putBack"
      busy={busy}
      onClick={() => {
        setBusy(true)
        idsOf()
          .then((all) => bringBack(engine, all), (err: unknown) => toastError(toEngineError(err)))
          .finally(() => {
            setBusy(false)
            onDone()
          })
          .catch(() => {})
      }}
    >
      {children}
    </Button>
  )
}

const canReturn = (entry: TrashEntry) => !isBusy(entry) && canComeBack(entry)

/** What a run has deleted and can still be put back. `entries` is null if there are more of them than one page has. `old` is how many old versions there are, or 200 of more. */
function useInTrash(run: Run): { things: number; entries: readonly TrashEntry[] | null; old: number; retry: () => void } {
  const { client } = useEngine()
  const [round, setRound] = useState(0)
  const [found, setFound] = useState<{ run: string; things: number; entries: readonly TrashEntry[] | null; old: number }>({ run: '', things: 0, entries: null, old: 0 })
  // Somebody can put things back or delete them for good on another page, and only those transfers tell of it.
  const sign = useEngineState(({ transfers }) =>
    (transfers.data ?? []).flatMap(({ id, operation, state }) => (operation === 'restore' || operation === 'erase' ? `${id} ${state}` : [])).join(),
  )
  useEffect(() => {
    const attempt = new AbortController()
    const look = async () => {
      const list = (replaced: boolean) => client.trash({ run: run.id, replaced }, attempt.signal)
      const [{ entries, next, totals }, { entries: old }] = await Promise.all([list(false), list(true)])
      const there = entries.filter(canReturn)
      setFound({ run: run.id, things: next === null || totals === null ? there.length : totals.things + totals.left, entries: next === null ? there : null, old: old.filter(canReturn).length })
    }
    look().catch(() => {})
    return () => attempt.abort()
    // oxlint-disable-next-line react/exhaustive-effect-dependencies
  }, [client, run.id, sign, round])
  return { ...(found.run === run.id ? found : { things: 0, entries: null, old: 0 }), retry: () => setRound(round + 1) }
}

/**
 * What the target does not have at the moment, because the run has ended between the two halves of a step, or the second one has failed: its old version
 * is in the trash, and the new one was not copied. It is only looked for among the first ones that were left or have failed, and the list below names each
 * of them too.
 */
function useMissing(run: Run): readonly RunEntry[] {
  const { client } = useEngine()
  const isPaused = run.state === 'paused'
  const isCut = (run.result === 'cancelled' || run.result === 'stopped') && run.groups.length > 0 // to make room is no step yet, so also with none done
  const hasFailed = run.state === 'ended' && run.steps.failed > 0
  const [found, setFound] = useState<{ run: string; entries: readonly RunEntry[] }>({ run: '', entries: [] })
  useEffect(() => {
    const states: RunEntry['state'][] = isPaused ? ['open'] : [...(isCut ? (['left'] as const) : []), ...(hasFailed ? (['failed'] as const) : [])]
    if (states.length === 0) return
    const attempt = new AbortController()
    const look = async () => {
      const entries: RunEntry[] = []
      for (const state of states) {
        let cursor: string | null = null
        for (let page = 0; page < 10; page++) {
          const from: string | null = cursor
          const { entries: some, next }: RunEntries = await patiently(() => client.runEntries(run.id, { state, cursor: from }, attempt.signal), attempt.signal)
          entries.push(...some.filter(({ trash, step, error }) => trash !== '' && step === 'copy' && error?.code !== 'changed')) // that is there again
          if (next === null) break
          cursor = next
        }
      }
      setFound({ run: run.id, entries })
    }
    look().catch(() => {})
    return () => attempt.abort()
  }, [client, run.id, isPaused, isCut, hasFailed])
  return (isPaused || isCut || hasFailed) && found.run === run.id ? found.entries : []
}

const missingText = (missing: readonly RunEntry[], { b }: Names): string => {
  const isOne = missing.length === 1
  return `${someOf(missing.map(({ path }) => lastName(path)))} ${isOne ? 'is' : 'are'} missing in ${b} at the moment: the old ${isOne ? 'one is' : 'ones are'} in its trash, and the new ${isOne ? 'one was' : 'ones were'} not copied.`
}

/** Asks before a run that has ended does not wait any more for a server that never comes back. */
export function GiveUpQuestion({ run, onClose }: { run: Run; onClose: () => void }) {
  const engine = useEngine()
  return (
    <ConfirmDialog title="End it without waiting?" confirm="End it without waiting" dismiss="Go on waiting" onConfirm={() => engine.giveUpRun(run.id)} onClose={onClose}>
      <p>{giveUpText(run)}</p>
      <p>All of that counts as failed then, and the report says where to look for it. The next comparison shows what is there.</p>
    </ConfirmDialog>
  )
}

/** Asks before a run ends in the middle. */
export function CancelQuestion({ run, onClose }: { run: Run; onClose: () => void }) {
  const engine = useEngine()
  const { steps } = run
  return (
    <ConfirmDialog title="End it in the middle?" confirm="End it now" dismiss="Go on" onConfirm={() => engine.controlRun(run.id, 'cancel')} onClose={onClose}>
      <p>
        {progressText(run)}, and {steps.done === 1 ? 'it stays' : 'they stay'} done. Nothing happens with the rest, and the next
        comparison shows it again.
      </p>
    </ConfirmDialog>
  )
}
