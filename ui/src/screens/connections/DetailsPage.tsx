import { type KeyboardEvent, useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from 'react'
import { addressOf } from '../../app/router'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, TextArea, TextField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, errorTitle, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import type { Connection, ConnectionChange } from '../../engine/types'
import { sentence, visibleText } from '../../lib/text'
import { outsideText, readField } from '../files/place'
import styles from './DetailsPage.module.css'
import { groupKey, groupsOf } from './order'

type Field = 'label' | 'note' | 'groups' | 'start' | 'download_to'

/**
 * The name of a connection, a note, its groups and two folders. No server is asked about any of it, and transfers go on.
 * Only what the user has changed is sent, so another window can change the rest at the same time.
 */
export function DetailsPage({ connection, onDone }: { connection: Connection; onDone: () => void }) {
  const engine = useEngine()
  const { data } = useConnections()
  const local = data?.find((each) => each.built_in)
  const others = (data ?? []).filter(({ id }) => id !== connection.id).flatMap(({ groups }) => groups)

  // What is not in here is as it is saved.
  const [typed, setTyped] = useState<Partial<Record<Exclude<Field, 'groups'>, string>>>({})
  const [chosen, setChosen] = useState<readonly string[]>(connection.groups)
  const [touched, setTouched] = useState(false)
  const groups = touched ? chosen : connection.groups
  // Those that were made here stay in sight when nobody chooses them any more.
  const [made, setMade] = useState<readonly string[]>([])
  const [newGroup, setNewGroup] = useState('')
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState(false)
  const [problem, setProblem] = useState<{ field: Field; text: string } | null>(null)
  const [error, setError] = useState<EngineError | null>(null)
  const form = useRef<HTMLFormElement>(null)
  const groupField = useRef<HTMLInputElement>(null)

  // No event says that another program has changed a connection. Whoever adds a line to an old note would take the new one away.
  useEffect(() => engine.refresh(), [engine])
  // In an effect, because those of a hidden screen wait: the user can be on another one while the engine is busy.
  const done = useEffectEvent(onDone)
  useEffect(() => {
    if (saved) done()
  }, [saved])
  useLayoutEffect(() => {
    if (problem !== null) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  }, [problem])

  const valueOf = (field: Exclude<Field, 'groups'>) => typed[field] ?? connection[field]
  const enter = (field: Exclude<Field, 'groups'>) => (value: string) => {
    // A letter that was taken back is no change. It must not take away what another window saves meanwhile.
    const { [field]: _, ...rest } = typed
    setTyped(value === connection[field] ? rest : { ...typed, [field]: value })
    forget(field)
  }
  const forget = (field: Field) => {
    if (problem?.field === field) setProblem(null)
  }
  const problemOf = (field: Field) => (problem?.field === field ? problem.text : undefined)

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

  const save = async () => {
    if (busy) return
    const change = changesOf(connection, { ...typed, groups: withNew() }, local?.home)
    if (change === null) {
      setProblem({ field: 'start', text: outsideText(connection.root) })
      return
    }
    if (Object.keys(change).length === 0) {
      onDone()
      return
    }
    setBusy(true)
    setProblem(null)
    setError(null)
    const here = addressOf('connections')
    try {
      await engine.changeConnection(connection.id, change)
      setSaved(true)
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      const field = (['label', 'note', 'groups', 'start', 'download_to'] as const).find((each) => each === failure.details?.field)
      if (addressOf('connections') !== here) {
        toast({ text: `“${connection.label}” was not changed: ${errorTitle(failure)}. ${sentence(failure.message)}`, tone: 'danger' })
      } else if (field) setProblem({ field, text: sentence(failure.message) })
      else setError(failure)
      // Another program has deleted it, or nobody knows whether it was saved.
      if (failure.code === 'not_found' || isUnsure(failure)) engine.refresh()
    }
  }

  const onNewGroupKey = (event: KeyboardEvent) => {
    // The first Enter makes the group, and only the next one ends the form.
    if (event.key !== 'Enter' || newGroup.trim() === '') return
    event.preventDefault()
    addGroup()
  }

  return (
    <form
      ref={form}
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
        error={problemOf('label')}
        onChange={enter('label')}
      />
      <TextArea
        label="Note"
        hint="Kept in the encrypted file with the passwords. The list shows the first line."
        rows={5}
        value={valueOf('note')}
        error={problemOf('note')}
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
            error={problemOf('groups')}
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
            error={problemOf('start')}
            onChange={enter('start')}
          />
          {local && (
            <TextField
              label="Folder for downloads"
              hint="A folder of this computer. Files shows it on the other side when you open this connection."
              placeholder={local.home === undefined ? undefined : `/${local.home}/Downloads`}
              value={valueOf('download_to')}
              error={problemOf('download_to')}
              onChange={enter('download_to')}
            />
          )}
        </>
      )}
      {error && <ErrorPanel error={error} />}
      {error && isUnsure(error) && <p role="alert">It is not certain whether this was saved. You can save it once more.</p>}
      <div className={styles['buttons']}>
        <Button variant="primary" submit busy={busy}>
          Save
        </Button>
        <Button disabled={busy} onClick={onDone}>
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
  { label, note, groups, start: folder, download_to: typedFolder }: Partial<Record<Exclude<Field, 'groups'>, string>> & { groups?: readonly string[] },
  home: string | undefined,
): ConnectionChange | null {
  const start = folder === undefined ? undefined : readField(folder, connection.root)
  if (start === null) return null
  const downloadTo = home === undefined ? typedFolder : typedFolder?.replace(/^~(?=\/|$)/, `/${home}`)
  const change: ConnectionChange = {
    ...(label !== undefined && label !== connection.label && { label }),
    ...(note !== undefined && note !== connection.note && { note }),
    ...(start !== undefined && start !== connection.start && { start }),
    ...(downloadTo !== undefined && downloadTo !== connection.download_to && { download_to: downloadTo }),
  }
  return groups === undefined || isSame(groups, connection.groups) ? change : { ...change, groups: [...groups] }
}

/** Whether these are the same groups. Their order says nothing. */
function isSame(some: readonly string[], others: readonly string[]): boolean {
  return some.length === others.length && some.every((name) => others.includes(name))
}
