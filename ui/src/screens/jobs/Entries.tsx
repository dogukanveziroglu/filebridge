import { createContext, use, useEffect, useId, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { IconButton } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Menu, type MenuItem, type Point } from '../../components/Menu'
import { Name } from '../../components/Name'
import { EmptyState, Loading } from '../../components/States'
import { toastError } from '../../components/Toast'
import { type Column, VirtualList } from '../../components/VirtualList'
import { isAbort, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Run, RunChoice, RunEntry, Side } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { formatBytes, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { EntryDialog } from './EntryDialog'
import { chooseIn, EntryList, hasBox, isEntryRow, isFolderRow, isStopped, isTicked, outOf, type Row, treeOf, type Which, withChoice, withoutTick } from './rows'
import styles from './Jobs.module.css'
import { choiceText, type Found, kindText, lastName, type Names, sideText, stepText } from './words'

interface Shared {
  names: Names
  /** Null where nobody can choose any more. */
  tick: ((row: Row, isOn: boolean) => void) | null
  more: () => void
  menu: (entry: RunEntry, at: Point) => void
}
// The cells need what changes all the time, and the columns do not.
const SharedContext = createContext<Shared | null>(null)

function useShared(): Shared {
  const shared = use(SharedContext)
  if (!shared) throw new Error('the cells of a plan need their list')
  return shared
}

const keyOf = (row: Row) => row.id
const textOf = (row: Row) => (isEntryRow(row) ? lastName(row.entry.path) : isFolderRow(row) ? row.name : '')
const none: ReadonlySet<string> = new Set()

/** A report is about what was there before the run, and that is not so any more. */
const columns = (names: Names, isPast: boolean): readonly Column<Row>[] => [
  { id: 'name', title: 'Name', width: 'minmax(150px, 1.4fr)', render: (row) => <NameCell row={row} /> },
  { id: 'a', title: isPast ? `${names.a} had` : `In ${names.a}`, width: 'minmax(150px, 0.8fr)', from: 760, render: (row) => isEntryRow(row) && <SideCell entry={row.entry} side="a" /> },
  { id: 'b', title: isPast ? `${names.b} had` : `In ${names.b}`, width: 'minmax(150px, 0.8fr)', from: 760, render: (row) => isEntryRow(row) && <SideCell entry={row.entry} side="b" /> },
  { id: 'size', title: 'Size', width: '78px', align: 'end', from: 420, render: (row) => isEntryRow(row) && formatBytes(sizeOf(row.entry)) },
  { id: 'what', title: isPast ? 'What has happened' : 'What happens', width: 'minmax(120px, 1.2fr)', render: (row) => isEntryRow(row) && <WhatCell entry={row.entry} /> },
]

const sizeOf = ({ kind, files, bytes, a, b }: RunEntry): number | null => (kind === 'folder' ? (files > 0 ? bytes : null) : ((a ?? b)?.size ?? null))

function NameCell({ row }: { row: Row }) {
  const { tick, more, names } = useShared()
  const pad = { paddingLeft: `${'depth' in row ? Math.min(row.depth, 6) * 16 : 0}px` }
  if (isFolderRow(row)) {
    return (
      <span className={styles['name']} style={pad}>
        {tick && row.boxes > 0 && <Box label={`Everything in ${visibleText(row.folder)}`} isOn={row.ticks > 0} isMixed={row.ticks > 0 && row.ticks < row.boxes} onChange={(isOn) => tick(row, isOn)} />}
        <Icon name="folder" />
        <strong>
          <Name>{row.name}</Name>
        </strong>
      </span>
    )
  }
  if (!isEntryRow(row)) return <More load={more} />
  const { entry } = row
  const name = lastName(entry.path) || names.a
  return (
    <span className={styles['name']} style={pad}>
      {tick && hasBox(entry) && <Box label={visibleText(name)} isOn={isTicked(entry)} disabled={isStopped(entry)} onChange={(isOn) => tick(row, isOn)} />}
      <Icon name={entry.kind} className={cx(entry.kind !== 'folder' && styles['muted'])} />
      <Name>{name}</Name>
      {entry.kind === 'folder' && <span className="visually-hidden">, folder</span>}
      {entry.files > 0 && <span className={styles['muted']}>{plural(entry.files, 'file')}</span>}
      {entry.along > 0 && <span className={styles['muted']}>and {plural(entry.along, 'file')} that computers make by themselves</span>}
    </span>
  )
}

/** A box in a row. The keys of the list do the same with the space bar, so it is not one more stop for the Tab key. */
function Box({ label, isOn, isMixed = false, disabled = false, onChange }: { label: string; isOn: boolean; isMixed?: boolean; disabled?: boolean; onChange: (isOn: boolean) => void }) {
  const box = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (box.current) box.current.indeterminate = isMixed
  }, [isMixed])
  return (
    <input
      ref={box}
      type="checkbox"
      aria-label={label}
      tabIndex={-1}
      className={styles['box']}
      checked={isOn}
      disabled={disabled}
      // The row would be selected by the click, and dragged by a move.
      onMouseDown={(event) => event.stopPropagation()}
      onClick={(event) => event.stopPropagation()}
      onDoubleClick={(event) => event.stopPropagation()}
      onChange={(event) => onChange(event.target.checked)}
    />
  )
}

function More({ load }: { load: () => void }) {
  useEffect(() => load(), [load])
  return <span className={styles['muted']}>Reading more…</span>
}

function SideCell({ entry, side }: { entry: RunEntry; side: Side }) {
  // A renamed file is still at its old place there.
  if (side === 'b' && entry.from !== '') return <Quiet>{entry.from}</Quiet>
  return <Quiet>{sideText(entry[side])}</Quiet>
}

function Quiet({ children }: { children: string }) {
  return (
    <span className={styles['muted']}>
      <Name>{children}</Name>
    </span>
  )
}

function WhatCell({ entry }: { entry: RunEntry }) {
  const { names, menu } = useShared()
  const text = entry.group === 'kind' && entry.state === 'open' && isTicked(entry) ? kindText(entry, names) : isStopped(entry) && entry.state === 'open' ? 'Stays, because something around it or in it stays' : stepText(entry, names)
  return (
    <>
      {entry.state === 'failed' && (
        <span className={styles['danger']}>
          <Icon name="error" />
        </span>
      )}
      <span className={cx(styles['what'], !isTicked(entry) && entry.state !== 'failed' && styles['muted'])}>
        <Name>{text}</Name>
      </span>
      {/* The menu key and Enter do the same for the current row. */}
      <IconButton
        icon="more"
        label={`More about ${visibleText(lastName(entry.path))}`}
        tabIndex={-1}
        className={cx(styles['dots'])}
        onClick={(event) => {
          event.stopPropagation()
          const { left, bottom } = event.currentTarget.getBoundingClientRect()
          menu(entry, { x: left, y: bottom })
        }}
      />
    </>
  )
}

/**
 * The rows of a run in one group or in one state, as a tree with a box for each. Only the pages that somebody has come to are read. With
 * `canChoose`, a tick says what will be done. Give it another `key` for another list.
 */
export function Entries({ run, which, names, label, canChoose = false, onFound, onPutBack }: {
  run: Run
  which: Which
  names: Names
  label: string
  canChoose?: boolean
  onFound?: (found: Found) => void
  /** Brings something back out of the trash that this row has put there. */
  onPutBack?: ((entry: RunEntry) => void) | undefined
}) {
  const engine = useEngine()
  const [list] = useState(() => new EntryList(engine.client, run.id, which))
  const view = useSyncExternalStore(list.subscribe, list.getView)
  const [selected, setSelected] = useState(none)
  /** What was chosen a moment ago and is not in the list yet. `at` is when the engine has answered the last of it. */
  const [news, setNews] = useState<{ choices: ReadonlyMap<string, RunChoice>; at: number }>({ choices: new Map(), at: Number.POSITIVE_INFINITY })
  const [menu, setMenu] = useState<{ entry: RunEntry; at: Point } | null>(null)
  const [shown, setShown] = useState<RunEntry | null>(null)
  const about = useId()

  // The run is the sign that its rows can have changed. This effect is before the next one, so that the first reading is only one.
  const sign = `${run.state} ${run.seen} ${run.steps.done} ${run.steps.failed} ${run.look.folders} ${run.look.equal}`
  // oxlint-disable-next-line react/exhaustive-effect-dependencies
  useEffect(() => list.touch(), [list, sign])
  useEffect(() => list.open(), [list])

  const { items, more, pages, error } = view
  useEffect(() => {
    if (items) onFound?.({ count: items.length, more })
  }, [items, more, onFound])
  if (news.choices.size > 0 && view.since > news.at) setNews({ choices: new Map(), at: Number.POSITIVE_INFINITY })

  const rows = useMemo((): readonly Row[] => {
    const tree: Row[] = treeOf((items ?? []).map((entry) => withChoice(entry, news.choices.get(entry.id))))
    // Its id changes with every page, so that the End key reads one page and not all of them.
    if (more) tree.push({ id: `more ${pages}`, more: true })
    return tree
  }, [items, more, pages, news])

  /** Shows some choices at once, and lets `ask` tell the engine. */
  const say = async (choices: readonly (readonly [id: string, choice: RunChoice])[], ask: () => Promise<unknown>) => {
    setNews((before) => ({ choices: new Map([...before.choices, ...choices]), at: Number.POSITIVE_INFINITY }))
    try {
      await ask()
      setNews((before) => ({ ...before, at: performance.now() }))
    } catch (err) {
      setNews({ choices: new Map(), at: Number.POSITIVE_INFINITY })
      if (isAbort(err)) return
      const failure = toEngineError(err)
      toastError(failure)
      if (failure.code === 'changed' || failure.code === 'not_found') engine.refresh()
    }
    list.touch()
  }
  const choose = (entries: readonly RunEntry[], choice: RunChoice) => {
    const ids = entries.filter((entry) => entry.choices.includes(choice)).map(({ id }) => id)
    if (ids.length > 0) void say(ids.map((id) => [id, choice] as const), () => engine.choose(run.id, { ids, choice }))
  }
  /** Of some rows with a box, those that stay anyway get another choice without their tick than the others. */
  const tickRows = (entries: readonly RunEntry[], isOn: boolean) => {
    for (const choice of isOn ? (['do'] as const) : (['leave', 'nothing'] as const)) choose(entries.filter((entry) => isOn || outOf(entry) === choice), choice)
  }
  const tick = (row: Row, isOn: boolean) => {
    if (isEntryRow(row)) tickRows([row.entry], isOn)
    else if (isFolderRow(row)) {
      const { group } = which
      const inside = (items ?? []).filter((entry) => entry.path.startsWith(`${row.folder}/`) && hasBox(entry))
      // Also for what is in the folder and was not read yet.
      if (group) void say(inside.map((entry) => [entry.id, isOn ? 'do' : outOf(entry)] as const), () => chooseIn(engine, run.id, group, row.folder, isOn ? ['do'] : withoutTick(group)))
    }
  }

  const shared = { names, tick: canChoose ? tick : null, more: list.loadMore, menu: (entry: RunEntry, at: Point) => setMenu({ entry, at }) }
  const isPast = run.state === 'ended' || which.state === 'done'
  const shownColumns = useMemo(() => columns({ a: names.a, b: names.b }, isPast), [names.a, names.b, isPast])
  if (items === null) {
    if (error) return <ErrorPanel title="These rows could not be read" error={error} onRetry={list.retry} />
    return <Loading>Reading the rows…</Loading>
  }
  const chosen = rows.filter((row) => selected.has(row.id))
  /** One key for all that is selected: if one of them has no tick, all get one. */
  const tickAll = () => {
    const boxes = chosen.filter(isEntryRow).map(({ entry }) => entry).filter((entry) => hasBox(entry) && !isStopped(entry))
    const [only] = chosen
    if (chosen.length === 1 && only && isFolderRow(only)) {
      tick(only, only.ticks < only.boxes)
      return
    }
    tickRows(boxes, !boxes.every(isTicked))
  }
  const itemsFor = (entry: RunEntry): MenuItem[] => {
    const isOut = canChoose && entry.choice !== 'nothing' && !isTicked(entry)
    const others = canChoose ? entry.choices.filter((choice) => choice !== entry.choice) : []
    return [
      ...others.map((choice) => ({
        label: choiceText(choice, entry.group, names, { bytes: 2 * entry.bytes, isOut: isOut && entry.choices[0] === 'do' }),
        onSelect: () => choose([entry], choice),
      })),
      ...(onPutBack && entry.trash !== '' ? [{ label: 'Put back', icon: 'putBack' as const, onSelect: () => onPutBack(entry) }] : []),
      ...(others.length > 0 || (onPutBack && entry.trash !== '') ? ['separator' as const] : []),
      { label: 'Details', icon: 'info', shortcut: 'Enter', onSelect: () => setShown(entry) },
    ]
  }
  // What the list knows about it goes on while the dialog is open.
  const open = shown && (items.find(({ id }) => id === shown.id) ?? shown)
  return (
    <SharedContext value={shared}>
      {error && <ErrorPanel title="This list could not be read again and may be old" error={error} onRetry={list.retry} />}
      <div className={styles['entries']} style={{ height: `min(60vh, calc(${rows.length + 1} * var(--row) + 2px))` }}>
        <VirtualList
          label={label}
          items={rows}
          columns={shownColumns}
          keyOf={keyOf}
          textOf={textOf}
          selected={selected}
          onSelect={setSelected}
          onOpen={(row) => {
            if (isEntryRow(row)) setShown(row.entry)
          }}
          onMenu={(row, at) => {
            if (row && isEntryRow(row)) setMenu({ entry: row.entry, at })
          }}
          onKeyDown={(event) => {
            if (!canChoose || event.key !== ' ' || event.ctrlKey || event.metaKey || chosen.length === 0) return
            event.preventDefault()
            tickAll()
          }}
          empty={<EmptyState title={run.state === 'ended' ? 'Nothing' : 'Nothing yet'} />}
        />
      </div>
      {canChoose && (
        <p id={about} className="visually-hidden">
          The space bar takes the tick of the selected rows away or gives it back.
        </p>
      )}
      {menu && <Menu label={visibleText(lastName(menu.entry.path))} items={itemsFor(menu.entry)} at={menu.at} onClose={() => setMenu(null)} />}
      {open && <EntryDialog entry={open} names={names} onClose={() => setShown(null)} />}
    </SharedContext>
  )
}
