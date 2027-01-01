import {
  type HTMLAttributes,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  useEffectEvent,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { Icon } from '../icons/Icon'
import { cx } from '../lib/cx'
import { isMac } from '../lib/keys'
import type { Point } from './Menu'
import styles from './VirtualList.module.css'

export interface Column<T> {
  id: string
  title: string
  /** A width of CSS grid, such as "minmax(120px, 1fr)" or "88px". */
  width: string
  align?: 'end'
  /** The column is left out while the list is narrower than this many pixels. */
  from?: number
  sortable?: boolean
  render: (item: T) => ReactNode
}

export interface Sort {
  column: string
  descending: boolean
}

type RowProps = Omit<
  HTMLAttributes<HTMLDivElement>,
  'id' | 'role' | 'style' | 'onMouseDown' | 'onClick' | 'onDoubleClick' | 'onContextMenu'
>

export interface VirtualListProps<T> {
  /** The name of the list for screen readers. */
  label: string
  items: readonly T[]
  columns: readonly Column<T>[]
  /** The identity of an item. The selection and the current row follow it when the items change. */
  keyOf: (item: T) => string
  /** The text that typing jumps to. Without it, letters do nothing. */
  textOf?: (item: T) => string
  /** The keys of the selected items. Without `onSelect`, nothing can be selected. */
  selected?: ReadonlySet<string>
  onSelect?: (selected: ReadonlySet<string>) => void
  /** Ctrl+A. Without it, `onSelect` gets all items that are there now. */
  onSelectAll?: () => void
  /** Enter or a double click. */
  onOpen?: (item: T) => void
  /** The space bar, in place of a change of the selection. With Ctrl or Shift it still does that: a Mac can keep the one with Ctrl for the next keyboard. */
  onSpace?: ((item: T) => void) | undefined
  /** Right click, the menu key or Shift+F10. The item is selected by then; null is the empty area. */
  onMenu?: (item: T | null, at: Point) => void
  /** Sees every key first. Call preventDefault for a key that the list must not use as well. */
  onKeyDown?: (event: KeyboardEvent<HTMLDivElement>) => void
  sort?: Sort
  onSort?: (sort: Sort) => void
  /** The current row at the start, for example the folder that the user comes back from. */
  initialKey?: string
  /** Makes a row the current one, once for every new object. The row has to be there by then. */
  goTo?: { key: string } | undefined
  /**
   * For a list that changes by itself: what the user looks at stays where it is on the screen when rows come or go
   * above it. This gets the key of a row that has to stay, or null at the top of the list.
   */
  onHold?: (key: string | null) => void
  /** More attributes for a row, for example to drag it. */
  rowProps?: (item: T) => RowProps
  /** What stands there without items. The caller knows whether the folder is really empty. */
  empty?: ReactNode
}

const spare = 8 // rows above and below what is visible
const none: ReadonlySet<string> = new Set()

/** What a click does with the selection. */
const howFor = ({ shiftKey, ctrlKey, metaKey }: MouseEvent) => (shiftKey ? 'extend' : ctrlKey || metaKey ? 'toggle' : 'only')

/** On a Mac, a click with Ctrl is the right click of whoever has one button. It must not take the row out of the selection that the menu is for. */
const isForMenu = ({ ctrlKey }: MouseEvent) => ctrlKey && isMac()

/**
 * A table that stays fast with tens of thousands of rows, because only the visible ones exist.
 * It works like a file manager: arrow keys, Page Up and Down, Home and End, Shift to extend
 * the selection, Ctrl or Cmd to change single rows, Ctrl+A, Space, and typing a name.
 *
 * It fills its parent, which must have a height. Give it another `key` for another folder.
 */
export function VirtualList<T>({
  label,
  items,
  columns,
  keyOf,
  textOf,
  selected = none,
  onSelect,
  onSelectAll,
  onOpen,
  onSpace,
  onMenu,
  onKeyDown,
  sort,
  onSort,
  initialKey,
  goTo,
  onHold,
  rowProps,
  empty,
}: VirtualListProps<T>) {
  const id = useId()
  const box = useRef<HTMLDivElement>(null)
  const [size, setSize] = useState({ width: 0, height: 0, row: 28 })
  const [first, setFirst] = useState(0)
  // The current row, by its key. The index is where to go on if the item has disappeared.
  const [current, setCurrent] = useState({ key: initialKey, index: -1 })
  const [known, setKnown] = useState(items) // the index is about these
  // Where a selection with Shift begins.
  const anchor = useRef<string | undefined>(initialKey)
  const typed = useRef({ text: '', at: 0 })
  const wasSelected = useRef(false)

  const indexes = useMemo(() => new Map(items.map((item, index) => [keyOf(item), index])), [items, keyOf])
  const place = current.key === undefined ? undefined : indexes.get(current.key)
  if (known !== items) {
    setKnown(items)
    // Rows can come and go above it. If it has gone itself, its place is that of the next one that is still there.
    const isThere = (item: T) => indexes.has(keyOf(item))
    const near = () => known.slice(current.index).find(isThere) ?? known.slice(0, current.index).findLast(isThere)
    const next = place === undefined && current.index >= 0 ? near() : undefined
    const index = next === undefined ? place : indexes.get(keyOf(next))
    if (index !== undefined && index !== current.index) setCurrent({ ...current, index })
  }
  const active = place ?? Math.min(current.index, items.length - 1)

  useLayoutEffect(() => {
    const element = box.current
    if (!element) return
    const measure = () => {
      const row = Number.parseInt(getComputedStyle(element).getPropertyValue('--row'), 10) || 28
      setSize({ width: element.clientWidth, height: element.clientHeight, row })
    }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(element)
    return () => observer.disconnect()
  }, [])

  const reveal = (index: number) => {
    const { row } = size
    const element = box.current
    if (!element || index < 0) return
    // The header lies over the first row of the visible part.
    const top = index * row
    if (top < element.scrollTop) element.scrollTop = top
    else if (top + 2 * row > element.scrollTop + element.clientHeight) {
      element.scrollTop = top + 2 * row - element.clientHeight
    }
    // The scroll event comes later, and until then there would be no rows to see.
    setFirst(Math.floor(element.scrollTop / row))
  }

  // Only once, when there are rows: later on, a change of the items must not move what is visible.
  const ready = size.height > 0 && active >= 0
  const revealed = useRef(false) // effects run again when a hidden screen comes back
  const revealActive = useEffectEvent(() => reveal(active))
  useLayoutEffect(() => {
    if (!ready || revealed.current) return
    revealed.current = true
    revealActive()
  }, [ready])

  const goThere = useEffectEvent((key: string) => {
    const index = indexes.get(key)
    if (index === undefined) return
    setCurrent({ key, index })
    anchor.current = key
    reveal(index)
  })
  const last = useRef(goTo) // that of another list is no wish for this one
  useLayoutEffect(() => {
    if (goTo && goTo !== last.current) goThere(goTo.key)
    last.current = goTo
  }, [goTo])

  // The next click must not hit another row than the one that the user sees there. Only at the top, with the
  // pointer somewhere else, new rows come into sight.
  const pointed = useRef<string | null>(null)
  const drawn = useRef(items)
  const lifted = useRef(0) // how far the list has gone away from its top by itself
  const stood = useRef(0) // where it was with the rows that are drawn
  const holdRows = () => {
    const element = box.current
    if (!element || !onHold) return
    const old = drawn.current
    drawn.current = items
    const isThere = (item: T) => indexes.has(keyOf(item))
    // With fewer rows, the browser has moved a list that was near its end to the new end already.
    const isCut = old !== items && element.scrollTop + element.clientHeight >= element.scrollHeight - 1
    const top = isCut ? Math.max(element.scrollTop, stood.current) : element.scrollTop
    const isAtTop = top === 0 || top === lifted.current
    const kept =
      old.find((item) => keyOf(item) === pointed.current && isThere(item)) ??
      (isAtTop ? undefined : old.slice(Math.floor(top / size.row)).find(isThere))
    if (kept !== undefined) {
      const by = (indexes.get(keyOf(kept)) ?? 0) - old.indexOf(kept)
      if (by !== 0) element.scrollTop = top + by * size.row
    } else if (isAtTop) element.scrollTop = 0
    stood.current = element.scrollTop
    lifted.current = isAtTop ? element.scrollTop : 0
    setFirst(Math.floor(element.scrollTop / size.row))
    onHold(kept === undefined ? null : keyOf(kept))
  }
  const holdNewRows = useEffectEvent(holdRows)
  // oxlint-disable-next-line react/exhaustive-effect-dependencies
  useLayoutEffect(() => holdNewRows(), [items])
  const point = (key: string | null) => {
    pointed.current = key
    holdRows()
  }

  /** The first row becomes the current one, but nothing is selected without the user. */
  const begin = () => {
    const top = items[0]
    if (!top) return
    setCurrent((now) =>
      now.index < 0 && (now.key === undefined || !indexes.has(now.key)) ? { key: keyOf(top), index: 0 } : now,
    )
  }
  // The focus is there before the rows, when a folder was opened with the keyboard.
  const hasRows = items.length > 0
  const beginWithFocus = useEffectEvent(() => {
    if (document.activeElement === box.current) begin()
  })
  useLayoutEffect(() => {
    if (hasRows) beginWithFocus()
  }, [hasRows])

  const visible = columns.filter((column) => column.from === undefined || size.width === 0 || size.width >= column.from)
  const template = { gridTemplateColumns: visible.map((column) => column.width).join(' ') }

  const height = size.height || 600 // no size is known in a test
  const from = Math.max(0, Math.min(first, items.length - 1) - spare)
  const to = Math.min(items.length, first + Math.ceil(height / size.row) + spare)
  const rows = Array.from({ length: Math.max(0, to - from) }, (_, n) => from + n)
  // The current row has to exist, because the list tells screen readers about it by its id.
  if (active >= 0 && active < from) rows.unshift(active)
  if (active >= to) rows.push(active)

  const range = (a: number, b: number) => items.slice(Math.min(a, b), Math.max(a, b) + 1).map(keyOf)

  /** Makes a row the current one and changes the selection as the held keys say. */
  const go = (index: number, how: 'only' | 'extend' | 'toggle' | 'move') => {
    const item = items[index]
    if (!item) return
    const key = keyOf(item)
    setCurrent({ key, index })
    if (how === 'extend') {
      const start = (anchor.current === undefined ? undefined : indexes.get(anchor.current)) ?? Math.max(active, 0)
      anchor.current = keyOf(items[start] ?? item)
      onSelect?.(new Set(range(start, index)))
      return
    }
    if (how === 'move') return
    anchor.current = key
    if (how === 'only') onSelect?.(new Set([key]))
    else {
      const next = new Set(selected)
      if (!next.delete(key)) next.add(key)
      onSelect?.(next)
    }
  }

  const handleKey = (event: KeyboardEvent<HTMLDivElement>) => {
    onKeyDown?.(event)
    if (event.defaultPrevented || event.target !== event.currentTarget) return
    const command = event.ctrlKey || event.metaKey
    const page = Math.max(1, Math.floor(height / size.row) - 2)
    const next = {
      ArrowDown: active + 1,
      ArrowUp: active < 0 ? 0 : active - 1,
      PageDown: active + page,
      PageUp: active - page,
      Home: 0,
      End: items.length - 1,
    }[event.key]
    const item = items[active]

    if (next !== undefined && !event.altKey) {
      if (items.length === 0) return
      const index = Math.max(0, Math.min(items.length - 1, next))
      go(index, event.shiftKey ? 'extend' : command ? 'move' : 'only')
      reveal(index)
    } else if (event.key === 'Enter' && item) {
      onOpen?.(item)
    } else if (event.key === ' ' && Date.now() - typed.current.at > 700) {
      if (item && onSpace && !event.ctrlKey && !event.shiftKey) {
        if (!event.repeat) onSpace(item) // or what it opens would come and go as long as somebody holds the key
      } else if (item) go(active, 'toggle')
    } else if (command && event.key.toLowerCase() === 'a') {
      if (onSelectAll) onSelectAll()
      else onSelect?.(new Set(items.map(keyOf)))
    } else if (event.key === 'Escape' && selected.size > 0) {
      onSelect?.(none)
    } else if (event.key === 'ContextMenu' || (event.key === 'F10' && event.shiftKey)) {
      const row = document.getElementById(`${id}-${active}`)?.getBoundingClientRect()
      const at = row ?? event.currentTarget.getBoundingClientRect()
      onMenu?.(item ?? null, { x: at.left + 24, y: at.top + size.row })
    } else if (textOf && event.key.length === 1 && !command && !event.altKey) {
      const index = search(event.key, textOf)
      if (index >= 0) {
        go(index, 'only')
        reveal(index)
      }
    } else {
      return
    }
    event.preventDefault()
  }

  /** The next item that begins with what was typed shortly after each other. */
  const search = (letter: string, text: (item: T) => string): number => {
    const now = Date.now()
    const before = now - typed.current.at > 700 ? '' : typed.current.text
    typed.current = { text: before + letter.toLocaleLowerCase(), at: now }
    const wanted = typed.current.text
    // A new word begins after the current row, so that one letter goes through all of its names.
    const start = Math.max(0, before === '' ? active + 1 : active)
    const matches = (item: T) => text(item).toLocaleLowerCase().startsWith(wanted)
    const after = items.slice(start).findIndex(matches)
    return after >= 0 ? start + after : items.findIndex(matches)
  }

  const press = (event: MouseEvent, index: number, key: string) => {
    if (event.button !== 0 || isForMenu(event)) return
    const how = howFor(event)
    wasSelected.current = selected.has(key)
    // A row that is selected already may be the beginning of dragging all of them, also with a key held.
    if (!wasSelected.current) go(index, how)
    else if (how === 'only') go(index, 'move')
  }
  const release = (event: MouseEvent, index: number) => {
    if (wasSelected.current && !isForMenu(event)) go(index, howFor(event))
  }

  return (
    <div
      ref={box}
      role="grid"
      aria-label={label}
      aria-rowcount={items.length + 1}
      aria-colcount={visible.length}
      aria-multiselectable={onSelect ? true : undefined}
      aria-activedescendant={active >= 0 ? `${id}-${active}` : undefined}
      tabIndex={0}
      className={styles['list']}
      onKeyDown={handleKey}
      onFocus={(event) => {
        // If the focus came with a click, that row is the current one already.
        if (event.target === event.currentTarget) begin()
      }}
      onScroll={(event) => {
        setFirst(Math.floor(event.currentTarget.scrollTop / size.row))
        holdRows()
      }}
      onContextMenu={(event) => {
        if (!onMenu) return
        event.preventDefault()
        onMenu(null, { x: event.clientX, y: event.clientY })
      }}
    >
      <div role="row" aria-rowindex={1} className={styles['header']} style={template}>
        {visible.map((column) => {
          const sorted = sort?.column === column.id
          const direction = sort?.descending ? 'descending' : 'ascending'
          return (
            <div
              key={column.id}
              role="columnheader"
              aria-sort={sorted ? direction : undefined}
              className={cx(styles['cell'], column.align && styles[column.align])}
            >
              {column.sortable && onSort ? (
                <button
                  type="button"
                  onClick={() => onSort({ column: column.id, descending: sorted && !sort.descending })}
                >
                  <span>{column.title}</span>
                  {sorted && <Icon name={sort.descending ? 'chevronDown' : 'chevronUp'} />}
                </button>
              ) : (
                <span>{column.title}</span>
              )}
            </div>
          )
        })}
      </div>
      {items.length === 0 && <div className={styles['empty']}>{empty}</div>}
      {/* A click next to the rows is only for the mouse; Escape does the same. */}
      {/* oxlint-disable-next-line jsx-a11y/no-noninteractive-element-interactions */}
      <div
        role="rowgroup"
        hidden={items.length === 0}
        className={styles['rows']}
        style={{ height: items.length * size.row }}
        onPointerLeave={() => point(null)}
        onMouseDown={(event) => {
          if (event.button === 0 && event.target === event.currentTarget) onSelect?.(none)
        }}
      >
        {rows.map((index) => {
          const item = items[index]
          if (item === undefined) return null
          const key = keyOf(item)
          const more = rowProps?.(item)
          return (
            // The keys are handled by the list, which has the focus.
            // oxlint-disable-next-line jsx-a11y/click-events-have-key-events
            <div
              key={key}
              {...more}
              role="row"
              id={`${id}-${index}`}
              aria-rowindex={index + 2}
              aria-selected={onSelect ? selected.has(key) : undefined}
              className={cx(styles['row'], index === active && styles['active'], more?.className)}
              style={{ ...template, top: index * size.row }}
              onPointerEnter={() => point(key)}
              onMouseDown={(event) => press(event, index, key)}
              onClick={(event) => release(event, index)}
              onDoubleClick={() => onOpen?.(item)}
              onContextMenu={(event) => {
                if (!onMenu) return
                event.preventDefault()
                event.stopPropagation()
                go(index, selected.has(key) ? 'move' : 'only')
                onMenu(item, { x: event.clientX, y: event.clientY })
              }}
            >
              {visible.map((column) => (
                <div key={column.id} role="gridcell" className={cx(styles['cell'], column.align && styles[column.align])}>
                  {column.render(item)}
                </div>
              ))}
            </div>
          )
        })}
      </div>
    </div>
  )
}
