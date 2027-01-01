import type { Connection, Location } from '../../engine/types'
import { isWithin } from '../../lib/paths'

export const sides = ['left', 'right'] as const
export type Side = (typeof sides)[number]

// Where a pane is: a folder of a connection. The path is relative to the root of the
// connection, and the empty path is the root itself.

/** The form of a place in the address: "local:home/user". The id of a connection has no colon. */
export function placeText({ connection, path }: Location): string {
  return `${connection}:${path}`
}

/** Where a pane begins when somebody chooses a connection. */
export function startOf({ id, start, home = '' }: Connection): Location {
  return { connection: id, path: start || home }
}

export function readPlace(text: string | null): Location | null {
  const end = text?.indexOf(':') ?? -1
  return text === null || end < 1 ? null : { connection: text.slice(0, end), path: text.slice(end + 1) }
}

export function samePlace(a: Location | null, b: Location | null): boolean {
  return a?.connection === b?.connection && a?.path === b?.path
}

export function parentOf(path: string): string {
  return path.slice(0, Math.max(0, path.lastIndexOf('/')))
}

export function nameOf(path: string): string {
  return path.slice(path.lastIndexOf('/') + 1)
}

/** The path of something with this name in a folder. */
export function pathIn({ path }: Location, name: string): string {
  return path === '' ? name : `${path}/${name}`
}

interface Named {
  place: Location | null
  /** The connection in words. */
  server: string
}

/**
 * What the panes are called: "Backup server: Contracts". Always with the connection, because a
 * backup has folders of the same name on both sides, and with the whole path if even that is
 * the same.
 */
export function paneNames(panes: Record<Side, Named>): Record<Side, string> {
  const name = ({ place, server }: Named, whole: boolean) =>
    place?.path ? `${server}: ${whole ? place.path : nameOf(place.path)}` : server
  const whole = name(panes.left, false) === name(panes.right, false)
  return { left: name(panes.left, whole), right: name(panes.right, whole) }
}

/** Every folder on the way to `path`, without the root. */
export function stepsTo(path: string): string[] {
  if (path === '') return []
  const names = path.split('/')
  return names.map((_, index) => names.slice(0, index + 1).join('/'))
}

/** The root without a slash at the end, or null if the connection does not say where it begins. */
function base(root: string): string | null {
  return root.startsWith('/') ? root.replace(/\/+$/, '') : null
}

/** What the path field shows: the whole path on the server, if it is known. */
export function fieldText(path: string, root: string): string {
  const start = base(root)
  if (start === null) return path
  return path === '' ? start || '/' : `${start}/${path}`
}

/**
 * The path that somebody has typed, or null if it is outside of the root. Only slashes at the
 * end are taken away; whether the rest is a good path is for the engine to say.
 *
 * Only this computer has a `home`. There `~` is the home folder, as in a terminal. On Windows it has no root, but drives: other programs write
 * a path as `C:\Users`, and the Explorer copies it with quotation marks. On a server, all of that can be the name of a folder.
 */
export function readField(text: string, root: string, home?: string): string | null {
  const path = (home === undefined ? text : readHere(text, root, home)).replace(/\/+$/, '')
  if (!path.startsWith('/')) return path
  const start = base(root)
  if (start === null || !path.startsWith(`${start}/`)) return path === start ? '' : null
  return path.slice(start.length + 1)
}

function readHere(text: string, root: string, home: string): string {
  const typed = root === '' ? text.replace(/^"([^"]*)"$/, '$1') : text
  const path = root === '' && /^([a-z]:|~)\\/i.test(typed) ? typed.replaceAll('\\', '/') : typed
  return home !== '' && /^~(\/|$)/.test(path) ? home + path.slice(1) : path
}

/** Why a typed path is outside of the root. */
export function outsideText(root: string): string {
  return root.startsWith('/')
    ? `This connection only reaches what is in ${root}.`
    : 'Leave out the slash at the start: paths begin in the folder that the connection opens.'
}

/** The places that a pane has shown, for its back and forward buttons. */
export interface Trail {
  places: readonly Location[]
  at: number
  /** The place before this one, so that the list can go back to the folder it was opened from. */
  from: Location | null
}

const most = 50

export const noTrail: Trail = { places: [], at: -1, from: null }

export function placeAt({ places, at }: Trail): Location | null {
  return places[at] ?? null
}

/** Goes to a new place and forgets what was ahead. */
export function visit(trail: Trail, place: Location): Trail {
  const from = placeAt(trail)
  if (samePlace(from, place)) return trail
  const places = [...trail.places.slice(0, trail.at + 1), place].slice(-most)
  return { places, at: places.length - 1, from }
}

export function step(trail: Trail, by: -1 | 1): Trail {
  const at = trail.at + by
  return trail.places[at] ? { places: trail.places, at, from: placeAt(trail) } : trail
}

/** Puts another place where one is that does not exist any more, or the way back would always end there. */
export function without({ places, at, from }: Trail, gone: Location, instead: Location): Trail {
  const next: Location[] = []
  let now = -1
  for (const [n, place] of places.entries()) {
    const other = samePlace(place, gone) ? instead : place
    if (!samePlace(next.at(-1) ?? null, other)) next.push(other)
    if (n === at) now = next.length - 1
  }
  return { places: next, at: now, from }
}

/** Follows a change of the address, which can also be the back button of the browser. */
export function follow(trail: Trail, place: Location): Trail {
  for (const by of [-1, 1] as const) {
    const next = step(trail, by)
    if (next !== trail && samePlace(placeAt(next), place)) return next
  }
  return visit(trail, place)
}

/** The path of the folder in the current place that the pane was in or below before. */
export function cameFrom(trail: Trail): string | null {
  const place = placeAt(trail)
  const { from } = trail
  if (!place || from?.connection !== place.connection) return null
  if (from.path === place.path || !isWithin(place.path, from.path)) return null
  return stepsTo(from.path)[stepsTo(place.path).length] ?? null
}
