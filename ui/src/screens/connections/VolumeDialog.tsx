import { type ReactNode, useEffect, useId, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, RadioGroup, Select, TextField } from '../../components/Field'
import { Loading } from '../../components/States'
import { toast, toastError } from '../../components/Toast'
import type { EngineClient } from '../../engine/client'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useFolder } from '../../engine/folder'
import { useConnections, useEngine, useEngineState, useVolumes } from '../../engine/hooks'
import { hasSealed } from '../../engine/lens'
import type { EngineStore } from '../../engine/store'
import type { Connection, ErrorPayload, NewVolume, Volume, VolumeSupport } from '../../engine/types'
import { isElsewhere } from '../../lib/focus'
import { sentence, visibleText } from '../../lib/text'
import { readsOnly } from '../encrypted/words'
import { useMoves } from '../files/moved'
import { outsideText } from '../files/place'
import { FolderChoice } from './FolderChoice'
import { useRead } from './read'
import { atStartLabel, madeText, newName, useThing, writeLabel } from './volumeWords'
import styles from './Volumes.module.css'

/** After a restart of the computer, nothing starts filebridge unless somebody has switched that on, and nobody expects that here. */
function StartsItself() {
  const [{ data }] = useRead((client, signal) => client.atSignIn(signal))
  if (data?.on !== false) return null
  return <p>filebridge does not start with your computer yet. Switch that on too, with “Start at the sign-in…” in the menu at the top right.</p>
}

/** Makes a folder of this computer from a connection or from a part of it, or says what is missing for that. */
export function VolumeDialog({
  connection,
  onMade,
  onClose,
}: {
  connection: Connection
  /** Programs can use the folder. The engine has asked the server, but it can be without an answer. The user can have closed the dialog before. */
  onMade: () => void
  onClose: () => void
}) {
  const engine = useEngine()
  const { data, error } = useEngineState((state) => state.engine)
  const title = `Use “${visibleText(connection.label)}” as a ${useThing()}`
  if (data?.volumes.problem) return <Missing title={title} problem={data.volumes.problem} error={error} onClose={onClose} />
  if (data) return <VolumeForm title={title} connection={connection} support={data.volumes} onMade={onMade} onClose={onClose} />
  return (
    <Dialog title={title} onClose={onClose}>
      {error ? <ErrorPanel error={error} onRetry={engine.refresh} /> : <Loading />}
    </Dialog>
  )
}

function Missing({
  title,
  problem,
  error,
  onClose,
}: {
  title: string
  problem: ErrorPayload
  /** Why the engine could not be asked once more, so nobody knows whether the problem is still there. */
  error: EngineError | null
  onClose: () => void
}) {
  const engine = useEngine()
  const [busy, setBusy] = useState(false)
  const [tries, setTries] = useState(0)
  // After fuse3 is there, something else can be missing.
  const [before, setBefore] = useState('')
  const again = async () => {
    setBefore(problem.message)
    setBusy(true)
    await engine.readEngine()
    setBusy(false)
    setTries((n) => n + 1)
  }
  return (
    <Dialog
      title={title}
      described
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose}>Close</Button>
          <Button variant="primary" icon="refresh" busy={busy} data-autofocus onClick={() => void again()}>
            Try again
          </Button>
        </>
      }
    >
      {/* As it is: a full stop at the end would get into the command that the user copies. */}
      <p className="server-text">{problem.message}</p>
      {problem.details?.missing?.includes('winfsp') && (
        <p>
          <Elsewhere to="https://winfsp.dev">Open the page of WinFsp</Elsewhere>
        </p>
      )}
      {before === problem.message && !busy && !error && (
        <p key={tries} role="alert">
          It is still the same.
        </p>
      )}
      {error && !busy && <ErrorPanel error={error} />}
    </Dialog>
  )
}

/** A link to a page of somebody else. */
const Elsewhere = ({ to, children }: { to: string; children: ReactNode }) => (
  <a href={to} target="_blank" rel="noopener noreferrer">
    {children}
  </a>
)

type Field = 'folder' | 'name' | 'place'

const parts = [
  { value: 'all', label: 'Everything' },
  { value: 'folder', label: 'One folder' },
] as const

function VolumeForm({
  title,
  connection,
  support: { folder, only_read: systemLimit, makes_folders: makesFolders, drives: letters },
  onMade,
  onClose,
}: {
  title: string
  connection: Connection
  support: VolumeSupport
  onMade: () => void
  onClose: () => void
}) {
  const engine = useEngine()
  const { data: volumes } = useVolumes()
  const { data: connections } = useConnections()
  const question = useId()
  const [part, setPart] = useState<(typeof parts)[number]['value']>('all')
  const [chosen, setChosen] = useState({ path: '', text: '' })
  // Null as long as the user has not typed one.
  const [typedName, setName] = useState<string | null>(null)
  const [typedPlace, setPlace] = useState<string | null>(null)
  const [wantsWrite, setCanWrite] = useState(false)
  const [atStart, setAtStart] = useState(false)
  /** The name of the volume that is being made. From then on it is taken, and must not become another one here. */
  const [making, setMaking] = useState<string | null>(null)
  const [problem, setProblem] = useState<{ field: Field; text: string } | null>(null)
  const [error, setError] = useState<EngineError | null>(null)
  /** Nobody knows whether the engine has made it. */
  const [isDoubtful, setDoubtful] = useState(false)
  const folderField = useRef<HTMLInputElement>(null)
  const nameField = useRef<HTMLInputElement>(null)
  const placeField = useRef<HTMLInputElement>(null)
  const driveField = useRef<HTMLSelectElement>(null)

  /** The user has closed it. It is also not open, but still there, while the user is on another screen. */
  const isLeft = useRef(false)
  const leave = () => {
    isLeft.current = true
    onClose()
  }
  const isOpen = useRef(false)
  useEffect(() => {
    isOpen.current = true
    return () => {
      isOpen.current = false
    }
  }, [])

  const path = part === 'all' ? '' : chosen.path
  const onlyRead = systemLimit || readsOnly({ connection: connection.id, path }, connections) || ''
  const canWrite = wantsWrite && !onlyRead
  // From then on the chosen folder is read, also behind "Everything": whoever comes back to it causes no further question.
  const [isRead, setIsRead] = useState(false)
  // After a refused sign-in, no other folder is opened before the user tries again: each would only be one more wrong password.
  const [readPath, setReadPath] = useState('')
  const view = useFolder(isRead ? connection.id : null, readPath, useMoves(connection.id))
  const isRefused = view.error?.code === 'remote_auth_failed'
  if (readPath !== chosen.path && !isRefused) setReadPath(chosen.path)
  const reload = () => {
    setReadPath(chosen.path)
    view.reload()
  }
  const ownName = making ?? newName(path, connection.label, volumes ?? [])
  const name = typedName?.trim() || ownName
  // The engine has said which letters are free when this page was opened, and the last volume can have got one of them since.
  const drives = letters?.filter((letter) => making !== null || !volumes?.some((volume) => volume.place === letter)) ?? null
  const thing = drives ? 'drive' : 'folder'
  const ownPlace = drives ? (drives[0] ?? '') : folder && `${folder}/${name}`
  const place = drives && typedPlace !== null && !drives.includes(typedPlace) ? ownPlace : typedPlace?.trim() || ownPlace

  const choosePart = (next: string) => {
    setPart(next === 'all' ? 'all' : 'folder')
    if (next !== 'all') setIsRead(true)
  }
  /** Leads to the field. After an answer, `from` is what had the focus when the user has asked. */
  const refuse = (field: Field, text: string, from = document.activeElement) => {
    if (!isOpen.current) return toast({ text: `${title}: ${text}`, tone: 'danger' })
    setProblem({ field, text })
    const fields = { folder: folderField, name: nameField, place: drives ? driveField : placeField }
    if (!isElsewhere(from)) fields[field].current?.focus()
  }
  const problemOf = (field: Field) => (problem?.field === field ? problem.text : undefined)
  const forget = (field: Field) => {
    setProblem((last) => (last?.field === field ? null : last))
  }
  const open = (next: string | null) => {
    if (next === null) {
      setProblem({ field: 'folder', text: outsideText(connection.root) })
      return
    }
    setChosen({ path: next, text: next })
    forget('folder')
  }

  const make = async () => {
    const from = document.activeElement
    setError(null)
    // Leaving the field opens what was typed, unless it is outside of the connection.
    if (part === 'folder' && chosen.text !== chosen.path) return refuse('folder', outsideText(connection.root))
    if (part === 'folder' && path === '') return refuse('folder', 'Choose a folder, or “Everything”.')
    setProblem(null)
    setMaking(name)
    const wrong = path === '' || view.folder || isRefused ? null : await problemAt(engine.client, connection.id, path)
    if (wrong !== null) {
      setMaking(null)
      return refuse('folder', wrong, from)
    }
    // Of its own place, the engine also makes the folder above.
    const wanted = { connection: connection.id, path, name, place: place === ownPlace ? '' : place, read_only: !canWrite, at_start: atStart }
    const { volume, failure, isGone } = await makeAndMount(engine, wanted)
    if (volume) {
      if (failure) toastError(failure) // the line of the volume has the button for another try
      else toast({ text: madeText(volume), tone: 'ok' })
      if (!isLeft.current) onClose()
      return onMade()
    }
    setMaking(null)
    setDoubtful(!isGone && isUnsure(failure))
    const { details } = failure
    if (details?.missing) void engine.readEngine() // then the text about it takes the place of this form
    if (details?.field === 'name' || details?.field === 'place') refuse(details.field, sentence(failure.message), from)
    else if (isOpen.current) setError(failure)
    else toastError(failure)
  }

  return (
    <Dialog
      title={title}
      onClose={leave}
      onSubmit={() => void make()}
      footer={
        <>
          {/* What the engine has been asked for cannot be taken back. */}
          <Button onClick={leave}>{making === null ? 'Cancel' : 'Do not wait'}</Button>
          <Button variant="primary" submit busy={making !== null}>
            Use as a {thing}
          </Button>
        </>
      }
    >
      <div className={styles['question']}>
        <h3 id={question}>Which part?</h3>
        <RadioGroup labelledBy={question} options={parts} value={part} onChange={choosePart} />
      </div>
      {part === 'folder' && (
        <FolderChoice
          connection={connection}
          view={{ ...view, reload }}
          {...chosen}
          problem={problemOf('folder')}
          field={folderField}
          onText={(text) => {
            setChosen({ path: chosen.path, text })
            forget('folder')
          }}
          onOpen={open}
        />
      )}
      <TextField
        ref={nameField}
        label="Name"
        value={typedName ?? ownName}
        placeholder={ownName}
        error={problemOf('name')}
        onChange={(next) => {
          setName(next)
          forget('name')
        }}
      />
      {drives ? (
        <Select
          ref={driveField}
          label="Letter"
          hint="The drive keeps this letter. If something else has it when filebridge starts, the drive stays off, and the list says why."
          error={problemOf('place')}
          options={drives.map((drive) => ({ value: drive, label: drive }))}
          value={place}
          onChange={(next) => {
            setPlace(next)
            forget('place')
          }}
        />
      ) : (
        <TextField
          ref={placeField}
          label="Place"
          hint={
            makesFolders
              ? 'A folder that is not there yet. On a Mac, filebridge makes it itself, so that no program takes it for an empty one after a crash.'
              : 'An empty folder of this computer. If it is not there yet, filebridge makes it.'
          }
          value={typedPlace ?? ownPlace}
          placeholder={ownPlace}
          error={problemOf('place')}
          onChange={(next) => {
            setPlace(next)
            forget('place')
          }}
        />
      )}
      <Checkbox
        label={writeLabel}
        hint={onlyRead ? sentence(onlyRead) : undefined}
        disabled={onlyRead !== ''}
        checked={canWrite}
        onChange={(next) => {
          setCanWrite(next)
          setError(null)
        }}
      />
      <Checkbox label={atStartLabel} checked={atStart} onChange={setAtStart} />
      {atStart && <StartsItself />}
      {canWrite ? (
        <p>
          Programs can use these files as if they were on this computer. What they save is sent a moment after they have closed the
          file. As long as the server does not answer, it waits on this computer{hasSealed({ connection: connection.id, path }, connections ?? []) && ', without encryption'}.
          Old versions and deleted files go to the trash.
        </p>
      ) : (
        <p>Programs can open these files as if they were on this computer, and only read them. Nothing of them stays on this computer.</p>
      )}
      {drives ? (
        <>
          <p>
            A backup or a search that goes through all drives downloads everything on this one, so leave it out there. It is only there
            while filebridge runs.
          </p>
          <p>
            A program that was started as an administrator does not see the drive. It finds the files at a second path, such as{' '}
            {'\\\\filebridge\\NAS'}, which the list shows.
          </p>
          <p className={styles['muted']}>
            The drive comes from WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos,{' '}
            <Elsewhere to="https://github.com/winfsp/winfsp">github.com/winfsp/winfsp</Elsewhere>.
          </p>
        </>
      ) : (
        <p>
          A backup or a search that goes through this folder downloads everything in it. If the folder is inside of one that you back
          up, leave it out there.
        </p>
      )}
      {error && <ErrorPanel error={error} />}
      {error && isDoubtful && <p role="alert">The {thing} may be there all the same, so look at the list before you try again.</p>}
    </Dialog>
  )
}

/**
 * Why a folder that somebody has typed cannot be the right one. A server that does not answer soon says nothing about it:
 * the folder can also be made while the server is away.
 */
async function problemAt(client: EngineClient, connection: string, path: string): Promise<string | null> {
  try {
    await client.files(connection, path, null, AbortSignal.timeout(patience))
    return null
  } catch (err) {
    const { code } = toEngineError(err)
    if (code === 'path_not_found') return 'There is no such folder.'
    return code === 'not_a_folder' ? 'This is a file, not a folder.' : null
  }
}

const patience = 5_000

/** With `isGone`, it was made and is away again. */
type Made = { volume: Volume; failure: EngineError | null; isGone: false } | { volume: null; failure: EngineError; isGone: boolean }

/** Makes a volume and mounts it. If that fails, nothing of it stays, so that the user can correct the form and send it again. */
async function makeAndMount(engine: EngineStore, wanted: NewVolume): Promise<Made> {
  let volume: Volume | null = null
  try {
    volume = await engine.createVolume(wanted)
    return { volume: await engine.mountVolume(volume.id), failure: null, isGone: false }
  } catch (err) {
    const failure = toEngineError(err)
    if (volume === null) return { volume, failure, isGone: false }
    // The engine refuses it if the folder is mounted, and only the answer that says so was lost.
    const isGone = await engine.removeVolume(volume.id).then(
      () => true,
      () => false,
    )
    return isGone ? { volume: null, failure, isGone } : { volume, failure, isGone }
  }
}
