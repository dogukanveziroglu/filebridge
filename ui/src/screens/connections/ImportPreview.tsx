import { type Dispatch, type ReactNode, type SetStateAction, useCallback, useDeferredValue, useEffect, useEffectEvent, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, PasswordField, TextField } from '../../components/Field'
import { EmptyState } from '../../components/States'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import type { Connection, Import, ImportState } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { isElsewhere, useFocusInSight } from '../../lib/focus'
import { formatCount, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import styles from './Import.module.css'
import { ImportRow } from './ImportRow'
import {
  canChoose,
  canComeFromAgent,
  choiceOf,
  type Choices,
  choose,
  chosenOf,
  isAsked,
  isChosen,
  isFromAgent,
  isOpened,
  isProblem,
  type LockedKey,
  lockedKeyOf,
  lockedKeysOf,
  noProblems,
  placeOfError,
  type Problems,
  problemsOf,
  searchEntries,
  serverKeyOf,
  withEntry,
  withMember,
} from './imports'
import { agentHintOf, fileName, overText, overTitle, plain, programName, someOf } from './importWords'

// A shorter list is seen at a glance.
const searchFrom = 10

const groups: readonly { state: ImportState; title: string; about?: string }[] = [
  { state: 'ready', title: 'Ready' },
  { state: 'needs', title: 'Something is missing', about: 'They come along as soon as you have filled in what is missing.' },
  {
    state: 'known',
    title: 'Already there',
    about: 'An import never changes a connection that filebridge has. If you choose one of these, it is there twice.',
  },
  { state: 'blocked', title: 'Cannot be imported' },
]

/** What can be taken over, and what the user wants of it. */
export function ImportPreview({
  preview,
  choices,
  onChoices,
  nameOf,
  reading,
  unread,
  onReadAgain,
  onSave,
  onImported,
  onDone,
}: {
  preview: Import
  choices: Choices
  onChoices: Dispatch<SetStateAction<Choices>>
  nameOf: (type: string) => string
  /** The file is being read again. */
  reading: boolean
  /** Why it could not be read again. */
  unread: EngineError | null
  onReadAgain: () => void
  /** The user tries to save, so the last answer about the file is old. */
  onSave: () => void
  /** At once, also when the user has left the page meanwhile. */
  onImported: (connections: Connection[]) => void
  /** Leaves the page. */
  onDone: () => void
}) {
  const engine = useEngine()
  const { data: connections } = useConnections()
  const [typed, setTyped] = useState('')
  const later = useDeferredValue(typed)
  // An empty search counts at once: a problem that it has hidden is about to get the focus.
  const search = typed && later
  const [problems, setProblems] = useState<Problems>(noProblems)
  const [error, setError] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState(false)
  const element = useRef<HTMLFormElement>(null)
  useFocusInSight(element)

  // In an effect, because it does not run on a page that was left, and waits on a screen that is hidden.
  const done = useEffectEvent(onDone)
  useEffect(() => {
    if (saved) done()
  }, [saved])

  // After a try to save, and not after every change of a field.
  const [tries, setTries] = useState(0)
  const mayMove = useRef(true)
  useLayoutEffect(() => {
    if (tries > 0 && mayMove.current) element.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  }, [tries])

  // An error makes the bar higher. In a low window, that pushes the button with the focus out of sight.
  const bar = useRef<HTMLElement>(null)
  useLayoutEffect(() => {
    if (error || unread) bar.current?.scrollIntoView({ block: 'end' })
  }, [error, unread])

  const change = useCallback(
    (about: { entry: string } | { file: string }, update: (all: Choices) => Choices) => {
      onChoices(update)
      setProblems(({ keys, entries }) => ({
        keys: new Map([...keys].filter(([file]) => !('file' in about) || file !== about.file)),
        entries: new Map([...entries].filter(([key]) => !('entry' in about) || key !== about.entry)),
      }))
    },
    [onChoices],
  )

  const { entries, source, path, warnings, agent } = preview
  const labels = useMemo(() => new Map(connections?.map(({ id, label }) => [id, label])), [connections])
  const keys = lockedKeysOf(preview, choices)
  const named = new Map<string, number>()
  for (const { file } of keys) named.set(fileName(file), (named.get(fileName(file)) ?? 0) + 1)
  const chosen = chosenOf(preview, choices)
  const found = useMemo(() => new Set(searchEntries(entries, search, nameOf)), [entries, search, nameOf])
  const searching = search.trim() !== ''
  const unseen = chosen.filter((entry) => !found.has(entry)).length
  const program = programName(source)

  /** Leads to the first problem. After an answer, `from` is what had the focus when the engine was asked. */
  const refuse = (what: Problems, from = document.activeElement) => {
    mayMove.current = !isElsewhere(from)
    setProblems(what)
    setTyped('') // the place of a problem must be in sight
    setTries((n) => n + 1)
  }
  const save = async () => {
    if (busy || reading) return
    const from = document.activeElement
    setError(null)
    onSave()
    const missing = problemsOf(preview, choices)
    if (isProblem(missing)) return refuse(missing)
    setBusy(true)
    try {
      onImported(await engine.takeOver(preview.id, choiceOf(preview, choices)))
      setSaved(true)
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      // Perhaps it was saved, by a try before this one or in another window.
      if (isUnsure(failure) || failure.code === 'not_found' || failure.code === 'changed') engine.refresh()
      const place = placeOfError(preview, failure)
      // It can also be about a server on the way that nobody has chosen, because it was there when the file was read.
      if (place && chosen.some(({ key }) => key === failure.details?.entry)) refuse(place, from)
      else setError(failure)
    }
  }

  if (entries.length === 0) {
    return (
      <EmptyState icon="file" title="There is nothing to import">
        The file with the settings of {program} has no connections.
        {warnings.length > 0 && <Warnings warnings={warnings} />}
      </EmptyState>
    )
  }
  return (
    // Enter in a field does not import: the other passwords would be missing then, and the page is gone.
    <form ref={element} noValidate className={styles['preview']} onSubmit={(event) => event.preventDefault()}>
      <div className={styles['content']}>
        <p>
          {path && (
            <>
              From <span className={styles['path']}>{visibleText(path)}</span>.{' '}
            </>
          )}
          The file stays as it is, and nothing is saved before you choose.
        </p>
        {warnings.length > 0 && <Warnings warnings={warnings} />}
        {keys.length > 0 && (
          <section className={styles['keys']}>
            <h2>{keys.length === 1 ? 'A key has a passphrase' : `${formatCount(keys.length)} keys have a passphrase`}</h2>
            <p className={styles['muted']}>
              filebridge saves a passphrase like a password.
              {!agent && ' The SSH agent cannot be used: the engine was started without it.'}
            </p>
            {keys.map((key) => (
              <KeyQuestion
                key={key.file}
                locked={key}
                // Two keys can have the same name in different folders.
                name={named.get(fileName(key.file)) === 1 ? fileName(key.file) : visibleText(key.file)}
                agent={canComeFromAgent(preview, key.file, choices)}
                inAgent={isFromAgent(preview, key.file, choices)}
                value={choices.passphrases.get(key.file) ?? ''}
                // Nothing is wrong with a key that nobody needs any more.
                problem={key.entries.some((entry) => isChosen(preview, entry, choices)) ? problems.keys.get(key.file) : undefined}
                onChange={(update) => change({ file: key.file }, update)}
              />
            ))}
          </section>
        )}
        {entries.length >= searchFrom && (
          <div className={styles['search']}>
            <TextField label="Search" type="search" hint="A name, a service or an address." value={typed} onChange={setTyped} />
            <p role="status" className={styles['muted']}>
              {searching && (found.size === 0 ? 'Nothing fits.' : `${formatCount(found.size)} of ${plural(entries.length, 'entry', 'entries')} fit`)}
            </p>
          </div>
        )}
        {entries.some((entry) => entry.server_key && isChosen(preview, entry, choices)) && (
          <p className={styles['muted']}>
            {program} knows the keys of some of these servers already, and filebridge trusts the same ones. Where you switch that
            off, it asks you when it connects for the first time.
          </p>
        )}
        {groups.map(({ state, title, about }) => {
          const all = entries.filter((entry) => entry.state === state)
          const shown = all.filter((entry) => found.has(entry))
          if (shown.length === 0) return null
          return (
            <Group
              key={state}
              title={title}
              about={about}
              count={searching ? `${formatCount(shown.length)} of ${formatCount(all.length)}` : formatCount(all.length)}
              // What cannot come is in the way, unless there is nothing else or somebody looks for it.
              folded={state === 'blocked' && !searching && entries.some(canChoose)}
              chooser={
                (state === 'ready' || state === 'known') &&
                shown.length > 1 && (
                  <ChooseAll
                    title={title}
                    chosen={shown.filter((entry) => isChosen(preview, entry, choices)).length}
                    of={shown.length}
                    onChange={(on) => onChoices((last) => choose(preview, last, shown, on))}
                  />
                )
              }
            >
              {shown.map((entry) => {
                const { key } = entry
                const file = lockedKeyOf(entry)
                const comes = isChosen(preview, entry, choices)
                return (
                  <ImportRow
                    key={key}
                    entry={entry}
                    preview={preview}
                    provider={visibleText(nameOf(entry.type))}
                    chosen={comes}
                    asked={isAsked(preview, entry, choices)}
                    label={choices.labels.get(key)}
                    secrets={choices.secrets.get(key)}
                    withAgent={choices.withAgent.has(key)}
                    trusted={!choices.distrusted.has(serverKeyOf(entry) ?? '')}
                    opened={file !== null && isOpened(preview, entry, file, choices)}
                    sameAs={labels.get(entry.same_as)}
                    // Something can be taken off in many ways, and then its problems are over.
                    problems={comes ? problems.entries.get(key) : undefined}
                    onChange={change}
                  />
                )
              })}
            </Group>
          )
        })}
      </div>
      <footer ref={bar} className={styles['footer']}>
        {/* The last try to read the file again counts more than what has led to it. */}
        {unread ? (
          <ErrorPanel error={unread} title="The file could not be read again" onRetry={onReadAgain} />
        ) : (
          error && <Failure error={error} reading={reading} onReadAgain={onReadAgain} />
        )}
        <div className={styles['buttons']}>
          <Button
            variant="primary"
            busy={busy}
            off={chosen.length === 0 ? 'Choose at least one connection.' : undefined}
            onClick={() => void save()}
          >
            {busy ? 'Importing…' : chosen.length === 0 ? 'Import' : `Import ${plural(chosen.length, 'connection')}`}
          </Button>
          {/* A passphrase can choose many at once, far from the field. The button only says it to the eyes. */}
          <span role="status" className="visually-hidden">
            {plural(chosen.length, 'connection')} chosen
          </span>
          <span role="status" className={styles['muted']}>
            {unseen > 0 && `${formatCount(unseen)} of them ${unseen === 1 ? 'does' : 'do'} not fit the search.`}
          </span>
        </div>
      </footer>
    </form>
  )
}

function Warnings({ warnings }: { warnings: readonly string[] }) {
  return (
    <div className={styles['notice']}>
      <h2>Not everything is taken into account</h2>
      <ul>
        {[...new Set(warnings)].map((warning) => (
          <li key={warning}>{plain(warning)}</li>
        ))}
      </ul>
    </div>
  )
}

/** One question for a key, however many connections use it. */
function KeyQuestion({
  locked: { file, entries },
  name,
  agent,
  inAgent,
  value,
  problem,
  onChange,
}: {
  locked: LockedKey
  name: string
  agent: boolean
  inAgent: boolean
  value: string
  problem: string | undefined
  onChange: (update: (all: Choices) => Choices) => void
}) {
  const wrong = useId()
  return (
    <div className={styles['key']}>
      <PasswordField
        label={`Passphrase of ${name}`}
        hint={`${visibleText(file)}, used by ${someOf(entries.map(({ label }) => label))}`}
        error={problem && !inAgent && plain(problem)}
        disabled={inAgent}
        value={inAgent ? '' : value}
        onChange={(text) =>
          // The agent can come back later, and this is the last word.
          onChange((all) => ({ ...all, passphrases: withEntry(all.passphrases, file, text), keysInAgent: withMember(all.keysInAgent, file, false) }))
        }
      />
      {agent && (
        <Checkbox
          label="Use the SSH agent"
          aria-label={`Use the SSH agent for ${name}`}
          hint={agentHintOf(entries)}
          aria-invalid={problem && inAgent ? true : undefined}
          aria-errormessage={problem && inAgent ? wrong : undefined}
          checked={inAgent}
          onChange={(on) => onChange((all) => ({ ...all, keysInAgent: withMember(all.keysInAgent, file, on) }))}
        />
      )}
      {problem && inAgent && (
        <p id={wrong} role="alert" className={styles['wrong']}>
          <Icon name="error" />
          <span>{plain(problem)}</span>
        </p>
      )}
    </div>
  )
}

function Group({
  title,
  about,
  count,
  folded,
  chooser,
  children,
}: {
  title: string
  about: string | undefined
  count: string
  /** Whether it begins folded. */
  folded: boolean
  chooser: ReactNode
  children: ReactNode
}) {
  const id = useId()
  const [open, setOpen] = useState(false)
  const visible = !folded || open
  const text = (
    <>
      {title} <span className={styles['count']}>{count}</span>
    </>
  )
  return (
    <section aria-labelledby={id} className={styles['group']}>
      <div className={styles['head']}>
        <h2 id={id}>
          {folded ? (
            <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}>
              <Icon name={open ? 'chevronDown' : 'chevronRight'} />
              {text}
            </button>
          ) : (
            text
          )}
        </h2>
        {visible && chooser}
      </div>
      {visible && about && <p className={styles['muted']}>{about}</p>}
      {visible && <ul>{children}</ul>}
    </section>
  )
}

function ChooseAll({ title, chosen, of, onChange }: { title: string; chosen: number; of: number; onChange: (on: boolean) => void }) {
  return (
    <Checkbox
      label={`All ${formatCount(of)}`}
      aria-label={`All ${formatCount(of)}: ${title}`}
      checked={chosen === of}
      mixed={chosen > 0 && chosen < of}
      onChange={onChange}
    />
  )
}

/** Why nothing was imported. In most cases the way out is to read the file once more. */
function Failure({ error, reading, onReadAgain }: { error: EngineError; reading: boolean; onReadAgain: () => void }) {
  const [title, text] = wordsFor(error)
  if (title === null) return <ErrorPanel error={error} />
  return (
    <div role="alert" className={styles['notice']}>
      <h2>{title}</h2>
      <p>{text}</p>
      <Button icon="refresh" busy={reading} onClick={onReadAgain}>
        Read it again
      </Button>
    </div>
  )
}

function wordsFor(error: EngineError): [title: string, text: string] | [null] {
  if (error.code === 'changed') {
    // The file, or the saved connections. The engine says which.
    return ['Nothing was imported, because something has changed', `${plain(error.message)} What you have typed stays.`]
  }
  if (error.details?.entry !== undefined) {
    return [
      `The connection for “${visibleText(error.details.entry)}” was deleted meanwhile`,
      'Others are reached through it, so nothing was imported. Read the file again, and it comes along with them. What you have typed stays.',
    ]
  }
  if (error.code === 'not_found') return [overTitle, `${overText} What you have typed stays.`]
  if (isUnsure(error)) {
    return [
      'It is not certain whether the connections were imported',
      'The answer of the engine is missing. Read the file again: what was imported is then under “Already there”.',
    ]
  }
  return [null]
}
