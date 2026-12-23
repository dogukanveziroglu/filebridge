import type { ReactNode } from 'react'
import { Icon, type IconName } from '../icons/Icon'
import { Spinner } from './Button'
import styles from './States.module.css'

/**
 * There is nothing here, and that is certain. Never use it for something that could not be
 * read: that is an ErrorPanel. Say in the text what the user can do next.
 */
export function EmptyState({
  icon,
  title,
  action,
  children,
}: {
  icon?: IconName
  title: string
  action?: ReactNode
  children?: ReactNode
}) {
  return (
    <div className={styles['state']}>
      {icon && <Icon name={icon} />}
      <h3>{title}</h3>
      {children && <div className={styles['text']}>{children}</div>}
      {action}
    </div>
  )
}

/** Something is being read. It appears after a moment, so that a fast answer does not flicker. */
export function Loading({ children = 'Loading…' }: { children?: ReactNode }) {
  return (
    <div role="status" className={styles['loading']}>
      <Spinner />
      <span>{children}</span>
    </div>
  )
}
