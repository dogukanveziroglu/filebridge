import { useEffect, useRef, useState } from 'react'
import { showBlocking } from '../../app/blocked'
import { linkTo, navigate, useQuery } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Menu, MenuButton, type MenuItem, type Point } from '../../components/Menu'
import { Name } from '../../components/Name'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { toast, toastError } from '../../components/Toast'
import { type Column, VirtualList } from '../../components/VirtualList'
import { failureOf, whenEnded } from '../../engine/ended'
import { isAbort, toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import type { Connection, TrashEntry } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { formatBytes, formatCount, formatTime, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { baseName, connectionName, countOf, parentOf, placeName } from '../transfers/words'
import styles from './Trash.module.css'
import { type TrashView, useTrash } from './useTrash'

/** The last row while more follows. It reads the next page when it comes into sight. */
interface MoreRow {
  id: string
  more: () => void
}
interface EntryRow {
  id: string
  entry: TrashEntry
  /** The folder that it was in, with the connection. */
  folder: string
}
type Row = EntryRow | MoreRow

const isMore = (row: Row): row is MoreRow => 'more' in row
const keyOf = (row: Row) => row.id
const textOf = (row: Row) => (isMore(row) ? '' : baseName(row.entry.path))
const none: ReadonlySet<string> = new Set()

const columns: readonly Column<Row>[] = [
  {
    id: 'name',
    title: 'Name',
    width: 'minmax(120px, 1fr)',
    render: (row) =>
      isMore(row) ? (
        <More load={row.more} />
      ) : (
        <>
          <Icon name={row.entry.kind ?? 'file'} className={cx(row.entry.kind !== 'folder' && styles['quiet'])} />
          <Name>{textOf(row)}</Name>
          {row.entry.kind === 'folder' && <span className="visually-hidden">, folder</span>}
          {row.entry.restoring && (
            <span className={styles['note']} data-tip="This is being put back">
              <Icon name="waiting" />
              <span className="visually-hidden">, being put back</span>
            </span>
          )}
        </>
      ),
  },
  { id: 'folder', title: 'Was in', width: 'minmax(110px, 1.2fr)', from: 320, render: (row) => !isMore(row) && <Quiet>{row.folder}</Quiet> },
  { id: 'time', title: 'Deleted', width: '136px', from: 560, render: (row) => !isMore(row) && <Quiet>{formatTime(row.entry.deleted_at)}</Quiet> },
  {
    id: 'size',
    title: 'Size',
    width: '84px',
    align: 'end',
    from: 460,
    // Nobody has counted what is in a folder.
    render: (row) => !isMore(row) && row.entry.kind === 'file' && formatBytes(row.entry.size),
  },
]

function Quiet({ children }: { children: string }) {
  return (
    <span className={styles['quiet']}>
      <Name>{children}</Name>
    </span>
  )
}

function More({ load }: { load: () => void }) {
  useEffect(() => load(), [load])
  return <span className={styles['quiet']}>Reading more…</span>
}

/**
 * Everything that was deleted with filebridge and can be put back, the newest first. The address
 * "/trash?connection=ID" shows that of one connection.
 */
export function TrashScreen() {
  const connection = useQuery('trash').get('connection')
  const { data: connections } = useConnections()
  const trash = useTrash(connection)
  const [sent, putBack] = usePutBack()
  const view = {
    ...trash,
    items: trash.items?.map((entry) => (sent.has(entry.id) ? { ...entry, restoring: true } : entry)) ?? null,
  }
  const [selection, setSelection] = useState({ connection, keys: none })
  const selected = selection.connection === connection ? selection.keys : none
  // What is on its way back already is not asked for twice.
  const chosen = view.items?.filter(({ id, restoring }) => selected.has(id) && !restoring) ?? []
  const restore = (entries: readonly TrashEntry[]) => void putBack(entries.map(({ id }) => id))
  const list = useRef<HTMLDivElement>(null)

  const all = 'All connections'
  const label = connection === null ? all : connectionName(connection, connections)
  return (
    <Screen
      title="Trash"
      actions={
        <>
          <MenuButton
            label={visibleText(label)}
            items={[
              { label: all, checked: connection === null, onSelect: () => show(null) },
              'separator',
              ...(connections ?? []).map((each) => ({
                label: visibleText(each.label),
                checked: each.id === connection,
                onSelect: () => show(each.id),
              })),
            ]}
          />
          <Button
            icon="putBack"
            {...(chosen.length > 0 && { variant: 'primary' as const })}
            disabled={chosen.length === 0}
            data-tip="Ctrl+Enter"
            onClick={() => {
              // The button cannot be used without a selection, and would lose the focus with it.
              list.current?.querySelector<HTMLElement>('[role="grid"]')?.focus()
              restore(chosen)
            }}
          >
            Put back
          </Button>
        </>
      }
    >
      <div ref={list} className={styles['list']}>
        <Entries
          // Another connection is another list, which begins at its top.
          key={connection}
          view={view}
          connections={connections}
          place={connection === null ? null : label}
          selected={selected}
          chosen={chosen}
          onSelect={(keys) => setSelection({ connection, keys })}
          onPutBack={restore}
        />
      </div>
    </Screen>
  )
}

function show(connection: string | null) {
  navigate('trash', { connection }, { replace: true })
}

/** The end of a restore that takes longer is news for the list of transfers only. */
const aWhile = 600_000

/**
 * Asks for the way back of some entries, and says what comes of it. `sent` are those that were asked
 * for: the list, which is read a moment later, would offer them once more.
 */
function usePutBack(): [sent: ReadonlySet<string>, putBack: (ids: string[]) => Promise<void>] {
  const engine = useEngine()
  const [sent, setSent] = useState(none)
  const putBack = async (ids: string[]) => {
    if (ids.length === 0) return
    setSent((all) => new Set([...all, ...ids]))
    /** From here on, the list knows best. What is back never gets into it again. */
    const release = () => {
      const own = new Set(ids)
      setSent((all) => new Set([...all].filter((id) => !own.has(id))))
    }
    try {
      const { id } = await engine.restoreTrash(ids)
      const action = { label: 'Show details', onSelect: () => navigate('transfers', { id }) }
      toast({ text: `Putting back ${plural(ids.length, 'entry', 'entries')}`, action })
      let hasWaited = false
      const ended = await whenEnded(engine, id, aWhile, () => {
        hasWaited = true
        toast({ text: 'Putting back has to wait. It goes on by itself as soon as it can.', action })
      })
      if (ended === null || ended.files.done < ended.files.total) release()
      if (ended === null) return
      if (ended.files.failed === 0) {
        const [warning, ...others] = ended.warnings
        if (warning !== undefined) {
          toast({ text: others.length === 0 ? sentence(warning) : `Put back, with ${formatCount(ended.warnings.length)} warnings.`, action })
        } else if (hasWaited && ended.state === 'finished') {
          toast({ text: `${countOf(ended, ended.files.done)} ${ended.files.done === 1 ? 'is' : 'are'} back` })
        }
        return
      }
      // One reason says nothing about the other entries.
      const failure = ended.files.failed === 1 ? await failureOf(engine, id).catch(() => null) : null
      const what = `Putting back has failed for ${countOf(ended, ended.files.failed)}`
      toast({ text: failure ? `${what}: ${sentence(failure.message)}` : `${what}.`, tone: 'danger', action })
    } catch (err) {
      release()
      const error = toEngineError(err)
      if (!isAbort(err)) toastError(error, showBlocking(error))
    }
  }
  return [sent, putBack]
}

function Entries({
  view: { items, pages, more, error, loadMore, retry },
  connections,
  place,
  selected,
  chosen,
  onSelect,
  onPutBack,
}: {
  view: TrashView
  connections: readonly Connection[] | null
  /** The connection in words, if only one is shown. */
  place: string | null
  selected: ReadonlySet<string>
  chosen: readonly TrashEntry[]
  onSelect: (keys: ReadonlySet<string>) => void
  onPutBack: (entries: readonly TrashEntry[]) => void
}) {
  const [menu, setMenu] = useState<{ entry: TrashEntry; at: Point } | null>(null)
  const [shown, setShown] = useState<TrashEntry | null>(null)
  if (items === null) {
    if (error) return <ErrorPanel title="The trash could not be read" error={error} onRetry={retry} />
    return <Loading>Reading the trash…</Loading>
  }
  const rows: Row[] = items.map((entry) => ({ id: entry.id, entry, folder: placeName({ connection: entry.connection, path: parentOf(entry.path) }, connections) }))
  // Its id changes with every page, so that the End key reads one page and not all of them.
  if (more) rows.push({ id: `more ${pages}`, more: loadMore })
  const menuItems = (entry: TrashEntry): MenuItem[] => [
    { label: 'Put back', icon: 'putBack', shortcut: 'Ctrl+Enter', disabled: chosen.length === 0, onSelect: () => onPutBack(chosen) },
    { label: 'Details', icon: 'info', shortcut: 'Enter', onSelect: () => setShown(entry) },
  ]
  // What the list knows about it goes on while the dialog is open.
  const present = items.find(({ id }) => id === shown?.id)
  const open = present ?? shown
  return (
    <>
      {error && <ErrorPanel title="This list could not be read again and may be old" error={error} onRetry={retry} />}
      {items.length > 0 && (
        <p className={styles['about']}>
          What was deleted is in a folder of filebridge beside its old place, and still takes up space there. filebridge cannot
          empty the trash yet.
        </p>
      )}
      <VirtualList
        label="Trash"
        items={rows}
        columns={columns}
        keyOf={keyOf}
        textOf={textOf}
        selected={selected}
        onSelect={onSelect}
        onOpen={(row) => {
          if (!isMore(row)) setShown(row.entry)
        }}
        onMenu={(row, at) => {
          if (row && !isMore(row)) setMenu({ entry: row.entry, at })
        }}
        onKeyDown={(event) => {
          if (!(event.ctrlKey || event.metaKey) || event.key !== 'Enter') return
          event.preventDefault()
          onPutBack(chosen)
        }}
        rowProps={(row) => ({ className: cx(!isMore(row) && row.entry.restoring && styles['leaving']) })}
        empty={
          <EmptyState icon="trash" title={place === null ? 'The trash is empty' : `Nothing from "${visibleText(place)}" is in the trash`}>
            What you delete in Files comes here first, and can be put back.
          </EmptyState>
        }
      />
      {items.length > 0 && (
        <p className={styles['summary']}>
          {chosen.length > 0 && `${formatCount(chosen.length)} of `}
          {plural(items.length, 'entry', 'entries')}
          {chosen.length > 0 && ' selected'}
          {more && '. More of them come when you go to the end of the list.'}
        </p>
      )}
      {menu && <Menu label="Trash" items={menuItems(menu.entry)} at={menu.at} onClose={() => setMenu(null)} />}
      {open && (
        <EntryDialog
          entry={open}
          isGone={present === undefined}
          connections={connections}
          onPutBack={() => {
            setShown(null)
            onPutBack([open])
          }}
          onClose={() => setShown(null)}
        />
      )}
    </>
  )
}

/** Everything about one entry. Its place counts most when filebridge cannot put it back. */
function EntryDialog({
  entry,
  isGone,
  connections,
  onPutBack,
  onClose,
}: {
  entry: TrashEntry
  /** Somebody has put it back since the dialog was opened. */
  isGone: boolean
  connections: readonly Connection[] | null
  onPutBack: () => void
  onClose: () => void
}) {
  const { data: transfers } = useTransfers()
  const { connection, path, place, kind, size, deleted_at: time, transfer, restoring } = entry
  const facts: [string, string][] = [
    ['Was in', placeName({ connection, path: parentOf(path) }, connections)],
    ['Is now in', placeName({ connection, path: parentOf(place) }, connections)],
    ['Deleted', formatTime(time)],
    ...(kind === 'file' ? [['Size', formatBytes(size)] satisfies [string, string]] : []),
  ]
  return (
    <Dialog
      title={visibleText(baseName(path))}
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose} data-autofocus>
            Close
          </Button>
          <Button variant="primary" icon="putBack" disabled={restoring || isGone} onClick={onPutBack}>
            Put back
          </Button>
        </>
      }
    >
      <dl className={styles['facts']}>
        {facts.map(([name, value]) => (
          <div key={name}>
            <dt>{name}</dt>
            <dd>{visibleText(value)}</dd>
          </div>
        ))}
      </dl>
      {isGone ? <p>It is not in the trash any more.</p> : restoring && <p>It is on its way back.</p>}
      {transfers?.some(({ id }) => id === transfer) && <a {...linkTo('transfers', { id: transfer })}>Show the transfer that has deleted it</a>}
    </Dialog>
  )
}
