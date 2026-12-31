import { useEffect, useId, useState } from 'react'
import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { RadioGroup } from '../../components/Field'
import { toastError } from '../../components/Toast'
import { isAbort, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Brake, BrakeKind, Job, Location, Run, RunGroup, Side } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatCount } from '../../lib/format'
import { useRead } from '../connections/read'
import { countRows } from './rows'
import styles from './Jobs.module.css'
import { acceptText, answerTexts, brakeTexts, brakeTitle, groupsOf, isForAll, type Line, type Names, trashText, type Work } from './words'

export type Answer = 'accept' | 'hold'

/** What waits for one kind of brake. The engine takes one answer for all brakes of a kind. */
export interface Waiting {
  kind: BrakeKind
  brakes: readonly Brake[]
}

export function waitingOf({ brakes }: Pick<Run, 'brakes'>): Waiting[] {
  const kinds = [...new Set(brakes.map(({ kind }) => kind))]
  return kinds.map((kind) => ({ kind, brakes: brakes.filter((brake) => brake.kind === kind) }))
}

/**
 * How many files of a plan go because of some folders that are empty now. The brake says how many there were at the last run, and at the other side
 * it can be another number. Null as long as nobody knows it.
 */
export function useEmptied(run: Run): number | null {
  const { client } = useEngine()
  const [found, setFound] = useState<{ run: Run; files: number } | null>(null)
  useEffect(() => {
    const folders = foldersOf(run)
    if (folders.length === 0) return
    const attempt = new AbortController()
    const which = folders.flatMap((folder) => (['gone', 'only_there'] as const).map((group) => ({ group, folder })))
    countRows(client, run.id, which, ({ kind, step }) => kind !== 'folder' && step === 'delete', attempt.signal).then(
      (files) => setFound({ run, files }),
      () => {},
    )
    return () => attempt.abort()
  }, [client, run]) // each choice makes another one of it
  return foldersOf(run).length === 0 ? 0 : found?.run === run ? found.files : null
}

const foldersOf = ({ brakes }: Run) => brakes.filter(({ kind }) => kind === 'emptied_folder').map(({ folder }) => folder)

/** The first names of what would go. */
function useFirstNames(run: Run, isWanted: boolean): readonly string[] {
  const { client } = useEngine()
  const about = `${run.id} ${run.seen}`
  const [found, setFound] = useState<{ about: string; names: readonly string[] }>({ about: '', names: [] })
  useEffect(() => {
    if (!isWanted) return
    const attempt = new AbortController()
    const read = async () => {
      const names: string[] = []
      for (const group of ['gone', 'only_there'] as const) {
        if (names.length >= 3) break
        const { entries } = await client.runEntries(run.id, { group }, attempt.signal)
        names.push(...entries.filter(({ kind, step }) => kind !== 'folder' && step === 'delete').map(({ path }) => path))
      }
      setFound({ about, names: names.slice(0, 3) })
    }
    read().catch(() => {})
    return () => attempt.abort()
  }, [client, run.id, about, isWanted])
  return found.about === about ? found.names : []
}

/**
 * Asks about one kind of brake: what looks like an accident. The safe way comes first, and nothing is chosen for anybody. `held` is what waits for the
 * answer, or null as long as nobody has counted it.
 */
export function BrakeQuestion({ job, run, waiting: { kind, brakes }, lines, names, held, answer, onAnswer, onCompare, onGetBack }: {
  job: Job
  run: Run
  waiting: Waiting
  lines: readonly Line[]
  names: Names
  held: Work | null
  answer: Answer | undefined
  onAnswer: (answer: Answer) => void
  onCompare: () => void
  onGetBack: () => void
}) {
  const engine = useEngine()
  const id = useId()
  const [busy, setBusy] = useState(false)
  const first = useFirstNames(run, kind === 'many_deleted' || kind === 'empty')
  const [one] = brakes
  if (!one) return null
  const side = job[one.side]
  const isLocal = (which: Side) => job[which].connection === 'local'
  const gone = held?.deleted ?? 0
  const isWhole = brakes.some(isForAll)
  const texts = answerTexts(kind, names)

  /** The third answer is a choice for these rows, and then the engine does not ask any more. */
  const leave = async () => {
    setBusy(true)
    const folders = kind === 'emptied_folder' ? brakes.map(({ folder }) => folder) : ['']
    try {
      for (const folder of folders) {
        for (const group of groupsOf(kind).filter((each) => willDo(lines, each))) {
          await engine.choose(run.id, { group, choice: 'leave', ...(folder !== '' && { folder }) }).catch((err: unknown) => {
            // Of a group that has nothing in this folder, there is nothing to leave.
            if (folder === '' || toEngineError(err).details?.field !== 'choice') throw err
          })
        }
      }
    } catch (err) {
      if (!isAbort(err)) toastError(toEngineError(err))
    } finally {
      setBusy(false)
    }
  }
  const accept = held && acceptText(brakes, names, held, isLocal)
  return (
    <section aria-labelledby={`${id}-title`} className={styles['brake']}>
      <Icon name="warning" />
      <div>
        <h2 id={`${id}-title`}>{brakeTitle(kind, brakes)}</h2>
        {brakes.slice(0, 5).map((brake) => (
          <div key={`${brake.side} ${brake.folder}`} className={styles['texts']}>
            {brakeTexts(brake, names, { deleted: gone, isLocal: isLocal(brake.side), lastRun: job.last_complete, first }).map((text) => (
              <p key={text}>{text}</p>
            ))}
            {kind === 'no_room' && <InTrash connection={job[brake.side].connection} />}
          </div>
        ))}
        {brakes.length > 5 && <p>The same is so for {formatCount(brakes.length - 5)} more folders.</p>}
        <div className={styles['ways']}>
          <Button icon="refresh" onClick={onCompare}>
            Compare again
          </Button>
          {(kind === 'empty' || kind === 'emptied_folder') && (
            <a {...linkTo('files', { left: text({ ...side, path: [side.path, one.folder].filter(Boolean).join('/') }), right: text(job[one.side === 'a' ? 'b' : 'a']) })}>Look at the folder</a>
          )}
          {kind === 'empty' && <Button onClick={onGetBack}>Get files back from {names.b}…</Button>}
        </div>
        {accept === null ? (
          <p className={styles['muted']}>Counting what would go…</p>
        ) : (
          <fieldset className={styles['question']} disabled={busy}>
            <legend id={`${id}-answer`}>What shall happen?</legend>
            <RadioGroup
              labelledBy={`${id}-answer`}
              options={[
                { value: 'accept', label: accept },
                ...(isWhole ? [] : [{ value: 'hold', label: texts.hold, hint: texts.holdHint }]),
              ]}
              value={answer ?? ''}
              onChange={(next) => onAnswer(next === 'hold' ? 'hold' : 'accept')}
            />
          </fieldset>
        )}
        {/* It happens at once, so it is no answer in the list above: there the arrow keys choose whatever they come to. */}
        {accept !== null && kind !== 'no_room' && kind !== 'other_side' && (
          <div className={styles['ways']}>
            <Button busy={busy} aria-describedby={`${id}-leave`} onClick={() => void leave()}>
              {texts.leave}
            </Button>
            <span id={`${id}-leave`} className={styles['muted']}>
              {texts.leaveHint}
            </span>
          </div>
        )}
      </div>
    </section>
  )
}

const willDo = (lines: readonly Line[], group: RunGroup) => lines.some((line) => line.group === group && line.canChoose && line.done > 0)

/** A place in the address of Files. */
const text = ({ connection, path }: Location) => `${connection}:${path}`

/** What old versions take up there. Whoever needs room can delete them for good. */
function InTrash({ connection }: { connection: string }) {
  const [{ data }] = useRead((client, signal) => client.trash({ connection }, signal))
  const bytes = data?.totals?.bytes ?? 0
  if (bytes === 0) return null
  return (
    <p>
      {trashText(bytes)} <a {...linkTo('trash', { connection })}>Look at the trash</a>
    </p>
  )
}
