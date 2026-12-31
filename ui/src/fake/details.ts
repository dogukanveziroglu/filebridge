import { groupKey } from '../screens/connections/order'
import type { Connection, ConnectionChange } from '../engine/types'
import { Failure } from './fail'

// What a person has chosen for a connection beside its options. It follows internal/connection/details.go.

const letters = (text: string) => Array.from(text).length

/** A name without the space around it, or why nobody can use it. */
export function cleanName(what: string, field: string, name: string, most: number): string {
  const clean = name.trim()
  const why =
    clean === ''
      ? 'is empty'
      : letters(clean) > most
        ? `is too long; it can have ${most} characters`
        : /\p{Cc}/u.test(clean)
          ? 'contains a control character'
          : /[\uFFFD\p{Cs}]/u.test(clean) // half of a pair becomes the first one on its way to the engine
            ? 'is not valid text'
            : null
  if (why !== null) throw new Failure('bad_request', `${what} ${why}`, { field })
  return clean
}

export function cleanLabel(label: string): string {
  if (label.trim() === '') throw new Failure('bad_request', 'a connection needs a label', { field: 'label' })
  return cleanName('the label', 'label', label, 100)
}

/** The change as it is saved. All of it is checked before anything is saved. */
export function tidy(connection: Pick<Connection, 'id' | 'type'>, change: ConnectionChange, all: readonly Connection[]): Partial<Connection> {
  const { label, note, groups, start, download_to: downloadTo } = change
  const refuse = (field: string, why: string) => new Failure('bad_request', why, { field })
  for (const [field, folder] of Object.entries({ start, download_to: downloadTo })) {
    if (!folder) continue
    if (connection.type === 'ssh') throw refuse(field, `this connection has no folders, because it only leads to other servers; leave ${field} out`)
    const parts = (field === 'start' ? folder : folder.replace(/^\//, '')).split('/')
    if (parts.some((part) => part === '.' || part === '..')) throw refuse(field, `"${folder}": the path must not contain "." or ".."`)
  }
  if (start && `/${start}/`.includes('//')) throw refuse('start', 'the path must not contain empty names, or begin or end with /')
  if (downloadTo && !downloadTo.startsWith('/')) {
    throw refuse('download_to', 'the download folder must be a whole path on this computer, which begins with /')
  }
  if (note !== undefined && letters(note.trimEnd()) > 10_000) throw refuse('note', 'the note is too long; it can have 10,000 characters')
  return {
    ...(label !== undefined && { label: cleanLabel(label) }),
    ...(note !== undefined && { note: note.trimEnd() }),
    ...(groups !== undefined && { groups: spelled(connection, groups, all) }),
    ...(start !== undefined && { start }),
    ...(downloadTo !== undefined && { download_to: downloadTo.replace(/(?<=.)\/+$/, '') }),
  }
}

/** Each group once, and in the way in which the other connections write it. */
function spelled({ id }: Pick<Connection, 'id'>, groups: readonly string[], all: readonly Connection[]): string[] {
  const own = new Map<string, string>()
  for (const group of groups) {
    const name = cleanName('the name of a group', 'groups', group, 50)
    if (!own.has(groupKey(name))) own.set(groupKey(name), name)
  }
  if (own.size > 10) throw new Failure('bad_request', `a connection can be in 10 groups, and these are ${own.size}`, { field: 'groups' })
  const others = all.filter((each) => each.id !== id).flatMap((each) => each.groups)
  return [...own].map(([key, name]) => others.find((other) => groupKey(other) === key) ?? name)
}
