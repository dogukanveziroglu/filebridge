import { useSyncExternalStore } from 'react'
import { readSetting, writeSetting } from '../lib/storage'

export type Theme = 'system' | 'light' | 'dark'

let theme: Theme = 'system'
const listeners = new Set<() => void>()

/** Changes the colours now and for later visits. */
export function setTheme(next: Theme): void {
  theme = next
  writeSetting('theme', next)
  apply()
  for (const listener of listeners) listener()
}

/** Call it before anything is drawn. */
export function loadTheme(): void {
  const saved = readSetting('theme')
  theme = saved === 'light' || saved === 'dark' ? saved : 'system'
  apply()
}

function apply(): void {
  // Without the attribute, the style sheet follows the system.
  if (theme === 'system') delete document.documentElement.dataset['theme']
  else document.documentElement.dataset['theme'] = theme
}

export function useTheme(): Theme {
  return useSyncExternalStore(
    (listener) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    () => theme,
  )
}
