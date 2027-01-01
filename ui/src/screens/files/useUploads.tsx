import { Fragment, type MouseEvent, type ReactNode, useEffect, useEffectEvent, useRef, useState, useSyncExternalStore } from 'react'
import { showBlocking } from '../../app/blocked'
import { Button, IconButton } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { useOwnClick } from '../../components/ownClick'
import { ProgressBar } from '../../components/Progress'
import { toast } from '../../components/Toast'
import { type EngineError, errorTitle, isAbort, isUnsure, toEngineError } from '../../engine/errors'
import { readFolder } from '../../engine/folder'
import type { HandOver } from '../../engine/handover'
import { useConnections, useEngine } from '../../engine/hooks'
import { showsFolderNames } from '../../engine/lens'
import type { Connection, Entry, Location, OnConflict, Transfer } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { unlessAborted } from '../../lib/abort'
import { formatBytes, formatCount, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { readsOnly } from '../encrypted/words'
import { placeName } from '../transfers/words'
import styles from './Files.module.css'
import { lostText, namesIn, namesText, readGiven, renamedText, type Source, takenBy } from './given'
import { mustBeSame } from './moved'
import { targetHas } from './requests'
import { leavingFrom } from './rows'

/** What the user has to say before anything is handed over. */
interface Question {
  /** The names of what goes, and what has one of them already. */
  names: readonly string[]
  used: readonly Entry[]
  /** False if the list can lack something, so that more names can be in use. */
  isAll: boolean
  to: string
  isPasted: boolean
  isInStore: boolean
  /** Whether a folder is among what goes or among what is there. */
  isAboutFolders: boolean
  answer: (rule: OnConflict | null) => void
}

/**
 * Files that somebody drops here, pastes, or chooses with "Upload…". Nothing is sent before it is clear what happens to names that are in use.
 * `onSent` gets the transfer that copies them, what the user has to know about the rest, and what can be missing without anybody knowing.
 */
export function useUploads(onSent: OnSent): {
  /** Call it as soon as the target is known. The result takes the files, which can come later. */
  giveTo: (target: Location, isPasted?: boolean) => (sources: readonly Source[]) => void
  question: ReactNode
  lines: ReactNode
} {
  const engine = useEngine()
  const { data: connections } = useConnections()
  /** What it is doing before the question, and how to end that. */
  const [reading, setReading] = useState<{ text: string; stop: () => void } | null>(null)
  const [question, setQuestion] = useState<Question | null>(null)
  const queue = useRef<Promise<void>>(Promise.resolve())

  /** `before` are the connections as they were when somebody has chosen the target. */
  const take = async (sources: readonly Source[], target: Location, isPasted: boolean, before: readonly Connection[] | null, stop: AbortController): Promise<void> => {
    const { signal } = stop
    signal.throwIfAborted()
    const blocked = readsOnly(target, engine.getState().connections.data)
    if (blocked) {
      toast({ text: blocked, tone: 'danger' })
      return
    }
    const say = (text: string) => setReading({ text, stop: () => stop.abort() })
    let told = performance.now()
    say('Reading what you have chosen')
    const listing = readGiven(sources, signal, (files) => {
      if (signal.aborted || performance.now() - told < 200) return
      told = performance.now()
      say(`Reading what you have chosen: ${plural(files, 'file')} so far`)
    })
    // A disk that says nothing must not hold up what comes after it.
    const given = await unlessAborted(listing, signal)
    if (typeof given === 'string') {
      toast({ text: given, tone: 'danger' })
      return
    }
    const to = placeName(target, connections)
    say(`Looking which names are in use in "${visibleText(to)}"`)
    // The list in the pane can be old, and that of a folder below the pointer is unknown.
    const { entries: all, complete: isAll } = await readFolder(engine.client, target.connection, target.path, { signal })
    const isInStore = connections?.find(({ id }) => id === target.connection)?.counts ?? false
    const names = namesIn(given)
    const folders = namesIn({ ...given, files: given.files.filter(({ path }) => path.includes('/')) })
    // Something foreign has another name as soon as it is encrypted, so no file can take its place. A folder can keep its name.
    const entries = all.filter(({ kind }) => kind !== 'foreign')
    const inTheWay = all.find(({ kind, name }) => kind === 'foreign' && folders.includes(name))
    // An object store can have a file and a folder of the same name.
    if (inTheWay && !isInStore && showsFolderNames(target, connections ?? [])) {
      const text = `Nothing was copied. “${visibleText(inTheWay.name)}” is a file there that is not encrypted, so no folder can have this name. Give your folder another one.`
      toast({ text, tone: 'danger' })
      return
    }
    const used = takenBy(names, entries)
    setReading(null)
    let rule: OnConflict | null = 'keep_both'
    if (isPasted || used.length > 0) {
      const isAboutFolders = used.some(({ kind }) => kind === 'folder') || takenBy(folders, entries).length > 0
      const answered = new Promise<OnConflict | null>((answer) => setQuestion({ names, used, isAll, to, isPasted, isInStore, isAboutFolders, answer }))
      rule = await unlessAborted(answered, signal)
      setQuestion(null)
    }
    if (rule === null) return
    mustBeSame(target.connection, before, engine.getState().connections.data)
    // As for a move: the folder can be the empty one below a disk that is not mounted any more when all of it is here.
    // What this copy can replace itself is no proof.
    const leaving = leavingFrom(target, engine.getState().transfers.data, engine.getState().connections.data)
    const replaced = new Set(rule === 'replace' ? used : [])
    const has = isInStore ? undefined : targetHas(entries.filter((entry) => !leaving.has(entry.path) && !replaced.has(entry)))
    const there = entries.map(({ name }) => name)
    engine.handOvers.begin({ target, on_conflict: rule, ...(has !== undefined && { target_has: has }) }, given, there)
  }

  const giveTo = (target: Location, isPasted = false) => {
    const { data: before } = engine.getState().connections
    return (sources: readonly Source[]) => give(sources, target, isPasted, before)
  }
  const give = (sources: readonly Source[], target: Location, isPasted: boolean, before: readonly Connection[] | null) => {
    const stop = new AbortController()
    // The screen and its question go with the session, and nobody could answer it any more.
    const forget = engine.subscribe(() => {
      if (engine.getState().link.state === 'signed_out') stop.abort(sessionEnded)
    })
    // One after the other, because each can have a question.
    queue.current = queue.current
      .then(() => {
        window.addEventListener('beforeunload', askFirst)
        return take(sources, target, isPasted, before, stop)
      })
      .catch((err: unknown) => {
        const why: unknown = stop.signal.aborted ? stop.signal.reason : err
        if (isAbort(why)) return
        toast({ text: `Nothing was copied. ${why === sessionEnded ? sessionEnded.message : whyText(toEngineError(why))}`, tone: 'danger' })
      })
      .finally(() => {
        forget()
        window.removeEventListener('beforeunload', askFirst)
        setReading(null)
        setQuestion(null)
      })
  }

  return {
    giveTo,
    question: question && <UploadQuestion {...question} />,
    lines: (
      <>
        {reading && (
          <Line label="Reading" text={reading.text} part={null}>
            <Button onClick={reading.stop}>Cancel</Button>
          </Line>
        )}
        <HandOverLines onSent={onSent} />
      </>
    ),
  }
}

/** Unlike "Cancel", nobody has wanted this. */
const sessionEnded = new Error('The session has ended before these files were handed over. Sign in, and choose them once more.')

/** Closing the page before the hand-over would lose all of it. */
const askFirst = (event: Event) => event.preventDefault()

/** Asks what happens to names that are in use, and before something from the clipboard goes to a server: "Upload "salaries.xlsx" to "web/public"?" */
function UploadQuestion({ names, used, isAll, to, isPasted, isInStore, isAboutFolders, answer }: Question) {
  const isOwnClick = useOwnClick(true)
  const say = (rule: OnConflict) => (event: MouseEvent) => {
    if (isOwnClick(event)) answer(rule)
  }
  const isOne = used.length === 1
  const isShort = names.length < 3
  const inUse = isOne && names.length === 1 ? `${namesText(names)} is there already` : `${formatCount(used.length)} of ${plural(names.length, 'name')} ${isOne ? 'is' : 'are'} there already`
  return (
    <Dialog
      title={isPasted ? `Upload ${isShort ? namesText(names) : plural(names.length, 'entry', 'entries')} to "${visibleText(to)}"?` : inUse}
      described
      onClose={() => answer(null)}
      footer={
        <>
          {/* The question comes later than the key for pasting. The next key can be meant for the list, and must not send anything. */}
          <Button data-autofocus={isPasted || undefined} onClick={() => answer(null)}>
            Cancel
          </Button>
          {used.length > 0 && (
            <>
              <Button onClick={say('skip')}>Skip</Button>
              {!isInStore && <Button onClick={say('replace')}>Replace</Button>}
            </>
          )}
          <Button variant="primary" data-autofocus={!isPasted || undefined} onClick={say('keep_both')}>
            {used.length > 0 ? 'Keep both' : 'Upload'}
          </Button>
        </>
      }
    >
      {isPasted && <p>{!isShort && `${namesText(names)}. `}This is what was copied last, and that can be a while ago.</p>}
      {used.length > 0 && (
        <>
          <p>{`${namesText(used.map(({ name }) => name))} ${isOne ? 'is' : 'are'} in "${visibleText(to)}" already.`}</p>
          {!isAll && <p>The list of this folder is perhaps not complete, so more names can be in use. The answer holds for them too.</p>}
          <p>
            With “Keep both”, the new one gets a number. {isInStore ? 'filebridge cannot replace files in an object store yet.' : 'With “Replace”, the old one goes to the trash.'} With “Skip”, the
            old one stays, and the new one is not copied.
          </p>
          {isAboutFolders && (
            <p>
              Without “Keep both”, a folder goes into the one that is there, and this is about each file in it. A file never takes the place of a folder, nor a folder that of a file: then the
              new one is left out.
            </p>
          )}
        </>
      )}
    </Dialog>
  )
}

/** What is on its way to the engine. It is drawn by itself, because its numbers change all the time. */
function HandOverLines({ onSent }: { onSent: OnSent }) {
  const { handOvers } = useEngine()
  const all = useSyncExternalStore(handOvers.subscribe, handOvers.get)
  // Also those that have ended while another screen was open.
  const pass = useEffectEvent((one: HandOver) => {
    if (one.transfer === null || !handOvers.get().includes(one)) return
    handOvers.forget(one.id)
    onSent(one.transfer, leftOutOf(one), one.hasFolders ? linksNote : '')
  })
  useEffect(() => {
    for (const one of all) pass(one)
  }, [all])
  // One that was sent becomes a line of the transfers in a moment, or when this screen is open again.
  const shown = all.filter(({ transfer }) => transfer === null)
  return (
    <>
      <p role="status" className="visually-hidden">
        {shown.map((one) => (
          <span key={one.id}>{one.state === 'working' ? `Handing over ${plural(one.files, 'file')}. ${stay} ${waitText(one)}` : endText(one).join(' ')}</span>
        ))}
      </p>
      {shown.map((one) => {
        const { id, state, files, bytes, handed, cancel } = one
        const isWorking = state === 'working'
        const size = bytes > 0 ? `, ${formatBytes(handed)} of ${formatBytes(bytes)}` : ''
        const [text, more] = isWorking
          ? [`Handing over ${plural(files, 'file')}${size}. ${stay}`, waitText(one)]
          : endText(one)
        const { action } = isWorking && one.error ? showBlocking(one.error) : {}
        return (
          <Fragment key={id}>
            <Line label="Handing over" text={text} part={isWorking ? (bytes > 0 ? handed / bytes : null) : undefined}>
              {action && <Button onClick={action.onSelect}>{action.label}</Button>}
              {isWorking ? <Button onClick={cancel}>Cancel</Button> : <IconButton icon="close" label="Hide this line" onClick={() => handOvers.forget(id)} />}
            </Line>
            {more && (
              <p className={styles['leftOut']}>
                <Icon name="warning" />
                {more}
              </p>
            )}
          </Fragment>
        )
      })}
    </>
  )
}

/**
 * Says on the other screens what was not copied. The lines below the panes wait until somebody looks there, but the transfer has no word
 * about it, and the page can be closed before.
 */
export function HiddenHandOvers({ isHidden }: { isHidden: boolean }): null {
  const { handOvers } = useEngine()
  const all = useSyncExternalStore(handOvers.subscribe, handOvers.get)
  const told = useRef(new Set<number>())
  useEffect(() => {
    for (const one of all) {
      if (one.state === 'working' || told.current.has(one.id)) continue
      told.current.add(one.id)
      if (!isHidden) continue
      const isWanted = one.state === 'cancelled' && !one.mayRun
      const text = one.transfer ? leftOutOf(one) : isWanted ? '' : endText(one).filter(Boolean).join(' ')
      if (text !== '') toast({ text, tone: 'danger' })
    }
  }, [all, isHidden])
  return null
}

type OnSent = (transfer: Transfer, leftOut: string, note: string) => void

/** What is not in the transfer, or not under its name. */
const leftOutOf = ({ lost, renamed }: HandOver) => [lostText(lost), renamedText(renamed)].filter(Boolean).join(' ')

const stay = 'Do not close this page yet.'
const linksNote = 'A browser leaves out links, and with “Upload” also empty folders. To copy a folder exactly, open it in a pane.'
const whyText = (error: EngineError) => `${errorTitle(error)}. ${sentence(error.message)}`

/** Why it does not go on at the moment. An engine that was ended has forgotten these files, and nobody can tell that from a line that is cut. */
function waitText({ error }: HandOver): string {
  if (error === null) return ''
  if (error.details?.changes) return `${whyText(error)} It goes on by itself when that file was sent or given up.`
  return `${whyText(error)} ${isUnsure(error) ? 'It goes on by itself, unless the engine was ended: then choose the files once more.' : 'It goes on by itself when that is over.'}`
}

/** How it has ended without a transfer, and what there is to say about that. */
function endText({ state, error, mayRun, lost }: HandOver): [text: string, more: string] {
  if (mayRun) return ['Nobody knows whether these files are copied.', 'The engine has not answered at the end. Look at the transfers before you try it again.']
  if (state === 'cancelled') return ['Cancelled: nothing was copied.', '']
  return ['Nothing was copied.', [error && whyText(error), lostText(lost)].filter(Boolean).join(' ')]
}

/** A line below the panes. `part` is how far it is, null if nobody knows, and undefined after the end. */
function Line({ label, text, part, children }: { label: string; text: string; part: number | null | undefined; children: ReactNode }) {
  return (
    <div role="group" aria-label={label} className={styles['last']}>
      <span className={styles['what']}>
        {part === undefined ? (
          <span className={styles['danger']}>
            <Icon name="error" />
          </span>
        ) : (
          <span className={styles['progress']}>
            <ProgressBar label="Progress" value={part} />
          </span>
        )}
        <span className={styles['lastText']}>{text}</span>
      </span>
      {children}
    </div>
  )
}
