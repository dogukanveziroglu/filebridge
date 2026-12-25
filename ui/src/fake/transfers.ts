import type { ItemState, Location, NewTransfer, Source, Transfer, TransferItem, TransferItems, TrashEntry } from '../engine/types'
import { Failure, payload } from './fail'
import { checkOrder, checkRequest, type FakeTrash, freeName, isCopy, join, makeFolder, nameOf, parentOf } from './moves'
import type { FakeNode } from './tree'
import type { FakeConnection } from './world'

/** What the transfers need from the rest of the fake engine. */
export interface Disk {
  /** The node at a place. Throws a Failure where the real engine would answer with an error. */
  open(place: Location): FakeNode
  connection(id: string): FakeConnection
  emit(event: string, data: object): void
}

/** A file or folder, and where it goes. */
interface Place {
  source: Location
  into: string
  /** What it is called there. */
  name: string
  /** True for what the user has selected. The rest is in one of these folders. */
  chosen?: boolean
}

interface Job {
  transfer: Transfer
  /** Where the files go. Only a copy uses it. */
  target: Location
  items: TransferItem[]
  /** What has not been read yet. */
  unread: Place[]
  /** Bytes per second while it runs. */
  rate: number
  request: NewTransfer
  /** What a restore brings back, in the order of its items. */
  entries: readonly TrashEntry[]
}

const atOnce = 4
const movesAtOnce = 8
const pageSize = 200
const open: ItemState[] = ['queued', 'copying', 'verifying', 'committing', 'moving']

/** The transfers of the fake engine. Nothing happens except in `step`. */
export class FakeTransfers {
  private jobs: Job[] = []
  private readonly disk: Disk
  private readonly trash: FakeTrash
  private count = 0

  constructor(disk: Disk, trash: FakeTrash) {
    this.disk = disk
    this.trash = trash
  }

  list(): Transfer[] {
    return this.jobs.map((job) => this.shown(job))
  }

  get(id: string): Transfer {
    return this.shown(this.job(id))
  }

  /** With the present number of things in the trash. When others take them out, there is no event. */
  private shown(job: Job): Transfer {
    const count = this.trash.of(job.transfer.id).length
    if (count !== job.transfer.in_trash) job.transfer = { ...job.transfer, in_trash: count }
    return job.transfer
  }

  items(id: string, state: string | null, cursor: string | null): TransferItems {
    const { items } = this.job(id)
    const from = cursor === null ? 0 : Number(cursor)
    const matching = state === null ? items : items.filter((item) => item.state === state)
    const next = from + pageSize
    return { items: matching.slice(from, next), next: next < matching.length ? String(next) : null }
  }

  create(request: NewTransfer, rate = 64_000_000): Transfer {
    checkRequest(request, (id) => this.disk.connection(id))
    const { operation = 'copy', sources, target, name = '', on_conflict: rule } = request
    return this.begin(request, {
      operation,
      sources: sources.map(({ connection, path }) => ({ connection, path })),
      target: target ?? null,
      name,
      on_conflict: operation === 'delete' ? '' : (rule ?? (name === '' ? 'keep_both' : 'fail')),
      folders: [...(target ? [target] : []), ...(operation === 'copy' ? [] : sources.map(folderOf))],
    }, [], rate)
  }

  /** Brings back what a transfer has put into the trash. */
  restore(id: string): Transfer {
    const { state } = this.job(id).transfer
    if (state !== 'finished' && state !== 'cancelled') {
      throw new Failure('in_use', 'the transfer has not ended yet', { transfer: id })
    }
    const entries = this.trash.of(id)
    if (entries.length === 0) throw new Failure('bad_request', 'this transfer has nothing in the trash')
    const rest = entries.filter(({ restoring }) => !restoring)
    return this.bringBack(rest.length === 0 ? entries : rest)
  }

  restoreTrash(ids: readonly string[]): Transfer {
    if (ids.length === 0) throw new Failure('bad_request', 'ids must not be empty', { field: 'ids' })
    return this.bringBack(this.trash.withIds(ids))
  }

  private bringBack(entries: readonly TrashEntry[]): Transfer {
    if (entries.some(({ restoring }) => restoring)) {
      const other = this.jobs.find((job) => job.entries.some(({ id }) => entries.some((each) => each.id === id)) && !hasEnded(job))
      throw new Failure('in_use', 'some of it is on its way back already', other && { transfer: other.transfer.id })
    }
    // The transfer names the old places, and its items those in the trash.
    const sources = entries.map(({ connection, path }) => ({ connection, path }))
    const things = entries.map(({ connection, place }) => ({ connection, path: place }))
    const folders = entries.map(folderOf)
    const transfer = this.begin({ sources: things }, { operation: 'restore', sources, target: null, name: '', on_conflict: '', folders }, entries)
    this.trash.mark(entries.map(({ id }) => id), true)
    return transfer
  }

  private begin(
    request: NewTransfer,
    what: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name' | 'on_conflict' | 'folders'>,
    entries: readonly TrashEntry[],
    rate = 0,
  ): Transfer {
    checkOrder(what, this.list())
    this.count++
    const copy = isCopy(what)
    const transfer: Transfer = {
      id: `t_${this.count.toString(36).padStart(12, 'a')}`,
      ...what,
      folders: what.folders.filter((place, n, all) => all.findIndex((each) => isSame(each, place)) === n),
      in_trash: 0,
      erased: 0,
      state: 'active',
      reason: null,
      scanned: !copy,
      files: { total: copy ? 0 : what.sources.length, done: 0, skipped: 0, failed: 0 },
      bytes: { total: 0, done: 0 },
      speed: 0,
      eta: null,
      warnings: [],
      created_at: new Date().toISOString(),
      finished_at: null,
    }
    const target = what.target ?? { connection: '', path: '' }
    const job: Job = { transfer, target, items: [], unread: [], rate, request, entries }
    if (copy) {
      job.unread = what.sources.map((source) => ({ source, into: target.path, name: what.name || nameOf(source.path), chosen: true }))
    } else {
      job.items = request.sources.map(({ connection, path, kind }, n) => {
        const source = { connection, path }
        return newItem(n, source, this.placeFor(job, source, n), { kind: kind ?? entries[n]?.kind ?? null })
      })
    }
    this.jobs.unshift(job)
    this.disk.emit('transfer', transfer)
    return transfer
  }

  /** Where something goes that is not copied. A delete says it only when the thing is there. */
  private placeFor({ transfer, target, entries }: Job, source: Location, n: number): Location | null {
    if (transfer.operation === 'delete') return null
    const path = entries[n]?.path ?? join(target.path, transfer.name || nameOf(source.path))
    return { connection: source.connection, path }
  }

  control(id: string, action: string): Transfer {
    const job = this.job(id)
    const { state } = job.transfer
    const ended = state === 'finished' || state === 'cancelled'
    // Whoever pauses a transfer that misses something in the target folder says that this is right.
    if (action === 'pause' && job.transfer.reason?.code === 'path_not_found') delete job.request.target_has
    if (action === 'pause' && !ended) this.stop(job, 'queued', { state: 'paused', reason: null })
    if (action === 'resume' && state === 'paused') this.change(job, { state: 'active' })
    if (action === 'cancel' && !ended) {
      job.unread = []
      this.trash.mark(job.entries.map((entry) => entry.id), false)
      this.stop(job, 'cancelled', { state: 'cancelled', reason: null, finished_at: new Date().toISOString() })
    }
    if (action === 'retry' && state !== 'cancelled') {
      for (const item of job.items) {
        if (item.state === 'failed') Object.assign(item, { state: 'queued', error: null, bytes: 0 })
      }
      if (state === 'finished') this.change(job, { state: 'active', finished_at: null })
    }
    return job.transfer
  }

  remove(id: string): void {
    const { state } = this.job(id).transfer
    if (state !== 'finished' && state !== 'cancelled') {
      throw new Failure('in_use', 'the transfer has not ended; cancel it first')
    }
    this.jobs = this.jobs.filter((job) => job.transfer.id !== id)
    this.disk.emit('transfer_removed', { id })
  }

  /** Removes what has finished without a problem. */
  clear(): number {
    const fine = this.list().filter(({ state, files, warnings }) => state === 'finished' && files.failed === 0 && warnings.length === 0)
    for (const { id } of fine) this.remove(id)
    return fine.length
  }

  /** The id of a transfer that has not ended and needs a connection. */
  using(connection: string): string | undefined {
    return this.list().find(
      ({ state, sources, target }) =>
        state !== 'finished' && state !== 'cancelled' && [target, ...sources].some((place) => place?.connection === connection),
    )?.id
  }

  /** Lets time pass. */
  step(seconds: number): void {
    for (const job of this.jobs) {
      const { state } = job.transfer
      if (state !== 'active' && state !== 'waiting') {
        // A step that the server has begun is finished, whatever the user has said meanwhile.
        if (this.finishMoves(job)) this.change(job, {})
        continue
      }
      try {
        this.checkPlaces(job)
      } catch (err) {
        if (!(err instanceof Failure)) throw err
        if (state === 'active' || job.transfer.reason?.code !== err.payload.code) {
          this.stop(job, 'queued', { state: 'waiting', reason: err.payload })
        }
        continue
      }
      const copy = isCopy(job.transfer)
      if (copy) this.read(job)
      const copied = copy ? this.copy(job, seconds) : 0
      if (!copy) this.move(job)
      const finished = job.unread.length === 0 && !job.items.some((item) => open.includes(item.state))
      if (finished) this.trash.mark(job.entries.map(({ id }) => id), false)
      this.change(job, {
        reason: null,
        scanned: job.unread.length === 0,
        state: finished ? 'finished' : 'active',
        speed: finished ? 0 : Math.round(copied / seconds),
        finished_at: finished ? new Date().toISOString() : null,
      })
    }
  }

  /** Throws if one of the servers is away, or the target may be on a disk that is not mounted. */
  private checkPlaces({ transfer: { target, sources }, request }: Job): void {
    for (const { connection } of sources) this.disk.open({ connection, path: '' })
    const folder = target && this.disk.open(target)
    const { target_has: has } = request
    if (has !== undefined && folder?.kind === 'folder' && !folder.children.has(has)) {
      throw new Failure('path_not_found', `"${has}" is not in the target folder any more, so its disk may not be mounted`)
    }
  }

  /** What has begun is done in the next step, so that one can see it. */
  private move(job: Job): void {
    this.finishMoves(job)
    for (const item of job.items.filter(({ state }) => state === 'queued').slice(0, movesAtOnce)) item.state = 'moving'
  }

  /** Returns false if there was nothing to finish. */
  private finishMoves({ transfer, items, request }: Job): boolean {
    let found = false
    for (const [n, item] of items.entries()) {
      if (item.state !== 'moving') continue
      found = true
      Object.assign(item, this.trash.step(transfer, item, request.sources[n]))
    }
    return found
  }

  /** Changes files of a transfer directly, to set up a certain situation. */
  edit(id: string, change: (item: TransferItem, index: number) => Partial<TransferItem> | null): void {
    const job = this.job(id)
    for (const [index, item] of job.items.entries()) Object.assign(item, change(item, index))
    this.change(job, {})
  }

  /** Changes a transfer itself, for the same purpose. */
  editTransfer(id: string, change: Partial<Transfer>): void {
    this.change(this.job(id), change)
  }

  private read(job: Job): void {
    for (const place of job.unread.splice(0, atOnce)) {
      try {
        const node = this.disk.open(place.source)
        if (place.chosen) this.rename(job, place, node)
        if (node.kind !== 'folder') {
          this.add(job, place, node.kind === 'file' ? { size: node.size } : refused(place.name, node.kind))
          continue
        }
        const into = join(place.into, place.name)
        for (const [name, child] of node.children) {
          const found = { source: { ...place.source, path: join(place.source.path, name) }, into, name }
          if (child.kind === 'folder') job.unread.push(found)
          else this.add(job, found, child.kind === 'file' ? { size: child.size } : refused(name, child.kind))
        }
      } catch (err) {
        if (!(err instanceof Failure)) throw err
        this.add(job, place, { state: 'failed', error: err.payload, attempts: 1 })
      }
    }
  }

  /** Something that the user has selected gets another name if the target has the same, and a warning. */
  private rename(job: Job, place: Place, node: FakeNode): void {
    const target = this.disk.open(job.target)
    if (target.kind !== 'folder' || job.transfer.on_conflict === 'skip') return
    const name = freeName(place.name, target, node.kind === 'folder')
    if (name === place.name) return
    const warning = `"${place.name}" exists already at the target, so the copy is called "${name}".`
    job.transfer = { ...job.transfer, warnings: [...job.transfer.warnings, warning] }
    place.name = name
  }

  private add(job: Job, place: Place, more: Partial<TransferItem>): void {
    const target = { ...job.target, path: join(place.into, place.name) }
    job.items.push(newItem(job.items.length, place.source, target, { kind: 'file', ...more }))
  }

  private copy(job: Job, seconds: number): number {
    for (const item of job.items) {
      if (item.state === 'committing') this.commit(job, item)
      else if (item.state === 'verifying') item.state = 'committing'
    }
    let budget = job.rate * seconds
    let small = 60 // files in one step, because each of them costs time however small it is
    const first = job.items.filter((item) => item.state === 'copying' || item.state === 'queued')
    for (const item of first) {
      if (budget <= 0 || small-- === 0) break
      item.state = 'copying'
      const part = Math.min(budget, (item.size ?? 0) - item.bytes)
      item.bytes += part
      budget -= part
      if (item.bytes >= (item.size ?? 0)) item.state = 'verifying'
    }
    return job.rate * seconds - budget
  }

  private commit(job: Job, item: TransferItem): void {
    const root = this.disk.open(job.target)
    if (root.kind !== 'folder' || !item.target) return
    const { path } = item.target
    const parent = makeFolder(root, parentOf(path.slice(job.target.path.length).replace(/^\//, '')))
    const wanted = nameOf(path)
    if (parent.children.has(wanted) && job.transfer.on_conflict === 'skip') {
      Object.assign(item, { state: 'skipped', bytes: 0, error: payload('bad_request', `"${wanted}" exists already at the target`) })
      return
    }
    const name = freeName(wanted, parent)
    item.target = { ...item.target, path: join(parentOf(path), name) }
    parent.children.set(name, { kind: 'file', size: item.size, mtime: new Date().toISOString() })
    Object.assign(item, { state: 'done', verified: Number(item.id.slice(2)) % 3 ? 'hash:sha256' : 'readback' })
  }

  /** Files that are half copied start again from zero, as with the real engine. What the server is moving goes on. */
  private stop(job: Job, to: ItemState, change: Partial<Transfer>): void {
    const ends = (item: TransferItem) => open.includes(item.state) && item.state !== 'moving'
    for (const item of job.items) if (ends(item)) Object.assign(item, { state: to, bytes: 0 })
    this.change(job, { ...change, speed: 0 })
  }

  private change(job: Job, change: Partial<Transfer>): void {
    const files = { total: job.items.length, done: 0, skipped: 0, failed: 0 }
    const bytes = { total: 0, done: 0 }
    for (const item of job.items) {
      if (item.state === 'done' || item.state === 'skipped' || item.state === 'failed') files[item.state]++
      if (!isCopy(job.transfer)) continue // nothing goes through the engine
      bytes.total += item.size ?? 0
      bytes.done += item.bytes
    }
    const next = { ...job.transfer, files, bytes, ...change }
    const running = next.state === 'active' && next.scanned && next.speed > 0
    next.eta = running ? Math.ceil((bytes.total - bytes.done) / next.speed) : null
    job.transfer = next
    this.disk.emit('transfer', this.shown(job))
  }

  private job(id: string): Job {
    const job = this.jobs.find((each) => each.transfer.id === id)
    if (!job) throw new Failure('not_found', 'no such transfer')
    return job
  }
}

const isSame = (a: Location, b: Location) => a.connection === b.connection && a.path === b.path
const hasEnded = ({ transfer: { state } }: Job) => state === 'finished' || state === 'cancelled'

function folderOf({ connection, path }: Location | Source): Location {
  return { connection, path: parentOf(path) }
}

function newItem(index: number, source: Location, target: Location | null, more: Partial<TransferItem>): TransferItem {
  return {
    id: `i_${index + 1}`,
    kind: null,
    source,
    target,
    trashed: null,
    state: 'queued',
    size: null,
    bytes: 0,
    verified: '',
    error: null,
    attempts: 0,
    ...more,
  }
}

/** What becomes of something that cannot be copied. */
function refused(name: string, kind: 'link' | 'special'): Partial<TransferItem> {
  const what = kind === 'link' ? 'a symbolic link' : 'neither a file nor a folder'
  return { kind, state: 'skipped', error: payload('bad_request', `"${name}" is ${what}, and only files and folders can be copied`) }
}
