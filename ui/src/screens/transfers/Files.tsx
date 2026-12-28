import { createContext, use, useEffect, useMemo, useState, useSyncExternalStore } from 'react'
import { Button, IconButton } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Name } from '../../components/Name'
import { EmptyState, Loading } from '../../components/States'
import { type Column, VirtualList } from '../../components/VirtualList'
import { useConnections, useEngine } from '../../engine/hooks'
import type { Transfer, TransferItem } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatBytes } from '../../lib/format'
import { cx } from '../../lib/cx'
import { visibleText } from '../../lib/text'
import styles from './Files.module.css'
import { emptyText, type FilterName, filters } from './filters'
import { ItemList } from './items'
import { OldNote } from './Parts'
import { aBrowser, baseName, copiesFiles, folderOf, isFromPage, isOriginal, itemReason, itemStatus, placeName, verifiedText } from './words'

/**
 * The last row while more files follow. The list makes it only when it comes into sight, and
 * then it reads the next page. It has another id after every page, so that the End key, which
 * makes it the current row, reads one page and not all of them.
 */
interface MoreRow {
  id: string
  more: true
}
type Row = TransferItem | MoreRow

const isMore = (row: Row): row is MoreRow => 'more' in row
const keyOf = (row: Row) => row.id
const textOf = (row: Row) => (isMore(row) ? '' : baseName(row.source.path))

interface Shared {
  transfer: Transfer
  list: ItemList
  show: (item: TransferItem) => void
}
// The cells need the transfer, which changes several times in a second; the columns do not.
const SharedContext = createContext<Shared | null>(null)

function useShared(): Shared {
  const shared = use(SharedContext)
  if (!shared) throw new Error('the cells of the files need their list')
  return shared
}

const columns: readonly Column<Row>[] = [
  { id: 'name', title: 'Name', width: 'minmax(110px, 2fr)', render: (row) => (isMore(row) ? <More /> : <FileName item={row} />) },
  { id: 'folder', title: 'Folder', width: 'minmax(100px, 1.2fr)', from: 860, render: (row) => !isMore(row) && <Folder item={row} /> },
  { id: 'size', title: 'Size', width: '80px', align: 'end', from: 480, render: (row) => !isMore(row) && formatBytes(row.size) },
  { id: 'state', title: 'State', width: 'minmax(150px, 2.4fr)', render: (row) => !isMore(row) && <State item={row} /> },
]
const columnsWithCheck: readonly Column<Row>[] = [
  ...columns,
  { id: 'verified', title: 'Verified', width: '190px', from: 700, render: (row) => !isMore(row) && <Name>{verifiedText(row)}</Name> },
]

/** The files of a transfer in one of the filters. Give it another `key` for another one. */
export function Files({ transfer, filter }: { transfer: Transfer; filter: FilterName }) {
  const { client } = useEngine()
  const [list] = useState(() => new ItemList(client, transfer.id, filters[filter].states))
  const { items, pages, more, error } = useSyncExternalStore(list.subscribe, list.getView)
  const [shown, setShown] = useState<TransferItem | null>(null)

  // The transfer is the sign that its files can have changed, also after a break. This effect
  // is before the next one, so that the first reading is only one.
  // oxlint-disable-next-line react/exhaustive-effect-dependencies
  useEffect(() => list.touch(), [list, transfer])
  useEffect(() => list.open(), [list])

  const rows = useMemo((): readonly Row[] => {
    const files = items ?? []
    return more ? [...files, { id: `more ${pages}`, more: true }] : files
  }, [items, pages, more])
  const shared = useMemo(() => ({ transfer, list, show: setShown }), [transfer, list])

  if (items === null) {
    if (error) return <ErrorPanel title="The files of this transfer could not be read" error={error} onRetry={list.retry} />
    return <Loading>Reading the files…</Loading>
  }
  const isCopy = copiesFiles(transfer)
  const expected = filters[filter].count?.(transfer) ?? 0
  return (
    <SharedContext value={shared}>
      {error && <OldNote error={error} onRetry={list.retry} />}
      <VirtualList
        label={isCopy ? 'Files of this transfer' : 'Entries of this transfer'}
        items={rows}
        // Only copied files are verified, and the reasons of the others need the room.
        columns={isCopy && (filter === 'all' || filter === 'copied') ? columnsWithCheck : columns}
        keyOf={keyOf}
        textOf={textOf}
        onOpen={(row) => {
          if (!isMore(row)) setShown(row)
        }}
        // The transfer can be ahead of the list. Then the files are on their way, and not missing.
        empty={expected > 0 ? <Loading>Reading the files…</Loading> : <EmptyState title={emptyText(filter, transfer)} />}
      />
      {shown && (
        // What the list knows about the file goes on while the dialog is open.
        <FileDialog item={items.find(({ id }) => id === shown.id) ?? shown} transfer={transfer} onClose={() => setShown(null)} />
      )}
    </SharedContext>
  )
}

function More() {
  const { list } = useShared()
  useEffect(() => list.loadMore(), [list])
  return <span className={styles['more']}>Reading more files…</span>
}

/** With a word behind the name of an original, because its copy can have the same one in this list. */
function FileName({ item }: { item: TransferItem }) {
  const isMoved = isOriginal(item, useShared().transfer)
  return (
    <>
      <Name>{textOf(item)}</Name>
      {isMoved && (
        <span className={styles['original']}>
          <span className="visually-hidden">, </span>
          Original
        </span>
      )}
    </>
  )
}

function Folder({ item }: { item: TransferItem }) {
  return (
    <span className={styles['folder']}>
      <Name>{folderOf(item, useShared().transfer)}</Name>
    </span>
  )
}

function State({ item }: { item: TransferItem }) {
  const { transfer, show } = useShared()
  const { tone, icon, text } = itemStatus(item, transfer)
  const reason = itemReason(item, transfer, true)
  return (
    <>
      <span className={cx(styles['icon'], styles[tone])}>
        <Icon name={icon} />
      </span>
      <Name>{reason === null ? text : `${text}: ${reason}`}</Name>
      {/* Enter does the same for the current row, so this is not one more stop for the Tab key. */}
      {(reason !== null || item.trashed) && (
        <IconButton icon="more" label="Details" tabIndex={-1} className={cx(styles['details'])} onClick={() => show(item)} />
      )}
    </>
  )
}

/** Everything about one file, where long names and reasons have room. */
function FileDialog({ item, transfer, onClose }: { item: TransferItem; transfer: Transfer; onClose: () => void }) {
  const connections = useConnections().data
  const { tone, icon, text } = itemStatus(item, transfer)
  const reason = itemReason(item, transfer)
  return (
    <Dialog
      title={visibleText(baseName(item.source.path) || placeName(item.source, connections))}
      onClose={onClose}
      footer={
        <Button onClick={onClose} data-autofocus>
          Close
        </Button>
      }
    >
      <dl className={styles['about']}>
        {isOriginal(item, transfer) && (
          <>
            <dt>What</dt>
            <dd>The original, and not its copy</dd>
          </>
        )}
        <dt>State</dt>
        <dd className={cx(styles['state'], styles[tone])}>
          <Icon name={icon} />
          {visibleText(text)}
        </dd>
        {reason !== null && (
          <>
            <dt>Reason</dt>
            <dd>{reason}</dd>
          </>
        )}
        <dt>From</dt>
        <dd>{isFromPage(transfer) ? aBrowser : visibleText(placeName(item.source, connections))}</dd>
        {item.target && (
          <>
            <dt>To</dt>
            <dd>{visibleText(placeName(item.target, connections))}</dd>
          </>
        )}
        {item.trashed && (
          <>
            {/* The server has not said whether something that has failed got there. Of an original, a difference was found there. */}
            <dt>{item.state === 'failed' && !(isOriginal(item, transfer) && item.error?.code === 'changed') ? 'Perhaps in the trash' : 'In the trash'}</dt>
            {/* A bucket that keeps versions gives it no other place, and something new can be at the old one. */}
            <dd>{item.trashed.path === item.source.path ? 'The bucket keeps what was deleted, and only hides it' : visibleText(placeName(item.trashed, connections))}</dd>
          </>
        )}
        <dt>Size</dt>
        <dd>{formatBytes(item.size)}</dd>
        {item.state === 'done' && (copiesFiles(transfer) || item.verified !== '') && (
          <>
            <dt>Verified</dt>
            <dd>{verifiedText(item)}</dd>
          </>
        )}
        {item.attempts > 0 && (
          <>
            <dt>Failed attempts</dt>
            <dd>{item.attempts}</dd>
          </>
        )}
      </dl>
    </Dialog>
  )
}
