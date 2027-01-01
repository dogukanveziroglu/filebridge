import { type RefObject, useEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import { type EngineError, isAbort, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import type { Connection, FileVersion, Location } from '../../engine/types'
import { versionNotes, whatVersion } from '../../engine/versions'
import { useKeptFocus } from '../../lib/focus'
import { formatBytes, formatSecond } from '../../lib/format'
import { folderText } from '../../lib/paths'
import { visibleText } from '../../lib/text'
import { useRead } from '../connections/read'
import { useChoice } from '../unsent/dialogs'
import styles from './Files.module.css'
import { movedError, useMoved } from './moved'
import { PreviewBox } from './Look'
import { fieldText, nameOf } from './place'
import { toRows } from './rows'

const onItsWay = 'A version is on its way. Stop it, or wait for its end'
const elsewhere = 'The connection leads somewhere else now'
/** Shows what appears below a row that is the last one in sight. An element that takes the place of another one needs a key for that. */
const reveal = (element: HTMLElement | null) => element?.scrollIntoView({ block: 'nearest' })

/**
 * Lists what a service has kept of a file and what filebridge itself has replaced, and saves one at a time on this computer.
 * A save ends without a file as soon as nobody waits for its answer. So the dialog stays open until then, and has a button for it.
 * onSaved gets null if a file can have come all the same, and nobody knows its name.
 */
export function VersionsDialog({ at: { connection, path }, onSaved, onClose }: { at: Location; onSaved: (file: string | null) => void; onClose: () => void }) {
  const store = useEngine()
  const { client } = store
  const { data: connections } = useConnections()
  const [{ data, error }, readAgain] = useRead((engine, signal) => engine.versions(connection, path, signal))
  // As long as nobody has chosen one, the engine takes the folder for downloads.
  const [folder, setFolder] = useState('')
  const [isChoosing, setChoosing] = useState(false)
  const [shown, setShown] = useState<FileVersion | null>(null)
  const [saving, setSaving] = useState<{ id: string; request: AbortController } | null>(null)
  /** How the last try with each version has ended, by its id. */
  const [ends, setEnds] = useState<ReadonlyMap<string, string | EngineError>>(new Map())
  const [said, setSaid] = useState('')
  // The list is about the file at the old place, and not about one with this name at another.
  const [isElsewhere, setElsewhere] = useState(false)
  useMoved([connection], () => setElsewhere(true))
  const box = useRef<HTMLDivElement>(null)
  const stop = useRef<HTMLButtonElement>(null)
  // No event says that another window or a command has changed the folder for downloads, which this dialog names.
  useEffect(() => store.refresh(), [store])
  useKeptFocus(box, (near) => near.closest('li')?.querySelector<HTMLElement>('[data-save]') ?? box.current)

  const here = connections?.find((each) => each.built_in)
  const downloads = connections?.find(({ id }) => id === connection)?.download_to || 'the folder for downloads of this computer'
  const choose = () => setChoosing(true)

  /** For another folder or another list, only what was saved is still true. */
  const forgetErrors = () => setEnds((before) => new Map([...before].filter(([, end]) => typeof end === 'string')))

  const save = async (id: string) => {
    const request = new AbortController()
    setSaving({ id, request })
    setSaid('Saving…')
    let end: string | EngineError
    try {
      const { file } = await client.saveVersion(connection, { path, version: id, ...(folder !== '' && { folder }) }, request.signal)
      end = `Saved as “${visibleText(folderText(file))}”.`
      onSaved(file)
    } catch (err) {
      end = isAbort(err) ? 'Stopped. If all of it was here already, the version is in the folder all the same.' : toEngineError(err)
      if (typeof end === 'string' || isUnsure(end)) onSaved(null)
    }
    setSaving(null)
    setEnds((before) => new Map(before).set(id, end))
    setSaid(typeof end === 'string' ? end : '') // an error speaks for itself
  }

  return (
    <>
      <Dialog
        title={`Old versions of "${visibleText(nameOf(path))}"`}
        onClose={saving ? () => stop.current?.focus() : onClose}
        footer={
          <Button off={saving ? onItsWay : undefined} onClick={onClose}>
            Close
          </Button>
        }
      >
        <div ref={box} tabIndex={-1} className={styles['versions']}>
          {isElsewhere ? <ErrorPanel error={movedError} /> : error && <ErrorPanel error={error} onRetry={readAgain} />}
          {!data && !error && <Loading>Asking the service…</Loading>}
          {data &&
            versionNotes(data).map((note) => (
              <p key={note} className="server-text">
                {visibleText(note)}
              </p>
            ))}
          {data && data.versions.length > 0 && (
            <>
              <p>
                What you save goes into {visibleText(folderText(folder || downloads))}, with the time of the version in its name. It replaces nothing there.
              </p>
              {here && (
                <div>
                  <Button off={saving ? onItsWay : undefined} onClick={choose}>
                    Choose another folder
                  </Button>
                </div>
              )}
              <ul aria-label="Versions">
                {data.versions.map((version) => (
                  <Line
                    key={version.id}
                    version={version}
                    saving={saving?.id === version.id ? { stop, onStop: () => saving.request.abort() } : null}
                    off={saving ? onItsWay : isElsewhere ? elsewhere : undefined}
                    end={ends.get(version.id)}
                    onLook={() => setShown(version)}
                    onSave={() => void save(version.id)}
                    onChoose={here && choose}
                    onReadAgain={() => {
                      forgetErrors()
                      readAgain()
                    }}
                  />
                ))}
              </ul>
            </>
          )}
          <div role="status" className="visually-hidden">
            {said}
          </div>
        </div>
      </Dialog>
      {shown && (
        <Dialog
          title={`${visibleText(nameOf(path))}, ${formatSecond(shown.time)}`}
          wide
          onClose={() => setShown(null)}
          footer={
            <Button data-autofocus onClick={() => setShown(null)}>
              Close
            </Button>
          }
        >
          <PreviewBox
            connection={connection}
            server={connections?.find(({ id }) => id === connection)?.label ?? connection}
            rows={toRows([{ name: nameOf(path), path, kind: 'file', size: shown.size, mtime: shown.time }])}
            version={shown.id}
            onReload={() => {
              setShown(null)
              readAgain()
            }}
          />
        </Dialog>
      )}
      {isChoosing && here && (
        <FolderDialog
          here={here}
          start={folder}
          onChoose={(next) => {
            setFolder(next)
            forgetErrors()
            setChoosing(false)
          }}
          onClose={() => setChoosing(false)}
        />
      )}
    </>
  )
}

function Line({
  version,
  saving,
  off,
  end,
  onLook,
  onSave,
  onChoose,
  onReadAgain,
}: {
  version: FileVersion
  /** If this one is on its way, what its button for the end does. */
  saving: { stop: RefObject<HTMLButtonElement | null>; onStop: () => void } | null
  /** Why no other one can be saved now. */
  off: string | undefined
  end: string | EngineError | undefined
  /** Shows what is in it. */
  onLook: () => void
  onSave: () => void
  onChoose: (() => void) | undefined
  onReadAgain: () => void
}) {
  const { size, time, deleted } = version
  return (
    <li>
      <div>
        <span className={styles['versionTime']}>{formatSecond(time)}</span>
        <span className={styles['versionWhat']}>{deleted ? whatVersion(version) : `${whatVersion(version)} · ${formatBytes(size)}`}</span>
      </div>
      {!deleted && (
        <div className={styles['versionButtons']}>
          <Button aria-label={`Preview: ${formatSecond(time)}`} onClick={onLook}>
            Preview
          </Button>
          <Button
            data-save
            aria-label={`Save to this computer: ${formatSecond(time)}`}
            busy={saving !== null}
            off={saving ? undefined : off}
            // The second half of a double click would save it twice.
            onClick={({ detail }) => detail < 2 && onSave()}
            // And a key that is held down would save it again and again.
            onKeyDown={(event) => event.repeat && event.key === 'Enter' && event.preventDefault()}
          >
            Save to this computer
          </Button>
        </div>
      )}
      {saving ? (
        <div key="saving" ref={reveal} className={styles['versionEnd']}>
          <p>Saving… Keep this page open until the end, or nothing is saved.</p>
          <Button ref={saving.stop} onClick={saving.onStop}>
            Stop
          </Button>
        </div>
      ) : typeof end === 'string' ? (
        <p ref={reveal} className={styles['versionEnd']}>{end}</p>
      ) : (
        end && (
          <div key="error" ref={reveal} className={styles['versionEnd']}>
            {/* Whoever has answered the question about the key of the server still wants the version. */}
            <ErrorPanel error={end} {...((end.code === 'trust_required' || end.code === 'code_required') && off === undefined && { onRetry: onSave })} />
            {isUnsure(end) && <p>Perhaps the version was saved all the same, so look into the folder.</p>}
            {end.details?.field === 'folder' ? (
              onChoose && (
                <Button off={off} onClick={onChoose}>
                  Choose a folder
                </Button>
              )
            ) : (
              (end.code === 'changed' || end.code === 'path_not_found') && (
                <Button icon="refresh" off={off} onClick={onReadAgain}>
                  Read the list again
                </Button>
              )
            )}
          </div>
        )
      )}
    </li>
  )
}

/** Asks for a folder of this computer. The first one is where somebody has saved before, or the home folder. */
function FolderDialog({ here, start, onChoose, onClose }: { here: Connection; start: string; onChoose: (folder: string) => void; onClose: () => void }) {
  const folder = useChoice(here, start === '' ? (here.home ?? '') : start.slice(1))
  return (
    <Dialog
      title="Save old versions in another folder"
      onClose={onClose}
      onSubmit={() => {
        if (folder.check()) onChoose(fieldText(folder.path, '/'))
      }}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit>
            Use this folder
          </Button>
        </>
      }
    >
      <p>Choose a folder of this computer. Nothing there is replaced.</p>
      {folder.choice}
    </Dialog>
  )
}
