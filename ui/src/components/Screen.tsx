import { type ReactNode, useRef } from 'react'
import { useKeptFocus } from '../lib/focus'
import styles from './Screen.module.css'

/**
 * The frame of a screen that is not split: a title, its buttons, and a content that scrolls.
 * If the element with the focus goes away, the title gets it, or what `nextFocus` finds near
 * its old place.
 */
export function Screen({
  title,
  actions,
  nextFocus,
  children,
}: {
  title: string
  actions?: ReactNode
  nextFocus?: (near: Element) => HTMLElement | null | undefined
  children: ReactNode
}) {
  const box = useRef<HTMLDivElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  useKeptFocus(box, (near) => nextFocus?.(near) ?? heading.current)
  return (
    <div ref={box} className={styles['screen']}>
      <header>
        <h1 ref={heading} tabIndex={-1}>
          {title}
        </h1>
        {actions && <div className={styles['actions']}>{actions}</div>}
      </header>
      <div className={styles['content']}>{children}</div>
    </div>
  )
}
