import { type KeyboardEvent, useEffect, useEffectEvent, useId, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { navigate, useQuery } from '../../app/router'
import { MenuButton } from '../../components/Menu'
import { SplitPane } from '../../components/SplitPane'
import { panelProps, TabList } from '../../components/Tabs'
import { toast } from '../../components/Toast'
import type { Entry, Location } from '../../engine/types'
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
import { load, type Rule, save } from './saved'
import { type PaneState, usePane } from './usePane'
import { useTasks } from './useTasks'

const other = (side: Side): Side => (side === 'left' ? 'right' : 'left')
const rules: Record<Rule, string> = { keep_both: 'keep both', skip: 'skip it' }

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
  const [onConflict, setOnConflict] = useState(begin.onConflict)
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
    /** Copies or moves what is selected into the folder of the other pane. */
    const bring = (operation: 'copy' | 'move') => {
      if (!picked || picked.rows.length === 0) return
      const target = across.view.folder && across.place
      if (!target || !across.view.folder) {
        toast({ text: 'The other pane has no folder that could be read. Open one there first.', tone: 'danger' })
        return
      }
      const seen = across.view.folder.entries.filter(({ path }) => !across.leaving.has(path))
      const task: Task = operation === 'copy' ? { operation, target, onConflict } : { operation, target, onConflict, seen }
      void start(picked, task)
    }
    return (
      <Pane
        pane={pane}
        active={active === side}
        onActive={() => setActive(side)}
        name={names[side]}
        targetName={names[other(side)]}
        canMove={pane.place?.connection === across.place?.connection}
        isBusy={(operation) => picked !== null && tasks.isAsked(picked, { operation, target: operation === 'delete' ? null : across.place })}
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
          // Nobody else tells the panes about it, because there is no transfer.
          for (const each of [left, right]) if (samePlace(each.place, pane.place)) each.view.reload()
        }}
        onOther={() => {
          // In a narrow window, the other list has to appear first.
          flushSync(() => setActive(other(side)))
          focusList(other(side))
        }}
        drag={{ get: () => drag.current, set: (next) => void (drag.current = next) }}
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
      <h1 className="visually-hidden">Files</h1>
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
          onHide={tasks.hide}
        />
        <span className={styles['rule']}>
          <MenuButton
            label={`If a name exists: ${rules[onConflict]}`}
            variant="quiet"
            items={[
              {
                label: 'Keep both: the new one becomes "name (2)"',
                checked: onConflict === 'keep_both',
                onSelect: () => setOnConflict('keep_both'),
              },
              {
                label: 'Skip it: what is there stays, and the new one is left out',
                checked: onConflict === 'skip',
                onSelect: () => setOnConflict('skip'),
              },
            ]}
          />
        </span>
      </div>
    </div>
  )
}

/** What keeps a new entry out of the list of a pane, or null if it has a row there. */
function whyUnseen(entry: Entry, { filter, showHidden }: PaneState): string | null {
  const { rows, hidden } = visibleRows(toRows([entry]), filter, showHidden)
  if (rows.length > 0) return null
  return hidden > 0 ? 'hidden entries are not shown' : 'the filter hides it'
}

/** Puts both places into the address, so that a reload and the back button find them there. */
function useCompleteAddress(left: Location | null, right: Location | null, onLink: (side: Side) => void): void {
  const query = useQuery('files')
  useEffect(() => {
    const given = sides.filter((side) => readPlace(query.get(side)))
    if (!left || !right || given.length === sides.length) return
    if (given[0]) onLink(given[0])
    navigate('files', { left: placeText(left), right: placeText(right) }, { replace: true })
  }, [query, left, right, onLink])
}
