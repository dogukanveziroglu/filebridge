import { Activity, type KeyboardEvent, type PointerEvent, type ReactNode, useRef, useState } from 'react'
import { readSetting, writeSetting } from '../lib/storage'
import styles from './SplitPane.module.css'

const least = 20
const step = 2

/**
 * Two panes next to each other with a line between them that can be moved, with the arrow keys
 * too. It needs a width of about 700 pixels. Below that, show `only` one of the panes. The other
 * one keeps its state, such as the place of scrolling.
 */
export function SplitPane({
  label,
  name,
  only = null,
  children: [first, second],
}: {
  /** What the line changes, for screen readers. */
  label: string
  /** The width is remembered under this name. */
  name: string
  only?: 0 | 1 | null
  children: [ReactNode, ReactNode]
}) {
  const box = useRef<HTMLDivElement>(null)
  const setting = `split.${name}`
  const [percent, setPercent] = useState(() => clamp(Number(readSetting(setting) ?? 50)))

  const move = (to: number) => {
    const next = clamp(to)
    setPercent(next)
    writeSetting(setting, String(next))
  }
  const onPointerMove = (event: PointerEvent) => {
    if (!event.currentTarget.hasPointerCapture(event.pointerId) || !box.current) return
    const { left, width } = box.current.getBoundingClientRect()
    move(((event.clientX - left) / width) * 100)
  }
  const onKeyDown = (event: KeyboardEvent) => {
    const to = { ArrowLeft: percent - step, ArrowRight: percent + step, Home: least, End: 100 - least, Enter: 50 }[event.key]
    if (to === undefined) return
    event.preventDefault()
    move(to)
  }

  const both = `minmax(0, ${percent}fr) auto minmax(0, ${100 - percent}fr)`
  return (
    <div ref={box} className={styles['split']} style={{ gridTemplateColumns: only === null ? both : 'minmax(0, 1fr)' }}>
      <Activity mode={only === 1 ? 'hidden' : 'visible'}>
        <div className={styles['pane']}>{first}</div>
      </Activity>
      {only === null && (
        <div
          role="separator"
          aria-label={label}
          aria-orientation="vertical"
          aria-valuemin={least}
          aria-valuemax={100 - least}
          aria-valuenow={Math.round(percent)}
          // A separator that can have the focus is a control.
          // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex
          tabIndex={0}
          className={styles['line']}
          onPointerDown={(event) => event.currentTarget.setPointerCapture(event.pointerId)}
          onPointerMove={onPointerMove}
          onDoubleClick={() => move(50)}
          onKeyDown={onKeyDown}
        />
      )}
      <Activity mode={only === 0 ? 'hidden' : 'visible'}>
        <div className={styles['pane']}>{second}</div>
      </Activity>
    </div>
  )
}

function clamp(percent: number): number {
  return Number.isFinite(percent) ? Math.min(100 - least, Math.max(least, percent)) : 50
}
