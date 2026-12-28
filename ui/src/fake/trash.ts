import type {
  AllTrash,
  EraseTrash,
  ErrorPayload,
  ItemState,
  Location,
  Source,
  Transfer,
  TransferItem,
  Trash,
  TrashEntry,
  TrashFilter,
  TrashTotals,
} from '../engine/types'
import { canErase, isInTrash } from '../engine/trash'
import { Failure, payload } from './fail'
import { freeName, isWithin, join, makeFolder, nameOf, parentOf } from './moves'
import { sealOf } from './originals'
import { type FakeFolder, type FakeNode, find, remove } from './tree'
import type { FakeConnection } from './world'

const pageSize = 200

/** What the steps need to know about their server. */
interface Server {
  connection: (id: string) => FakeConnection
  open: (place: Location) => FakeNode
}

/** What the fake engine keeps of an entry. The rest comes from the transfers and from the other entries. */
export interface Kept extends Omit<TrashEntry, 'holds' | 'restoring' | 'erasing' | 'mark' | 'unproven'> {
  /** The size of all files in the original of a move to another connection. Of other folders, nobody has counted it. */
  held: number | null
  /**
   * For such an original: "" as long as nobody has found it here as it was copied, and then all that is in it. An
   * erase compares that before it begins.
   */
  seal: string | null
  /** How often an erase has left it because something was written into it. */
  refusals: number
  /** The original of a move that nobody has looked at here yet. No list and no number has it before that. */
  arriving: boolean
  /** Where something in it was that is not in the list any more, although it can have what is nowhere else. */
  forgotten: string | null
}

type User = Pick<Transfer, 'id' | 'operation'>

const numberOf = ({ id }: { id: string }) => Number(id.slice(2))
const keyOf = (connection: string, path: string) => `${connection}:${path}`

/** Everything that is in the trash, and the steps that put things there, take them out and delete them. */
export class FakeTrash {
  /** By their ids, the oldest first. */
  private readonly entries = new Map<string, Kept>()
  private readonly server: Server
  private count = 0
  /** FakeTransfers knows which transfer that has not ended brings an entry back or deletes it, or is in the way of that. */
  users: { takes: (entry: Kept) => User | undefined; blocks: (entry: Kept) => User | undefined } = {
    takes: () => undefined,
    blocks: () => undefined,
  }

  constructor(server: Server) {
    this.server = server
  }

  page(filter: TrashFilter, cursor: string | null): Trash {
    const all = this.matching(filter)
    const inside = this.inside()
    // As in the engine, the cursor is an entry and no index: others can go between two pages.
    const rest = cursor === null ? all : all.filter((entry) => numberOf(entry) < Number(cursor))
    const page = rest.slice(0, pageSize)
    const last = page.at(-1)
    return {
      entries: page.map((entry) => {
        const operation = this.users.takes(entry)?.operation
        const holds = inside.get(entry.id)?.length ?? 0
        return { ...show(entry), holds, restoring: operation === 'restore', erasing: operation === 'erase' }
      }),
      next: last && page.length < rest.length ? String(numberOf(last)) : null,
      totals: cursor === null ? this.totals(all, inside) : null,
    }
  }

  private totals(all: readonly Kept[], inside: ReadonlyMap<string, readonly Kept[]>): TrashTotals {
    const things = this.erasable(all, inside)
    const own = new Set(things)
    const newest = things[0] ? numberOf(things[0]) : 0
    const stay = all.filter((entry) => !own.has(entry) && numberOf(entry) < newest)
    const others = new Set(things.flatMap(({ id }) => inside.get(id) ?? []).filter((entry) => !own.has(entry)))
    return {
      things: things.length,
      replaced: things.filter(({ replaced }) => replaced).length,
      bytes: things.reduce((sum, entry) => sum + (sizeOf(entry) ?? 0), 0),
      unsized: things.filter((entry) => sizeOf(entry) === null).length,
      left: all.length - things.length,
      holds: others.size,
      earlier: { count: 0, bytes: 0 },
      // The newest of these things, how many they are, and which ones before it are not among them.
      seen: [newest, things.length, ...stay.map(numberOf)].join('-'),
    }
  }

  /** The newest first. */
  private matching({ connection, before, replaced, transfer }: TrashFilter): Kept[] {
    const matches = (entry: Kept) =>
      !entry.arriving &&
      (connection === undefined || entry.connection === connection) &&
      (transfer === undefined || entry.transfer === transfer) &&
      (replaced === undefined || entry.replaced === replaced) &&
      (before === undefined || Date.parse(entry.deleted_at) < Date.parse(before))
    return [...this.entries.values()].filter(matches).toReversed()
  }

  /** Those of some entries that an erase of all of them takes. What is not proven keeps everything around it. */
  private erasable(all: readonly Kept[], inside: ReadonlyMap<string, readonly Kept[]>): Kept[] {
    const isOpen = (entry: Kept) => [entry, ...(inside.get(entry.id) ?? [])].some((each) => each.unclear || isUnproven(each))
    return all.filter((entry) => !isOpen(entry) && !this.worker(entry, inside))
  }

  /** The entries inside of each other one, by the id of that. */
  private inside(): Map<string, Kept[]> {
    const at = new Map([...this.entries.values()].map((entry) => [keyOf(entry.connection, entry.place), entry.id]))
    const inside = new Map<string, Kept[]>()
    for (const entry of this.entries.values()) {
      for (let path = parentOf(entry.place); path !== ''; path = parentOf(path)) {
        const outer = at.get(keyOf(entry.connection, path))
        if (outer !== undefined) inside.set(outer, [...(inside.get(outer) ?? []), entry])
      }
    }
    return inside
  }

  /** Who works with an entry, or with one that is inside of it. `operation` is what becomes of that. */
  private worker(entry: Kept, inside: ReadonlyMap<string, readonly Kept[]>) {
    for (const each of [entry, ...(inside.get(entry.id) ?? [])]) {
      const taker = this.users.takes(each)
      const other = taker ?? this.users.blocks(each)
      if (other) return { id: other.id, operation: taker?.operation, name: nameOf(each.path) }
    }
    return undefined
  }

  /** What a transfer has deleted and can put back. Old versions come back only one by one. */
  of(transfer: string): Kept[] {
    return [...this.entries.values()].filter((entry) => entry.transfer === transfer && !entry.arriving && !entry.incomplete && !entry.replaced).toReversed()
  }

  /** The places of everything that a transfer has put here, also of what is still arriving. For tests. */
  placesOf(transfer: string): string[] {
    return [...this.entries.values()].filter((entry) => entry.transfer === transfer).map(({ place }) => place)
  }

  /** Where an entry is. Null if it is not in the trash any more. */
  placeOf(id: string | null): Location | null {
    const entry = id === null ? undefined : this.entries.get(id)
    return entry ? { connection: entry.connection, path: entry.place } : null
  }

  withIds(ids: readonly string[]): Kept[] {
    return ids.map((id) => {
      const entry = this.entries.get(id)
      if (!entry) throw new Failure('not_found', 'it is not in the trash any more')
      return entry
    })
  }

  /** The same, if nobody works with them, if no more goes along than the user has seen, and if he has read of all that is new. */
  free(ids: readonly string[], seen?: EraseTrash['holds'], marks?: EraseTrash['marks']): Kept[] {
    const entries = this.withIds(ids)
    const inside = this.inside()
    for (const entry of entries) {
      const other = this.worker(entry, inside)
      const now = inside.get(entry.id)?.length ?? 0
      if (!other && seen && now > (seen[entry.id] ?? 0)) {
        throw new Failure('changed', `by now, ${now} other things that were deleted would go with "${nameOf(entry.path)}"; look at the trash again`)
      }
      const unread = [entry, ...(inside.get(entry.id) ?? [])].map(show).find(({ id, mark }) => mark !== (marks?.[id] ?? ''))
      if (!other && marks && unread) {
        throw new Failure('changed', `something was found out about "${unread.path}" since you have looked at the trash, so nothing was deleted: ${unread.problem?.message}`)
      }
      if (!other) continue
      const what = { restore: 'is on its way back already', erase: 'is being deleted for good' }[other.operation as string]
      throw new Failure('in_use', `"${other.name}" ${what ?? 'is still in use by another transfer'}`, { transfer: other.id })
    }
    return entries
  }

  /** Everything that matches and that the user has seen counted. */
  seen({ seen, ...filter }: AllTrash): Kept[] {
    const [newest = 0, count = 0, ...stay] = seen.split('-').map(Number)
    if (!/^\d+(-\d+)+$/.test(seen)) throw new Failure('bad_request', 'seen has to come from the totals of the trash', { field: 'seen' })
    const all = this.matching(filter)
    const things = this.erasable(all, this.inside())
    if (all.length > 0 && things.length === 0) throw new Failure('in_use', 'other transfers work with everything that is in the trash')
    const known = things.filter((entry) => numberOf(entry) <= newest)
    if (known.length === 0) throw new Failure('bad_request', 'nothing in the trash matches')
    // The number alone does not tell that one of them has gone and another one has taken its place.
    if (known.length > count || known.some((entry) => stay.includes(numberOf(entry)))) {
      throw new Failure('changed', 'by now this would delete something that you have not seen counted')
    }
    return known
  }

  /** The entries that were not found at their places. What can also be somewhere else is not missing. */
  missing(connection: string | undefined): string[] {
    const all = this.matching(connection === undefined ? {} : { connection })
    const inside = this.inside()
    // Also an original that was not proven, because there is nothing left to look at.
    return all.filter((entry) => entry.problem?.code === 'path_not_found' && !entry.unclear && !this.worker(entry, inside)).map(({ id }) => id)
  }

  /** Takes entries off the list, and leaves everything where it is. One that is not there any more is no error. */
  drop(ids: readonly string[]): TrashEntry[] {
    const entries = this.free(ids.filter((id) => this.entries.has(id)))
    const fine = entries.find((entry) => show(entry).problem === null)
    if (fine) throw new Failure('bad_request', `"${nameOf(fine.path)}" has no problem, so it stays in the list`, { field: 'ids' })
    for (const { id, connection, place, path } of entries.filter(isUnproven)) {
      this.edit((other) => (other.id !== id && other.connection === connection && isWithin(other.place, place) ? { forgotten: other.forgotten ?? path } : {}))
    }
    for (const { id } of entries) this.entries.delete(id)
    return entries.map(show)
  }

  countIn(connection: string): number {
    return [...this.entries.values()].filter((entry) => entry.connection === connection).length
  }

  forget(connection: string): void {
    for (const entry of this.entries.values()) if (entry.connection === connection) this.entries.delete(entry.id)
  }

  /** Changes entries directly, to set up a certain situation. */
  edit(change: (entry: Kept) => Partial<Kept>): void {
    for (const entry of this.entries.values()) this.entries.set(entry.id, { ...entry, ...change(entry) })
  }

  /**
   * Somebody tries again. That an original has to be looked at stays true until it has gone, also if the try does not
   * come to its end.
   */
  tryAgain(id: string): void {
    const entry = this.entries.get(id)
    if (entry && !lasts(entry)) this.setProblem(id, null)
  }

  /** Why something could not be put back or deleted for good, or null when nobody has to know anything more. */
  setProblem(id: string, problem: ErrorPayload | null): void {
    const entry = this.entries.get(id)
    if (entry) this.entries.set(id, { ...entry, problem })
  }

  /**
   * Puts something into the trash that was nowhere else before, as if it had been deleted at that time, or
   * replaced by a copy. Returns its id.
   */
  put(connection: string, path: string, node: FakeNode, at: string, replaced = false): string {
    const { tree } = this.server.connection(connection)
    const place = this.placeFor({ connection, path }, at, 'aaaaaaaaaaaa')
    makeFolder(tree, parentOf(place)).children.set(nameOf(place), node)
    return this.add({ connection, path }, place, node, at, '', replaced)
  }

  /** Puts the file into the trash whose name a copy is about to use. */
  replace({ id, created_at: at }: Transfer, place: Location): void {
    const { tree } = this.server.connection(place.connection)
    const from = find(tree, parentOf(place.path))
    const old = from?.kind === 'folder' && from.children.get(nameOf(place.path))
    if (!from || from.kind !== 'folder' || !old) return
    const wanted = this.placeFor(place, at, id.slice(2))
    const operation = makeFolder(tree, parentOf(wanted))
    const name = freeName(nameOf(wanted), operation)
    from.children.delete(nameOf(place.path))
    operation.children.set(name, old)
    this.add(place, join(parentOf(wanted), name), old, at, id, true)
  }

  private placeFor({ connection, path }: Location, at: string, id: string): string {
    const operation = `${at.slice(0, 19).replace('T', '_').replaceAll(':', '')}_${id}`
    const trash = this.server.connection(connection).type === 'ftp' ? 'filebridge-trash' : '.filebridge-trash'
    return [parentOf(path), trash, operation, nameOf(path)].filter(Boolean).join('/')
  }

  private add({ connection, path }: Location, place: string, node: FakeNode, at: string, transfer: string, replaced = false): string {
    const id = `x_${++this.count}`
    const { kind } = node
    const size = node.kind === 'file' ? node.size : null
    const fine = { moved_to: null, incomplete: false, unclear: false, problem: null, held: null, seal: null, refusals: 0, arriving: false, forgotten: null }
    const everywhere = { way: 'folder', until: null, until_unknown: false, objects: null, earlier: { count: 0, bytes: 0 } } as const
    this.entries.set(id, { id, connection, path, place, kind, size, deleted_at: at, transfer, replaced, ...everywhere, ...fine })
    return id
  }

  /**
   * The rename of an original whose copy has arrived. Returns its id, and how many things of the trash went along in
   * it. It counts as not proven until `prove` or `doubt` says what the last look has found.
   */
  takeOriginal({ id: transfer, created_at: at }: Transfer, source: Location, movedTo: Location): { id: string; along: number } {
    const { connection, path } = source
    const node = this.server.open(source)
    const { tree } = this.server.connection(connection)
    const place = this.placeFor(source, at, transfer.slice(2))
    const along = [...this.entries.values()].filter((entry) => entry.connection === connection && isWithin(path, entry.place)).length
    this.rename(connection, path, place, makeFolder(tree, parentOf(place)))
    const id = this.add(source, place, node, at, transfer)
    this.change(id, { moved_to: movedTo, held: bytesIn(node), seal: '', arriving: true })
    return { id, along }
  }

  /** The last look has found nothing new in an original. */
  prove(id: string): void {
    const entry = this.entries.get(id)
    const node = entry && find(this.server.connection(entry.connection).tree, entry.place)
    if (node) this.change(id, { seal: sealOf(node) })
  }

  /** Somebody has looked at an original here, whatever has come of it. */
  arrived(id: string): void {
    this.change(id, { arriving: false })
  }

  private change(id: string, change: Partial<Kept>): void {
    const entry = this.entries.get(id)
    if (entry) this.entries.set(id, { ...entry, ...change })
  }

  /**
   * What an erase says if something was written into the original of a move, or into one that is inside of a thing, or
   * null. The original gets a new seal then. Whoever chooses it for the third time takes what is in it by then: a program
   * that never ends would keep it for ever otherwise. Once a part of it is gone, there is nothing to compare any more.
   */
  private whatIsWritten(entry: Kept): string | null {
    const { id, connection, place } = entry
    const texts: string[] = []
    for (const each of [entry, ...[...this.entries.values()].filter((other) => other !== entry)]) {
      if (each.seal === null || each.refusals > 1 || each.incomplete || each.connection !== connection || !isWithin(place, each.place)) continue
      const node = find(this.server.connection(connection).tree, each.place)
      if (!node || sealOf(node) === each.seal) continue
      const text = each.refusals === 0 ? maybeWritten(each.path) : writtenAgain(each.path)
      const size = node.kind === 'file' ? node.size : null
      this.change(each.id, { seal: sealOf(node), kind: node.kind, size, held: bytesIn(node), refusals: each.refusals + 1 })
      if (each.id !== id) this.setProblem(each.id, payload('changed', text))
      texts.push(text)
    }
    return texts[0] ?? null
  }

  /**
   * Goes on deleting something for good, and is done with it when there is an `end`. `most` is how many files
   * and folders can go in this step, and `gone` how many did.
   */
  erase(id: string, { connection, path }: Location, most: number): { gone: number; end?: Partial<TransferItem> } {
    const fail = (error: ErrorPayload, change: Partial<Kept> = {}) => {
      const entry = this.entries.get(id)
      const stays = entry !== undefined && lasts(entry)
      // If only the server cannot delete it, somebody has looked at it by then, and needs to know what to do.
      const isNews = ['path_not_found', 'changed', 'cannot_erase'].includes(error.code)
      if (entry) this.entries.set(id, { ...entry, ...change, problem: stays && !isNews ? entry.problem : error })
      // Of what is not there, that is all there is to say. If it comes back, it is as unproven as before.
      if (stays && error.code === 'path_not_found') this.change(id, { seal: '' })
      return { state: 'failed' as const, error, attempts: 1 }
    }
    const { type, tree } = this.server.connection(connection)
    const kept = this.entries.get(id)
    // This comes first on every server. Where filebridge cannot delete, the user does it himself after that.
    const written = kept && !kept.unclear && find(tree, path) ? this.whatIsWritten(kept) : null
    if (written !== null) return { gone: 0, end: fail(payload('changed', written)) }
    if (!canErase(type)) {
      const isThere = find(tree, path) !== null
      return { gone: 0, end: fail(isThere ? payload('cannot_erase', 'filebridge cannot delete things for good on this kind of server yet') : payload('path_not_found', `there is no "${path}"`)) }
    }
    if (type === 'webdav' && find(tree, path)?.kind === 'folder') {
      return { gone: 0, end: fail(payload('cannot_erase', `over WebDAV, filebridge deletes only files for good, because nobody can see from here what is in "${nameOf(path)}"; delete it on the server itself, and take it off the list`)) }
    }
    const operation = find(tree, parentOf(path))
    if (operation?.kind !== 'folder') {
      return { gone: 0, end: fail(payload('path_not_found', `there is no "${parentOf(path)}"; perhaps its disk is not mounted`)) }
    }
    const entry = this.entries.get(id)
    const name = nameOf(path)
    const node = operation.children.get(name)
    if (entry?.unclear && find(tree, entry.path)) {
      if (node) return { gone: 0, end: fail(payload('changed', `a part of "${name}" may be at its old place too`)) }
      this.entries.delete(id)
      return { gone: 0, end: { state: 'skipped', error: payload('changed', `"${name}" is at its old place and not in the trash`) } }
    }
    const size = node?.kind === 'file' ? node.size : null
    if (node && entry && entry.moved_to === null && (node.kind !== entry.kind || size !== entry.size)) {
      const error = payload('changed', `"${name}" is not what was put into the trash; look at it and choose it again`)
      return { gone: 0, end: fail(error, { kind: node.kind, size }) }
    }

    const work = { left: most, stuck: [] as string[] }
    remove(operation, name, work)
    const gone = most - work.left
    if (!operation.children.has(name)) {
      this.entries.delete(id)
      // What was deleted from a folder before goes with it.
      for (const each of node?.kind === 'folder' ? this.entries.values() : []) {
        if (each.connection === connection && isWithin(path, each.place)) this.entries.delete(each.id)
      }
      tidy(tree, parentOf(path), true)
      return { gone, end: { state: 'done' } }
    }
    if (gone > 0) {
      this.edit((each) => ({ incomplete: each.incomplete || (each.kind === 'folder' && each.connection === connection && isWithin(path, each.place)) }))
    }
    if (work.left === 0) return { gone }
    const what = `${work.stuck.length} of its files and folders could not be deleted, the first one is "${work.stuck[0]}"`
    return { gone, end: fail(payload('remote_denied', `${what}: permission denied. The rest is gone.`)) }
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
      const place = this.placeFor(item.source, transfer.created_at, transfer.id.slice(2))
      this.rename(connection, path, place, makeFolder(tree, parentOf(place)))
      this.add(item.source, place, node, transfer.created_at, transfer.id)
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
    for (const entry of this.entries.values()) {
      if (entry.connection === connection && entry.place === place && !isInTrash(place)) this.entries.delete(entry.id)
    }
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
    this.edit((entry) => {
      if (entry.connection !== connection || !isWithin(from, entry.place)) return {}
      // While a folder is in the trash, the way back of what was in it before stays the same.
      return { place: along(entry.place), ...(!isInTrash(from) && !isInTrash(to) && { path: along(entry.path) }) }
    })
  }
}

/** What a client sees of an entry with which no transfer works. */
function show(entry: Kept): TrashEntry {
  const { held: _held, seal: _seal, refusals: _refusals, arriving: _arriving, forgotten, ...shown } = entry
  const unproven = isUnproven(entry)
  const text =
    forgotten === null
      ? `nobody has compared "${entry.path}" with its copy since it is in the trash; look at both before you delete it for good`
      : `"${forgotten}" is inside of it, and may have something that is nowhere else. The list does not have that any more, so look for it before you delete "${entry.path}" for good`
  const problem = entry.problem ?? (unproven && !entry.unclear ? payload('changed', text) : null)
  const size = sizeOf(entry)
  const mark = problem?.code === 'changed' ? [entry.kind, size, entry.refusals, problem.message].join(' ') : ''
  return { ...shown, problem, mark, size, unproven, holds: 0, restoring: false, erasing: false }
}

/**
 * Whether the problem of an entry stays until it has gone: something in the original of a move can be nowhere else. As
 * soon as a part of it can be gone, somebody has chosen it, and it is like everything else.
 */
const lasts = ({ moved_to: movedTo, incomplete, problem }: Kept) => movedTo !== null && !incomplete && problem?.code === 'changed'

/**
 * Whether an erase of everything leaves an entry: the original of a move that nobody has found here as it was copied, or
 * something around one that was taken off the list.
 */
const isUnproven = (entry: Kept) =>
  lasts(entry) || (!entry.incomplete && (entry.forgotten !== null || (entry.moved_to !== null && entry.seal === '')))

const sizeOf = ({ size, held, incomplete }: Kept) => (incomplete ? size : (held ?? size))

const maybeWritten = (path: string) =>
  `something in "${path}" may have been written after it was copied, so nothing was deleted; look at it, and choose it again if you do not need that`

const writtenAgain = (path: string) =>
  `something writes into "${path}" again and again, so nothing was deleted. End that program, or choose "${path}" once more: then it goes with whatever is in it by then`

function bytesIn(node: FakeNode): number {
  return node.kind === 'folder' ? [...node.children.values()].reduce((sum, child) => sum + bytesIn(child), 0) : (node.size ?? 0)
}

/** Removes the folder of an operation when nothing is in it any more, and with `both` an empty trash too. */
function tidy(tree: FakeFolder, path: string, both: boolean): void {
  for (const each of both ? [path, parentOf(path)] : [path]) {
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
