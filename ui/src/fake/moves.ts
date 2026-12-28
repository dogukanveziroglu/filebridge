import type { Location, NewTransfer, Operation, Transfer, TrashEntry } from '../engine/types'
import { isInTrash, isTemporary, isTrash } from '../engine/trash'
import { Failure } from './fail'
import { isReplacing } from './replace'
import { type FakeFolder, find, folder } from './tree'
import type { FakeConnection } from './world'

// What the server does by itself, without a copy: names and places, and what the engine refuses. The
// steps themselves are in trash.ts.

export const join = (parent: string, name: string) => (parent === '' ? name : `${parent}/${name}`)
export const nameOf = (path: string) => path.slice(path.lastIndexOf('/') + 1)
export const parentOf = (path: string) => path.slice(0, Math.max(0, path.lastIndexOf('/')))
export const isWithin = (above: string, path: string) => above === '' || path === above || path.startsWith(`${above}/`)

/** "report.pdf", or "report (2).pdf" if that name is taken. A folder has no ending. */
export function freeName(name: string, { children }: { children: { has: (name: string) => boolean } }, isFolder = false): string {
  const [, base = name, end = ''] = (isFolder ? null : /^(.+?)(\.[^.]*)?$/s.exec(name)) ?? []
  let free = name
  for (let n = 2; children.has(free); n++) free = `${base} (${n})${end}`
  return free
}

/** Refuses what the engine refuses at once, whatever is on the server. */
export function checkRequest(request: NewTransfer, connection: (id: string) => FakeConnection): void {
  const { operation = 'copy', sources, target, name, on_conflict: rule } = request
  const refuse = (field: string, message: string): never => {
    throw new Failure('bad_request', message, { field })
  }
  if (sources.length === 0) refuse('sources', 'sources must not be empty')
  if (!['copy', 'move', 'delete'].includes(operation)) refuse('operation', `unknown operation "${operation}"`)
  if (operation === 'delete') {
    if (target || name !== undefined || rule !== undefined) refuse('target', 'a delete has no target, no name and no rule')
  } else if (!target) refuse('target', 'a target is required')
  const between = target !== undefined && isBetween({ operation, sources, target })
  if (between && rule !== undefined && !['keep_both', 'skip'].includes(rule)) refuse('on_conflict', 'on_conflict must be one of keep_both, skip')
  if (rule !== undefined && !['keep_both', 'skip', ...(operation === 'move' ? ['fail'] : ['replace', 'update'])].includes(rule)) {
    refuse('on_conflict', `unknown rule "${rule}"`)
  }
  if (between && name !== undefined) refuse('name', 'a move to another connection cannot give a new name; move it first, and then rename it')
  if (name !== undefined) {
    if (sources.length !== 1) refuse('name', 'only a single source can get a new name')
    checkName(name)
  }
  if (operation === 'copy') {
    if (target && isReplacing({ operation, on_conflict: rule ?? '' })) checkSources(sources, target, refuse)
    return
  }
  for (const { connection: id, path } of sources) {
    const { home = null } = connection(id)
    if (path === '') refuse('sources', 'the root of a connection cannot be moved or deleted')
    if (home !== null && isWithin(path, home)) refuse('sources', 'the home folder, and what it is in, cannot be moved or deleted')
    if (operation === 'delete' && isInTrash(path)) refuse('sources', `"${path}" is in the trash already`)
    if (between && id !== sources[0]?.connection) {
      refuse('sources', 'everything that goes to another connection has to come from one connection; use one transfer for each')
    }
    if (between && isInTrash(path)) refuse('sources', `"${path}" is in a trash; put it back first, or copy it`)
    if (target?.connection === id && isWithin(path, target.path)) refuse('target', 'a folder cannot be moved into itself')
  }
}

/** A copy that replaces must not take away what it still has to read. The target can ignore case. */
function checkSources(sources: readonly Location[], target: Location, refuse: (field: string, message: string) => never): void {
  /** What goes to each place. The root of a connection has no name, so what is in it goes to the target itself. */
  const places = new Map<string, Location[]>()
  for (const one of sources) {
    const place = (one.path === '' ? target.path : join(target.path, nameOf(one.path))).toLowerCase()
    const others = places.get(place)
    if (others) others.push(one)
    else places.set(place, [one])
  }
  for (const other of sources) {
    if (other.connection !== target.connection) continue
    const from = other.path.toLowerCase()
    for (let place: string | null = from; place !== null; place = place === '' ? null : parentOf(place)) {
      const one = places.get(place)?.find((each) => each !== other || place !== from)
      if (!one) continue
      const why = other === one ? 'is inside of the folder in which its copy would replace files' : `is at the place that "${one.path}" gets`
      refuse('sources', `"${other.path}" ${why}, so it could be replaced before it was copied`)
    }
  }
}

/** A new name is a single one, and none that filebridge needs for itself. */
export function checkName(name: string): void {
  const own = isTrash(name) || isTemporary(name)
  if (name === '' || name === '.' || name === '..' || name.includes('/') || own) {
    throw new Failure('bad_request', own ? `"${name}" is a name that filebridge uses itself` : `"${name}" is not a valid name`, { field: 'name' })
  }
}

/** Whether a move takes things to another connection. It copies them, and then the originals go to the trash. */
export const isBetween = ({ operation, sources, target }: Pick<Transfer, 'operation' | 'sources' | 'target'>) =>
  operation === 'move' && target !== null && sources.some(({ connection }) => connection !== target.connection)

/** Whether a transfer copies, or lets the server do the work. */
export const isCopy = (what: Pick<Transfer, 'operation' | 'sources' | 'target'>) => what.operation === 'copy' || isBetween(what)

/** The places that a transfer takes away, and all that it needs or makes. */
export interface Places {
  operation: Operation
  taken: readonly Location[]
  all: readonly Location[]
}

export function placesOf(
  { operation, sources, target, name, on_conflict }: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name' | 'on_conflict'>,
  entries: readonly Pick<TrashEntry, 'connection' | 'place'>[],
): Places {
  if (operation === 'erase') {
    // It works in the folder that belongs to an operation, and that can have very many of its things.
    const folders = new Map(entries.map(({ connection, place }) => [`${connection}:${parentOf(place)}`, { connection, path: parentOf(place) }]))
    return { operation, taken: [...folders.values()], all: [...folders.values()] }
  }
  const things = entries.map(({ connection, place }) => ({ connection, path: place }))
  const made = target ? sources.map(({ path }) => ({ ...target, path: join(target.path, name || nameOf(path)) })) : []
  const all = [...sources, ...things, ...made]
  // A copy that replaces takes away what has the names of its files.
  const copied = isReplacing({ operation, on_conflict }) ? made : []
  return { operation, taken: operation === 'copy' ? copied : operation === 'restore' ? all : sources, all }
}

const meet = (a: Location, b: Location) => {
  const [one, other] = [a.path.toLowerCase(), b.path.toLowerCase()]
  return a.connection === b.connection && (isWithin(one, other) || isWithin(other, one))
}

/** Where a transfer takes something away from another one, or needs what that one takes away. */
export function clash(one: Places, other: Places): Location | undefined {
  const [own, its] = [besides(one, other), besides(other, one)]
  return (
    own.taken.find((place) => its.all.some((each) => meet(place, each))) ??
    own.all.find((place) => its.taken.some((each) => meet(place, each)))
  )
}

/** A copy leaves out every trash that it finds. So an erase only meets what the copy was told to use. */
function besides(one: Places, other: Places): Places {
  if (one.operation !== 'copy' || other.operation !== 'erase') return one
  return { ...one, taken: [], all: one.all.filter(({ path }) => isInTrash(path)) }
}

/** The folder at a path, made where it is missing. */
export function makeFolder(root: FakeFolder, path: string): FakeFolder {
  let here = root
  for (const name of path === '' ? [] : path.split('/')) {
    let next = here.children.get(name)
    if (next?.kind !== 'folder') {
      next = { ...folder({}, {}, 0), marker: false }
      here.children.set(name, next)
    }
    here = next
  }
  return here
}

/** What an object store does by itself when something has left a folder: that goes if nothing is left, and so do those above it. */
export function dropEmpty(root: FakeFolder, path: string): void {
  for (let each = path; each !== ''; each = parentOf(each)) {
    const here = find(root, each)
    if (here && (here.kind !== 'folder' || here.marker || here.children.size > 0)) return
    const above = find(root, parentOf(each))
    if (above?.kind === 'folder') above.children.delete(nameOf(each))
  }
}
