import { type KeyboardEvent, type ReactNode, useId, useRef, useState } from 'react'
import { Button, IconButton } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { panelProps, TabList } from '../../components/Tabs'
import { plural } from '../../lib/format'
import { isMac } from '../../lib/keys'
import { useMediaQuery } from '../../lib/media'
import { readSetting, writeSetting } from '../../lib/storage'
import { visibleName } from '../../lib/text'
import { DetailsBox, type Looked, PreviewBox } from './Look'
import styles from './Look.module.css'
import type { Side } from './place'
import type { Row } from './rows'
import type { PaneState } from './usePane'

export type What = 'preview' | 'details'

const whats: readonly { id: What; label: string }[] = [
  { id: 'preview', label: 'Preview' },
  { id: 'details', label: 'Details' },
]
/** Whether something stands beside the lists, and what. It has no name of a file in it. */
const setting = 'look'
const read = (): What | null => whats.find(({ id }) => id === readSetting(setting))?.id ?? null

/**
 * The preview and the details of what is selected: in a window, or beside the lists for whoever wants to see them for each file. Both follow the
 * selection of the pane that the keys go to, and change nothing.
 */
export function useLook(panes: Record<Side, PaneState>, active: Side, focusList: (side: Side) => void) {
  const [asked, setAsked] = useState<What | null>(null)
  const [beside, setBeside] = useState(read)
  // In a narrow window there is no room beside the lists.
  const isWide = useMediaQuery('(min-width: 1000px)')
  const tabs = useId()
  const box = useRef<HTMLElement>(null)
  const pane = panes[active]
  const rows = pane.chosen
  const looked: Looked | null = pane.place && {
    connection: pane.place.connection,
    server: pane.server,
    rows,
    onReload: pane.search ? pane.searchAgain : pane.view.reload,
  }
  const isBeside = beside !== null && isWide
  const keep = (what: What | null) => {
    setBeside(what)
    writeSetting(setting, what ?? '')
  }
  const show = (what: What) => {
    if (!isBeside) setAsked(what)
    else {
      keep(what)
      // It is on the page already. The keys go there now, so that a long text can be scrolled.
      requestAnimationFrame(() => (box.current?.querySelector<HTMLElement>('pre[tabindex]') ?? box.current)?.focus())
    }
  }
  const body = (what: What) => looked && (what === 'preview' ? <PreviewBox {...looked} /> : <DetailsBox {...looked} />)

  const window: ReactNode = asked !== null && looked && (
    <LookWindow
      what={asked}
      pane={pane}
      onWhat={setAsked}
      onKeep={
        isWide
          ? () => {
              keep(asked)
              setAsked(null)
            }
          : null
      }
      onClose={() => setAsked(null)}
    >
      {body(asked)}
    </LookWindow>
  )

  const aside: ReactNode = isBeside && (
    // The handler only watches what happens to the controls inside.
    // oxlint-disable-next-line jsx-a11y/no-noninteractive-element-interactions
    <aside
      ref={box}
      tabIndex={-1}
      aria-label="Preview and details"
      className={styles['beside']}
      onKeyDown={(event) => {
        if (event.key !== 'Escape') return
        event.preventDefault()
        focusList(active)
      }}
    >
      <div className={styles['head']}>
        <TabList id={tabs} label="Beside the lists" tabs={whats} value={beside} onChange={keep} />
        <IconButton
          icon="close"
          label="Close the preview"
          onClick={() => {
            keep(null)
            focusList(active)
          }}
        />
      </div>
      <div {...panelProps(tabs, beside)} className={styles['inside']}>
        <h2>{titleOf(rows)}</h2>
        {body(beside)}
      </div>
    </aside>
  )
  return { show, window, aside }
}

const titleOf = (rows: readonly Row[]) => (rows.length === 1 ? visibleName(rows[0]?.entry.name ?? '') : rows.length === 0 ? 'Nothing is selected' : plural(rows.length, 'thing'))

/** The two buttons go through the list behind the window, and so do the arrow keys on them. */
function LookWindow({
  what,
  pane,
  onWhat,
  onKeep,
  onClose,
  children,
}: {
  what: What
  pane: PaneState
  onWhat: (what: What) => void
  onKeep: (() => void) | null
  onClose: () => void
  children: ReactNode
}) {
  const { chosen, list, expect } = pane
  const [row] = chosen
  const at = chosen.length === 1 && row ? list.rows.findIndex(({ key }) => key === row.key) : -1
  const next = (step: 1 | -1) => (at < 0 ? undefined : list.rows[at + step])
  const go = (step: 1 | -1) => {
    const to = next(step)
    if (to) expect()(to.key)
  }
  const onKeyDown = (event: KeyboardEvent) => {
    const { key } = event
    if (key === 'ArrowDown' || key === 'ArrowRight') go(1)
    if (key === 'ArrowUp' || key === 'ArrowLeft') go(-1)
    if (key === ' ' && isMac()) {
      event.preventDefault() // or it presses the button too
      if (!event.repeat) onClose() // the key that has opened it, unless that is still down
    }
  }
  const other = what === 'preview' ? 'details' : 'preview'
  return (
    <Dialog
      title={`${what === 'preview' ? 'Preview' : 'Details'}: ${titleOf(chosen)}`}
      wide
      onClose={onClose}
      footer={
        <>
          {onKeep && <Button onClick={onKeep}>Keep it beside the lists</Button>}
          <Button onClick={() => onWhat(other)}>{other === 'details' ? 'Details' : 'Preview'}</Button>
          <Button icon="up" off={next(-1) ? undefined : 'This is the first one in the list'} onKeyDown={onKeyDown} onClick={() => go(-1)}>
            Previous
          </Button>
          <Button data-autofocus icon="chevronDown" off={next(1) ? undefined : 'This is the last one in the list'} onKeyDown={onKeyDown} onClick={() => go(1)}>
            Next
          </Button>
        </>
      }
    >
      {/* Screen readers say the title only when the window opens, and the keys stay on "Next". */}
      <p aria-live="polite" className="visually-hidden">
        {titleOf(chosen)}
      </p>
      {children}
    </Dialog>
  )
}
