import { type KeyboardEvent, useEffect, useEffectEvent, useId, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { navigate, useQuery } from '../../app/router'
import { MenuButton } from '../../components/Menu'
import { SplitPane } from '../../components/SplitPane'
import { panelProps, TabList } from '../../components/Tabs'
import { toast } from '../../components/Toast'
import type { Entry, Location } from '../../engine/types'
import { cx } from '../../lib/cx'
import { useKeptFocus } from '../../lib/focus'
import { formatCount } from '../../lib/format'
import { useMediaQuery } from '../../lib/media'
import { visibleText } from '../../lib/text'
import { type Drag, refuseFiles } from './drag'
import styles from './Files.module.css'
import { Lines } from './Lines'
import { focusList, listOf, Pane } from './Pane'
import { paneNames, pathIn, placeText, readPlace, samePlace, type Side, sides } from './place'
import type { Picked, Task } from './requests'
import { keyFor, toRows, visibleRows } from './rows'
import { load, type Rule, safeRule, save } from './saved'
import { type PaneState, usePane } from './usePane'
import { useTasks } from './useTasks'

/** Why nothing can be copied or moved. */
const noTarget = 'The other pane has no folder that could be read. Open one there first'

const other = (side: Side): Side => (side === 'left' ? 'right' : 'left')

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
    short: 'replace it (only with Copy)',
    long: 'Replace it: the old one goes to the trash',
    note: 'Replaces files that have the same name. The old ones go to the trash.',
  },
  update: {
    short: 'replace it if newer (only with Copy)',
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
  // It ends with the page, and is only for the buttons and keys that say "Copy".
  const [replacing, setReplacing] = useState<Replacing | null>(null)
  const { into = {} } = replacing ?? {}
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
  const drag = useRef<Drag | null>(null)
  const tasks = useTasks()

  const start = async (picked: Picked, task: Task) => {
    if (!(await tasks.run(picked, task))) return
    // What is on its way is not selected any more, so that the same key does not take it twice.
    for (const pane of [left, right]) if (samePlace(pane.place, picked.from)) pane.deselect(picked.rows)
  }

  // A line goes away with its buttons, for example when one of them has put something back.
  const bottom = useRef<HTMLDivElement>(null)
  useKeptFocus(bottom, () => listOf(active))

  useEffect(() => save({ left: left.saved, right: right.saved, active, onConflict }))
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
  // A link to one pane is meant to be seen, also where only one of them has room.
  useCompleteAddress(left.place, right.place, setActive)
  // The keys work from the start, and also when the browser went back to another folder, whose
  // new list has taken the place of the one with the focus. The link that leads to this screen
  // has done its work.
  const takeFocus = useEffectEvent(() => {
    const now = document.activeElement
    if (now === document.body || now?.matches('nav a[aria-current="page"]')) focusList(active)
  })
  // oxlint-disable-next-line react/exhaustive-effect-dependencies
  useEffect(() => takeFocus(), [left.place, right.place])

  const paneOf = (side: Side) => {
    const pane = panes[side]
    const across = panes[other(side)]
    const picked = pane.place && { from: pane.place, rows: pane.chosen, partial: pane.growing }
    const rule = ruleFrom(side)
    const { note: copyNote } = rules[rule]
    /** Copies or moves what is selected into the folder of the other pane. */
    const bring = (operation: 'copy' | 'move') => {
      if (!picked || picked.rows.length === 0) return
      const target = across.view.folder && across.place
      if (!target || !across.view.folder) {
        const text = across.view.loading ? 'The folder in the other pane is still being read. Try again in a moment.' : `${noTarget}.`
        toast({ text, tone: 'danger' })
        return
      }
      // In an object store no disk can be missing, and the engine sees by itself whether the folder is still there.
      const seen = across.connection?.counts ? [] : across.view.folder.entries.filter(({ path }) => !across.leaving.has(path))
      if (operation === 'copy' && rule !== onConflict) setReplacing({ rule, into: { [other(side)]: target } })
      const task: Task =
        operation === 'copy' ? { operation, target, onConflict: rule } : { operation, target, onConflict, seen }
      void start(picked, task)
    }
    return (
      <Pane
        pane={pane}
        active={active === side}
        onActive={() => setActive(side)}
        name={names[side]}
        targetName={names[other(side)]}
        moveNote={
          pane.place && across.place && pane.place.connection !== across.place.connection
            ? `The originals go to the trash of "${visibleText(pane.server)}". They take up space there until you delete them for good.`
            : undefined
        }
        isBusy={(operation) => picked !== null && tasks.isAsked(picked, { operation, target: operation === 'delete' ? null : across.place })}
        copyNote={copyNote}
        off={across.view.folder === null && across.view.error !== null ? noTarget : undefined}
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
        onNewFolder={async (name) => {
          if (!pane.place) return
          const select = pane.expect()
          const made = await tasks.makeFolder(pane.place, name)
          const why = whyUnseen(made, pane)
          if (why === null) select(keyFor(made))
          else toast({ text: `The folder "${visibleText(made.name)}" was made, but ${why}.`, tone: 'ok' })
          // Nobody else tells the panes about it, because there is no transfer. One can show that it did not exist.
          const places = [pane.place, { ...pane.place, path: made.path }]
          for (const each of [left, right]) if (places.some((place) => samePlace(each.place, place))) each.view.reload()
        }}
        onOther={() => {
          // In a narrow window, the other list has to appear first.
          flushSync(() => setActive(other(side)))
          focusList(other(side))
        }}
        drag={{ get: () => drag.current, set: (next) => void (drag.current = next) }}
        dropNote={copyNote === undefined ? undefined : 'A drop keeps both'}
        onDrop={(held, target) => void start(held, { operation: 'copy', target, onConflict })}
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
    <div role="presentation" className={styles['screen']} onDragOver={refuseFiles} onKeyDown={onKeyDown}>
      <h1 tabIndex={-1} className="visually-hidden">
        Files
      </h1>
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
        </div>
      </div>
      <div ref={bottom} className={styles['bottom']}>
        <Lines
          lines={tasks.lines}
          isPuttingBack={tasks.isPuttingBack}
          onPutBack={(ids) => void tasks.putBack(ids)}
          onAsk={tasks.hold}
          onHide={tasks.hide}
        />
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
    </div>
  )
}

/** What keeps a new entry out of the list of a pane, or null if it has a row there. */
function whyUnseen(entry: Entry, { filter, showHidden }: PaneState): string | null {
  const { rows, hidden } = visibleRows(toRows([entry]), filter, showHidden)
  if (rows.length > 0) return null
  return hidden > 0 ? 'hidden entries are not shown' : 'the filter hides it'
}

/**
 * Puts both places into the address, so that a reload and the back button find them there. A link is about the only pane
 * that it names, or about its `side`. That one is brought to the front, and gets the keys.
 */
function useCompleteAddress(left: Location | null, right: Location | null, onLink: (side: Side) => void): void {
  const query = useQuery('files')
  useEffect(() => {
    const given = sides.filter((side) => readPlace(query.get(side)))
    const meant = given.length === sides.length ? sides.find((side) => side === query.get('side')) : given[0]
    if (!left || !right || (given.length === sides.length && !meant)) return
    if (meant) onLink(meant)
    navigate('files', { left: placeText(left), right: placeText(right) }, { replace: true })
  }, [query, left, right, onLink])
}
