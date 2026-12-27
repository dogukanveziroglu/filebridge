import { useEffect, useState, useSyncExternalStore } from 'react'
import { type EngineError, errorTitle } from '../engine/errors'
import { Icon, type IconName } from '../icons/Icon'
import { sentence, visibleText } from '../lib/text'
import { Button, IconButton } from './Button'
import styles from './Toast.module.css'

interface Message {
  text: string
  tone?: 'ok' | 'danger'
  action?: { label: string; onSelect: () => void }
}

type Shown = Message & { id: number }

let shown: readonly Shown[] = []
let last = 0
const listeners = new Set<() => void>()

function set(next: readonly Shown[]) {
  shown = next
  for (const listener of listeners) listener()
}

/**
 * Says shortly that something has happened. Errors stay until the user closes them, the rest
 * goes away by itself, so never put something there that is not visible elsewhere.
 */
export function toast(message: Message): void {
  // Whoever tries the same again gets the same answer, and needs it only once.
  const others = shown.filter(({ text }) => text !== message.text)
  set([...others.slice(-3), { ...message, id: ++last }])
}

/** For an action without a place of its own for the error, such as an item of a menu. */
export function toastError(error: EngineError, more: Pick<Message, 'action'> = {}): void {
  toast({ text: `${errorTitle(error)}. ${sentence(error.message)}`, tone: 'danger', ...more })
}

const close = (id: number) => set(shown.filter((message) => message.id !== id))

/** Where the messages appear. The shell has one. */
export function Toasts() {
  const messages = useSyncExternalStore(
    (listener) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    () => shown,
  )
  return (
    // Always there, because screen readers only follow a region that they know already.
    <div role="status" className={styles['toasts']}>
      {messages.map((message) => (
        <ToastMessage key={message.id} message={message} />
      ))}
    </div>
  )
}

const icons: Record<NonNullable<Message['tone']>, IconName> = { ok: 'ok', danger: 'error' }

function ToastMessage({ message: { id, text, tone, action } }: { message: Shown }) {
  const [held, setHeld] = useState(false)
  useEffect(() => {
    if (held || tone === 'danger') return
    const timer = setTimeout(() => close(id), 6000)
    return () => clearTimeout(timer)
  }, [held, id, tone])

  return (
    <div
      className={styles['toast']}
      onPointerEnter={() => setHeld(true)}
      onPointerLeave={() => setHeld(false)}
      onFocus={() => setHeld(true)}
      onBlur={() => setHeld(false)}
    >
      {tone && (
        <span className={styles[tone]}>
          <Icon name={icons[tone]} />
        </span>
      )}
      <p className="server-text">{visibleText(text)}</p>
      {action && (
        <Button
          onClick={() => {
            close(id)
            action.onSelect()
          }}
        >
          {action.label}
        </Button>
      )}
      <IconButton icon="close" label="Close this message" onClick={() => close(id)} />
    </div>
  )
}
