import { type KeyboardEvent, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, TextArea, TextField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import { baseText, isBuilt } from '../../engine/lens'
import type { Connection, ConnectionChange, ConnectionCopy, Field as ProviderField, Provider } from '../../engine/types'
import { isElsewhere } from '../../lib/focus'
import { folderText } from '../../lib/paths'
import { sentence, visibleText } from '../../lib/text'
import { outsideText, readField } from '../files/place'
import { type Agreed, type Filled, filledFrom, type Given, questionIn, saveChange, saveCopy } from './change'
import { ChangeQuestion } from './ChangeQuestion'
import styles from './DetailsPage.module.css'
import {
  changeableOf,
  type Draft,
  isSecret,
  keyOf,
  matches,
  newClientProblems,
  newOptions,
  type Problems,
  problemsOf,
  secretIsMissing,
  valuesOf,
  variantOf,
  willAsk,
  without,
  withValue,
} from './form'
import { joined } from './importWords'
import { groupKey, groupsOf } from './order'
import { useRead } from './read'
import { ServerFields } from './ServerFields'
import { copyName, labelOf, leftText } from './texts'

const words = ['label', 'note', 'groups', 'start', 'download_to', 'root'] as const
type Word = (typeof words)[number]
type Text = Exclude<Word, 'groups'>

/** What happens when all is saved. */
export interface Ends {
  onDone: (copy?: string) => void
  /** The connection can lead to another server, or sign in in another way. It comes before `onDone`. */
  onChanged: () => void
  /** Its provider asks something before it takes what is new, and `draft` is the id of the questions. */
  onAsked: (draft: string, given: Given) => void
  /** In place of a change, there is a second connection. It comes before `onDone`, which gets its id. */
  onCopied: (made: ConnectionCopy) => void
  /** The same, but its provider asks something first. */
  onFilled: (filled: Filled) => void
}

/**
 * Everything about a saved connection: its name, a note, groups and folders, about which no server is asked, and below that where
 * it leads. Only what the user has changed is sent, so another window can change the rest at the same time.
 */
export function DetailsPage({ connection, onDone, onChanged, onAsked, onCopied, onFilled }: { connection: Connection } & Ends) {
  const engine = useEngine()
  const { data } = useConnections()
  const [{ data: form, error: unread }, readForm] = useRead((client, signal) => client.provider(connection.type, signal))
  const local = data?.find((each) => each.built_in)
  const others = (data ?? []).filter(({ id }) => id !== connection.id).flatMap(({ groups }) => groups)

  // What is not in here is as it is saved.
  const [typed, setTyped] = useState<Partial<Record<Text, string>>>({})
  /** The fields of the provider, and how the connection was when somebody began to type there. */
  const [server, setServer] = useState<{ seen: Connection; values: Draft['values'] } | null>(null)
  const [chosen, setChosen] = useState<readonly string[]>(connection.groups)
  const [touched, setTouched] = useState(false)
  const groups = touched ? chosen : connection.groups
  // Those that were made here stay in sight when nobody chooses them any more.
  const [made, setMade] = useState<readonly string[]>([])
  const [newGroup, setNewGroup] = useState('')
  const [busy, setBusy] = useState(false)
  /** Leads away from here, once all is saved. */
  const [end, setEnd] = useState<{ go: () => void } | null>(null)
  const [problems, setProblems] = useState<Problems>({})
  const [tries, setTries] = useState(0)
  const [error, setError] = useState<EngineError | null>(null)
  /** The error is about a second connection. */
  const [isCopy, setIsCopy] = useState(false)
  const [question, setQuestion] = useState<EngineError | null>(null)
  /** To what the user has said yes before the open question. */
  const [agreed, setAgreed] = useState<Agreed>({})
  const element = useRef<HTMLFormElement>(null)
  const groupField = useRef<HTMLInputElement>(null)
  /** What had the focus when the engine was asked. */
  const from = useRef<Element | null>(null)

  // No event says that another program has changed a connection. Whoever adds a line to an old note would take the new one away.
  useEffect(() => engine.refresh(), [engine])
  // In an effect, because those of a hidden screen wait: the user can be on another one while the engine is busy.
  useEffect(() => end?.go(), [end])
  // Only after a try to save, and not after every change of a field.
  useLayoutEffect(() => {
    if (tries > 0 && !isElsewhere(from.current)) element.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  }, [tries])

  /** What is saved, as its field shows it. */
  const savedText = (field: Text) => (field === 'download_to' ? folderText(connection[field]) : connection[field])
  const valueOf = (field: Text) => typed[field] ?? savedText(field)
  const enter = (field: Text) => (value: string) => {
    // A letter that was taken back is no change. It must not take away what another window saves meanwhile.
    const { [field]: _, ...rest } = typed
    setTyped(value === savedText(field) ? rest : { ...typed, [field]: value })
    forget(field)
  }
  const forget = (key: string) => setProblems((all) => (key in all ? without(all, key) : all))
  const refuse = (found: Problems) => {
    setProblems(found)
    setTries((n) => n + 1)
  }

  const saved = useMemo(() => (form ? valuesOf(form, connection) : {}), [form, connection])
  const values = server?.values ?? saved
  const enterServer = (field: ProviderField, value: string) => {
    if (!form) return
    setServer({ seen: server?.seen ?? connection, values: withValue(form, values, field, value) })
    forget(keyOf(field))
  }

  const setGroups = (next: readonly string[]) => {
    setChosen(next)
    setTouched(!isSame(next, connection.groups))
    forget('groups')
  }
  /** With the typed group, in the way in which others write it already. */
  const withNew = (): readonly string[] => {
    const name = newGroup.trim()
    if (name === '') return groups
    const spelled = others.find((each) => groupKey(each) === groupKey(name)) ?? name
    return [...groups.filter((each) => groupKey(each) !== groupKey(name)), spelled]
  }
  const addGroup = () => {
    setMade([newGroup.trim(), ...made])
    setGroups(withNew())
    setNewGroup('')
    groupField.current?.focus() // the button cannot be used without a name, and would lose the focus with it
  }

  const save = async (yes: Agreed = {}, asCopy = false) => {
    if (busy) return
    if (question === null) from.current = document.activeElement // which gets the focus back after a question
    const seen = server?.seen ?? connection
    const change = changesOf(connection, { ...typed, groups: withNew() }, local?.home)
    if (change === null) {
      refuse({ start: outsideText(valueOf('root')) })
      return
    }
    const options = form && server ? newOptions(form, valuesOf(form, seen), values) : {}
    const wrong = form ? problemsOf(form, { label: 'any', root: '', values }, true) : {}
    // Only of what is new: a connection from another program can work without what the form wants.
    const own = Object.entries(wrong).filter(([key]) => form?.fields.some((field) => keyOf(field) === key && options[field.name] !== undefined))
    if (own.length > 0) {
      refuse(Object.fromEntries(own))
      return
    }
    // Before the first question, because the service would only say it at the end of the sign-in.
    const isFirst = !asCopy && Object.keys(yes).length === 0
    const client = isFirst && form && server && willAsk(form, values) ? newClientProblems(form, seen, values) : {}
    const isTold = client['client_secret'] === secretIsMissing && problems['client_secret'] === secretIsMissing
    if (Object.keys(client).length > 0 && !isTold) {
      refuse(client)
      return
    }
    const whole = { ...change, ...(Object.keys(options).length > 0 && { options }), ...yes }
    if (Object.keys(whole).length === 0) {
      onDone()
      return
    }
    setBusy(true)
    setProblems({})
    setError(null)
    setQuestion(null)
    setAgreed(yes)
    setIsCopy(asCopy)
    const page = element.current
    try {
      if (asCopy) {
        const label = change.label ?? copyName(connection.label, (data ?? []).map((each) => each.label))
        const copy = await saveCopy(engine, seen, label, { ...whole, root: valueOf('root') })
        if (copy) {
          onCopied(copy)
          setEnd({ go: () => onDone(copy.connection.id) })
        } else if (form) onFilled(filledFrom(form, seen, { label, root: valueOf('root'), values }, change))
        return
      }
      const draft = await saveChange(engine, seen, whole)
      if (draft !== null) return onAsked(draft, { seen, options, ...yes })
      if (whole.options || whole.root !== undefined) onChanged()
      setEnd({ go: onDone })
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      if (!page?.isConnected) {
        toast({ text: leftText(connection, failure, asCopy ? 'copy' : 'change'), tone: 'danger' })
      } else if (questionIn(failure)) setQuestion(failure)
      else show(failure)
      // Another program has deleted or changed it, or nobody knows whether it was saved.
      if (['not_found', 'changed'].includes(failure.code) || isUnsure(failure)) engine.refresh()
      if (failure.code === 'changed' && form) await lookAgain(form)
    }
  }
  const show = (failure: EngineError) => {
    const { field, fields: again = [] } = failure.details ?? {}
    const { main, advanced } = form ? changeableOf(form, values) : { main: [], advanced: [] }
    const shown = [...main, ...advanced]
    const missing = shown.filter(({ name }) => again.includes(name))
    const place = words.find((each) => each === field) ?? shown.find(({ name }) => name === field)
    // Another service behind S3 has other fields, and what is saved for the old one has none here.
    const unseen = again.filter((name) => {
      const own = form?.fields.filter((each) => each.name === name) ?? []
      return form && own.length > 0 && !own.some(({ provider }) => matches(provider, variantOf(form, values)))
    })
    if (unseen.length > 0) {
      const message = `The new service does not know everything that is saved here as a secret: ${unseen.map(labelOf).join(', ')}. filebridge cannot take that away, so add a new connection for the new service`
      setError(new EngineError({ code: 'option_denied', message, retryable: false }))
    } else if (missing.length > 0) refuse(Object.fromEntries(missing.map((each) => [keyOf(each), againText(connection, each)])))
    else if (place) refuse({ [typeof place === 'string' ? place : keyOf(place)]: sentence(failure.message) })
    else setError(failure)
  }
  /** Goes on from how the connection is now, with what was typed, but without the passwords: they were for the server or the user of before. */
  const lookAgain = async (of: Provider) => {
    const now = await engine.client.connection(connection.id).catch(() => null)
    if (now === null) return
    const secrets = new Set(of.fields.filter(isSecret).map(keyOf))
    const gone = Object.entries(server?.values ?? {}).filter(([key, value]) => secrets.has(key) && value !== '')
    // Without a word, the next “Save” would have nothing to send, and look as if it had saved the password.
    if (gone.length > 0) refuse(Object.fromEntries(gone.map(([key]) => [key, typedBefore])))
    setServer((all) => {
      if (all === null) return null
      const before = valuesOf(of, all.seen)
      const kept = Object.entries(all.values).filter(([key, value]) => value !== (before[key] ?? '') && !secrets.has(key))
      return { seen: now, values: { ...valuesOf(of, now), ...Object.fromEntries(kept) } }
    })
  }

  const onNewGroupKey = (event: KeyboardEvent) => {
    // The first Enter makes the group, and only the next one ends the form.
    if (event.key !== 'Enter' || newGroup.trim() === '') return
    event.preventDefault()
    addGroup()
  }

  return (
    <form
      ref={element}
      noValidate
      className={styles['form']}
      onSubmit={(event) => {
        event.preventDefault()
        void save()
      }}
    >
      <h2>Name and notes</h2>
      <TextField
        // The user has just asked for this form, and this is its first field.
        // oxlint-disable-next-line jsx-a11y/no-autofocus
        autoFocus
        required
        label="Name"
        value={valueOf('label')}
        error={problems['label']}
        onChange={enter('label')}
      />
      <TextArea
        label="Note"
        hint="Kept in the encrypted file with the passwords. The list shows the first line."
        rows={5}
        value={valueOf('note')}
        error={problems['note']}
        onChange={enter('note')}
      />
      <fieldset className={styles['groups']}>
        <legend>Groups</legend>
        <div className={styles['choices']}>
          {groupsOf([...others, ...groups, ...made, ...connection.groups]).map((name) => (
            <Checkbox
              key={groupKey(name)}
              label={visibleText(name)}
              checked={groups.some((each) => groupKey(each) === groupKey(name))}
              onChange={(on) => setGroups(on ? [...groups, name] : groups.filter((each) => groupKey(each) !== groupKey(name)))}
            />
          ))}
        </div>
        <div className={styles['newGroup']}>
          <TextField
            ref={groupField}
            label="New group"
            value={newGroup}
            error={problems['groups']}
            onChange={(value) => {
              setNewGroup(value)
              forget('groups')
            }}
            onKeyDown={onNewGroupKey}
          />
          <Button icon="plus" disabled={newGroup.trim() === ''} onClick={addGroup}>
            Add group
          </Button>
        </div>
      </fieldset>
      {!isOnlyAWay(connection) && (
        <>
          <TextField
            label="Folder that is shown first"
            hint="Files opens it when you open this connection. The folders above it stay open too. Empty for the one where the connection begins."
            value={valueOf('start')}
            error={problems['start']}
            onChange={enter('start')}
          />
          {local && (
            <TextField
              label="Folder for downloads"
              hint="A folder of this computer. Files shows it on the other side when you open this connection."
              placeholder={local.home === undefined ? undefined : folderText(`/${local.home}/Downloads`)}
              value={valueOf('download_to')}
              error={problems['download_to']}
              onChange={enter('download_to')}
            />
          )}
        </>
      )}
      {isBuilt(connection) && (
        <p>
          It is built on {joined(connection.builds_on.map((base) => visibleText(baseText(base, data))))}, and that stays so. For another folder, add
          a new connection.
        </p>
      )}
      {!isBuilt(connection) && (
        <ServerFields
          form={form}
          unread={unread}
          onRetry={readForm}
          connection={connection}
          values={values}
          root={valueOf('root')}
          problems={problems}
          tries={tries}
          onRoot={enter('root')}
          onChange={enterServer}
        />
      )}
      {error && <ErrorPanel error={error} />}
      {error && isUnsure(error) && (
        <p role="alert">
          {isCopy
            ? 'The second connection may be there all the same, so look at the list before you try again.'
            : 'It is not certain whether this was saved. You can save it once more.'}
        </p>
      )}
      {question && (
        <ChangeQuestion
          error={question}
          connection={connection}
          onYes={() => void save({ ...agreed, ...questionIn(question) })}
          onCopy={() => void save(agreed, true)}
          onClose={() => setQuestion(null)}
        />
      )}
      <div className={styles['buttons']}>
        <Button variant="primary" submit busy={busy}>
          Save
        </Button>
        <Button disabled={busy} onClick={() => onDone()}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

/**
 * What of the form is not saved yet, or null if the first folder is outside of the connection. `home` is the home folder of
 * this computer, for which people write "~".
 */
export function changesOf(
  connection: Connection,
  { label, note, groups, start: folder, download_to: typedFolder, root }: Partial<Record<Text, string>> & { groups?: readonly string[] },
  home: string | undefined,
): ConnectionChange | null {
  const start = folder === undefined ? undefined : readField(folder, root ?? connection.root)
  if (start === null) return null
  const downloadTo = home === undefined ? typedFolder : typedFolder?.replace(/^~(?=\/|$)/, folderText(`/${home}`))
  const change: ConnectionChange = {
    ...(label !== undefined && label !== connection.label && { label }),
    ...(note !== undefined && note !== connection.note && { note }),
    ...(start !== undefined && start !== connection.start && { start }),
    ...(downloadTo !== undefined && downloadTo !== folderText(connection.download_to) && { download_to: downloadTo }),
    ...(root !== undefined && root !== connection.root && { root }),
  }
  return groups === undefined || isSame(groups, connection.groups) ? change : { ...change, groups: [...groups] }
}

/** Whether these are the same groups. Their order says nothing. */
function isSame(some: readonly string[], others: readonly string[]): boolean {
  return some.length === others.length && some.every((name) => others.includes(name))
}

const typedBefore = 'What you have typed here was for the old server or user, so it is gone and was not saved. Enter what the new one takes.'

/** Why a saved secret is needed once more. The parts of a sign-in at Storj belong together, whatever the server is. */
function againText({ type }: Connection, { name }: ProviderField): string {
  if (type === 'storj') return 'This belongs to the access that you have changed. Enter it again.'
  const what = name === 'pass' || name === 'password' ? 'the password' : 'this'
  return `This is another server, or another way to it. Enter ${what} again, so that it does not go to a stranger.`
}
