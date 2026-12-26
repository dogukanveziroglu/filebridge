import type { Location, NewTransfer, Operation, Transfer, TrashEntry } from '../engine/types'
import { isInTrash, isTemporary, isTrash } from '../engine/trash'
import { Failure } from './fail'
import { type FakeFolder, folder } from './tree'
import type { FakeConnection } from './world'

// What the server does by itself, without a copy: names and places, and what the engine refuses. The
// steps themselves are in trash.ts.

export const join = (parent: string, name: string) => (parent === '' ? name : `${parent}/${name}`)
export const nameOf = (path: string) => path.slice(path.lastIndexOf('/') + 1)
export const parentOf = (path: string) => path.slice(0, Math.max(0, path.lastIndexOf('/')))
export const isWithin = (above: string, path: string) => above === '' || path === above || path.startsWith(`${above}/`)

/** "report.pdf", or "report (2).pdf" if that name is taken. A folder has no ending. */
export function freeName(name: string, { children }: FakeFolder, isFolder = false): string {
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
  if (rule !== undefined && !['keep_both', 'skip', ...(operation === 'move' ? ['fail'] : [])].includes(rule)) {
    refuse('on_conflict', `unknown rule "${rule}"`)
  }
  if (name !== undefined) {
    if (sources.length !== 1) refuse('name', 'only a single source can get a new name')
    checkName(name)
  }
  if (operation === 'copy') return
  for (const { connection: id, path } of sources) {
    const { home = null } = connection(id)
    if (path === '') refuse('sources', 'the root of a connection cannot be moved or deleted')
    if (home !== null && isWithin(path, home)) refuse('sources', 'the home folder, and what it is in, cannot be moved or deleted')
    if (operation === 'delete' && isInTrash(path)) refuse('sources', `"${path}" is in the trash already`)
    if (target && target.connection !== id) refuse('target', 'things can only be moved within one connection')
    if (target && isWithin(path, target.path)) refuse('target', 'a folder cannot be moved into itself')
  }
}

/** A new name is a single one, and none that filebridge needs for itself. */
export function checkName(name: string): void {
  const own = isTrash(name) || isTemporary(name)
  if (name === '' || name === '.' || name === '..' || name.includes('/') || own) {
    throw new Failure('bad_request', own ? `"${name}" is a name that filebridge uses itself` : `"${name}" is not a valid name`, { field: 'name' })
  }
}

/** Whether a transfer copies, or lets the server do the work. */
export const isCopy = ({ operation }: Pick<Transfer, 'operation'>) => operation === 'copy'

/** The places that a transfer takes away, and all that it needs or makes. */
export interface Places {
  operation: Operation
  taken: readonly Location[]
  all: readonly Location[]
}

export function placesOf(
  { operation, sources, target, name }: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name'>,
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
  return { operation, taken: operation === 'copy' ? [] : operation === 'restore' ? all : sources, all }
}

const meet = (a: Location, b: Location) => {
  const [one, other] = [a.path.toLowerCase(), b.path.toLowerCase()]
  return a.connection === b.connection && (isWithin(one, other) || isWithin(other, one))
}

/** Where a transfer takes something away from another one, or needs what that one takes away. */
export function clash(one: Places, other: Places): Location | undefined {
  const its = needs(other, one)
  return (
    one.taken.find((place) => its.some((each) => meet(place, each))) ??
    needs(one, other).find((place) => other.taken.some((each) => meet(place, each)))
  )
}

/** A copy leaves out every trash that it finds. So an erase only meets what the copy was told to use. */
function needs({ operation, all }: Places, other: Places): readonly Location[] {
  return operation === 'copy' && other.operation === 'erase' ? all.filter(({ path }) => isInTrash(path)) : all
}

/** The folder at a path, made where it is missing. */
export function makeFolder(root: FakeFolder, path: string): FakeFolder {
  let here = root
  for (const name of path === '' ? [] : path.split('/')) {
    let next = here.children.get(name)
    if (next?.kind !== 'folder') {
      next = folder({}, {}, 0)
      here.children.set(name, next)
    }
    here = next
  }
  return here
}
