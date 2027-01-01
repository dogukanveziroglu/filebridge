import { memo, useEffect, useId, useRef, useState } from 'react'
import { showBlocking } from '../../app/blocked'
import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Switch } from '../../components/Field'
import { Name } from '../../components/Name'
import { useOwnClick } from '../../components/ownClick'
import { Loading } from '../../components/States'
import { toast, toastError } from '../../components/Toast'
import { type EngineError, toEngineError } from '../../engine/errors'
import { useChanges, useConnections, useEngine, useEngineState, useVolumes } from '../../engine/hooks'
import { hasSealed } from '../../engine/lens'
import type { Change, Connection, Volume } from '../../engine/types'
import { Icon, type IconName } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { readsOnly } from '../encrypted/words'
import { baseName } from '../transfers/words'
import { isUnsent } from '../unsent/words'
import { someOf } from './importWords'
import { atStartLabel, inUseText, keptIn, stateText, useThing, writeLabel } from './volumeWords'
import styles from './Volumes.module.css'

/** The folders of this computer that show a connection, one line for each. */
export function Volumes({ label, volumes, connections }: { label: string; volumes: readonly Volume[]; connections: readonly Connection[] }) {
  const { data } = useConnections()
  const things = useThing() === 'drive' ? 'Drives' : 'Folders'
  if (volumes.length === 0) return null
  return (
    <ul aria-label={`${things} of ${visibleText(label)}`} className={styles['volumes']}>
      {volumes.map((volume) => (
        <Line key={volume.id} volume={volume} connections={connections} isEncrypted={hasSealed(volume, data ?? [])} />
      ))}
    </ul>
  )
}

const looks: Partial<Record<Volume['state'], { tone: 'ok' | 'warn'; icon: IconName }>> = {
  on: { tone: 'ok', icon: 'ok' },
  waiting: { tone: 'warn', icon: 'waiting' },
}

/** With many folders, an event about one of them must not draw all others again. */
const Line = memo(function Line({ volume, connections, isEncrypted }: { volume: Volume; connections: readonly Connection[]; isEncrypted: boolean }) {
  const engine = useEngine()
  const place = useId()
  const text = useRef<HTMLDivElement>(null)
  const [busy, setBusy] = useState({ mount: false, start: false, write: false })
  const [inUse, setInUse] = useState<EngineError | null>(null)
  const [removing, setRemoving] = useState(false)
  const { id, path, state, reason, warnings, read_only: readOnly, at_start: atStart } = volume
  const isOff = state === 'off'
  const isMoving = state === 'starting' || state === 'stopping'
  const onlyRead = useEngineState(({ engine: { data }, connections: all }) => data?.volumes.only_read || readsOnly(volume, all.data) || '')
  // One that comes from another computer can still be switched off.
  const cannotWrite = readOnly && onlyRead !== ''
  const writeHint = cannotWrite
    ? sentence(onlyRead)
    : [isEncrypted && 'What they save waits on this computer without encryption until it is sent.', !isOff && 'Unmount it to change this.'].filter(Boolean).join(' ')
  const { tone, icon } = looks[state] ?? (isOff && reason !== null ? { tone: 'warn' as const, icon: 'warning' as const } : {})

  // The folder can go while the question is open, and the question must not come back with the next mount.
  if (inUse !== null && isOff) setInUse(null)

  const run = async (what: 'mount' | 'start' | 'write', action: () => Promise<unknown>) => {
    setBusy((now) => ({ ...now, [what]: true }))
    try {
      await action()
    } catch (err) {
      const error = toEngineError(err)
      if (what === 'mount' && !isOff && error.code === 'in_use') setInUse(error)
      else toastError(error, showBlocking(error))
    }
    setBusy((now) => ({ ...now, [what]: false }))
  }
  const common = { 'aria-describedby': place }
  return (
    <li aria-label={visibleText(volume.place)}>
      <div className={styles['what']}>
        <div ref={text} id={place} className={styles['place']}>
          <Name>{volume.place}</Name>
        </div>
        <p aria-live="polite" className={styles['state']} data-tone={tone}>
          {icon && <Icon name={icon} />}
          <span className="server-text">{stateText(volume, connections)}</span>
        </p>
        {/* The question about a key says it itself. */}
        {state === 'waiting' && reason && !reason.details?.challenge && <p className={cx(styles['muted'], 'server-text')}>{sentence(reason.message)}</p>}
        <div className={styles['muted']}>
          <Name>{path === '' ? 'Shows everything' : `Shows ${path}`}</Name>
        </div>
        {volume.network_path && (
          <div className={styles['muted']}>
            <Name>{`Also at ${volume.network_path}, for programs that were started as an administrator`}</Name>
          </div>
        )}
      </div>
      <div className={styles['actions']}>
        {/* One button, which keeps the focus. */}
        <Button
          {...common}
          busy={busy.mount || isMoving}
          onClick={({ detail }) => {
            // The second half of a double click would take back what the first one has done.
            if (detail < 2) void run('mount', () => (isOff ? engine.mountVolume(id) : engine.unmountVolume(id)))
          }}
        >
          {isOff || state === 'starting' ? 'Mount' : 'Unmount'}
        </Button>
        <Button {...common} icon="copy" onClick={() => void copyPath(volume.place, text.current)}>
          Copy the path
        </Button>
        <Button {...common} off={isOff ? undefined : 'Unmount it first.'} onClick={() => setRemoving(true)}>
          Remove
        </Button>
      </div>
      <div className={styles['more']}>
        <Switch
          {...common}
          label={writeLabel}
          hint={writeHint || undefined}
          disabled={!isOff || cannotWrite}
          checked={!readOnly}
          onChange={(wanted) => {
            if (!busy.write) void run('write', () => engine.changeVolume(id, { read_only: !wanted }))
          }}
        />
        <Switch
          {...common}
          label={atStartLabel}
          checked={atStart}
          onChange={(wanted) => {
            if (!busy.start) void run('start', () => engine.changeVolume(id, { at_start: wanted }))
          }}
        />
        <Warnings>{warnings}</Warnings>
      </div>
      {inUse && <InUse volume={volume} reason={inUse} onStill={setInUse} onClose={() => setInUse(null)} />}
      {removing && <RemoveDialog volume={volume} onClose={() => setRemoving(false)} />}
    </li>
  )
})

/** Asks before a folder is removed. What programs have saved in it and what its server does not have would go with it. */
function RemoveDialog({ volume, onClose }: { volume: Volume; onClose: () => void }) {
  const { id, name } = volume
  const engine = useEngine()
  const changes = useChanges().data
  const volumes = useVolumes().data ?? []
  const reading = useReading()
  const thing = useThing()
  const unsent = (changes ?? []).filter((change) => change.volume === id && isUnsent(change)).length
  if (unsent > 0) {
    return (
      <Dialog
        title={`“${visibleText(name)}” is still needed`}
        described
        onClose={onClose}
        footer={
          <Button onClick={onClose} data-autofocus>
            Close
          </Button>
        }
      >
        <p>
          {plural(unsent, 'file')} that programs have saved there {unsent === 1 ? 'was' : 'were'} not sent yet.{' '}
          <a {...linkTo('unsent', {}, onClose)}>Look at {unsent === 1 ? 'it' : 'them'}</a> first.
        </p>
      </Dialog>
    )
  }
  return (
    <ConfirmDialog
      title={`Remove the ${thing} “${visibleText(name)}”?`}
      confirm={`Remove the ${thing}`}
      off={reading}
      onConfirm={() => engine.removeVolume(id)}
      onClose={onClose}
    >
      <p>filebridge does not show this {thing} any more. The files on the server stay as they are.</p>
      <GoesToo files={changes && keptIn(volume, volumes, changes)} />
    </ConfirmDialog>
  )
}

/** Why nobody can say yet what goes with a folder or a connection: the list of the files is still on its way. */
export function useReading(): string | undefined {
  const { data, error } = useChanges()
  return data === null && error === null ? 'filebridge is still reading which files are only on this computer.' : undefined
}

/** Names the files that are only on this computer and that go with a folder or a connection. Null means that nobody knows them. */
export function GoesToo({ files }: { files: readonly Change[] | null }) {
  const { error } = useChanges() // then the list is from before
  if (useReading()) return <Loading>Reading which files are only on this computer…</Loading>
  if (files === null || (files.length === 0 && error)) {
    return <p>Files that are only on this computer, because of their names, are deleted with it. Their list could not be read.</p>
  }
  if (files.length === 0) return null
  const names = someOf(files.map(({ path }) => baseName(path)))
  return (
    <p>
      {names} {files.length === 1 ? 'is only on this computer, because of its name, and is' : 'are only on this computer, because of their names, and are'} deleted with it.
      {error && ' There can be more of them by now: their list could not be read again.'}
    </p>
  )
}

/** The path as it is, for a file manager or a terminal: a page in the browser cannot open them. */
async function copyPath(place: string, shown: Node | null): Promise<void> {
  try {
    await navigator.clipboard.writeText(place)
    toast({ text: 'The path was copied.', tone: 'ok' })
  } catch {
    if (shown) getSelection()?.selectAllChildren(shown)
    toast({ text: 'The browser does not let filebridge copy it. The path is selected now, so copy it yourself.', tone: 'danger' })
  }
}

/** What programs have met there since the mount, such as a folder that could not be read completely. */
function Warnings({ children: warnings }: { children: readonly string[] }) {
  if (warnings.length === 0) return null
  const list = (
    <ul>
      {warnings.map((warning) => (
        <li key={warning} className="server-text">
          {sentence(warning)}
        </li>
      ))}
    </ul>
  )
  return (
    <div className={styles['warnings']}>
      <Icon name="warning" />
      {warnings.length < 4 ? (
        list
      ) : (
        <details>
          <summary>{plural(warnings.length, 'warning')}</summary>
          {list}
        </details>
      )}
    </div>
  )
}

/** A program uses the folder. The user closes it, or takes the folder away all the same. */
function InUse({
  volume: { id, name },
  reason,
  onStill,
  onClose,
}: {
  volume: Volume
  reason: EngineError
  /** It is still in use, but the reason can be another one. */
  onStill: (reason: EngineError) => void
  onClose: () => void
}) {
  const engine = useEngine()
  const closesFiles = useEngineState((state) => state.engine.data?.volumes.closes_files ?? false)
  const thing = useThing()
  const [busy, setBusy] = useState<'again' | 'force' | null>(null)
  const [tries, setTries] = useState(0)
  const [error, setError] = useState<EngineError | null>(null)
  const isOwnClick = useOwnClick(busy === null)
  const isOpen = useRef(false)
  useEffect(() => {
    isOpen.current = true
    return () => {
      isOpen.current = false
    }
  }, [])
  const unmount = async (force: boolean) => {
    setBusy(force ? 'force' : 'again')
    setError(null)
    try {
      await engine.unmountVolume(id, force)
      onClose()
    } catch (err) {
      const failure = toEngineError(err)
      setBusy(null)
      // A question that the user has closed must not come back over what they do by then.
      if (!isOpen.current) return toastError(failure)
      setTries((n) => n + 1)
      if (failure.code === 'in_use') onStill(failure)
      else setError(failure)
    }
  }
  return (
    <Dialog
      title={`“${visibleText(name)}” is in use`}
      described
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button
            busy={busy === 'force'}
            disabled={busy === 'again'}
            onClick={(event) => {
              if (isOwnClick(event)) void unmount(true)
            }}
          >
            Unmount all the same
          </Button>
          <Button variant="primary" busy={busy === 'again'} disabled={busy === 'force'} data-autofocus onClick={() => void unmount(false)}>
            Try again
          </Button>
        </>
      }
    >
      <p>{inUseText(reason, thing)}</p>
      <p>
        A terminal counts too, as long as it is {thing === 'drive' ? 'on this drive, and so does a window of the Explorer' : 'in this folder'}. If programs use it and you unmount it all the same, that happens at once,{' '}
        {closesFiles ? 'and they get errors for the files that they have open' : 'and they keep the files that they have open'}.
      </p>
      {/* Another element each time, or nobody would hear the same answer twice. */}
      {tries > 0 && !error && busy === null && (
        <p key={tries} role="alert">
          It is still in use.
        </p>
      )}
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}
