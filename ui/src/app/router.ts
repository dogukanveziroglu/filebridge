import { type MouseEvent, useSyncExternalStore } from 'react'

export const screens = ['files', 'transfers', 'jobs', 'trash', 'unsent', 'shared', 'connections'] as const
export type ScreenName = (typeof screens)[number]

// An address is "/files?left=..."; what stands after "?" belongs to the screen alone. Names of
// files must stay behind the "?", because the engine takes a path like "/a.txt" for a file of
// the web screens.
//
// All screens stay alive while another one is visible, so each has its own last address. The
// links of the navigation lead back to it.
const queries: Record<ScreenName, URLSearchParams> = {
  files: new URLSearchParams(),
  transfers: new URLSearchParams(),
  jobs: new URLSearchParams(),
  trash: new URLSearchParams(),
  unsent: new URLSearchParams(),
  shared: new URLSearchParams(),
  connections: new URLSearchParams(),
}
let screen: ScreenName = 'files'
let steps = 0
const listeners = new Set<() => void>()

function read(): void {
  steps++
  const name = window.location.pathname.slice(1)
  screen = screens.find((each) => each === name) ?? 'files'
  if (queries[screen].toString() !== window.location.search.slice(1)) {
    queries[screen] = new URLSearchParams(window.location.search)
  }
  for (const listener of listeners) listener()
}

function subscribe(listener: () => void): () => void {
  if (listeners.size === 0) window.addEventListener('popstate', read)
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
    if (listeners.size === 0) window.removeEventListener('popstate', read)
  }
}

read()

export type Query = Record<string, string | null | undefined>

/** The address of a screen, for a link. Without a query, it is the last one of that screen. */
export function addressOf(name: ScreenName, query?: Query): string {
  const text = (query ? paramsOf(query) : queries[name]).toString()
  return `/${name}${text && `?${text}`}`
}

function paramsOf(query: Query): URLSearchParams {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query)) {
    if (value !== null && value !== undefined) params.set(key, value)
  }
  return params
}

/**
 * Goes to a screen. With `replace`, the back button does not return to the address before,
 * which is right for small changes such as a filter.
 */
export function navigate(name: ScreenName, query?: Query, options: { replace?: boolean } = {}): void {
  const address = addressOf(name, query)
  if (address !== window.location.pathname + window.location.search) {
    if (options.replace) window.history.replaceState(null, '', address)
    else window.history.pushState(null, '', address)
  }
  read()
}

/**
 * Tells later whether the user is still there, and has not even gone away and come back. The end of something that takes time must
 * not pull anybody back.
 */
export function stay(): () => boolean {
  const before = steps
  return () => steps === before
}

/**
 * Gives a screen another address, or its first one again. If the user is on another screen, they stay there: the end
 * of something that takes time must not pull them back.
 */
export function reset(name: ScreenName, query: Query = {}, options = { replace: true }): void {
  if (screen === name) return navigate(name, query, options)
  queries[name] = paramsOf(query)
  for (const listener of listeners) listener()
}

/**
 * Ends a way through a screen that has begun on another one: that one takes its place again. If the user has gone on
 * meanwhile, they stay where they are.
 */
export function returnTo(name: ScreenName, from: ScreenName): void {
  if (screen === from) navigate(name, undefined, { replace: true })
}

/** The visible screen. */
export function useScreen(): ScreenName {
  return useSyncExternalStore(subscribe, () => screen)
}

/** The part of the address after "?" of one screen, also while another screen is visible. */
export function useQuery(name: ScreenName): URLSearchParams {
  return useSyncExternalStore(subscribe, () => queries[name])
}

/**
 * The properties of a link to a screen: it works like any link, but without loading the page. `onFollow` is
 * called when the user goes there, and not for a new tab.
 */
export function linkTo(name: ScreenName, query?: Query, onFollow?: () => void) {
  return {
    href: addressOf(name, query),
    onClick: (event: MouseEvent) => {
      if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return
      event.preventDefault()
      onFollow?.()
      navigate(name, query)
    },
  }
}
