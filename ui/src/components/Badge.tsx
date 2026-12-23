import type { ReactNode } from 'react'
import { Icon, type IconName } from '../icons/Icon'
import { cx } from '../lib/cx'
import styles from './Badge.module.css'

export type Tone = 'neutral' | 'accent' | 'ok' | 'warn' | 'danger'

/** A state in one or two words. The colour repeats what the words say and never replaces them. */
export function Badge({ tone = 'neutral', icon, children }: { tone?: Tone; icon?: IconName; children: ReactNode }) {
  return (
    <span className={cx(styles['badge'], styles[tone])}>
      {icon && <Icon name={icon} />}
      {children}
    </span>
  )
}
