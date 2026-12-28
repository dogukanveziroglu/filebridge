import type { ComponentPropsWithRef, MouseEvent } from 'react'
import { Icon, type IconName } from '../icons/Icon'
import { cx } from '../lib/cx'
import styles from './Button.module.css'

type Common = Omit<ComponentPropsWithRef<'button'>, 'type'>

export interface ButtonProps extends Common {
  /** At most one primary button in a view. "quiet" has no edge until the pointer is on it. */
  variant?: 'primary' | 'danger' | 'quiet'
  icon?: IconName
  /** The action is running. The button keeps the focus and ignores clicks. */
  busy?: boolean
  /** Sends the form around it. */
  submit?: boolean
  /**
   * Why the button cannot be used now. It becomes the tooltip. The focus can still reach it, or
   * nobody without a mouse would learn the reason.
   */
  off?: string | undefined
}

export function Button({ variant, icon, busy = false, submit = false, off, className, children, onClick, ...rest }: ButtonProps) {
  return (
    <button
      {...rest}
      {...(off !== undefined && { 'data-tip': off, 'aria-description': off })}
      type={submit ? 'submit' : 'button'}
      className={cx(styles['button'], variant && styles[variant], off !== undefined && styles['off'], className)}
      aria-busy={busy || undefined}
      aria-disabled={busy || off !== undefined || undefined}
      onClick={busy || off !== undefined ? ignore : onClick}
    >
      {busy ? <Spinner /> : icon && <Icon name={icon} />}
      {children}
    </button>
  )
}

/** A link to a page of somebody else that looks like a button. It opens in a new tab, which learns nothing about this page. */
export function LinkButton({ href, children, ...rest }: Omit<ComponentPropsWithRef<'a'>, 'target' | 'rel' | 'className'> & { href: string }) {
  return (
    <a {...rest} href={href} target="_blank" rel="noopener noreferrer" className={cx(styles['button'], styles['primary'], styles['link'])}>
      <Icon name="link" />
      {children}
    </a>
  )
}

export interface IconButtonProps extends Common {
  icon: IconName
  /** What the button does. It is the name for screen readers and the tooltip. */
  label: string
  /** The tooltip, if it has to say more than the label. */
  tip?: string | undefined
  /** For buttons that switch something on and off. */
  pressed?: boolean
  busy?: boolean
}

export function IconButton({ icon, label, tip = label, pressed, busy = false, className, onClick, ...rest }: IconButtonProps) {
  return (
    <button
      {...rest}
      type="button"
      className={cx(styles['button'], styles['quiet'], styles['iconOnly'], className)}
      aria-label={label}
      data-tip={tip}
      aria-pressed={pressed}
      aria-busy={busy || undefined}
      aria-disabled={busy || undefined}
      onClick={busy ? ignore : onClick}
    >
      {busy ? <Spinner /> : <Icon name={icon} />}
    </button>
  )
}

/** Something is going on. Put a word next to it, or a label on what contains it. */
export function Spinner() {
  return <span className={styles['spinner']} aria-hidden="true" />
}

function ignore(event: MouseEvent) {
  event.preventDefault() // also stops a submit button from sending its form again
}
