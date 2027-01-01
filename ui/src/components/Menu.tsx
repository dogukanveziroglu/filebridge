import {
  type KeyboardEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useRef,
  useState,
} from 'react'
import { Icon, type IconName } from '../icons/Icon'
import { cx } from '../lib/cx'
import { keysText } from '../lib/keys'
import { Button, IconButton } from './Button'
import styles from './Menu.module.css'

export type MenuItem =
  | 'separator'
  | {
      label: string
      icon?: IconName
      /** Shown on the right, such as "Ctrl+C", which becomes "⌘C" on a Mac. The screen itself has to react to the key. */
      shortcut?: string
      danger?: boolean
      disabled?: boolean
      /** For an item that is one of several choices. */
      checked?: boolean
      onSelect: () => void
    }

export interface Point {
  x: number
  y: number
}

/**
 * An open menu at a point or below an element. It takes the focus and gives it back when it
 * closes. Most screens use MenuButton or useContextMenu instead.
 */
export function Menu({
  label,
  items,
  at,
  onClose,
}: {
  label: string
  items: readonly MenuItem[]
  at: Point | HTMLElement
  onClose: () => void
}) {
  const menu = useRef<HTMLDivElement>(null)
  const typed = useRef({ text: '', at: 0 })
  const close = useEffectEvent(onClose)

  useLayoutEffect(() => {
    const element = menu.current
    if (!element) return
    const before = document.activeElement
    // The top layer: a parent with "overflow: hidden" or a dialog cannot cut it off.
    element.showPopover()
    place(element, at)
    element.querySelector<HTMLElement>('[role^="menuitem"]:not([aria-disabled="true"])')?.focus()
    return () => {
      if (before instanceof HTMLElement && element.contains(document.activeElement)) before.focus()
    }
  }, [at])

  useEffect(() => {
    const outside = (event: Event) => {
      // A click on its own button closes the menu too, but the button does that.
      const own = [menu.current, at].some(
        (part) => part instanceof HTMLElement && event.target instanceof Node && part.contains(event.target),
      )
      if (!own) close()
    }
    const gone = () => close()
    document.addEventListener('pointerdown', outside, true)
    document.addEventListener('scroll', outside, true)
    window.addEventListener('resize', gone)
    window.addEventListener('blur', gone)
    return () => {
      document.removeEventListener('pointerdown', outside, true)
      document.removeEventListener('scroll', outside, true)
      window.removeEventListener('resize', gone)
      window.removeEventListener('blur', gone)
    }
  }, [at])

  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    event.stopPropagation() // the keys belong to the menu and not to the list below it
    const all = [...event.currentTarget.querySelectorAll<HTMLElement>('[role^="menuitem"]')]
    const now = all.findIndex((item) => item === document.activeElement)
    const next = { ArrowDown: now + 1, ArrowUp: now === -1 ? -1 : now - 1, Home: 0, End: -1 }[event.key]
    if (next !== undefined) {
      event.preventDefault()
      all.at(next % all.length)?.focus()
    } else if (event.key === 'Escape' || event.key === 'Tab') {
      event.preventDefault()
      onClose()
    } else if (event.key.length === 1 && event.key !== ' ' && !event.ctrlKey && !event.metaKey) {
      const fresh = event.timeStamp - typed.current.at > 700
      typed.current = { text: (fresh ? '' : typed.current.text) + event.key.toLowerCase(), at: event.timeStamp }
      all.find((item) => item.textContent.toLowerCase().startsWith(typed.current.text))?.focus()
    }
  }

  return (
    <div ref={menu} popover="manual" role="menu" aria-label={label} tabIndex={-1} className={styles['menu']} onKeyDown={onKeyDown}>
      {items.map((item, index) =>
        item === 'separator' ? (
          // The items of a menu have no other identity than their place.
          <hr key={index} />
        ) : (
          <button
            key={index}
            type="button"
            role={item.checked === undefined ? 'menuitem' : 'menuitemradio'}
            aria-checked={item.checked}
            aria-disabled={item.disabled || undefined}
            tabIndex={-1}
            className={cx(item.danger && styles['danger'])}
            onPointerMove={(event) => event.currentTarget.focus({ preventScroll: true })}
            onClick={() => {
              if (item.disabled) return
              // First, so that a dialog that opens now gives the focus back to the right place.
              onClose()
              item.onSelect()
            }}
          >
            {item.checked === undefined ? item.icon ? <Icon name={item.icon} /> : <i /> : item.checked ? <Icon name="check" /> : <i />}
            <span>{item.label}</span>
            {item.shortcut && <kbd>{keysText(item.shortcut)}</kbd>}
          </button>
        ),
      )}
    </div>
  )
}

/** Keeps the menu inside the window, and above the button when there is no room below it. */
function place(menu: HTMLElement, at: Point | HTMLElement): void {
  const { offsetWidth: width, offsetHeight: height } = menu
  const margin = 4
  let x: number
  let y: number
  if (at instanceof HTMLElement) {
    const box = at.getBoundingClientRect()
    x = box.left + width + margin > window.innerWidth ? box.right - width : box.left
    y = box.bottom + 2
    if (y + height + margin > window.innerHeight && box.top - height - 2 > 0) y = box.top - height - 2
  } else {
    x = at.x
    y = at.y + height + margin > window.innerHeight && at.y - height > 0 ? at.y - height : at.y
  }
  menu.style.left = `${Math.max(margin, Math.min(x, window.innerWidth - width - margin))}px`
  menu.style.top = `${Math.max(margin, Math.min(y, window.innerHeight - height - margin))}px`
}

/** A button that opens a menu. With `iconOnly`, the label is a tooltip. */
export function MenuButton({
  label,
  icon,
  iconOnly = false,
  items,
  variant,
  disabled,
}: {
  label: string
  icon?: IconName
  iconOnly?: boolean
  items: readonly MenuItem[]
  variant?: 'primary' | 'quiet'
  disabled?: boolean
}) {
  const [at, setAt] = useState<HTMLElement | null>(null)
  const common = {
    'aria-haspopup': 'menu' as const,
    'aria-expanded': at !== null,
    disabled,
    onClick: (event: { currentTarget: HTMLElement }) => setAt(at ? null : event.currentTarget),
    onKeyDown: (event: KeyboardEvent<HTMLElement>) => {
      if (event.key !== 'ArrowDown') return
      event.preventDefault()
      setAt(event.currentTarget)
    },
  }
  return (
    <>
      {iconOnly ? (
        <IconButton {...common} icon={icon ?? 'more'} label={label} />
      ) : (
        <Button {...common} {...(icon && { icon })} {...(variant && { variant })}>
          {label}
          <Icon name="chevronDown" />
        </Button>
      )}
      {at && <Menu label={label} items={items} at={at} onClose={() => setAt(null)} />}
    </>
  )
}

/**
 * A menu for a list or an area. Call `open` with a point and the items, for example from
 * `onMenu` of VirtualList, and render `element` anywhere in the same component.
 */
export function useContextMenu(label: string): {
  open: (at: Point, items: readonly MenuItem[]) => void
  element: ReactNode
} {
  const [shown, setShown] = useState<{ at: Point; items: readonly MenuItem[] } | null>(null)
  const open = useCallback((at: Point, items: readonly MenuItem[]) => setShown({ at, items }), [])
  const element = shown && <Menu label={label} items={shown.items} at={shown.at} onClose={() => setShown(null)} />
  return { open, element }
}
