import { useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { TextField } from '../../components/Field'
import { FolderWarnings } from '../../components/FolderWarnings'
import { Loading } from '../../components/States'
import { toast } from '../../components/Toast'
import { EngineError, toEngineError } from '../../engine/errors'
import { useFolder } from '../../engine/folder'
import { useEngine } from '../../engine/hooks'
import { isTrash } from '../../engine/trash'
import type { Change, Connection } from '../../engine/types'
import { formatBytes, formatTime, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { FolderChoice } from '../connections/FolderChoice'
import { someOf } from '../connections/importWords'
import { useMoves } from '../files/moved'
import { fieldText, outsideText, pathIn } from '../files/place'
import { baseName, connectionName, parentOf, placeName } from '../transfers/words'
import { explain } from './words'

/** The folder that is open in a dialog, and what is typed in its field. */
export function useChoice(connection: Connection, start: string) {
  const { id, root, built_in: isHere } = connection
  // A path of this computer has its slash in front, as everywhere else.
  const textOf = (path: string) => (isHere ? fieldText(path, root) : path)
  const [{ path, text }, setChosen] = useState({ path: start, text: textOf(start) })
  const [problem, setProblem] = useState<string>()
  const view = useFolder(id, path, useMoves(id))
  const field = useRef<HTMLInputElement>(null)
  const refuse = (why: string) => {
    setProblem(why)
    field.current?.focus()
  }
  return {
    path,
    /** Whether the open folder is the one in the field. Leaving the field opens what was typed, unless it is outside of the connection. */
    check: (): boolean => {
      if (text === textOf(path)) return true
      refuse(outsideText(root))
      return false
    },
    refuse,
    choice: (
      <FolderChoice
        connection={connection}
        view={view}
        path={path}
        text={text}
        whole={isHere}
        problem={problem}
        field={field}
        onText={(next) => {
          setChosen({ path, text: next })
          setProblem(undefined)
        }}
        onOpen={(next) => {
          if (next === null) return setProblem(outsideText(root))
          setChosen({ path: next, text: textOf(next) })
          setProblem(undefined)
        }}
      />
    ),
  }
}

export type Props = {
  change: Change
  connections: readonly Connection[]
  /** Deletes a change for good, but only in the version that is given. */
  giveUp: (change: Change) => Promise<void>
  onClose: () => void
}

/** Saves a copy on this computer, for example to look at a file before it takes the place of another one. */
export function SaveDialog({ connections, ...props }: Props) {
  const here = connections.find((each) => each.built_in)
  return here ? <SaveForm here={here} {...props} /> : null
}

function SaveForm({ here, change: { id, path }, onClose }: Pick<Props, 'change' | 'onClose'> & { here: Connection }) {
  const { client } = useEngine()
  const folder = useChoice(here, here.home ?? '')
  const { busy, error, run } = useAction(folder.refuse)
  const save = async () => {
    if (!folder.check()) return
    const saved = await run(() => client.saveChange(id, { connection: here.id, path: folder.path }))
    if (!saved) return
    toast({ text: `Saved as ${fieldText(saved.path, here.root)}.`, tone: 'ok' })
    onClose()
  }
  return (
    <Dialog
      title={`Save a copy of “${visibleText(baseName(path))}”`}
      onClose={onClose}
      onSubmit={() => void save()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy}>
            Save the copy
          </Button>
        </>
      }
    >
      <p>Choose a folder of this computer. Nothing there is replaced, and the file stays in this list.</p>
      {folder.choice}
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}

/** Sends a file to another folder of its connection, or under another name. */
export function ElsewhereDialog({ connections, ...props }: Props) {
  const connection = connections.find(({ id }) => id === props.change.connection)
  return connection ? <ElsewhereForm connection={connection} {...props} /> : null
}

function ElsewhereForm({ connection, change: { id, path }, onClose }: Pick<Props, 'change' | 'onClose'> & { connection: Connection }) {
  const engine = useEngine()
  const folder = useChoice(connection, parentOf(path))
  const [name, setName] = useState(baseName(path))
  const [problem, setProblem] = useState<string>()
  const { busy, error, run } = useAction(setProblem)
  const send = async () => {
    if (!folder.check()) return
    if (name === '' || name.includes('/')) return setProblem('A name must not be empty, and must not contain a slash.')
    const to = pathIn({ connection: connection.id, path: folder.path }, name)
    // For the engine, that is only another try, and then it replaces what is there.
    if (to === path) return setProblem('This is the place that it had. Choose another folder or another name.')
    if (await run(() => engine.retryChange(id, { path: to }))) onClose()
  }
  return (
    <Dialog
      title={`Send “${visibleText(baseName(path))}” to another place`}
      onClose={onClose}
      onSubmit={() => void send()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy}>
            Send it there
          </Button>
        </>
      }
    >
      <p>Choose a folder on {visibleText(connection.label)}. If a file has the same name there, this one gets another one.</p>
      {folder.choice}
      <TextField
        label="Name"
        value={name}
        error={problem}
        onChange={(next) => {
          setName(next)
          setProblem(undefined)
        }}
      />
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}

/** Runs what a form is for. An error about a field goes to that field. */
function useAction(refuse: (why: string) => void) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const run = async <T,>(action: () => Promise<T>): Promise<T | null> => {
    setBusy(true)
    setError(null)
    try {
      return await action()
    } catch (err) {
      const failure = toEngineError(err)
      if (failure.details?.field === 'path') refuse(sentence(failure.message))
      else setError(failure)
      return null
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, run }
}

/**
 * Asks whether the folder at the server is the right one. A disk can be missing there, and an empty folder in its place: whoever
 * says yes without a look would not find the file again.
 */
export function FolderQuestion({ change: { id, connection, path }, connections, onClose }: Props) {
  const place = placeName({ connection, path: parentOf(path) }, connections)
  const engine = useEngine()
  const { folder, loading, error, reload } = useFolder(connection, parentOf(path), useMoves(connection))
  const names = folder?.entries.filter(({ kind, name }) => kind !== 'foreign' && !isTrash(name)).map(({ name }) => name) ?? []
  // Their names say nothing to anybody, and that they are there is no sign that this is the right folder.
  const foreign = folder?.entries.filter(({ kind }) => kind === 'foreign').length ?? 0
  return (
    <ConfirmDialog
      title={`Is this still the right folder for “${visibleText(baseName(path))}”?`}
      confirm="Send it there"
      // Without the folder, the engine would only wait again.
      off={loading ? 'filebridge is still looking into the folder.' : error ? 'Nobody knows what is in the folder. Look again first.' : undefined}
      onConfirm={() => engine.retryChange(id, { force: true })}
      onClose={onClose}
    >
      <p>
        filebridge finds nothing in “{visibleText(place)}” of what was there before. Perhaps a disk is not connected at the server. If you send the
        file now, it can end up in an empty folder that nobody sees later.
      </p>
      {error ? (
        <>
          <p>
            {error.code === 'path_not_found'
              ? 'There is no such folder at the moment. Choose another place, or wait until it is back.'
              : `The folder cannot be read at the moment. ${sentence(error.message)}`}
          </p>
          <p>
            <Button icon="refresh" busy={loading} onClick={reload}>
              Look again
            </Button>
          </p>
        </>
      ) : loading || !folder ? (
        <Loading>Looking into the folder…</Loading>
      ) : names.length === 0 ? (
        <p>
          {!folder.complete
            ? 'The server did not say everything that is in this folder, so it can look empty and not be.'
            : foreign > 0
              ? 'Nothing that is in this folder now opens with its password.'
              : 'There is nothing in this folder now.'}
        </p>
      ) : (
        <p>
          {!folder.complete && 'At least '}
          {plural(names.length, 'entry is', 'entries are')} in this folder now: {someOf(names)}.
        </p>
      )}
      {foreign > 0 && !loading && !error && (
        <p>{plural(foreign, 'entry in it is', 'entries in it are')} not encrypted with the password of this folder.</p>
      )}
      {folder && !folder.complete && !error && folder.warnings.length > 0 && (
        <div className="server-text">
          <FolderWarnings>{folder.warnings}</FolderWarnings>
        </div>
      )}
    </ConfirmDialog>
  )
}

/** Asks before something that can be only a part of a file takes the place of a good one. */
export function PartQuestion({ change, onClose }: Props) {
  const engine = useEngine()
  return (
    <ConfirmDialog
      title={`Send “${visibleText(baseName(change.path))}” all the same?`}
      confirm="Send it"
      onConfirm={() => engine.retryChange(change.id)}
      onClose={onClose}
    >
      <p>{explain(change)[0]}</p>
      <p>
        If there is an older version at the server, this one takes its place, and the old one goes to the trash there. Save a copy and look at it
        first if you are not sure.
      </p>
    </ConfirmDialog>
  )
}

/** Asks before a file goes for good. The engine compares the version: a program can save the file again while the question is open. */
export function GiveUpQuestion({ change, connections, giveUp, onClose }: Props) {
  const { connection, path, size, since, is_new: isNew } = change
  const server = visibleText(connectionName(connection, connections))
  return (
    <ConfirmDialog
      danger
      title={`Give up “${visibleText(baseName(path))}”?`}
      confirm="Delete it for good"
      onConfirm={() => giveUp(change)}
      onClose={onClose}
    >
      <p>
        This deletes what programs have saved in this file since {formatTime(since)}, {formatBytes(size)}. No server has it, and nobody can bring it back.
      </p>
      {/* After “Another place…”, the server can have an older version at the first one. */}
      <p>{isNew ? `filebridge knows of no older version at this place on ${server}.` : `What ${server} has at this place stays as it is.`}</p>
    </ConfirmDialog>
  )
}
