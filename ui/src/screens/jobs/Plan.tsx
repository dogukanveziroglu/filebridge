import { useEffect, useId, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { MenuButton } from '../../components/Menu'
import { Name } from '../../components/Name'
import { toast, toastError } from '../../components/Toast'
import { type EngineError, isAbort, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { deletes, replaces } from '../../engine/jobs'
import type { BrakeKind, Job, Run, RunChoice, RunEntry, RunGroup } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { formatBytes, formatMoment, plural } from '../../lib/format'
import { type Answer, BrakeQuestion, useEmptied, waitingOf } from './Brakes'
import { Entries } from './Entries'
import { chooseIn, countRows, useSamePlan, withoutTick } from './rows'
import styles from './Jobs.module.css'
import { Notes } from './RunView'
import { beginText, choiceText, foldersText, kindText, type Line, linesOf, lineText, type Names, notCounted, planText, readSomeText, tickText, withoutHeld, type Work, workOf } from './words'

/** Both sides with what the look has found there. A wrong direction is the most common mistake, so nobody has to look for it. */
export function Sides({ run, names, onSwap }: { run: Run; names: Names; onSwap: (() => void) | undefined }) {
  const { look, state } = run
  // The work changes these numbers, and nobody has counted since.
  const before = state === 'ready' || state === 'looking' ? '' : ' before this run'
  // A look that has not come to its end has only a part of the numbers, and that would look like files that are missing.
  const isWhole = look.folders > 0 && look.folders >= look.folders_known
  const side = (title: string, name: string, files: number, newest: string | null, rest = '') => (
    <div className={styles['side']}>
      <span className={styles['muted']}>{title}</span>
      <strong>
        <Name>{name}</Name>
      </strong>
      <span>
        {isWhole ? plural(files, 'file') + before : 'Not all of it was read'}
        {isWhole && newest !== null && `, the newest from ${formatMoment(newest)}`}
        {isWhole && rest}
      </span>
    </div>
  )
  return (
    <section aria-label="The two sides" className={styles['sides']}>
      {side('The original', names.a, look.files_a, look.newest_a)}
      <Icon name="right" />
      {side('Gets the changes', names.b, look.files_b, look.newest_b, notCounted(run))}
      {onSwap && <Button onClick={onSwap}>Swap the two</Button>}
    </section>
  )
}

/** What would happen, before it happens: the questions first, then the groups, then the one button that begins. */
export function Plan({ job, run, names, onCompare, onGetBack }: { job: Job; run: Run; names: Names; onCompare: () => void; onGetBack: () => void }) {
  const engine = useEngine()
  const [open, setOpen] = useState<RunGroup | null>(null)
  // An answer is for exactly these brakes. With other numbers, it is another question.
  const [given, setGiven] = useState<ReadonlyMap<string, Answer>>(new Map())
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const lines = linesOf(run)
  const all = workOf(lines)
  const waiting = waitingOf(run)
  const answers = new Map(waiting.flatMap((each) => { const answer = given.get(JSON.stringify(each.brakes)); return answer ? [[each.kind, answer] as const] : [] }))
  const plan = useSamePlan(run)
  const emptied = useEmptied(plan)
  const folders = useFolders(plan)
  const isReady = run.state === 'ready'
  const held = waiting.filter(({ kind }) => answers.get(kind) === 'hold').map(({ kind }) => kind)
  const unanswered = waiting.some(({ kind }) => !answers.has(kind))
  const left = withoutHeld(all, held, emptied ?? 0)
  const begins = beginText(left, names, held.length === 0 ? folders : { ...folders, deleted: 0 }, left.kinds < all.kinds)
  // Where no file is left, each step is about a folder without one. A brake is among the steps, also if somebody holds it.
  const text = begins ?? (held.length === 0 && run.steps.total > 0 ? foldersText(run.steps.total, names) : null)
  const loses = left.deleted + left.kinds + left.replaced > 0

  /** What waits for the answer to a brake. */
  const heldBy = (kind: BrakeKind): Work | null => {
    if (kind === 'emptied_folder') return emptied === null ? null : { copied: 0, replaced: 0, renamed: 0, deleted: emptied, kinds: 0 }
    const rest = withoutHeld(all, [kind], 0)
    return { copied: 0, renamed: 0, replaced: all.replaced - rest.replaced, deleted: all.deleted - rest.deleted, kinds: all.kinds - rest.kinds }
  }
  const begin = async () => {
    setBusy(true)
    setError(null)
    const kinds = waiting.map(({ kind }) => kind)
    try {
      await engine.startRun(run.id, { seen: run.seen, accept: kinds.filter((kind) => answers.get(kind) === 'accept'), hold: kinds.filter((kind) => answers.get(kind) === 'hold') })
    } catch (err) {
      if (isAbort(err)) return
      setError(toEngineError(err))
      engine.refresh() // the plan can be another one by now
    } finally {
      setBusy(false)
    }
  }
  const why = !isReady ? 'The content of some files is still being compared' : unanswered ? 'Answer the question above first' : emptied === null ? 'The files in the empty folders are still being counted' : undefined
  return (
    <>
      <div className={styles['plan']}>
        <p className={styles['muted']}>{planText(run.mode, all, names)}</p>
        <Notes run={run} />
        {waiting.map((each) => (
          <BrakeQuestion
            key={each.kind}
            job={job}
            run={run}
            waiting={each}
            lines={lines}
            names={names}
            held={heldBy(each.kind)}
            answer={answers.get(each.kind)}
            onAnswer={(answer) => setGiven(new Map([...given, [JSON.stringify(each.brakes), answer]]))}
            onCompare={onCompare}
            onGetBack={onGetBack}
          />
        ))}
        <p>{plural(run.look.equal, 'file')} {run.look.equal === 1 ? 'is' : 'are'} the same.</p>
        <ul aria-label="What is different" className={styles['groups']}>
          {lines.map((line) => (
            <Group
              key={line.group}
              run={run}
              line={line}
              names={names}
              isOpen={open === line.group}
              onOpen={() => setOpen(open === line.group ? null : line.group)}
              onGetBack={line.group === 'gone' || line.group === 'only_there' ? onGetBack : undefined}
            />
          ))}
        </ul>
        {error && <ErrorPanel title="The work has not begun" error={error} />}
      </div>
      <div className={styles['begin']}>
        {text === null ? (
          // Without an end, nobody would remember what somebody has just said: the next run would ask again, or delete what shall stay.
          <>
            <p>{held.length === 0 ? 'Nothing would be changed with these choices.' : 'With these answers, no file would be changed.'}</p>
            <Button busy={busy} off={why} onClick={() => void begin()}>
              {held.length === 0 ? 'End without changes' : 'Go on with these answers'}
            </Button>
          </>
        ) : (
          <Button variant={loses ? 'danger' : 'primary'} busy={busy} off={why} onClick={() => void begin()}>
            {text}
          </Button>
        )}
        <span className={styles['muted']}>
          {text === null ? 'Only then does filebridge remember what you have said here.' : left.copied === all.copied && left.kinds === all.kinds && roomText(run, left)}
        </span>
      </div>
    </>
  )
}

/** How much is to be copied, and how much room is left for it. */
function roomText({ bytes, room_b: room }: Run, { copied, kinds }: Work): string {
  if (copied + kinds === 0) return ''
  return `${formatBytes(bytes.total)} to copy${room === null ? '' : `, ${formatBytes(room)} free there`}`
}

/** How many folders without a file are made or deleted, where nothing else says that something happens. */
function useFolders(run: Run): { made: number; deleted: number } {
  const { client } = useEngine()
  const [found, setFound] = useState<{ run: Run; made: number; deleted: number } | null>(null)
  useEffect(() => {
    const empty = linesOf(run).filter(({ files, group }) => files === 0 && ['new', 'returns', 'gone', 'only_there'].includes(group))
    if (empty.length === 0) return
    const attempt = new AbortController()
    const count = (step: RunEntry['step']) => countRows(client, run.id, empty.map(({ group }) => ({ group })), (entry) => entry.step === step, attempt.signal)
    Promise.all([count('copy'), count('delete')]).then(
      ([made, deleted]) => setFound({ run, made, deleted }),
      () => {},
    )
    return () => attempt.abort()
  }, [client, run]) // each choice makes another one of it
  return found?.run === run ? found : { made: 0, deleted: 0 }
}

/** One group of a plan: its line with a box for all of it, and below that its rows if somebody has opened it. */
function Group({ run, line, names, isOpen, onOpen, onGetBack }: { run: Run; line: Line; names: Names; isOpen: boolean; onOpen: () => void; onGetBack: (() => void) | undefined }) {
  const engine = useEngine()
  const id = useId()
  const box = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  /** What somebody has just said about all of it, until the engine has answered. */
  const [said, setSaid] = useState<boolean | null>(null)
  const { group, files, done, bytes, canChoose } = line
  const canTick = canChoose && group !== 'unclear' && group !== 'conflict'
  const isOn = said ?? (done > 0 || (files === 0 && canTick && run.steps.total > 0))
  const isMixed = said === null && done > 0 && done < files
  useEffect(() => {
    if (box.current) box.current.indeterminate = isMixed
  }, [isMixed])
  const only = useOnlyKind(run, line)
  const text = only ? kindText(only, names) : lineText(line, names, run.steps.total === 0)

  const say = async (...choices: RunChoice[]) => {
    setBusy(true)
    try {
      await chooseIn(engine, run.id, group, undefined, choices)
    } catch (err) {
      if (isAbort(err)) return
      const failure = toEngineError(err)
      if (choices[0] === 'read' && failure.details?.field === 'choice') toast({ text: 'There is nothing to read: each of these files has another size at the two sides, or was read already.', tone: 'ok' })
      else toastError(failure)
    } finally {
      setBusy(false)
      setSaid(null)
    }
  }
  const others: RunChoice[] =
    group === 'unclear' ? ['read', 'same', 'leave', 'do'] : ['new', 'returns', 'moved'].includes(group) ? ['never'] : replaces.has(group) ? ['leave', 'read'] : []
  const tip = tickText(group, run.mode, names)
  return (
    <li className={styles['group']}>
      <div className={styles['line']}>
        {canTick && (
          <input
            ref={box}
            type="checkbox"
            className={styles['box']}
            aria-label={`All: ${text}`}
            checked={isOn}
            aria-busy={busy || undefined}
            onChange={(event) => {
              if (busy) return
              setSaid(event.target.checked)
              void say(...(event.target.checked ? ['do' as const] : withoutTick(group)))
            }}
          />
        )}
        <button type="button" aria-expanded={isOpen} aria-controls={isOpen ? `${id}-rows` : undefined} className={styles['open']} onClick={onOpen}>
          <Icon name={isOpen ? 'chevronDown' : 'chevronRight'} />
          <span className={cx(isDangerous(line) && styles['danger'])}>{text}</span>
          {bytes > 0 && <span className={styles['size']}>{formatBytes(bytes)}</span>}
        </button>
        {canChoose && others.length > 0 && (
          <MenuButton
            iconOnly
            label={`More about: ${text}`}
            items={others.map((choice) => ({ label: choice === 'read' && group !== 'unclear' ? readSomeText : choiceText(choice, group, names, { files, bytes: 2 * bytes }), onSelect: () => void say(choice) }))}
          />
        )}
        {onGetBack && (
          <Button variant="quiet" onClick={onGetBack}>
            Get files back from {names.b}…
          </Button>
        )}
      </div>
      {isOpen && (
        <div id={`${id}-rows`} className={styles['rows']}>
          {tip && canTick && <p className={styles['muted']}>{tip}</p>}
          <Entries key={run.id} run={run} which={{ group }} names={names} label={text} canChoose={canChoose || group === 'left'} />
        </div>
      )}
    </li>
  )
}

const isDangerous = ({ group, done }: Line) => done > 0 && (deletes.has(group) || group === 'kind' || group === 'older')

/** If only one name is a file here and a folder there, its line can say which one. */
function useOnlyKind(run: Run, { group, files, done }: Line): RunEntry | null {
  const { client } = useEngine()
  const isWanted = group === 'kind' && files === 1 && done === 1
  const about = `${run.id} ${run.seen}`
  const [found, setFound] = useState<{ about: string; entry: RunEntry | null }>({ about: '', entry: null })
  useEffect(() => {
    if (!isWanted) return
    const attempt = new AbortController()
    client.runEntries(run.id, { group: 'kind' }, attempt.signal).then(
      ({ entries: [entry = null] }) => setFound({ about, entry }),
      () => {},
    )
    return () => attempt.abort()
  }, [client, run.id, about, isWanted])
  return isWanted && found.about === about ? found.entry : null
}
