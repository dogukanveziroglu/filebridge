import { useEffect, useEffectEvent, useId, useRef, useState } from 'react'
import { navigate, reset } from '../../app/router'
import { Button, IconButton } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Select, TextField } from '../../components/Field'
import { Loading } from '../../components/States'
import { toast } from '../../components/Toast'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import { isOnlyRead } from '../../engine/lens'
import type { Bases, Connection, Provider } from '../../engine/types'
import { isElsewhere } from '../../lib/focus'
import { sentence, visibleText } from '../../lib/text'
import { hasMoved, useMoved } from '../files/moved'
import { fieldText, nameOf } from '../files/place'
import { useChoice } from '../unsent/dialogs'
import styles from './BuiltForm.module.css'
import { leftText } from './texts'

/** A folder of another connection. The number is only for this form. */
interface Part {
  key: number
  name: string
  connection: string
  path: string
  /** The connections as they were when somebody has chosen this one or its folder. */
  seen: readonly Connection[] | null
}

interface Ends {
  onCreated: (id: string) => void
  /** Leaves the page, for the new connection in the list. */
  onDone: (id: string) => void
  onCancel: () => void
}

/** The form of a connection that is built on folders of others: one, or several side by side with a name for each. */
export function BuiltForm({ form, bases, ...ends }: { form: Provider; bases: Bases } & Ends) {
  const { onCancel } = ends
  if (form.type === 'crypt') {
    return (
      <Elsewhere
        to="Go to Files"
        onGo={() => {
          navigate('files')
          reset('connections') // or this page would stand in the place of the list from now on
        }}
        onCancel={onCancel}
      >
        An encrypted folder begins where it shall be: open that folder under Files, and choose “New encrypted folder…” in the menu that a right click
        opens there. For one that is encrypted already, also with rclone, choose “Open as encrypted folder…”.
      </Elsewhere>
    )
  }
  if (form.type === 'cryptomator') {
    return (
      <Elsewhere
        to="Go to Files"
        onGo={() => {
          navigate('files')
          reset('connections')
        }}
        onCancel={onCancel}
      >
        Open the folder of the vault under Files, which has vault.cryptomator in it. filebridge says there that it is a vault, and asks for its passphrase.
        It reads in it, and changes nothing. It makes no new vaults yet: the app of Cryptomator does that.
      </Elsewhere>
    )
  }
  if (isOnlyRead(form.type)) {
    return (
      <Elsewhere to="Import" onGo={() => navigate('connections', { import: '' })} onCancel={onCancel}>
        filebridge can only read through such a connection, because it keeps one file in several places. So it makes none itself. One that is in the
        settings of rclone can come from there.
      </Elsewhere>
    )
  }
  return <Folders type={form.type} isNamed={bases.named} {...ends} />
}

function Elsewhere({ to, onGo, onCancel, children }: { to: string; onGo: () => void; onCancel: () => void; children: string }) {
  return (
    <div className={styles['form']}>
      <p>{children}</p>
      <div className={styles['buttons']}>
        <Button variant="primary" onClick={onGo}>
          {to}
        </Button>
        <Button onClick={onCancel}>Cancel</Button>
      </div>
    </div>
  )
}

function Folders({ type, isNamed, onCreated, onDone, onCancel }: { type: string; isNamed: boolean } & Ends) {
  const engine = useEngine()
  const { data, error: unread } = useConnections()
  const all = (data ?? []).filter((each) => !isOnlyAWay(each))
  const [label, setLabel] = useState('')
  const [parts, setParts] = useState<readonly Part[]>([{ key: 0, ...nothing }])
  const [choosing, setChoosing] = useState<Part | null>(null)
  useMoved([choosing?.connection], () => setChoosing(null))
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<{ field: string; text: string } | null>(null)
  const [error, setError] = useState<EngineError | null>(null)
  const [saved, setSaved] = useState<string | null>(null)
  const box = useRef<HTMLFormElement>(null)
  const next = useRef(1)
  const title = useId()

  // As in ConnectionForm: not while another screen hides this page, or it would pull the user back.
  const done = useEffectEvent(onDone)
  useEffect(() => {
    if (saved !== null) done(saved)
  }, [saved])

  const change = (key: number, by: Partial<Part>) => {
    setParts((now) => now.map((each) => (each.key === key ? { ...each, ...by } : each)))
    setProblem(null)
    setError(null)
  }
  /** Leads to the field. After an answer, `from` is what had the focus when the engine was asked. */
  const refuse = (field: string, text: string, from = document.activeElement) => {
    setProblem({ field, text })
    if (!isElsewhere(from)) box.current?.querySelector<HTMLElement>(`[data-field="${field}"]`)?.focus()
  }
  const problemOf = (field: string) => (problem?.field === field ? problem.text : undefined)
  const create = async () => {
    if (busy) return
    const from = document.activeElement
    const page = box.current
    setError(null)
    setProblem(null)
    if (label.trim() === '') return refuse('label', 'Type a name.')
    for (const { key, name, connection, seen } of parts) {
      if (connection === '') return refuse(`connection-${key}`, 'Choose a connection.')
      if (hasMoved(connection, seen, data ?? [])) {
        change(key, { connection: '', path: '', seen: data }) // or the next try would take all of the new place
        return refuse(`connection-${key}`, 'This connection leads somewhere else since you have chosen it. Choose both again.')
      }
      const isTwice = parts.some((each) => each.key < key && each.name.trim().toLowerCase() === name.trim().toLowerCase())
      if (isNamed && name.trim() === '') return refuse(`name-${key}`, 'Type a name.')
      if (isNamed && isTwice) return refuse(`name-${key}`, 'Another folder has this name already.')
    }
    setBusy(true)
    try {
      const folders = parts.map(({ name, connection, path }) => ({ connection, path, ...(isNamed && { name: name.trim() }) }))
      const { id } = await engine.createConnection({ label: label.trim(), type, root: '', options: {}, builds_on: folders })
      onCreated(id)
      setSaved(id)
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      if (!page?.isConnected) toast({ text: leftText({ label: label.trim() }, failure, 'new'), tone: 'danger' })
      else if (failure.details?.field === 'label') refuse('label', sentence(failure.message), from)
      else setError(failure)
      if (isUnsure(failure)) engine.refresh()
    }
  }
  return (
    <>
      <form
        ref={box}
        noValidate
        className={styles['form']}
        onSubmit={(event) => {
          event.preventDefault()
          void create()
        }}
      >
        <TextField
          // The user has just asked for this form, and this is its first field.
          // oxlint-disable-next-line jsx-a11y/no-autofocus
          autoFocus
          required
          data-field="label"
          label="Name"
          value={label}
          error={problemOf('label')}
          onChange={(text) => {
            setLabel(text)
            setProblem(null)
          }}
        />
        {isNamed && <h2 id={title}>Folders in it</h2>}
        {!data && (unread ? <ErrorPanel title="The connections could not be read" error={unread} onRetry={engine.refresh} /> : <Loading>Reading the connections…</Loading>)}
        {(data ? parts : []).map((part, n) => (
          <div key={part.key} role="group" aria-label={isNamed ? `Folder ${n + 1}` : 'Folder'} className={styles['part']}>
            {isNamed && (
              <TextField
                required
                data-field={`name-${part.key}`}
                label="Name of the folder"
                value={part.name}
                error={problemOf(`name-${part.key}`)}
                onChange={(name) => change(part.key, { name })}
              />
            )}
            <Select
              required
              data-field={`connection-${part.key}`}
              label="Connection"
              value={part.connection}
              error={problemOf(`connection-${part.key}`)}
              options={[{ value: '', label: 'Choose one' }, ...all.map((each) => ({ value: each.id, label: visibleText(each.label) }))]}
              onChange={(connection) => change(part.key, { connection, path: '', seen: data })}
            />
            <p>{part.connection === '' ? 'Then choose a folder in it.' : `Folder: ${part.path === '' ? 'all of it' : visibleText(part.path)}`}</p>
            <div className={styles['buttons']}>
              <Button disabled={part.connection === ''} onClick={() => setChoosing(part)}>
                Choose the folder…
              </Button>
              {parts.length > 1 && (
                <IconButton
                  icon="trash"
                  label={`Take folder ${n + 1} out`}
                  onClick={() => {
                    setParts(parts.filter((each) => each !== part))
                    box.current?.querySelector<HTMLElement>('[data-add]')?.focus() // this button goes away
                  }}
                />
              )}
            </div>
          </div>
        ))}
        {isNamed && data && (
          <div>
            <Button data-add icon="plus" onClick={() => setParts([...parts, { key: next.current++, ...nothing }])}>
              Add a folder
            </Button>
          </div>
        )}
        <p className={styles['muted']}>The files stay where they are, and what is deleted goes to the trash there. These folders cannot be changed later.</p>
        {error && <ErrorPanel error={error} />}
        {error && isUnsure(error) && <p role="alert">It may have been added all the same, so look at the list before you try again.</p>}
        <div className={styles['buttons']}>
          <Button variant="primary" submit busy={busy} disabled={!data}>
            Add connection
          </Button>
          <Button disabled={busy} onClick={onCancel}>
            Cancel
          </Button>
        </div>
      </form>
      {/* Beside the form, because one cannot be in another one. */}
      {choosing && (
        <Choice
          key={choosing.key}
          connection={all.find(({ id }) => id === choosing.connection)}
          start={choosing.path}
          onChosen={(path) => {
            // The name of the folder is mostly the right one here too.
            change(choosing.key, { path, seen: data, ...(choosing.name.trim() === '' && { name: nameOf(path) }) })
            setChoosing(null)
          }}
          onClose={() => setChoosing(null)}
        />
      )}
    </>
  )
}

const nothing: Omit<Part, 'key'> = { name: '', connection: '', path: '', seen: null }

function Choice({ connection, ...rest }: { connection: Connection | undefined; start: string; onChosen: (path: string) => void; onClose: () => void }) {
  return connection ? <FolderDialog connection={connection} {...rest} /> : null
}

function FolderDialog({ connection, start, onChosen, onClose }: { connection: Connection; start: string; onChosen: (path: string) => void; onClose: () => void }) {
  const folder = useChoice(connection, start || (connection.home ?? ''))
  const place = visibleText(connection.built_in ? fieldText(folder.path, connection.root) : folder.path)
  return (
    <Dialog
      title={`A folder in “${visibleText(connection.label)}”`}
      onClose={onClose}
      onSubmit={() => {
        if (folder.check()) onChosen(folder.path)
      }}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit>
            {folder.path === '' ? 'Take all of it' : `Take ${place}`}
          </Button>
        </>
      }
    >
      {folder.choice}
    </Dialog>
  )
}
