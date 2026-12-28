import { type FormEvent, type ReactNode, useEffectEvent, useId, useLayoutEffect, useRef } from 'react'
import { cx } from '../lib/cx'
import { IconButton } from './Button'
import styles from './Dialog.module.css'

/**
 * A modal dialog, open as long as it is rendered. The browser keeps the focus inside and gives
 * it back afterwards. The first field gets the focus, or the element with `data-autofocus`.
 * A click next to the dialog does not close it, because that would lose what was typed.
 */
export function Dialog({
  title,
  onClose,
  footer,
  onSubmit,
  wide = false,
  described = false,
  children,
}: {
  title: string
  /** Called for Escape and the close button. Leave the dialog open if something is still running. */
  onClose: () => void
  /** The buttons, the main one last. */
  footer?: ReactNode
  /** Makes a form of the content and the footer. Give the main button `submit`. */
  onSubmit?: () => void
  wide?: boolean
  /** Screen readers read the content too when it opens. Only for a short text. */
  described?: boolean
  children: ReactNode
}) {
  const id = useId()
  const dialog = useRef<HTMLDialogElement>(null)

  const askToClose = useEffectEvent(onClose)

  useLayoutEffect(() => {
    const element = dialog.current
    if (!element) return
    element.showModal()
    element.querySelector<HTMLElement>('[data-autofocus]')?.focus()
    // Browsers close a dialog at the second Escape without asking. Then it has to open again,
    // because only the parent decides when it goes away.
    const closed = () => {
      if (element.open) return
      element.showModal()
      askToClose()
    }
    element.addEventListener('close', closed)
    return () => {
      element.removeEventListener('close', closed)
      element.close()
    }
  }, [])

  const content = (
    <>
      <h2 id={id}>{title}</h2>
      <div id={`${id}-body`} className={styles['body']}>
        {children}
      </div>
      {footer && <footer>{footer}</footer>}
      {/* Last, so that the focus starts in the content. */}
      <IconButton icon="close" label="Close" className={styles['close']} onClick={onClose} />
    </>
  )
  return (
    <dialog
      ref={dialog}
      aria-labelledby={id}
      aria-describedby={described ? `${id}-body` : undefined}
      className={cx(styles['dialog'], wide && styles['wide'])}
      onCancel={(event) => {
        if (event.target !== event.currentTarget) return // from a file field inside
        event.preventDefault()
        onClose()
      }}
      // The keys of a dialog do not belong to the screen behind it.
      onKeyDown={(event) => event.stopPropagation()}
    >
      {onSubmit ? (
        <form
          noValidate
          className={styles['content']}
          onSubmit={(event: FormEvent) => {
            event.preventDefault()
            event.stopPropagation() // to the form that this dialog can be in
            onSubmit()
          }}
        >
          {content}
        </form>
      ) : (
        <div className={styles['content']}>{content}</div>
      )}
    </dialog>
  )
}
