import { useEffect, useEffectEvent, useId, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { navigate, useQuery } from '../../app/router'
import { MenuButton } from '../../components/Menu'
import { SplitPane } from '../../components/SplitPane'
import { panelProps, TabList } from '../../components/Tabs'
import { toast } from '../../components/Toast'
import { errorTitle, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Location, OnConflict, Transfer } from '../../engine/types'
import { formatCount } from '../../lib/format'
import { useMediaQuery } from '../../lib/media'
import { sentence, visibleText } from '../../lib/text'
import { copyRequests, leftOutText, type Picked, refusal } from './copy'
import { type Drag, refuseFiles } from './drag'
import styles from './Files.module.css'
import { LastCopy } from './LastCopy'
import { focusList, Pane } from './Pane'
import { paneNames, placeText, readPlace, samePlace, type Side, sides } from './place'
import { load, save } from './saved'
import { usePane } from './usePane'

const other = (side: Side): Side => (side === 'left' ? 'right' : 'left')
const rules: Record<OnConflict, string> = { keep_both: 'keep both', skip: 'skip it' }

/**
 * Two folders side by side, and copying between them. The address has both places:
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
  const [last, setLast] = useState<Started>(nothing)
  const narrow = useMediaQuery('(max-width: 719px)')
  const tabs = useId()
  const drag = useRef<Drag | null>(null)
  const { copy, copying } = useCopy(onConflict, (started, from) => {
    setLast(started)
    // What is on its way is not selected any more, so that the same key does not copy it twice.
    for (const pane of [left, right]) if (from && samePlace(pane.place, from)) pane.deselect()
  })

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
    const { view, place } = panes[other(side)]
    return (
      <Pane
        pane={pane}
        active={active === side}
        onActive={() => setActive(side)}
        name={names[side]}
        targetName={names[other(side)]}
        copying={copying === side}
        onCopy={() => {
          if (!pane.place || pane.chosen.length === 0) return
          const picked = { from: pane.place, rows: pane.chosen, partial: pane.growing }
          void copy(picked, view.folder ? place : null, side)
        }}
        onOther={() => {
          // In a narrow window, the other list has to appear first.
          flushSync(() => setActive(other(side)))
          focusList(other(side))
        }}
        drag={{ get: () => drag.current, set: (next) => void (drag.current = next) }}
        onDrop={(picked, into) => void copy(picked, into, null)}
      />
    )
  }

  return (
    <div role="presentation" className={styles['screen']} onDragOver={refuseFiles}>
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
      <div className={styles['bottom']}>
        <LastCopy {...last} onClose={() => setLast(nothing)} />
        <span className={styles['rule']}>
          <MenuButton
            label={`If a name exists: ${rules[onConflict]}`}
            variant="quiet"
            items={[
              {
                label: 'Keep both: the new file becomes "name (2)"',
                checked: onConflict === 'keep_both',
                onSelect: () => setOnConflict('keep_both'),
              },
              {
                label: 'Skip it: the file that is there stays',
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

/** What has become of a request to copy: its transfers, and what is in none of them, in words. */
interface Started {
  started: readonly Transfer[]
  leftOut: string
}

const nothing: Started = { started: [], leftOut: '' }

/**
 * The function that starts a copy. It asks nothing and says what it could not do. `onStarted`
 * also gets the folder that the copy is from if all of it has started.
 */
function useCopy(onConflict: OnConflict, onStarted: (copy: Started, from: Location | null) => void) {
  const engine = useEngine()
  const [copying, setCopying] = useState<Side | 'drop' | null>(null)
  const busy = useRef(false)

  const copy = async (picked: Picked, target: Location | null, side: Side | null): Promise<void> => {
    // A second click before the answer would copy everything twice.
    if (busy.current) return
    const refused = target ? refusal(picked, target) : 'The other pane has no folder that could be read. Open one there first.'
    if (!target || refused !== null) {
      toast({ text: refused ?? '', tone: 'danger' })
      return
    }
    const { requests, leftOut: rows } = copyRequests(picked, target, onConflict)
    const leftOut = leftOutText(rows)
    busy.current = true
    setCopying(side ?? 'drop')
    const started: Transfer[] = []
    try {
      for (const request of requests) {
        // One after the other, because each of them can be the one that fails.
        started.push(await engine.startTransfer(request))
      }
      if (started.length > 0) onStarted({ started, leftOut }, picked.from)
      if (requests.length > 1) toast({ text: `This is a lot, so it became ${requests.length} transfers.` })
      if (leftOut !== '') toast({ text: leftOut, tone: 'danger' })
    } catch (err) {
      const error = toEngineError(err)
      const entries = started.reduce((sum, { sources }) => sum + sources.length, 0)
      if (entries > 0) onStarted({ started, leftOut }, null)
      const why = `${errorTitle(error)}. ${sentence(error.message)}`
      // Without an answer, nobody knows whether the engine has the copy already.
      const unsure = error.code === 'engine_unreachable' || error.code === 'bad_answer'
      toast({
        text: [
          entries > 0 ? `Only the first ${formatCount(entries)} entries are being copied.` : !unsure && 'Nothing was copied.',
          why,
          unsure && 'The copy may have started all the same, so look at the transfers before you try again.',
        ]
          .filter(Boolean)
          .join(' '),
        tone: 'danger',
      })
    } finally {
      busy.current = false
      setCopying(null)
    }
  }
  return { copy, copying }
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
