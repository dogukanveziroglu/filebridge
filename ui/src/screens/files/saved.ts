import type { Sort } from '../../components/VirtualList'
import type { OnConflict } from '../../engine/types'
import { readSetting, writeSetting } from '../../lib/storage'
import { noTrail, placeText, readPlace, type Side, type Trail } from './place'

/** What a pane keeps when the page is loaded again. */
export interface SavedPane {
  trail: Trail
  sort: Sort
  showHidden: boolean
  /** The text of the filter, and the place that it belongs to. */
  filter: { place: string; text: string }
}

/** What to do with a name that exists, as the user can choose it. */
export type Rule = Exclude<OnConflict, 'fail'>

/** The rules that replace nothing. */
export type SafeRule = Exclude<Rule, 'replace' | 'update'>

/**
 * The rule for everything that must not replace a file while somebody has chosen that: a move, a drop, which can
 * be a slip of the hand, and a copy to another folder. A page that is loaded again begins with it too.
 */
export const safeRule = (rule: Rule): SafeRule => (rule === 'skip' ? 'skip' : 'keep_both')

export type Saved = Record<Side, SavedPane> & { active: Side; onConflict: SafeRule }

/** A window without anything of its own is new. It begins where the last one was, which only the engine knows. */
export type Loaded = Saved & { isNew: boolean }

// The whole state is in the session, like the token. How the lists look has no names in it, and the browser keeps it for the next tab too.
// Where the last window was, the engine keeps, which has the names of all folders anyway, see `useShown`.
const key = 'filebridge.files'
const setting = 'files'

export function load(): Loaded {
  const session = parse(readSession())
  const value = isObject(session) ? session : parse(readSetting(setting))
  return {
    left: readPane(get(value, 'left')),
    right: readPane(get(value, 'right')),
    active: get(value, 'active') === 'right' ? 'right' : 'left',
    onConflict: get(value, 'onConflict') === 'skip' ? 'skip' : 'keep_both',
    isNew: !isObject(session),
  }
}

const look = ({ sort, showHidden }: SavedPane) => ({ sort, showHidden })

export function save({ left, right, active, onConflict }: Saved): void {
  const whole = (pane: SavedPane) => ({
    ...look(pane),
    filter: pane.filter,
    places: pane.trail.places.map(placeText),
    at: pane.trail.at,
  })
  try {
    sessionStorage.setItem(key, JSON.stringify({ left: whole(left), right: whole(right), active, onConflict }))
  } catch {
    // Without storage, the address still has both places.
  }
  writeSetting(setting, JSON.stringify({ left: look(left), right: look(right) }))
}

// The stored text can come from another version of the page, so nothing in it is certain.

function readPane(value: unknown): SavedPane {
  const stored = get(get(value, 'sort'), 'column')
  // The hits of a search also have the column "folder". The direction means nothing without its column.
  const column = stored === 'name' || stored === 'size' || stored === 'mtime' ? stored : null
  const filter = get(value, 'filter')
  return {
    trail: readTrail(get(value, 'places'), get(value, 'at')),
    sort: {
      column: column ?? 'name',
      descending: column !== null && get(get(value, 'sort'), 'descending') === true,
    },
    showHidden: get(value, 'showHidden') === true,
    filter: { place: text(get(filter, 'place')), text: text(get(filter, 'text')) },
  }
}

function readTrail(value: unknown, at: unknown): Trail {
  const places = Array.isArray(value) ? value.map((each) => readPlace(text(each))) : []
  const known = places.filter((place) => place !== null)
  if (known.length !== places.length || typeof at !== 'number' || !known[at]) return noTrail
  return { places: known, at, from: null }
}

function readSession(): string | null {
  try {
    return sessionStorage.getItem(key)
  } catch {
    return null
  }
}

function parse(json: string | null): unknown {
  try {
    return JSON.parse(json ?? 'null')
  } catch {
    return null
  }
}

const isObject = (value: unknown): value is object => typeof value === 'object' && value !== null
const get = (value: unknown, name: string): unknown => (isObject(value) ? Reflect.get(value, name) : undefined)
const text = (value: unknown): string => (typeof value === 'string' ? value : '')
