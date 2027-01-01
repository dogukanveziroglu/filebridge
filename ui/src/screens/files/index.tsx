import { type KeyboardEvent, useEffect, useEffectEvent, useId, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { navigate, useQuery } from '../../app/router'
import { Button } from '../../components/Button'
import { MenuButton } from '../../components/Menu'
import { SplitPane } from '../../components/SplitPane'
import { panelProps, TabList } from '../../components/Tabs'
import { toast } from '../../components/Toast'
import { useConnections, useEngine, useEngineState } from '../../engine/hooks'
import { canBeRenamed, vaultAt } from '../../engine/lens'
import type { Connection, Entry, Location } from '../../engine/types'
import { cx } from '../../lib/cx'
import { useKeptFocus } from '../../lib/focus'
import { formatCount } from '../../lib/format'
import { useMediaQuery } from '../../lib/media'
import { isWithin } from '../../lib/paths'
import { visibleText } from '../../lib/text'
import { CompareDialog, type Compared, comparedIn } from '../jobs/CompareDialog'
import { readsOnly } from '../encrypted/words'
import { useClipboard } from './clipboard'
import { type Drag, fromOutside, useOutside } from './drag'
import { EditLines } from './EditLines'
import styles from './Files.module.css'
import { Lines } from './Lines'
import { hasMoved, useMoved } from './moved'
import { MoveQuestion } from './MoveQuestion'
import { focusList, listOf, Pane } from './Pane'
import { nameOf, paneNames, parentOf, pathIn, placeAt, placeText, readPlace, samePlace, type Side, sides, startOf } from './place'
import type { Picked, Task } from './requests'
import { keyFor, toRows, visibleRows } from './rows'
import { load, type Rule, safeRule, save } from './saved'
import { useLook } from './useLook'
import { useOpenFile } from './useOpenFile'
import { type PaneState, usePane } from './usePane'
import { useTasks } from './useTasks'
import { useUploads } from './useUploads'

/** Why nothing can be copied or moved. */
const noTarget = 'The other pane has no folder that could be read. Open one there first'

/** Why nothing can go to a place, whatever is in the way there. */
function noWayTo(target: Location | null, all: readonly Connection[] | null): string | undefined {
  const vault = target && all ? vaultAt(target, all) : undefined
  return vault && readsOnly(vault)
}

const other = (side: Side): Side => (side === 'left' ? 'right' : 'left')
/** Why nothing can be pasted among hits. */
const notHere = 'this pane shows what a search has found, from many folders. Go back to the folder first'
/** The pane whose list the keys go to. */
const focused = () => sides.find((side) => listOf(side) === document.activeElement)

interface RuleText {
  /** On the button: "If a name exists: keep both". */
  short: string
  /** In the menu. */
  long: string
  /** What the buttons for copying have to say, because nobody can take it back with one key. */
  note?: string
}
const rules: Record<Rule, RuleText> = {
  keep_both: { short: 'keep both', long: 'Keep both: the new one becomes "name (2)"' },
  skip: { short: 'skip it', long: 'Skip it: what is there stays, and the new one is left out' },
  replace: {
    short: 'replace it (only with "Copy to")',
    long: 'Replace it: the old one goes to the trash',
    note: 'Replaces files that have the same name. The old ones go to the trash.',
  },
  update: {
    short: 'replace it if newer (only with "Copy to")',
    long: 'Replace it only if the new one is newer, or has another size at the same time: the old one goes to the trash',
    note: 'Replaces files of the same name that are older, or have the same time and another size. They go to the trash.',
  },
}
const ruleNames: readonly Rule[] = ['keep_both', 'skip', 'replace', 'update']

/**
 * The choice to replace files holds only in the folders that were open when somebody made it. If something was selected
 * then, that is only the one on the other side. Otherwise nobody can tell yet which one is meant, so it holds in both until the first copy.
 */
interface Replacing {
  rule: Rule
  /** By the panes that show them. */
  into: Partial<Record<Side, Location | null>>
}

/**
 * Two folders side by side, and everything that one can do with what is in them. The address has
 * both places:
 * "/files?left=local:home/user&right=c_abc:photos". A link with only one of them leaves the
 * other pane where it is.
 */
export function FilesScreen() {
  const [begin] = useState(load)
  const left = usePane('left', begin.left)
  const right = usePane('right', begin.right)
  const panes = { left, right }
  const names = paneNames(panes)
  const [active, setActive] = useState(begin.active)
  /** For everything that `replacing` is not about. */
  const [onConflict, setOnConflict] = useState(begin.onConflict)
  // It ends with the page, and is only for the buttons and keys that say "Copy to".
  const [replacing, setReplacing] = useState<Replacing | null>(null)
  const { into = {} } = replacing ?? {}
  const leaves = (side: Side) => setReplacing((now) => now && { ...now, into: { ...now.into, [side]: null } })
  useMoved([into.left?.connection], () => leaves('left'))
  useMoved([into.right?.connection], () => leaves('right'))
  const isInto = (side: Side) => side in into && samePlace(into[side] ?? null, panes[side].place)
  const ruleFrom = (side: Side): Rule => (replacing && isInto(other(side)) ? replacing.rule : onConflict)
  // Whoever looks at the target makes that pane the active one, and the next copy still comes from the other one.
  const source = [active, other(active)].find((side) => panes[side].chosen.length > 0)
  const present = ruleFrom(source ?? active)
  const choose = (rule: Rule) => {
    setOnConflict(safeRule(rule))
    const targets = sides.filter((side) => side !== source)
    const places = Object.fromEntries(targets.map((side) => [side, panes[side].place]))
    setReplacing(rule === safeRule(rule) ? null : { rule, into: places })
  }
  const { short, note } = rules[present]
  const narrow = useMediaQuery('(max-width: 719px)')
  const tabs = useId()
  const engine = useEngine()
  const drag = useRef<Drag | null>(null)
  /** The connections as they were when it has begun. */
  const before = useRef(engine.getState().connections.data)
  // A question can come late, and the panes have gone on by then.
  const latest = useRef({ left, right, active })
  useLayoutEffect(() => {
    latest.current = { left, right, active }
  })
  const tasks = useTasks((encrypted, target) => {
    const now = latest.current
    // Something can also have been dropped on a folder in the list of a pane.
    const shows = ({ place }: PaneState) => place?.connection === target.connection && isWithin(place.path, target.path)
    const [pane = now[now.active]] = [now.left, now.right].filter(shows).toSorted((a, b) => (b.place?.path.length ?? 0) - (a.place?.path.length ?? 0))
    pane.go(startOf(encrypted))
  })
  const uploads = useUploads(tasks.adopt)
  const look = useLook(panes, active, focusList)
  const files = useOpenFile()
  const { data: connections } = useConnections()
  // As at the first start, when both sides show the same and nothing says how there can be anything else.
  const isAlone = connections !== null && connections.every((each) => each.built_in)
  /** A drop with Shift, as long as nobody has said what to do with it. */
  const [dropped, setDropped] = useState<{ picked: Picked; target: Location; to: string; note: string | undefined; seen: readonly Entry[] } | null>(null)
  useMoved([dropped?.picked.from.connection, dropped?.target.connection], () => setDropped(null))
  /** The two folders that somebody wants to compare, as long as nobody has said what for. */
  const [compared, setCompared] = useState<Compared | null>(null)
  useMoved(compared?.folders.map(({ connection }) => connection) ?? [], () => setCompared(null))
  const shownIn = (side: Side) => {
    const { place, chosen, view } = panes[side]
    const [row, ...more] = chosen
    const isFolder = row !== undefined && more.length === 0 && row.entry.kind === 'folder' && row.problem === null
    return { place, picked: place && isFolder ? { connection: place.connection, path: row.entry.path } : null, hasOthers: row !== undefined && !isFolder, entries: view.folder?.entries ?? [] }
  }
  const comparable = comparedIn(shownIn('left'), shownIn('right'))
  const isOneFolder = samePlace(left.place, right.place) && (shownIn('left').picked === null || shownIn('right').picked === null)
  const notCompared = !comparable
    ? 'Open a folder in both panes first'
    : isOneFolder || samePlace(...comparable.folders)
      ? 'Both panes show the same folder. Open the other one beside it first'
      : undefined

  const isEmpty = (side: Side) => shownIn(side).picked === null && panes[side].view.folder?.complete === true && panes[side].view.folder?.entries.length === 0

  const pickedIn = (side: Side): Picked | null => {
    const { place, chosen, growing } = panes[side]
    return place && { from: place, rows: chosen, partial: growing }
  }
  /** The entries of the folder in a pane that prove to the engine that its disk is there. */
  const seenIn = (side: Side): readonly Entry[] => {
    const { connection, view, leaving } = panes[side]
    // In an object store no disk can be missing, and the engine sees by itself whether the folder is still there.
    return connection?.counts ? [] : (view.folder?.entries.filter(({ path }) => !leaving.has(path)) ?? [])
  }

  const start = async (picked: Picked, task: Task) => {
    const { rows } = await tasks.run(picked, task)
    // What is on its way is not selected any more, so that the same key does not take it twice.
    for (const pane of [left, right]) pane.deselect(picked.from, rows)
  }

  const clipboard = useClipboard(focused, pickedIn, async ({ operation, picked }, side) => {
    const { place: target, view, search } = panes[side]
    if (!target || !view.folder || search) {
      const why = search ? notHere : 'this folder has not been read'
      toast({ text: `Nothing was pasted, because ${why}.`, tone: 'danger' })
      return { isWhole: false, rows: [] }
    }
    return tasks.run(picked, operation === 'copy' ? { operation, target, onConflict } : { operation, target, onConflict, seen: seenIn(side) })
  }, (sources, side) => {
    const { place: target, search } = panes[side]
    if (target && !search) uploads.giveTo(target, true)(sources)
    else toast({ text: `Nothing was pasted, because ${notHere}.`, tone: 'danger' })
  })

  // No transfer tells the panes about an old version that has come to this computer. They can have gone on since it began. Without a name,
  // it can be in every folder.
  const [saved, setSaved] = useState<{ file: string | null } | null>(null)
  const showSaved = useEffectEvent((file: string | null) => {
    for (const { connection, place, view } of [left, right]) if (connection?.built_in && (file === null || place?.path === parentOf(file.slice(1)))) view.reload()
  })
  useEffect(() => {
    if (saved) showSaved(saved.file)
  }, [saved])

  // A drag that has ended somewhere else has only looked into the folders that it has opened.
  const [ended, setEnded] = useState<Drag | null>(null)
  const endDrag = () => {
    // The panes are drawn once more before one of them goes back.
    if (drag.current) setEnded(drag.current)
    drag.current = null
  }
  const beginDrag = (next: Drag) => {
    drag.current = next
    before.current = engine.getState().connections.data
  }
  /** What is being dragged. Its rows are none of the server to which the connection leads since then. */
  const dragged = () => {
    if (drag.current && hasMoved(drag.current.from.connection, before.current, engine.getState().connections.data ?? [])) endDrag()
    return drag.current
  }
  useOutside(
    () => {
      if (drag.current?.type !== 'Files') drag.current = fromOutside()
    },
    () => {
      if (drag.current?.type === 'Files') endDrag()
    },
  )
  const goBack = useEffectEvent(({ opened }: Drag) => {
    if (opened.size === 0) return
    const [toLeft, toRight] = sides.map((side) => {
      const trail = opened.get(side)
      // The list begins at the folder that was opened, and not at its top.
      if (trail) panes[side].settle({ ...trail, from: panes[side].place })
      const place = trail ? placeAt(trail) : panes[side].place
      return place && placeText(place)
    })
    // Another screen can hide this one, and then this runs once more when it is back.
    opened.clear()
    navigate('files', { left: toLeft, right: toRight }, { replace: true })
  })
  useEffect(() => {
    if (ended) goBack(ended)
  }, [ended])

  // A line goes away with its buttons, for example when one of them has put something back.
  const bottom = useRef<HTMLDivElement>(null)
  useKeptFocus(bottom, () => listOf(active))

  useEffect(() => save({ left: left.saved, right: right.saved, active, onConflict }))
  useShown(left.place, right.place, active, setActive, begin.isNew)
  // A pane has gone on to another folder. By the next copy, nobody may think of the choice any more.
  const isLeft = sides.some((side) => side in into && !isInto(side))
  const endChoice = useEffectEvent(() => {
    const [rest] = sides.filter(isInto)
    setReplacing(replacing && rest ? { ...replacing, into: { [rest]: into[rest] } } : null)
    toast({
      text: rest
        ? `From here on, files are replaced only in "${visibleText(names[rest])}".`
        : 'The choice to replace files was for another folder. From here on, both are kept.',
    })
  })
  useEffect(() => {
    // Nothing is replaced from the first moment on. This only makes it stay so, also when the pane comes back.
    // oxlint-disable-next-line react/set-state-in-effect
    if (isLeft) endChoice()
  }, [isLeft])
  // A link to one pane is meant to be seen, also where only one of them has room, and the folder and not what a search has found in it.
  useCompleteAddress(left.place, right.place, (side, named) => {
    setActive(side)
    for (const each of named) if (panes[each].search) panes[each].closeSearch()
  })
  // The keys work from the start, and also when the browser went back to another folder, whose
  // new list has taken the place of the one with the focus. The link that leads to this screen
  // has done its work.
  const takeFocus = useEffectEvent(() => {
    const now = document.activeElement
    if (now === document.body || now?.matches('nav a[aria-current="page"]')) focusList(active)
  })
  // oxlint-disable-next-line react/exhaustive-effect-dependencies
  useEffect(() => takeFocus(), [left.place, right.place])

  const serverOf = ({ connection }: Location) => sides.map((side) => panes[side]).find(({ place }) => place?.connection === connection)?.server ?? connection
  /** What the user has to know before a move, if it copies. */
  const moveNote = ({ from, rows: [first] }: Picked, target: Location) => {
    // The hits of a search are all below its folder, and that can show several servers side by side.
    const canRename = canBeRenamed({ ...from, path: first?.entry.path ?? from.path }, target, connections ?? [])
    if (canRename && from.connection === target.connection) return undefined
    const [trash, until] = [`the trash of "${visibleText(serverOf(from))}"`, 'They take up space there until you delete them for good.']
    // Two connections can lead to the same files. Then the server can do it itself, and only the engine knows whether it does.
    return canRename ? `If the files have to be copied, the originals go to ${trash}. ${until}` : `The originals go to ${trash}. ${until}`
  }

  const paneOf = (side: Side) => {
    const pane = panes[side]
    const across = panes[other(side)]
    const picked = pickedIn(side)
    const rule = ruleFrom(side)
    const isSame = samePlace(pane.place, across.place)
    const copyNote = isSame ? undefined : rules[rule].note
    const { clip } = clipboard
    /** Copies or moves what is selected into the folder of the other pane. */
    const bring = (operation: 'copy' | 'move') => {
      if (!picked || picked.rows.length === 0) return
      const target = across.view.folder && across.place
      if (!target || !across.view.folder) {
        const text = across.view.loading ? 'The folder in the other pane is still being read. Try again in a moment.' : `${noTarget}.`
        toast({ text, tone: 'danger' })
        return
      }
      if (operation === 'copy' && rule !== onConflict && !isSame) setReplacing({ rule, into: { [other(side)]: target } })
      const task: Task =
        operation === 'copy' ? { operation, target, onConflict: rule } : { operation, target, onConflict, seen: seenIn(other(side)) }
      void start(picked, task)
    }
    /** Makes something new that no transfer is needed for. */
    const add = async (kind: 'folder' | 'file', name: string) => {
      if (!pane.place) return
      const select = pane.expect()
      const path = pathIn(pane.place, name)
      try {
        const made = await tasks.make(kind, pane.place, name)
        const why = whyUnseen(made, pane)
        if (why === null) select(keyFor(made))
        else toast({ text: `The ${kind} "${visibleText(made.name)}" was made, but ${why}.`, tone: 'ok' })
      } finally {
        // Nobody else tells the panes about it, because there is no transfer. One can show that it did not exist. After
        // an error, the list can be older than what has the name.
        const places = [pane.place, { ...pane.place, path }]
        for (const each of [left, right]) if (places.some((place) => samePlace(each.place, place))) each.view.reload()
      }
    }
    return (
      <Pane
        pane={pane}
        active={active === side}
        onActive={() => setActive(side)}
        name={names[side]}
        targetName={names[other(side)]}
        moveNote={picked && across.place ? moveNote(picked, across.place) : undefined}
        isBusy={(operation) => picked !== null && tasks.isAsked(picked, { operation, target: operation === 'delete' ? null : across.place })}
        copyNote={copyNote}
        off={noWayTo(across.place, connections) ?? (across.view.folder === null && across.view.error !== null ? noTarget : undefined)}
        onCopy={() => bring('copy')}
        onMove={() => bring('move')}
        onDelete={() => {
          if (picked && picked.rows.length > 0) void start(picked, { operation: 'delete' })
        }}
        onRename={async (row, name) => {
          if (!pane.place) return
          const { place } = pane
          const select = pane.expect()
          await tasks.rename(place, row, name, () => select(keyFor({ kind: row.entry.kind, path: pathIn(place, name) })))
        }}
        onNew={add}
        onFolder={(at) => {
          for (const each of [left, right]) if (samePlace(each.place, at)) each.view.reload()
        }}
        onDuplicate={() => {
          if (picked && picked.rows.length > 0) void start(picked, { operation: 'copy', target: null })
        }}
        clip={clip}
        onTake={(operation) => picked && clipboard.take(operation, picked)}
        onPaste={() => clip && clipboard.paste(clip, side)}
        onForget={clipboard.forget}
        onOther={() => {
          // In a narrow window, the other list has to appear first.
          flushSync(() => setActive(other(side)))
          focusList(other(side))
        }}
        onLook={look.show}
        onOpenFile={(row, isReadOnly) => {
          if (pane.place) files.open(pane.place.connection, row.entry, isReadOnly)
        }}
        onSaved={(file) => setSaved({ file })}
        drag={{
          get: dragged,
          set: (next) => (next ? beginDrag(next) : endDrag()),
        }}
        dropNote={copyNote === undefined ? undefined : 'A drop keeps both'}
        onUpload={uploads.giveTo}
        onDrop={(held, target, operation, sources) => {
          held.opened.delete(side)
          pane.settle()
          if (sources) {
            uploads.giveTo(target)(sources)
            return
          }
          if (operation === 'copy') {
            void start(held, { operation, target, onConflict })
            return
          }
          const to = target.path === '' ? pane.server : nameOf(target.path)
          // Of a folder below the pointer, nobody has seen what is in it.
          const seen = samePlace(target, pane.place) ? seenIn(side) : []
          setDropped({ picked: held, target, to, note: moveNote(held, target), seen })
        }}
      />
    )
  }
  /** It works from everywhere on this screen, because the button that has deleted something can have the focus. */
  const onKeyDown = (event: KeyboardEvent) => {
    const isUndo = (event.ctrlKey || event.metaKey) && !event.shiftKey && !event.altKey && event.key.toLowerCase() === 'z'
    // In a text field, the key takes back what was typed.
    if (!isUndo || event.defaultPrevented || event.target instanceof HTMLInputElement) return
    event.preventDefault()
    // Held down, the key would bring back everything that was ever deleted here.
    if (!event.repeat) void tasks.undo()
  }

  return (
    <div role="presentation" className={styles['screen']} onKeyDown={onKeyDown}>
      <h1 tabIndex={-1} className="visually-hidden">
        Files
      </h1>
      {isAlone && (
        <div className={styles['begin']}>
          <Button variant="quiet" icon="plus" onClick={() => navigate('connections', { add: '' })}>
            Add a server or a cloud service
          </Button>
          <span>Both sides show this computer until then.</span>
        </div>
      )}
      <div className={styles['panes']}>
        {narrow && (
          <TabList
            id={tabs}
            label="Panes"
            tabs={sides.map((side) => ({
              id: side,
              label: visibleText(names[side]),
              ...(panes[side].chosen.length > 0 && { extra: formatCount(panes[side].chosen.length) }),
            }))}
            value={active}
            onChange={setActive}
          />
        )}
        <div {...(narrow && panelProps(tabs, active))} className={styles['both']}>
          <SplitPane label="Width of the panes" name="files" only={!narrow ? null : active === 'left' ? 0 : 1}>
            {paneOf('left')}
            {paneOf('right')}
          </SplitPane>
          {look.aside}
        </div>
      </div>
      <div ref={bottom} className={styles['bottom']}>
        <Lines
          lines={tasks.lines}
          isPuttingBack={tasks.isPuttingBack}
          onPutBack={(ids) => void tasks.putBack(ids)}
          onAsk={tasks.hold}
          onHide={tasks.hide}
        >
          <EditLines />
          {uploads.lines}
        </Lines>
        <Button variant="quiet" icon="panes" className={styles['compare']} off={notCompared} onClick={() => setCompared(comparable)}>
          Compare…
        </Button>
        <span className={cx(styles['rule'], note !== undefined && styles['replaces'])}>
          <MenuButton
            label={`If a name exists: ${short}`}
            variant="quiet"
            {...(note !== undefined && { icon: 'warning' as const })}
            items={ruleNames.map((name) => ({
              label: rules[name].long,
              checked: present === name,
              onSelect: () => choose(name),
            }))}
          />
        </span>
      </div>
      {tasks.question}
      {uploads.question}
      {look.window}
      {files.question}
      {compared && <CompareDialog compared={compared} isEmpty={[isEmpty('left'), isEmpty('right')]} onClose={() => setCompared(null)} />}
      {dropped && (
        <MoveQuestion
          picked={dropped.picked}
          to={dropped.to}
          note={dropped.note}
          onAnswer={(operation) => {
            setDropped(null)
            const { picked, target, seen } = dropped
            if (operation) void start(picked, operation === 'copy' ? { operation, target, onConflict } : { operation, target, onConflict, seen })
          }}
        />
      )}
    </div>
  )
}

/** What keeps a new entry out of the list of a pane, or null if it has a row there. */
function whyUnseen(entry: Entry, { filter, showHidden }: PaneState): string | null {
  const { rows, hidden } = visibleRows(toRows([entry]), filter, showHidden)
  if (rows.length > 0) return null
  return hidden > 0 ? 'hidden entries are not shown' : 'the filter hides it'
}

/** How long somebody has to stay in a folder until the next window begins there. A drag opens folders on its way, for example. */
const settled = 1000

/** Keeps in the engine where both panes are, for the next window, and gives a new window the side that was in use. */
function useShown(left: Location | null, right: Location | null, active: Side, setActive: (side: Side) => void, isNew: boolean): void {
  const engine = useEngine()
  const last = useEngineState((state) => state.shown)
  const [isBegun, setBegun] = useState(!isNew)
  if (!isBegun && last !== undefined) {
    setBegun(true)
    if (last && last.active !== active) setActive(last.active)
  }
  useEffect(() => {
    if (!isBegun || !left || !right) return
    const timer = setTimeout(() => {
      // One that nobody looks at must not take the place of the one in which somebody works.
      if (document.visibilityState === 'visible') engine.keepShown({ left, right, active })
    }, settled)
    return () => clearTimeout(timer)
  }, [engine, left, right, active, isBegun])
}

/**
 * Puts both places into the address, so that a reload and the back button find them there. A link is about the only pane
 * that it names, or about its `side`. `onLink` gets that one, and all that the link names.
 */
function useCompleteAddress(left: Location | null, right: Location | null, onLink: (side: Side, named: readonly Side[]) => void): void {
  const query = useQuery('files')
  const link = useEffectEvent(onLink)
  useEffect(() => {
    const given = sides.filter((side) => readPlace(query.get(side)))
    const meant = given.length === sides.length ? sides.find((side) => side === query.get('side')) : given[0]
    if (!left || !right || (given.length === sides.length && !meant)) return
    if (meant) link(meant, given)
    navigate('files', { left: placeText(left), right: placeText(right) }, { replace: true })
  }, [query, left, right])
}
