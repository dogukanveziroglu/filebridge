import type { ItemState, Location, NewTransfer, Source, Transfer, TransferItem, Trash, TrashEntry } from '../engine/types'
import { isInTrash, isTemporary, isTrash } from '../engine/trash'
import { Failure, payload } from './fail'
import { type FakeFolder, type FakeNode, find, folder } from './tree'
import type { FakeConnection } from './world'

// What the server does by itself: it gives things another place in their connection, or puts
// them into the trash and back.

const pageSize = 200

export const join = (parent: string, name: string) => (parent === '' ? name : `${parent}/${name}`)
export const nameOf = (path: string) => path.slice(path.lastIndexOf('/') + 1)
export const parentOf = (path: string) => path.slice(0, Math.max(0, path.lastIndexOf('/')))
const isWithin = (above: string, path: string) => above === '' || path === above || path.startsWith(`${above}/`)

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

const hasEnded = ({ state }: Transfer) => state === 'finished' || state === 'cancelled'

/** The places that a transfer takes away, and those that it needs or makes. */
function placesOf({ operation, sources, target, name }: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name'>) {
  const made = target ? sources.map(({ path }) => ({ ...target, path: join(target.path, name || nameOf(path)) })) : []
  return { taken: operation === 'copy' ? [] : sources, all: [...sources, ...made] }
}

const meet = (a: Location, b: Location) => {
  const [one, other] = [a.path.toLowerCase(), b.path.toLowerCase()]
  return a.connection === b.connection && (isWithin(one, other) || isWithin(other, one))
}

/** Refuses a transfer that takes something away from another one, or needs what that one takes away. */
export function checkOrder(next: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name'>, others: readonly Transfer[]): void {
  const own = placesOf(next)
  for (const other of others) {
    if (hasEnded(other)) continue
    const its = placesOf(other)
    const inTheWay =
      own.taken.find((place) => its.all.some((each) => meet(place, each))) ??
      own.all.find((place) => its.taken.some((each) => meet(place, each)))
    if (inTheWay) throw new Failure('in_use', `another transfer still works with "${nameOf(inTheWay.path)}"`, { transfer: other.id })
  }
}

/** What the steps need to know about their server. */
interface Server {
  connection: (id: string) => FakeConnection
  open: (place: Location) => FakeNode
}

/** Everything that is in the trash, and the steps that put things there and take them out. */
export class FakeTrash {
  /** The newest first. */
  private entries: TrashEntry[] = []
  private readonly server: Server
  private count = 0

  constructor(server: Server) {
    this.server = server
  }

  page(connection: string | null, cursor: string | null): Trash {
    const matching = this.entries.filter((entry) => connection === null || entry.connection === connection)
    const from = cursor === null ? 0 : Number(cursor)
    const next = from + pageSize
    return { entries: matching.slice(from, next), next: next < matching.length ? String(next) : null, totals: null }
  }

  of(transfer: string): TrashEntry[] {
    return this.entries.filter((entry) => entry.transfer === transfer)
  }

  withIds(ids: readonly string[]): TrashEntry[] {
    return ids.map((id) => {
      const entry = this.entries.find((each) => each.id === id)
      if (!entry) throw new Failure('not_found', 'it is not in the trash any more')
      return entry
    })
  }

  countIn(connection: string): number {
    return this.entries.filter((entry) => entry.connection === connection).length
  }

  forget(connection: string): void {
    this.entries = this.entries.filter((entry) => entry.connection !== connection)
  }

  /** Something that a transfer wants to bring back, or not any more. */
  mark(ids: readonly string[], restoring: boolean): void {
    this.entries = this.entries.map((entry) => (ids.includes(entry.id) ? { ...entry, restoring } : entry))
  }

  /** Changes entries directly, to set up a certain situation. */
  edit(change: (entry: TrashEntry) => Partial<TrashEntry>): void {
    this.entries = this.entries.map((entry) => ({ ...entry, ...change(entry) }))
  }

  /** One step of a move, a delete or a restore. It says what becomes of the item. */
  step(transfer: Transfer, item: TransferItem, seen: Source | undefined): Partial<TransferItem> {
    try {
      return this.act(transfer, item, seen)
    } catch (err) {
      if (!(err instanceof Failure)) throw err
      return { state: 'failed', error: err.payload, attempts: item.attempts + 1 }
    }
  }

  private act(transfer: Transfer, item: TransferItem, seen: Source | undefined): Partial<TransferItem> {
    const { connection, path } = item.source
    const { type, tree } = this.server.connection(connection)
    const node = this.server.open(item.source)
    if (seen && isChanged(node, seen)) {
      throw new Failure('changed', `"${nameOf(path)}" is not the same any more as when it was chosen, so nothing was done with it; look at it and choose it again`)
    }
    if (type === 's3') throw new Failure('cannot_move', 'things in an object store cannot be moved or deleted yet')
    const from = find(tree, parentOf(path))
    if (from?.kind !== 'folder') throw new Failure('path_not_found', `there is no "${parentOf(path)}"`)
    const known = { kind: node.kind, size: node.kind === 'file' ? node.size : null }
    const done = (change: Partial<TransferItem>) => ({ ...known, state: 'done' as ItemState, verified: 'moved', ...change })

    if (transfer.operation === 'delete') {
      const operation = `${transfer.created_at.slice(0, 19).replace('T', '_').replaceAll(':', '')}_${transfer.id.slice(2)}`
      const trash = join(join(parentOf(path), type === 'ftp' ? 'filebridge-trash' : '.filebridge-trash'), operation)
      const place = join(trash, nameOf(path))
      this.rename(connection, path, place, makeFolder(tree, trash))
      this.entries.unshift({
        id: `x_${++this.count}`,
        connection,
        path,
        place,
        ...known,
        deleted_at: transfer.created_at,
        transfer: transfer.id,
        holds: 0,
        restoring: false,
        erasing: false,
        incomplete: false,
        unclear: false,
        problem: null,
      })
      return done({ trashed: { connection, path: place } })
    }

    // What is brought back gets its folder again, and a move needs one that is there.
    const wanted = item.target?.path ?? path
    const into = transfer.operation === 'restore' ? makeFolder(tree, parentOf(wanted)) : find(tree, parentOf(wanted))
    if (into?.kind !== 'folder') throw new Failure('path_not_found', `there is no "${parentOf(wanted)}"`)
    if (wanted === path) return done({})
    const name = nameOf(wanted)
    if (into.children.has(name)) {
      const message = `"${name}" exists already at the target`
      if (transfer.on_conflict === 'skip') return { ...known, state: 'skipped', error: payload('exists', message) }
      if (transfer.on_conflict === 'fail') throw new Failure('exists', message)
    }
    const free = freeName(name, into, node.kind === 'folder')
    const place = join(parentOf(wanted), free)
    this.rename(connection, path, place, into)
    // What was moved out of the trash is not in it any more, by whatever way.
    this.entries = this.entries.filter((entry) => entry.connection !== connection || entry.place !== place || isInTrash(place))
    if (transfer.operation === 'restore') tidy(tree, parentOf(path), type === 'local')
    return done({ target: { connection, path: place } })
  }

  /** Gives something another place, and everything of the trash that is inside of it goes along. */
  private rename(connection: string, from: string, to: string, into: FakeFolder): void {
    const { tree } = this.server.connection(connection)
    const old = find(tree, parentOf(from))
    const node = find(tree, from)
    if (old?.kind !== 'folder' || !node) return
    old.children.delete(nameOf(from))
    into.children.set(nameOf(to), node)
    const along = (path: string) => (isWithin(from, path) ? to + path.slice(from.length) : path)
    this.entries = this.entries.map((entry) => {
      if (entry.connection !== connection || !isWithin(from, entry.place)) return entry
      // While a folder is in the trash, the way back of what was in it before stays the same.
      return { ...entry, place: along(entry.place), path: isInTrash(from) || isInTrash(to) ? entry.path : along(entry.path) }
    })
  }
}

/** Removes the folder of an operation when nothing is in it any more, and an empty trash on this computer. */
function tidy(tree: FakeFolder, path: string, isLocal: boolean): void {
  for (const each of isLocal ? [path, parentOf(path)] : [path]) {
    const here = find(tree, each)
    const above = find(tree, parentOf(each))
    if (isInTrash(each) && here?.kind === 'folder' && above?.kind === 'folder' && here.children.size === 0) {
      above.children.delete(nameOf(each))
    }
  }
}

function isChanged(node: FakeNode, { kind, size, mtime }: Source): boolean {
  if (kind !== undefined && kind !== node.kind) return true
  if (node.kind !== 'file') return false
  return (size !== undefined && size !== node.size) || (mtime !== undefined && mtime !== node.mtime)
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
