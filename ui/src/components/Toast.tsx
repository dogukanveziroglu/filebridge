import { useEffect, useState, useSyncExternalStore } from 'react'
import { type EngineError, errorTitle } from '../engine/errors'
import { Icon, type IconName } from '../icons/Icon'
import { cx } from '../lib/cx'
import { sentence, visibleText } from '../lib/text'
import { Button, IconButton } from './Button'
import styles from './Toast.module.css'

interface Message {
  text: string
  tone?: 'ok' | 'danger'
  /** `to` names what it leads to. Without that, nobody knows whether it is the one of another message with the same text. */
  action?: { label: string; onSelect: () => void; to?: string }
}

/** `said` grows with every message, so the smallest one was said the longest time ago. */
type Shown = Message & { id: number; said: number }

/** There is room for so many. */
const most = 4

let shown: readonly Shown[] = []
let last = 0
const listeners = new Set<() => void>()

function set(next: readonly Shown[]) {
  shown = next
  for (const listener of listeners) listener()
}

/**
 * Says shortly that something has happened. Errors stay until the user closes them, the rest
 * goes away by itself, so never put something there that is not visible elsewhere. The result takes the message away
 * again, for something that does not stay true.
 */
export function toast(message: Message): () => void {
  // Whoever tries the same again gets the same answer, and needs it only once. It keeps its id, and with that the focus.
  const same = shown.find((each) => isSame(each, message))
  const said = ++last
  if (same) set(shown.map((each) => (each === same ? { ...message, id: same.id, said } : each)))
  else {
    const oldest = shown.length < most ? undefined : Math.min(...shown.map((each) => each.said))
    set([...shown.filter((each) => each.said !== oldest), { ...message, id: said, said }])
  }
  // If somebody has said it once more, it is still true.
  return () => set(shown.filter((each) => each.said !== said))
}

/** The same words can be about two things, and then each action is needed. */
function isSame(one: Message, other: Message): boolean {
  if (one.text !== other.text) return false
  return one.action === undefined ? other.action === undefined : one.action.to !== undefined && one.action.to === other.action?.to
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

function ToastMessage({ message: { id, said, text, tone, action } }: { message: Shown }) {
  const [held, setHeld] = useState(false)
  useEffect(() => {
    if (held || tone === 'danger') return
    const timer = setTimeout(() => close(id), 6000)
    return () => clearTimeout(timer)
    // oxlint-disable-next-line react/exhaustive-effect-dependencies
  }, [held, id, tone, said])

  return (
    <div
      className={cx(styles['toast'], action && styles['offers'])}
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
      {/* Screen readers say it again only if it is a new one. */}
      <p key={said} className="server-text">
        {visibleText(text)}
      </p>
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
