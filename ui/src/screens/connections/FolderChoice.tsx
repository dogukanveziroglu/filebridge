import { type KeyboardEvent, type RefObject, useMemo, useRef } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { TextField } from '../../components/Field'
import { Name } from '../../components/Name'
import { Loading } from '../../components/States'
import type { FolderView } from '../../engine/folder'
import { isTrash } from '../../engine/trash'
import type { Connection } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatCount } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { fieldText, parentOf, readField } from '../files/place'
import styles from './Volumes.module.css'

type Reading = FolderView & { reload: () => void }

// More of them would make the page slow, and nobody looks through them.
const most = 500

/**
 * The choice of one folder of a connection: the one that is open is the chosen one. Its path can also be typed, for a folder
 * in one that nobody may list.
 */
export function FolderChoice({
  connection: { label, root, built_in: isHere },
  view,
  path,
  text,
  whole = false,
  problem,
  field,
  onText,
  onOpen,
}: {
  connection: Connection
  /** What is in the folder that is open. */
  view: Reading
  path: string
  /** What stands in the field, which can be more or less than that. */
  text: string
  /** The field has the whole path, and not only the part from the root of the connection on. */
  whole?: boolean
  problem: string | undefined
  field: RefObject<HTMLInputElement | null>
  onText: (text: string) => void
  /** Null if the typed path is outside of the connection. */
  onOpen: (path: string | null) => void
}) {
  const list = useRef<HTMLDivElement>(null)
  const isOpen = text === (whole ? fieldText(path, root) : path)
  const go = (next: string) => {
    // The button in it goes away. And if the field loses the focus, that opens what was typed, so it comes first.
    list.current?.focus()
    onOpen(next)
  }
  const onKeyDown = (event: KeyboardEvent) => {
    // The first Enter opens what was typed, and only the next one ends the form.
    if (event.key !== 'Enter' || isOpen) return
    event.preventDefault()
    onOpen(readField(text, root, isHere))
  }
  return (
    <div className={styles['folder']}>
      <TextField
        ref={field}
        label="Folder"
        hint="Open it below, or type its path."
        error={problem}
        value={text}
        onChange={onText}
        onKeyDown={onKeyDown}
        onBlur={() => {
          if (!isOpen) onOpen(readField(text, root, isHere))
        }}
      />
      <div>
        <Button icon="up" disabled={path === ''} onClick={() => go(parentOf(path))}>
          Go to the folder above
        </Button>
      </div>
      <div ref={list} role="group" tabIndex={-1} aria-label={`Folders in ${visibleText(path || label)}`} className={styles['inside']}>
        <Inside view={view} onOpen={go} />
      </div>
    </div>
  )
}

function Inside({ view: { folder, loading, error, reload }, onOpen }: { view: Reading; onOpen: (path: string) => void }) {
  const folders = useMemo(
    () => (folder?.entries ?? []).filter(({ kind, name }) => kind === 'folder' && !isTrash(name)).toSorted((a, b) => a.name.localeCompare(b.name)),
    [folder],
  )
  if (!folder) {
    if (error) return <ErrorPanel error={error} onRetry={reload} {...(error.code === 'path_not_found' && { title: 'This folder does not exist' })} />
    return <Loading />
  }
  return (
    <>
      {folders.length > 0 && (
        <ul>
          {folders.slice(0, most).map(({ name, path }) => (
            <li key={path}>
              {/* The focus stays in the field until the click, or what was typed there would take the place of this list before. And the
                  second half of a double click would hit a folder of the next list. */}
              <button type="button" onMouseDown={(event) => event.preventDefault()} onClick={({ detail }) => detail < 2 && onOpen(path)}>
                <Icon name="folder" />
                <Name>{name}</Name>
              </button>
            </li>
          ))}
        </ul>
      )}
      {folders.length > most && <p>These are the first {formatCount(most)} of {formatCount(folders.length)} folders. Type the path of another one.</p>}
      {loading ? (
        <Loading />
      ) : error ? (
        <ErrorPanel error={error} title="This list is not complete" onRetry={reload} />
      ) : !folder.complete ? (
        <p>This list is not complete. {folder.warnings[0] !== undefined && sentence(folder.warnings[0])}</p>
      ) : (
        folders.length === 0 && <p className={styles['muted']}>There are no folders in this one.</p>
      )}
    </>
  )
}
