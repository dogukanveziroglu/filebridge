import { cx } from '../lib/cx'
import styles from './Progress.module.css'

/**
 * How far something is. `value` goes from 0 to 1, and null means that nobody knows. Show the
 * number next to it as text.
 */
export function ProgressBar({
  label,
  value,
  tone = 'accent',
}: {
  label: string
  value: number | null
  /** "quiet" is for something that stands still, such as a paused transfer. */
  tone?: 'accent' | 'ok' | 'warn' | 'danger' | 'quiet'
}) {
  const percent = value === null ? undefined : Math.floor(Math.min(1, Math.max(0, value)) * 100)
  return (
    <div
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={percent}
      className={cx(styles['bar'], styles[tone], value === null && styles['unknown'])}
    >
      <div style={percent === undefined ? undefined : { width: `${percent}%` }} />
    </div>
  )
}
