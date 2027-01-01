import { type DragEvent, type KeyboardEvent, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { navigate } from '../../app/router'
import { Button, IconButton, Spinner } from '../../components/Button'
import { Menu, MenuButton, type MenuItem, type Point } from '../../components/Menu'
import { Name } from '../../components/Name'
import { toast } from '../../components/Toast'
import { type Column, VirtualList } from '../../components/VirtualList'
import { useConnections, useEngine, useEngineState } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import { encryptedAround, encryptedIn, encrypts, isVault, leavesFiles, looksLikeVault, vaultAt } from '../../engine/lens'
import type { Connection, EntryKind, Location, Operation } from '../../engine/types'
import type { Followed } from '../../engine/walks'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { useKeptFocus } from '../../lib/focus'
import { formatBytes, formatCount, formatTime, plural } from '../../lib/format'
import { isMac, keysText } from '../../lib/keys'
import { readSetting, writeSetting } from '../../lib/storage'
import { visibleName, visibleText } from '../../lib/text'
import { AddFolder } from '../encrypted/AddFolder'
import { NewEncrypted } from '../encrypted/NewEncrypted'
import { OpenEncrypted } from '../encrypted/OpenEncrypted'
import { OpenVault } from '../encrypted/OpenVault'
import { useLock } from '../encrypted/useLock'
import { readsOnly } from '../encrypted/words'
import { type Clip, writeClipboard } from './clipboard'
import { ListNotes, LostStart, NoRows } from './Contents'
import { beginDrag, canDrop, canLead, type Drag, dropFor, isDrag, useSpring } from './drag'
import styles from './Files.module.css'
import { type Source, sourcesIn } from './given'
import { type ListForm, listText, whatText } from './listText'
import { useMoved } from './moved'
import { NameDialog } from './NameDialog'
import { PathBar } from './PathBar'
import { nameOf, parentOf, samePlace, type Side, startOf } from './place'
import { withoutNested } from './requests'
import { isTrashFolder, markLocks, type Row } from './rows'
import { NoHits, SearchBar, WalkNotes } from './SearchNotes'
import { ShareDialog } from './ShareDialog'
import type { What } from './useLook'
import type { PaneState } from './usePane'
import { VersionsDialog } from './VersionsDialog'
import { placeBelow, sizeText, whyNotAll } from './walkWords'

const problems: Record<NonNullable<Row['problem']>, string> = {
  bytes: 'This name is not valid text. filebridge can show it, but not open or copy it yet.',
  twice: 'Another entry has the same name. filebridge cannot tell them apart, so it leaves both alone.',
  foreign: 'Not encrypted with the password of this folder',
}

// What the icon says to those who see it. A file needs no word.
const kinds: Partial<Record<EntryKind, string>> = {
  folder: 'folder',
  link: 'symbolic link, cannot be copied',
  special: 'special file, cannot be copied',
}

const columns: readonly Column<Row>[] = [
  {
    id: 'name',
    title: 'Name',
    width: 'minmax(120px, 1fr)',
    sortable: true,
    render: ({ entry, entry: { why }, problem, lock, leaving, isCut }) => (
      <>
        <Icon
          name={isTrashFolder(entry) ? 'trash' : entry.kind}
          className={styles[entry.kind === 'folder' ? 'folder' : 'file']}
        />
        <Name>{entry.name}</Name>
        {entry.volume && (
          <span className={styles['time']}>
            <Name>{`shows ${entry.volume}`}</Name>
          </span>
        )}
        {kinds[entry.kind] && <span className="visually-hidden">, {kinds[entry.kind]}</span>}
        {leaving && (
          <span className={styles['note']} data-tip={`This is ${leaving}`}>
            <Icon name={leaving.startsWith('being') ? 'waiting' : leaving.startsWith('perhaps') ? 'warning' : 'check'} />
            <span className="visually-hidden">, {leaving}</span>
          </span>
        )}
        {isCut && !leaving && (
          <span className={styles['note']} data-tip="This was cut. It moves when you paste it">
            <Icon name="cut" />
            <span className="visually-hidden">, cut</span>
          </span>
        )}
        {lock !== undefined && (
          <span className={styles['note']} data-tip={`Encrypted. “${visibleText(lock)}” shows what is in it`}>
            <Icon name="lock" />
            <span className="visually-hidden">, encrypted, see “{visibleText(lock)}”</span>
          </span>
        )}
        {problem === 'foreign' ? (
          <span className="visually-hidden">, {why ? visibleText(why) : problems.foreign.toLowerCase()}</span>
        ) : (
          problem && (
            <span className={styles['problem']} data-tip={problems[problem]}>
              <Icon name="warning" />
              <span className="visually-hidden">{problems[problem]}</span>
            </span>
          )
        )}
      </>
    ),
  },
  {
    id: 'size',
    title: 'Size',
    width: '84px',
    align: 'end',
    from: 300,
    sortable: true,
    render: ({ entry: { kind, size: bytes, path }, size }) =>
      kind === 'file' || (kind === 'foreign' && bytes !== null) ? formatBytes(bytes) : size && <FolderSize size={size} path={path} />,
  },
  {
    id: 'mtime',
    title: 'Changed',
    width: '136px',
    from: 440,
    sortable: true,
    render: ({ entry }) => <span className={styles['time']}>{formatTime(entry.mtime)}</span>,
  },
]
const forms: readonly [ListForm, string][] = [
  ['names', 'Names'],
  ['paths', 'Paths'],
  ['table', 'Table'],
]

/** The folder of a hit takes the place of the numbers first. */
const columnsIn = (folder: string): readonly Column<Row>[] => [
  ...columns.filter(({ id }) => id === 'name'),
  {
    id: 'folder',
    title: 'Folder',
    width: 'minmax(90px, 0.8fr)',
    sortable: true,
    render: ({ entry }) => {
      const above = parentOf(entry.path)
      return above === folder ? <span className={styles['time']}>(this folder)</span> : <Name>{placeBelow(folder, above)}</Name>
    },
  },
  ...columns.filter(({ id }) => id !== 'name').map((column) => ({ ...column, from: (column.from ?? 0) + 140 })),
]
/** A size that is not certain has more words than a number. */
const withRoom = (all: readonly Column<Row>[]) => all.map((column) => (column.id === 'size' ? { ...column, width: '132px' } : column))

const keyOf = (row: Row) => row.key
const textOf = (row: Row) => row.entry.name

const paneId = (side: Side) => `files-${side}`

/** The list of a pane. */
export const listOf = (side: Side) => document.getElementById(paneId(side))?.querySelector<HTMLElement>('[role="grid"]')

/** Gives the focus to the list of a pane. */
export function focusList(side: Side): void {
  listOf(side)?.focus()
}

/** For whoever selects rows: otherwise a text that was marked before would be copied, and not these rows. */
const unmark = () => getSelection()?.removeAllRanges()

export interface PaneProps {
  pane: PaneState
  /** The keys go to this pane, or would, if the focus were not on something else. */
  active: boolean
  onActive: () => void
  /** What the folder of this pane is called. */
  name: string
  /** Where the buttons copy and move to: the name of the other pane. */
  targetName: string
  /** What the user has to know before a move, if it goes to another connection. */
  moveNote: string | undefined
  /** Whether the engine has not answered yet to exactly this, with the rows that are selected now. */
  isBusy: (operation: Operation) => boolean
  /** What the user has to know before a copy, if it can replace files. */
  copyNote: string | undefined
  /** Why nothing can go to the other pane, if that is so. */
  off: string | undefined
  onCopy: () => void
  onMove: () => void
  onDelete: () => void
  /** Both throw if the name cannot be used. */
  onRename: (row: Row, name: string) => Promise<void>
  onNew: (kind: 'folder' | 'file', name: string) => Promise<void>
  /** There is a new folder at this place, and no transfer tells it. */
  onFolder: (at: Location) => void
  onDuplicate: () => void
  /** What can be pasted, from whichever pane it is. */
  clip: Clip | null
  /** Copies or cuts what is selected. */
  onTake: (operation: Clip['operation']) => void
  onPaste: () => void
  onForget: (clip: Clip) => void
  onOther: () => void
  /** Shows what is in the selected file, or what is known about what is selected. */
  onLook: (what: What) => void
  /** Opens a file in its program, to edit it or only to read. */
  onOpenFile: (row: Row, isReadOnly: boolean) => void
  /** An old version of a file is in this new file of this computer. */
  onSaved: (file: string | null) => void
  /** What is being dragged. `set` with null ends it, and takes the panes back that have only looked into folders. */
  drag: { get: () => Drag | null; set: (drag: Drag | null) => void }
  /** What a drop does otherwise than a copy with the button. The pointer carries it along. */
  dropNote: string | undefined
  /** `sources` are the files of a drag that comes from another program. */
  onDrop: (drag: Drag, target: Location, operation: 'copy' | 'move', sources: readonly Source[] | null) => void
  /** Called when the user begins to choose files in the browser. The result copies them to this place. */
  onUpload: (target: Location) => (sources: readonly Source[]) => void
}

export function Pane({
  pane,
  active,
  onActive,
  name,
  targetName,
  moveNote,
  isBusy,
  copyNote,
  off,
  onCopy,
  onMove,
  onDelete,
  onRename,
  onNew,
  onFolder,
  onDuplicate,
  clip,
  onTake,
  onPaste,
  onForget,
  onOther,
  onLook,
  onOpenFile,
  onSaved,
  drag,
  dropNote,
  onDrop,
  onUpload,
}: PaneProps) {
  const { side, place, view, search, list, chosen, selected, growing } = pane
  const box = useRef<HTMLDivElement>(null)
  const filterField = useRef<HTMLInputElement>(null)
  const dragImage = useRef<HTMLDivElement>(null)
  const [typing, setTyping] = useState(false)
  // The key of the folder that a drop would go into, or "" for the folder of the pane.
  const [over, setOver] = useState<string | null>(null)
  /** What a drop of files from another program would do. Everything that is dragged from here has a text of its own. */
  const [hint, setHint] = useState<string | null>(null)
  const chooser = useRef<HTMLInputElement>(null)
  /** Takes the files that the user is choosing now. */
  const upload = useRef<ReturnType<PaneProps['onUpload']> | null>(null)
  const [menu, setMenu] = useState<{ row: Row | null; at: Point; forms?: boolean } | null>(null)
  // The dialog for another name of a row, or for that of something new.
  const [asking, setAsking] = useState<{ what: Row | 'folder' | 'file'; place: Location | null } | null>(null)
  useMoved([asking?.place?.connection], () => setAsking(null))
  const [sharing, setSharing] = useState<Location | null>(null)
  const [versionsOf, setVersionsOf] = useState<Location | null>(null)
  /** The dialog about a folder on which another connection is to be built. */
  const [building, setBuilding] = useState<Building | null>(null)
  /** The same one, for an answer that comes after its dialog was given up. */
  const built = useRef<Building | null>(null)
  const build = (next: Building | null) => {
    built.current = next
    setBuilding(next)
  }
  /** For what comes later than its own render: the address has both panes in it, and the other one can have gone on. */
  const latest = useRef(pane)
  useLayoutEffect(() => {
    latest.current = pane
  })
  const connections = useConnections().data
  const doubleClick = useEngineState((state) => state.shown?.double_click) ?? 'preview'
  const spring = useSpring()
  /** The last event of a drag that was about a row. The pane gets it too. */
  const overRow = useRef<Event | null>(null)
  /** The last one that was about a folder which cannot take it. */
  const refused = useRef<Event | null>(null)

  // Also in the hits of a search, and in the folder of a hit.
  const cut = clip?.operation === 'move' && clip.picked.from.connection === place?.connection ? clip : null
  const locks = useMemo(() => (place && connections && !search ? encryptedIn(place, connections) : noLocks), [place, connections, search])
  const rows = useMemo(() => {
    const keys = new Set(cut?.picked.rows.map(({ key }) => key))
    const all = markLocks(list.rows, locks)
    return keys.size === 0 ? all : all.map((row) => (keys.has(row.key) ? { ...row, isCut: true } : row))
  }, [cut, list.rows, locks])

  const folder = search && place ? place.path : null
  const isWide = list.rows.some(({ size }) => size !== undefined && size.end !== null)
  const shown = useMemo(() => {
    const all = folder === null ? columns : columnsIn(folder)
    return isWide ? withRoom(all) : all
  }, [folder, isWide])

  // Every folder has a new list, and the focus has to go along to it.
  const follow = useRef(false)
  useLayoutEffect(() => {
    if (follow.current) focusList(side)
    follow.current = false
  })

  // "Try again" and the other buttons in place of the rows go away when they have worked.
  useKeptFocus(box, () => listOf(side))

  const goTo = (path: string, from?: Row) => {
    if (!place) return
    follow.current = true
    setTyping(false)
    pane.go({ ...place, path }, from)
  }
  const goToConnection = (connection: Connection) => along(() => latest.current.go(startOf(connection)))
  const tellOf = (added: Connection) =>
    toast({ text: `“${visibleText(added.label)}” is in your connections now.`, tone: 'ok', action: { label: 'Open it', onSelect: () => latest.current.go(startOf(added)) } })
  const along = (move: (() => void) | null) => {
    if (!move) return
    follow.current = true
    move()
  }
  const closeField = () => {
    follow.current = box.current?.contains(document.activeElement) ?? false
    setTyping(false)
  }
  const above = place && place.path !== '' ? { ...place, path: parentOf(place.path) } : null
  const goUp = search ? pane.closeSearch : above && (() => pane.go(above))
  const open = (row: Row) => {
    if (row.entry.kind === 'folder' && row.problem !== 'bytes') goTo(row.entry.path, row)
    // Not with several of them selected: that would take the others out of the selection.
    if (row.entry.kind === 'file' && row.problem === null && chosen.length < 2) {
      pane.select(new Set([row.key]))
      if (doubleClick === 'edit' || doubleClick === 'read') onOpenFile(row, doubleClick === 'read' || fixed !== undefined)
      else onLook(doubleClick)
    }
  }
  const startSearch = () => {
    if (!place || pane.filter === '') return
    follow.current = true
    pane.startSearch(pane.filter)
  }

  const [first] = chosen
  const only = chosen.length === 1 && !growing && first?.problem === null ? first : null
  // The one row that can get another name.
  const vault = (place && connections && vaultAt(place, connections)) ?? undefined
  /** Why nothing can be changed here, if that is so. */
  const fixed = vault && readsOnly(vault)
  const named = search || fixed !== undefined ? null : only
  const canAdd = place !== null && view.folder !== null && !search && fixed === undefined
  const rename = () => {
    if (named) setAsking({ what: named, place })
  }
  const add = (what: 'folder' | 'file') => {
    if (canAdd) setAsking({ what, place })
  }
  /** The browser can ask for files or for a folder, but not for both at once. */
  const choose = (areFolders: boolean) => {
    if (!canAdd || !chooser.current) return
    upload.current = onUpload(place)
    chooser.current.webkitdirectory = areFolders
    chooser.current.click()
  }
  const selectAll = () => {
    unmark()
    pane.selectAll()
  }
  /** Copies the names of some rows, or more of them, for other programs. */
  const copyList = (some: readonly Row[], form: ListForm) => {
    const what = { names: 'The names of', paths: 'The paths of', table: 'A table with' }[form]
    if (!writeClipboard(listText(some, form, pane.connection?.root, search !== null))) {
      toast({ text: 'The browser does not let filebridge use the clipboard.', tone: 'danger' })
      return
    }
    const lacks = search ? search.end === null || whyNotAll(search).length > 0 : view.partial || view.error !== null || !view.folder?.complete
    const isPart = (some.length === list.rows.length || growing) && lacks
    const text = `${what} ${some.length === 1 ? whatText(some) : plural(some.length, 'entry', 'entries')} can be pasted into another program.`
    toast({ text: isPart ? `${text} The list is not complete.` : text, tone: isPart ? 'danger' : 'ok' })
  }
  /** The buttons for this cannot be used without a selection, and would lose the focus with it. */
  const withSelection = (action: () => void) => () => {
    focusList(side)
    action()
  }
  const [copy, move, remove, duplicate] = [withSelection(onCopy), withSelection(onMove), withSelection(onDelete), withSelection(onDuplicate)]

  const onKeyDown = (event: KeyboardEvent) => {
    if (event.target !== event.currentTarget) return
    const command = event.ctrlKey || event.metaKey
    const isFinder = event.metaKey && isMac() // elsewhere, that key is for the desktop
    if (command && event.key === 'Enter') copy()
    // A Mac has no key for Delete, and its file manager uses this one.
    else if (event.key === 'Delete' || (event.metaKey && event.key === 'Backspace')) remove()
    else if (event.key === 'F2') rename()
    else if (event.key === 'F3') onLook('preview')
    else if (event.key === 'F4') {
      if (only?.entry.kind === 'file') onOpenFile(only, fixed !== undefined)
    }
    else if ((event.altKey && event.key === 'Enter') || (isFinder && event.key.toLowerCase() === 'i')) onLook('details')
    else if (event.key === 'F7') add(event.shiftKey ? 'file' : 'folder')
    else if (command && event.key.toLowerCase() === 'f') filterField.current?.focus()
    else if (command && event.key.toLowerCase() === 'd') duplicate()
    // The keys of the Finder for the folder above and for what is selected.
    else if (isFinder && event.key === 'ArrowUp') along(goUp)
    else if (isFinder && event.key === 'ArrowDown') {
      if (only) open(only)
    }
    else if (command) return
    else if (event.key === 'Escape') {
      if (clip?.operation === 'move') onForget(clip)
      return // the list has a use for it too
    } else if (event.altKey && event.key === 'ArrowLeft') along(pane.back)
    else if (event.altKey && event.key === 'ArrowRight') along(pane.forward)
    else if (event.key === 'Backspace' || (event.altKey && event.key === 'ArrowUp')) {
      along(goUp)
    } else if (event.key === '/') setTyping(true)
    else if (event.key === 'F6') onOther()
    else return
    // Also where there is nothing to go back to: the browser would leave the page.
    event.preventDefault()
  }

  /** Where a drop on this row goes, or a drop next to all rows. Null if it cannot go there. */
  const targetOf = (row: Row | null): Location | null => {
    if (!place) return null
    if (fixed !== undefined) return null
    if (!row) return search ? null : view.folder && place
    return row.entry.kind === 'folder' && row.problem === null && row.leaving === undefined ? { ...place, path: row.entry.path } : null
  }
  // First the row gets the event, and then the pane, if the row has not taken it. A folder that cannot take it is meant all the same, also
  // one that is just being moved. The event still has to get to the window, or the browser would open a dropped file in place of the page.
  const hover = (event: DragEvent, row: Row | null) => {
    const held = drag.get()
    const target = targetOf(row)
    if (row) overRow.current = event.nativeEvent
    if (held && (row || overRow.current !== event.nativeEvent)) {
      spring(held.pointer, event, isDrag(event, held) && row && target && canLead(held, target) ? opener(held, row) : null)
    }
    if (event.defaultPrevented || refused.current === event.nativeEvent) return
    const operation = dropFor(event)
    const isOurs = isDrag(event, held)
    if (isOurs && target && canDrop(held, operation, target)) {
      event.preventDefault()
      event.dataTransfer.dropEffect = operation
      setOver(row?.key ?? '')
      setHint(held.type === 'Files' ? (row ? `Copy to "${visibleText(row.entry.name)}"` : 'Copy here') : null)
    } else if (!row) setOver(null)
    else if (isOurs && row.entry.kind === 'folder') {
      setOver(null)
      refused.current = event.nativeEvent
    }
  }
  const opener = (held: Drag, row: Row) => ({
    key: row.key,
    open: () => {
      if (drag.get() !== held || !place) return
      if (!held.opened.has(side)) held.opened.set(side, pane.saved.trail)
      pane.peek({ ...place, path: row.entry.path }, row)
    },
  })
  const drop = (event: DragEvent, row: Row | null) => {
    if (event.defaultPrevented || refused.current === event.nativeEvent) return
    const held = drag.get()
    const target = targetOf(row)
    const operation = dropFor(event)
    if (!isDrag(event, held)) return
    if (!target || !canDrop(held, operation, target)) {
      if (row?.entry.kind === 'folder') refused.current = event.nativeEvent
      return
    }
    event.preventDefault()
    setOver(null)
    onDrop(held, target, operation, held.type === 'Files' ? sourcesIn(event.dataTransfer) : null)
    drag.set(null)
  }
  const pull = (event: DragEvent, row: Row) => {
    if (!place) return
    const picked = selected.has(row.key) ? { rows: chosen, partial: growing } : { rows: [row] }
    const { rows: dragged } = picked
    if (dragImage.current) {
      const what = dragged.length === 1 ? visibleText(row.entry.name) : plural(dragged.length, 'entry', 'entries')
      // The note comes first, because the end of a long name is cut off.
      dragImage.current.textContent = dropNote === undefined ? what : `${dropNote}: ${what}`
    }
    const begun = beginDrag(event, { from: place, ...picked }, dragImage.current, () => {
      setOver(null)
      if (drag.get() === begun) drag.set(null)
    })
    drag.set(begun)
  }

  return (
    // The handlers only watch what happens to the controls inside.
    // oxlint-disable-next-line jsx-a11y/no-noninteractive-element-interactions
    <section
      ref={box}
      id={paneId(side)}
      aria-label={side === 'left' ? 'Left pane' : 'Right pane'}
      className={cx(styles['pane'], active && styles['active'], over === '' && styles['over'])}
      onFocus={onActive}
      onPointerDown={onActive}
      onDragOver={(event) => hover(event, null)}
      onDragLeave={(event) => {
        if (event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return
        setOver(null)
        const held = drag.get()
        if (held) spring(held.pointer, event, null)
      }}
      onDrop={(event) => drop(event, null)}
    >
      <div className={styles['bar']}>
        <ConnectionPicker pane={pane} />
        <span className={styles['buttons']}>
          <IconButton icon="left" label="Back" disabled={!pane.back} onClick={() => pane.back?.()} />
          <IconButton icon="right" label="Forward" disabled={!pane.forward} onClick={() => pane.forward?.()} />
          <IconButton icon="up" label={search ? 'From the search to the folder' : 'Folder above'} disabled={!goUp} onClick={() => goUp?.()} />
          <IconButton
            icon="refresh"
            label="Reload"
            disabled={!place}
            busy={search ? search.end === null : view.loading && view.folder !== null}
            onClick={search ? pane.searchAgain : view.reload}
          />
        </span>
        <input
          ref={filterField}
          type="search"
          aria-label={search ? 'Search all folders below' : 'Filter this folder'}
          placeholder={search ? 'Search' : 'Filter'}
          autoComplete="off"
          spellCheck={false}
          className={cx(styles['input'], styles['filter'])}
          value={pane.filter}
          onChange={(event) => {
            pane.setFilter(event.target.value)
            // The matches begin at the top, wherever the list was before.
            if (!search) listOf(side)?.scrollTo({ top: 0 })
          }}
          onKeyDown={(event) => {
            if (event.key === 'Enter' && (event.shiftKey || (search && pane.filter !== search.text)) && pane.filter !== '') {
              event.preventDefault()
              startSearch()
              return
            }
            if (event.key === 'Escape') pane.setFilter(search?.text ?? '')
            if (['Escape', 'Enter', 'ArrowDown'].includes(event.key)) {
              event.preventDefault()
              focusList(side)
            }
          }}
        />
        <IconButton
          icon={pane.showHidden ? 'eye' : 'eyeOff'}
          label="Show hidden entries"
          pressed={pane.showHidden}
          onClick={() => pane.setShowHidden(!pane.showHidden)}
        />
      </div>
      {place && (
        <PathBar
          place={place}
          server={pane.server}
          root={pane.connection?.root ?? ''}
          home={pane.connection?.home}
          typing={typing}
          onTyping={(next) => (next ? setTyping(true) : closeField())}
          onGo={goTo}
        />
      )}
      {!search && <LostStart pane={pane} />}
      {!search && <Noise pane={pane} onOpen={goToConnection} onVault={(at) => build({ what: 'vault', at })} />}
      <SearchBar pane={pane} onSearch={startSearch} />
      {!search && <ListNotes pane={pane} />}
      <VirtualList
        key={pane.listKey}
        label={place ? `${search ? 'Found' : 'Files'} in ${visibleText(name)}` : 'Files'}
        items={rows}
        columns={shown}
        keyOf={keyOf}
        textOf={textOf}
        selected={selected}
        onSelect={(keys) => {
          unmark()
          pane.select(keys)
        }}
        onSelectAll={selectAll}
        onOpen={open}
        // As in the Finder.
        onSpace={isMac() ? () => onLook('preview') : undefined}
        onMenu={(clicked, at) => setMenu({ row: clicked, at })}
        onKeyDown={onKeyDown}
        sort={pane.sort}
        onSort={pane.setSort}
        {...(pane.initialKey !== undefined && { initialKey: pane.initialKey })}
        goTo={pane.arrived}
        {...((search || pane.fills) && { onHold: keepRows })}
        rowProps={(row) => ({
          draggable: row.leaving === undefined && row.problem !== 'foreign',
          className: cx(over === row.key && styles['overRow'], (row.leaving !== undefined || row.isCut) && styles['leaving'], row.problem === 'foreign' && styles['foreign']),
          ...(row.problem === 'foreign' && { 'aria-disabled': true, 'data-tip': row.entry.why ? `This ${visibleText(row.entry.why)}` : problems.foreign }),
          onDragStart: (event) => pull(event, row),
          onDragOver: (event) => hover(event, row),
          onDrop: (event) => drop(event, row),
        })}
        empty={search ? <NoHits pane={pane} search={search} /> : <NoRows pane={pane} onGo={goTo} onSearch={startSearch} onStop={pane.leave && (() => along(pane.leave))} />}
      />
      <WalkNotes pane={pane} />
      <div className={styles['foot']}>
        <Summary pane={pane} />
        <div role="group" aria-label="Actions" className={styles['actions']}>
          <span className={styles['buttons']}>
            <IconButton icon="newFolder" label="New folder" tip={fixed ?? 'New folder (F7)'} disabled={!canAdd} onClick={() => add('folder')} />
            <IconButton icon="newFile" label="New file" tip={fixed ?? `New file (${keysText('Shift+F7')})`} disabled={!canAdd} onClick={() => add('file')} />
            <MenuButton
              icon="upload"
              iconOnly
              label="Upload…"
              disabled={!canAdd}
              items={[
                { label: 'Files…', icon: 'file', onSelect: () => choose(false) },
                { label: 'A folder…', icon: 'folder', onSelect: () => choose(true) },
              ]}
            />
            <IconButton icon="edit" label="Rename" tip={fixed ?? 'Rename (F2)'} disabled={!named} onClick={rename} />
            <IconButton
              icon="trash"
              label="Delete"
              tip={fixed ?? `Delete (${keysText('Del')})`}
              disabled={chosen.length === 0 || fixed !== undefined}
              busy={isBusy('delete')}
              onClick={remove}
            />
          </span>
          <Button
            disabled={chosen.length === 0}
            busy={isBusy('move')}
            off={fixed ?? off}
            aria-label={`Move to ${visibleText(targetName)}`}
            data-tip={[`Move to ${visibleText(targetName)}`, moveNote].filter(Boolean).join('. ')}
            aria-description={moveNote}
            onClick={move}
          >
            Move
          </Button>
          <Button
            icon={side === 'left' ? 'right' : 'left'}
            {...(active && chosen.length > 0 && { variant: 'primary' as const })}
            disabled={chosen.length === 0}
            busy={isBusy('copy')}
            off={off}
            data-tip={[keysText('Ctrl+Enter'), copyNote].filter(Boolean).join('. ')}
            aria-description={copyNote}
            className={styles['copy']}
            onClick={copy}
          >
            <Name>{`Copy to ${targetName}`}</Name>
          </Button>
        </div>
      </div>
      <div ref={dragImage} aria-hidden="true" className={styles['dragImage']} />
      {over !== null && hint !== null && (
        <div aria-hidden="true" className={styles['dropHint']}>
          {hint}
        </div>
      )}
      <input
        ref={chooser}
        type="file"
        multiple
        hidden
        aria-label="Files to upload"
        onChange={({ currentTarget: input }) => {
          const files = Array.from(input.files ?? [])
          // The same ones can be chosen once more.
          input.value = ''
          if (files.length > 0) upload.current?.(files)
        }}
      />
      {menu?.forms && (
        <Menu
          key="forms"
          label="Copy the list as"
          items={forms.map(([form, label]) => ({ label, onSelect: () => copyList(menu.row && selected.size > 0 ? list.rows.filter(({ key }) => selected.has(key)) : list.rows, form) }))}
          at={menu.at}
          onClose={() => setMenu(null)}
        />
      )}
      {menu && !menu.forms && (
        <RowMenu
          {...menu}
          pane={pane}
          targetName={targetName}
          canBring={off === undefined}
          isFixed={fixed !== undefined}
          canRename={named !== null}
          isOne={only !== null}
          canAdd={canAdd}
          onOpen={open}
          onCopy={copy}
          onMove={move}
          onRename={rename}
          onDelete={remove}
          onShare={() => {
            if (only && place) setSharing({ ...place, path: only.entry.path })
          }}
          onVersions={() => {
            if (only && place) setVersionsOf({ ...place, path: only.entry.path })
          }}
          onDuplicate={duplicate}
          onLook={onLook}
          onOpenFile={(isReadOnly) => only && onOpenFile(only, isReadOnly)}
          onNew={add}
          onChoose={choose}
          onSelectAll={selectAll}
          clip={clip}
          onTake={onTake}
          onPaste={onPaste}
          onForms={() => setMenu({ ...menu, at: { ...menu.at }, forms: true })}
          onGoToFolder={(row) => along(() => pane.goToFolderOf(row))}
          locks={locks}
          onConnection={goToConnection}
          onBuild={build}
          onClose={() => setMenu(null)}
        />
      )}
      {/* The back button of the browser can change the folder below the dialog. Its question was about the old one. */}
      {asking && samePlace(asking.place, place) && (
        <AskName
          what={asking.what}
          pane={pane}
          onSubmit={(typed) => (typeof asking.what === 'string' ? onNew(asking.what, typed) : onRename(asking.what, typed))}
          onClose={(isDone) => {
            if (isDone) follow.current = true // to the row with the new name
            // The one that has closed itself late must not take the next one with it.
            setAsking((now) => (now === asking ? null : now))
          }}
        />
      )}
      {/* It stays when the pane goes to another folder: nobody can show the address of a link again. */}
      {sharing && <ShareDialog at={sharing} onClose={() => setSharing(null)} />}
      {versionsOf && <VersionsDialog at={versionsOf} onSaved={onSaved} onClose={() => setVersionsOf(null)} />}
      {building?.what === 'new' && (
        <NewEncrypted
          {...building}
          onFolder={() => onFolder(building.at)}
          onMade={(made) => {
            build(null)
            goToConnection(made)
          }}
          onClose={() => build(null)}
        />
      )}
      {building?.what === 'open' && (
        <OpenEncrypted
          at={building.at}
          onOpened={(opened, isHere) => {
            // Another dialog can be open by then, with the only key to a new folder, and the pane belongs to the user again.
            if (built.current !== building) return tellOf(opened)
            build(null)
            if (isHere()) goToConnection(opened)
            else tellOf(opened)
          }}
          onVault={() => build({ what: 'vault', at: building.at })}
          onNew={(isItself) => build({ what: 'new', at: isItself ? building.at : { ...building.at, path: parentOf(building.at.path) }, isItself })}
          onClose={() => build(null)}
        />
      )}
      {building?.what === 'vault' && (
        <OpenVault
          at={building.at}
          onOpened={(opened, isHere) => {
            if (built.current !== building) return tellOf(opened)
            build(null)
            if (isHere()) goToConnection(opened)
            else tellOf(opened)
          }}
          onClose={() => build(null)}
        />
      )}
      {building?.what === 'add' && (
        <AddFolder
          at={building.at}
          onAdded={(added) => {
            if (built.current === building) build(null)
            tellOf(added)
          }}
          onClose={() => build(null)}
        />
      )}
    </section>
  )
}

/** A connection that is to be built on a folder: a new encrypted one in it or, if it is empty, in its place; one that is there; or the folder as it is. */
type Building = { what: 'new'; at: Location; isItself?: boolean } | { what: 'open' | 'vault' | 'add'; at: Location }

const noLocks: ReadonlyMap<string, Connection> = new Map()

/** The setting with which nobody hears any more that a folder is a vault. */
const quietVaults = 'vaults.quiet'

/** Above the rows of an encrypted folder that somebody has opened at the server itself, of a vault that nobody has opened yet, and in one. */
function Noise({ pane: { place, view }, onOpen, onVault }: { pane: PaneState; onOpen: (connection: Connection) => void; onVault: (at: Location) => void }) {
  const connections = useConnections().data
  const { lock, question } = useLock()
  const [isQuiet, setQuiet] = useState(() => readSetting(quietVaults) !== null)
  if (!place || !connections || !view.folder) return null
  const own = connections.find(({ id }) => id === place.connection)
  if (own && isVault(own)) {
    if (own.vault?.locked) return null
    return (
      <>
        <div role="note" className={styles['found']}>
          <Icon name="unlock" />
          <p>This vault of Cryptomator is unlocked. You can see and copy what is in it. filebridge changes nothing there.</p>
          <Button onClick={() => void lock(own)}>Lock</Button>
        </div>
        {question}
      </>
    )
  }
  const around = encryptedAround(place, connections)
  if (!around) {
    if (isQuiet || vaultAt(place, connections) || !looksLikeVault(view.folder.entries.filter(({ kind }) => kind === 'file').map(({ name }) => name))) return null
    return (
      <div role="note" className={styles['found']}>
        <Icon name="lock" />
        <p>This is a vault of Cryptomator. Its passphrase shows what is in it.</p>
        <Button variant="primary" onClick={() => onVault(place)}>
          Open it…
        </Button>
        <Button
          variant="quiet"
          onClick={() => {
            writeSetting(quietVaults, 'yes')
            setQuiet(true)
          }}
        >
          Do not ask again
        </Button>
      </div>
    )
  }
  const label = visibleText(around.label)
  if (isVault(around)) {
    return (
      <div role="note" className={styles['found']}>
        <Icon name="lock" />
        <p>This folder belongs to a vault of Cryptomator. “{label}” shows what is in it. Nothing is changed here, because that could damage it.</p>
        <Button onClick={() => onOpen(around)}>Open “{label}”</Button>
      </div>
    )
  }
  const hasOnlyNames = leavesFiles(around)
  return (
    <div role="note" className={styles['found']}>
      <Icon name="lock" />
      <p>
        {hasOnlyNames ? 'Only the names in this folder are encrypted.' : 'This folder is encrypted.'} “{label}” shows what is in it, and encrypts{' '}
        {hasOnlyNames && 'only the names of '}what you copy there.
      </p>
      <Button onClick={() => onOpen(around)}>Open “{label}”</Button>
    </div>
  )
}

/** Asks for the new name of a row, or for that of a new folder or file. */
function AskName({
  what,
  pane: { place, server, view },
  onSubmit,
  onClose,
}: {
  what: Row | 'folder' | 'file'
  pane: PaneState
  onSubmit: (name: string) => Promise<void>
  onClose: (isDone: boolean) => void
}) {
  // Mostly something foreign has another name as soon as it is encrypted. The engine says it if that is not so.
  const others = new Set(view.folder?.entries.filter(({ kind }) => kind !== 'foreign').map(({ name }) => name))
  const common = { others, onSubmit, onClose }
  if (typeof what !== 'string') {
    const { name, kind } = what.entry
    others.delete(name)
    return (
      <NameDialog {...common} title={`Rename "${visibleName(name)}"`} label="New name" confirm="Rename" name={name} isFile={kind !== 'folder'} />
    )
  }
  const folder = place?.path ? nameOf(place.path) : server
  return <NameDialog {...common} title={`New ${what} in "${visibleText(folder)}"`} label="Name" confirm="Create" />
}

/**
 * The menu of a right click. It makes its items while it is shown and not in the moment of the
 * click, because the click selects the row first, and "Copy" must mean the new selection.
 */
function RowMenu({
  row,
  at,
  pane: { place, connection, list, chosen, view, search, searchAgain, sizes },
  targetName,
  canBring,
  isFixed,
  canRename,
  isOne,
  canAdd,
  onOpen,
  onCopy,
  onMove,
  onRename,
  onDelete,
  onShare,
  onVersions,
  onDuplicate,
  onLook,
  onOpenFile,
  onNew,
  onChoose,
  onSelectAll,
  clip,
  onTake,
  onPaste,
  onForms,
  onGoToFolder,
  locks,
  onConnection,
  onBuild,
  onClose,
}: {
  row: Row | null
  at: Point
  pane: PaneState
  targetName: string
  /** Whether something can go to the other pane. */
  canBring: boolean
  /** Whether nothing can be changed here. */
  isFixed: boolean
  canRename: boolean
  isOne: boolean
  canAdd: boolean
  onOpen: (row: Row) => void
  onCopy: () => void
  onMove: () => void
  onRename: () => void
  onDelete: () => void
  onShare: () => void
  onVersions: () => void
  onDuplicate: () => void
  onLook: (what: What) => void
  onOpenFile: (isReadOnly: boolean) => void
  onNew: (what: 'folder' | 'file') => void
  /** Uploads files, or a folder. */
  onChoose: (areFolders: boolean) => void
  onSelectAll: () => void
  clip: Clip | null
  onTake: (operation: Clip['operation']) => void
  onPaste: () => void
  /** Asks in which form the list is copied. */
  onForms: () => void
  /** Leads from a hit to the folder that it is in. */
  onGoToFolder: (row: Row) => void
  /** The encrypted folders in this one, by their path here. */
  locks: ReadonlyMap<string, Connection>
  onConnection: (connection: Connection) => void
  /** Asks for what a connection on this folder needs. */
  onBuild: (building: Building) => void
  onClose: () => void
}) {
  // The folder that is meant: that of the row, or beside all rows the one that is open.
  const isFolder = row?.entry.kind === 'folder' && row.problem === null && chosen.length === 1
  const here = place && (row ? (isFolder && !isTrashFolder(row.entry) ? { ...place, path: row.entry.path } : null) : view.folder && !search ? place : null)
  const lock = row ? locks.get(row.entry.path) : undefined
  // A look can read twenty folders. For the order of a menu, nobody has to pay for that.
  const isEncrypted = useIsEncrypted(lock || connection?.counts ? null : here)
  const nothing = !row || chosen.length === 0
  const target = visibleText(targetName)
  const share: MenuItem = { label: 'Share…', icon: 'link', disabled: !isOne, onSelect: onShare }
  // On every connection, because filebridge itself can have replaced a file on each.
  const versions: MenuItem = { label: 'Old versions…', disabled: !isOne, onSelect: onVersions }
  const items: MenuItem[] = [
    { label: `Copy to ${target}`, icon: 'copy', shortcut: 'Ctrl+Enter', disabled: nothing || !canBring, onSelect: onCopy },
    { label: `Move to ${target}`, icon: 'moveTo', disabled: nothing || !canBring || isFixed, onSelect: onMove },
    'separator',
    { label: 'Cut', icon: 'cut', shortcut: 'Ctrl+X', disabled: nothing || isFixed, onSelect: () => onTake('move') },
    { label: 'Copy', shortcut: 'Ctrl+C', disabled: nothing, onSelect: () => onTake('copy') },
    { label: clip ? `Paste ${whatText(clip.picked.rows)}` : 'Paste', shortcut: 'Ctrl+V', disabled: !clip || !canAdd, onSelect: onPaste },
    'separator',
    { label: 'Rename', icon: 'edit', shortcut: 'F2', disabled: nothing || !canRename, onSelect: onRename },
    { label: 'Duplicate', shortcut: 'Ctrl+D', disabled: nothing || isFixed, onSelect: onDuplicate },
    { label: 'Delete', icon: 'trash', shortcut: 'Del', disabled: nothing || isFixed, onSelect: onDelete },
    'separator',
    { label: 'Preview', icon: 'eye', shortcut: 'F3', disabled: nothing, onSelect: () => onLook('preview') },
    { label: 'Details', icon: 'info', shortcut: 'Alt+Enter', disabled: nothing, onSelect: () => onLook('details') },
    ...(row?.entry.kind === 'file'
      ? ([
          { label: 'Edit', icon: 'edit', shortcut: 'F4', disabled: !isOne || isFixed, onSelect: () => onOpenFile(false) },
          { label: 'Open to read', disabled: !isOne, onSelect: () => onOpenFile(true) },
        ] as const)
      : []),
    ...(row?.entry.kind === 'file' && !isFixed ? ([...(connection?.can.includes('links') ? [share] : []), versions] as const) : []),
    'separator',
    { label: 'New folder', icon: 'newFolder', shortcut: 'F7', disabled: !canAdd, onSelect: () => onNew('folder') },
    { label: 'New file', icon: 'newFile', shortcut: 'Shift+F7', disabled: !canAdd, onSelect: () => onNew('file') },
    { label: 'Upload files…', icon: 'upload', disabled: !canAdd, onSelect: () => onChoose(false) },
    { label: 'Upload a folder…', disabled: !canAdd, onSelect: () => onChoose(true) },
    'separator',
    { label: 'Copy the list as…', disabled: list.rows.length === 0, onSelect: onForms },
    { label: 'Select all', shortcut: 'Ctrl+A', disabled: list.rows.length === 0, onSelect: onSelectAll },
    { label: 'Reload', icon: 'refresh', disabled: !place, onSelect: search ? searchAgain : view.reload },
  ]
  if (here && !isFixed) {
    const make: MenuItem = { label: 'New encrypted folder…', icon: 'lock', onSelect: () => onBuild({ what: 'new', at: here }) }
    const open: MenuItem = { label: 'Open as encrypted folder…', icon: 'key', onSelect: () => onBuild({ what: 'open', at: here }) }
    const add: MenuItem = { label: 'Add as a connection…', icon: 'server', onSelect: () => onBuild({ what: 'add', at: here }) }
    // Nothing new belongs beside what is encrypted, and it would not be.
    items.push('separator', ...(lock ? [open] : isEncrypted ? [open, make] : [make, open]), add)
  }
  const folders = chosen.filter(({ entry, problem }) => entry.kind === 'folder' && problem === null).map(({ entry }) => entry.path)
  const open = folders.filter((path) => sizes.all.get(path)?.end === null)
  if (place && row && open.length > 0) {
    items.unshift({ label: 'Stop working out the size', icon: 'stop', onSelect: () => sizes.stop(open) })
  } else if (place && row && folders.length > 0) {
    const what = folders.length === 1 ? 'Work out the size' : `Work out the sizes of ${plural(folders.length, 'folder')}`
    items.unshift({ label: what, onSelect: () => sizes.count(folders.map((path) => ({ ...place, path }))) })
  }
  if (row && search) items.unshift({ label: 'Go to its folder', icon: 'right', onSelect: () => onGoToFolder(row) })
  if (row?.entry.kind === 'folder' && row.problem !== 'bytes') {
    items.unshift({ label: 'Open', icon: 'folder', shortcut: 'Enter', onSelect: () => onOpen(row) })
    if (lock) items.unshift({ label: `Open “${visibleText(lock.label)}”`, icon: 'lock', onSelect: () => onConnection(lock) })
  }
  return <Menu label="Files" items={items} at={at} onClose={onClose} />
}

/**
 * Whether a folder looks encrypted, as soon as the engine has looked at it. It stays false if the user has done something meanwhile: the items
 * whose order depends on it must not change places below the pointer, and also not under a hand that is on its way to them.
 */
function useIsEncrypted(at: Location | null): boolean {
  const { client } = useEngine()
  const [isEncrypted, setIsEncrypted] = useState(false)
  const { connection, path } = at ?? {}
  useEffect(() => {
    if (connection === undefined || path === undefined) return
    const request = new AbortController()
    let isMoving = false
    const move = () => (isMoving = true)
    // A tap has no move before it.
    for (const sign of ['pointermove', 'pointerdown', 'keydown']) document.addEventListener(sign, move, { capture: true, signal: request.signal })
    const look = async () => {
      // Whoever chooses one of them sees the error there.
      const found = await client.look({ connection, path }, request.signal).catch(() => null)
      const isThere = document.activeElement?.textContent.includes('encrypted folder…') ?? false
      if (found?.state === 'encrypted' && !request.signal.aborted && !isThere && !isMoving) setIsEncrypted(true)
    }
    void look()
    return () => request.abort()
  }, [client, connection, path])
  return isEncrypted
}

function ConnectionPicker({ pane: { place, connection, server, go } }: { pane: PaneState }) {
  const { data } = useConnections()
  const [at, setAt] = useState<HTMLElement | null>(null)
  const places = (data ?? []).filter((each) => !isOnlyAWay(each))
  const items: MenuItem[] = [
    ...places.map((each) => ({
      label: visibleText(each.label),
      checked: each.id === place?.connection,
      onSelect: () => go(startOf(each)),
    })),
    ...(places.length > 0 ? (['separator'] as const) : []),
    { label: 'Add a connection…', icon: 'plus', onSelect: () => navigate('connections', { add: '' }) },
  ]
  return (
    <>
      <Button
        icon={connection?.type === 'local' ? 'computer' : connection && isVault(connection) && !connection.vault?.locked ? 'unlock' : connection && encrypts(connection) ? 'lock' : 'server'}
        aria-haspopup="menu"
        aria-expanded={at !== null}
        className={styles['picker']}
        onClick={(event) => setAt(at ? null : event.currentTarget)}
        onKeyDown={(event) => {
          if (event.key !== 'ArrowDown') return
          event.preventDefault()
          setAt(event.currentTarget)
        }}
      >
        <span className="visually-hidden">Connection: </span>
        <Name>{place ? server : 'Choose'}</Name>
        <Icon name="chevronDown" />
      </Button>
      {at && <Menu label="Connections" items={items} at={at} onClose={() => setAt(null)} />}
    </>
  )
}

/** The browser draws the list anew for every hit, and nobody has to know which row it has kept in its place. */
const keepRows = () => {}

function FolderSize({ size, path }: { size: Followed; path: string }) {
  const { text, tip, tone } = sizeText(size, path)
  return (
    <span className={cx(styles['size'], tone === 'counting' && styles['time'])} data-tip={tip}>
      {tone === 'unsure' && <Icon name="warning" className={styles['warn']} />}
      {text}
      <span className="visually-hidden">. {tip}</span>
    </span>
  )
}

/** How much there is, how much of it is selected, and what is not shown. */
function Summary({ pane: { view, search, list, chosen } }: { pane: PaneState }) {
  const { folder, partial } = view
  if (search) {
    const total = list.rows.length
    const text = `${plural(total, 'entry', 'entries')}${search.hidden ? '' : ' · without hidden ones'}`
    return (
      <span className={styles['summary']}>
        <span>{chosen.length > 0 ? selectionText(chosen, total) : text}</span>
      </span>
    )
  }
  if (!folder) return <span className={styles['summary']} />
  const total = list.rows.length + list.filtered
  const parts = [
    chosen.length > 0
      ? selectionText(chosen, total)
      : list.filtered > 0
        ? `${formatCount(list.rows.length)} of ${plural(total, 'entry', 'entries')}`
        : plural(total, 'entry', 'entries'),
    list.hidden > 0 && `${formatCount(list.hidden)} hidden`,
  ]
  return (
    <span className={styles['summary']}>
      {partial && <Spinner />}
      <span>
        {/* Before the last page is there, the numbers are not those of the folder. */}
        {partial && 'Reading… '}
        {parts.filter(Boolean).join(' · ')}
        {partial && ' so far'}
      </span>
    </span>
  )
}

function selectionText(rows: readonly Row[], total: number): string {
  const files = rows.filter(({ entry }) => entry.kind === 'file')
  const inside = rows.filter(({ entry }) => entry.kind === 'folder').map(({ size }) => (size?.end === null ? undefined : size))
  const folders = inside.length
  const others = rows.length - files.length - folders
  // Only if the user wanted to know it, somebody has counted what is in the folders.
  const isCounted = folders > 0 && inside.every((size) => size?.walk)
  const sizes = (isCounted ? withoutNested(rows) : files).flatMap(({ entry, size }) =>
    entry.kind === 'file' ? [entry.size] : entry.kind === 'folder' ? [size?.walk?.bytes ?? null] : [],
  )
  const bytes = sizes.reduce<number>((sum, size) => sum + (size ?? 0), 0)
  const unknown = sizes.includes(null) || (isCounted && inside.some((size) => size && whyNotAll(size).length > 0))
  const what = [
    folders > 0 && plural(folders, 'folder'),
    files.length > 0 && plural(files.length, 'file'),
    others > 0 && plural(others, 'link or special file', 'links or special files'),
  ]
  const size = sizes.length > 0 && `${unknown ? 'at least ' : ''}${formatBytes(bytes)}${folders > 0 && !isCounted ? ' without the folders' : ''}`
  const whole = rows.length < total ? ` of ${plural(total, 'entry', 'entries')}` : ''
  return `${what.filter(Boolean).join(' and ')}${whole} selected${size ? `, ${size}` : ''}`
}
