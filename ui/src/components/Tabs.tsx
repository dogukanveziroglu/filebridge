import { type KeyboardEvent, type ReactNode, useId, useRef } from 'react'
import styles from './Tabs.module.css'

export interface Tab<Id extends string> {
  id: Id
  label: string
  /** For a number, such as how many files have failed. */
  extra?: ReactNode
}

interface TabListProps<Id extends string> {
  label: string
  tabs: readonly Tab<Id>[]
  value: Id
  onChange: (id: Id) => void
}

/** A row of tabs and the panel of the selected one, which is `children`. */
export function Tabs<Id extends string>({ children, ...list }: TabListProps<Id> & { children: ReactNode }) {
  const id = useId()
  return (
    <div className={styles['tabs']}>
      <TabList {...list} id={id} />
      <div {...panelProps(id, list.value)} className={styles['panel']}>
        {children}
      </div>
    </div>
  )
}

/** What makes an element the panel of a TabList with the same `id`. */
export function panelProps(id: string, value: string) {
  return { role: 'tabpanel', id: `${id}-panel`, 'aria-labelledby': `${id}-${value}` }
}

/** Only the row of tabs, for a panel that is not always one. */
export function TabList<Id extends string>({ id, label, tabs, value, onChange }: TabListProps<Id> & { id: string }) {
  const list = useRef<HTMLDivElement>(null)

  const onKeyDown = (event: KeyboardEvent) => {
    const now = tabs.findIndex((tab) => tab.id === value)
    const next = { ArrowRight: now + 1, ArrowLeft: now - 1, Home: 0, End: tabs.length - 1 }[event.key]
    if (next === undefined) return
    event.preventDefault()
    const tab = tabs.at(next % tabs.length)
    if (!tab) return
    onChange(tab.id)
    list.current?.querySelector<HTMLElement>(`[data-tab="${tab.id}"]`)?.focus()
  }

  return (
    <div ref={list} role="tablist" tabIndex={-1} aria-label={label} className={styles['list']} onKeyDown={onKeyDown}>
      {tabs.map((tab) => (
        <button
          key={tab.id}
          type="button"
          role="tab"
          id={`${id}-${tab.id}`}
          data-tab={tab.id}
          aria-selected={tab.id === value}
          aria-controls={`${id}-panel`}
          tabIndex={tab.id === value ? 0 : -1}
          onClick={() => onChange(tab.id)}
        >
          <span className={styles['label']}>{tab.label}</span>
          {tab.extra !== undefined && <span className={styles['extra']}>{tab.extra}</span>}
        </button>
      ))}
    </div>
  )
}
