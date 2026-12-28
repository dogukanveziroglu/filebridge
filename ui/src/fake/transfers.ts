import type {
  EraseTrash,
  ForgetTrash,
  ForgottenTrash,
  ItemState,
  Location,
  NewTransfer,
  Source,
  Transfer,
  TransferItem,
  TransferItems,
} from '../engine/types'
import { isInTrash, isTrash } from '../engine/trash'
import { Failure, payload } from './fail'
import { checkRequest, clash, freeName, isCopy, isWithin, join, makeFolder, nameOf, parentOf, type Places, placesOf } from './moves'
import { decide, isReplacing, whyLeftOut } from './replace'
import type { FakeTrash, Kept } from './trash'
import { type FakeFolder, type FakeNode, find } from './tree'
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
  /** How many items there were, also those that an update has taken out again. */
  count: number
  /** What has not been read yet. */
  unread: Place[]
  /** Bytes per second while it runs. */
  rate: number
  request: NewTransfer
  /** What a restore brings back and an erase deletes, in the order of its items. */
  entries: readonly Kept[]
  /** The ids of these entries. */
  takes: ReadonlySet<string>
  places: Places
  /** Only for a copy that replaces: the names that it has given away, and the items that have replaced a file. */
  names: Set<string>
  replaced: Set<string>
  /** Only for an update: the items that it has found unchanged, which no list has, and how many it has left out. */
  unchanged: Set<string>
  leftOut: number
  /** The first warnings, and how many more there were. */
  warnings: string[]
  moreWarnings: number
}

const atOnce = 4
const movesAtOnce = 8
/** How many files an update can compare in a second. */
const comparedInASecond = 4000
/** Files and folders that a server deletes for good in a second, and in how many folders of the trash at a time. */
const erasedInASecond = 1000
const erasesAtOnce = 4
/** How many places an erase shows. It can have very many. */
const placesShown = 100
const pageSize = 200
/** How many warnings a transfer keeps, and how many of them can be about new names. */
const mostWarnings = 50
const mostNewNames = 10
const noUpdate =
  'An update is not possible at this target, because it does not keep the times of files, or because nobody can find that out. ' +
  'The files that exist there stay as they are. To copy them all the same, choose to replace them.'
const open: ItemState[] = ['queued', 'copying', 'verifying', 'committing', 'moving', 'erasing']

/** The transfers of the fake engine. Nothing happens except in `step`. */
export class FakeTransfers {
  private jobs: Job[] = []
  private readonly disk: Disk
  private readonly trash: FakeTrash
  private count = 0

  constructor(disk: Disk, trash: FakeTrash) {
    this.disk = disk
    this.trash = trash
    const who = (uses: (job: Job, entry: Kept) => boolean) => (entry: Kept) =>
      this.jobs.find((job) => !hasEnded(job) && uses(job, entry))?.transfer
    trash.users = { takes: who(({ takes }, { id }) => takes.has(id)), blocks: who(isInTheWay) }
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
    if (isReplacing(this.job(id).transfer)) {
      throw new Failure('bad_request', 'this copy has replaced files; put single old versions back from the trash')
    }
    const ids = this.trash.of(id).map((entry) => entry.id)
    if (ids.length === 0) throw new Failure('bad_request', 'this transfer has nothing in the trash')
    const rest = ids.filter((each) => !this.jobs.some((job) => !hasEnded(job) && job.takes.has(each)))
    return this.restoreTrash(rest.length === 0 ? ids : rest)
  }

  restoreTrash(ids: readonly string[]): Transfer {
    if (ids.length === 0) throw new Failure('bad_request', 'ids must not be empty', { field: 'ids' })
    const entries = this.trash.withIds(ids)
    const part = entries.find(({ incomplete }) => incomplete)
    if (part) throw new Failure('changed', `"${nameOf(part.path)}" cannot be put back any more, because a part of it may be gone`)
    const other = this.jobs.find((job) => !hasEnded(job) && ids.some((id) => job.takes.has(id)))
    if (other) {
      const what = other.transfer.operation === 'erase' ? 'some of it is being deleted for good' : 'some of it is on its way back already'
      throw new Failure('in_use', what, { transfer: other.transfer.id })
    }
    return this.beginInTrash('restore', entries)
  }

  /** Deletes entries of the trash for good, or everything that the user has seen counted. */
  eraseTrash({ ids, holds, marks, all }: EraseTrash): Transfer {
    if ((ids === undefined) === (all === undefined) || (all && (holds || marks))) throw new Failure('bad_request', 'either ids or all is needed')
    if (ids?.length === 0) throw new Failure('bad_request', 'ids must not be empty', { field: 'ids' })
    const entries = all ? this.trash.seen(all) : this.trash.free(ids ?? [], holds, marks)
    // What is in the place of another one goes with that.
    const isInside = ({ connection, place }: Kept) =>
      entries.some((other) => other.connection === connection && place.startsWith(`${other.place}/`))
    return this.beginInTrash('erase', entries.filter((entry) => !isInside(entry)))
  }

  /** Takes entries off the list of the trash, and says for the last time where they are. */
  forgetTrash({ ids, missing, connection }: ForgetTrash): ForgottenTrash {
    if ((ids === undefined) === !missing) throw new Failure('bad_request', 'either ids or missing is needed')
    const entries = this.trash.drop(ids ?? this.trash.missing(connection))
    return { removed: entries.length, entries }
  }

  private beginInTrash(operation: 'restore' | 'erase', entries: readonly Kept[]): Transfer {
    // The transfer names the old places, and its items those in the trash.
    const old = entries.map(({ connection, path }) => ({ connection, path }))
    const things = entries.map(({ connection, place }) => ({ connection, path: place }))
    const isErase = operation === 'erase'
    // At least one of each connection, because others find it by them.
    const isShown = ({ connection }: Location, n: number) => n < placesShown || old.findIndex((each) => each.connection === connection) === n
    const what = { operation, sources: isErase ? old.filter(isShown) : old, target: null, name: '', on_conflict: '' }
    const transfer = this.begin({ sources: things }, { ...what, folders: isErase ? [] : entries.map(folderOf) }, entries)
    for (const { id } of entries) this.trash.setProblem(id, null)
    return transfer
  }

  private begin(
    request: NewTransfer,
    what: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name' | 'on_conflict' | 'folders'>,
    entries: readonly Kept[],
    rate = 0,
  ): Transfer {
    const places = placesOf(what, entries)
    for (const job of this.jobs) {
      const place = hasEnded(job) ? undefined : clash(places, job.places)
      if (place) throw new Failure('in_use', `another transfer still works with "${nameOf(place.path)}"`, { transfer: job.transfer.id })
    }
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
      files: { total: copy ? 0 : request.sources.length, done: 0, skipped: 0, failed: 0, replaced: 0, unchanged: 0 },
      bytes: { total: 0, done: 0 },
      originals: null,
      speed: 0,
      eta: null,
      warnings: [],
      created_at: new Date().toISOString(),
      finished_at: null,
    }
    const target = what.target ?? { connection: '', path: '' }
    const takes = new Set(entries.map(({ id }) => id))
    const seen = { names: new Set<string>(), replaced: new Set<string>(), unchanged: new Set<string>(), leftOut: 0 }
    const said = { warnings: [], moreWarnings: 0 }
    const job: Job = { transfer, target, items: [], count: 0, unread: [], rate, request, entries, takes, places, ...seen, ...said }
    if (what.on_conflict === 'update' && this.disk.connection(target.connection).keepsTimes === false) warn(job, noUpdate)
    if (copy) {
      job.unread = what.sources.map((source) => ({ source, into: target.path, name: what.name || nameOf(source.path), chosen: true }))
    } else {
      job.items = request.sources.map(({ connection, path, kind }, n) => {
        const source = { connection, path }
        return newItem(n, source, this.placeFor(job, source, n), { kind: kind ?? entries[n]?.kind ?? null, size: entries[n]?.size ?? null })
      })
    }
    this.jobs.unshift(job)
    this.disk.emit('transfer', transfer)
    return transfer
  }

  /** Where something goes that is not copied. A delete says it only when the thing is there, and an erase never. */
  private placeFor({ transfer, target, entries }: Job, source: Location, n: number): Location | null {
    if (transfer.operation === 'delete' || transfer.operation === 'erase') return null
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
      this.stop(job, 'cancelled', { state: 'cancelled', reason: null, finished_at: new Date().toISOString() })
    }
    if (action === 'retry' && state !== 'cancelled') {
      // What is not what somebody has chosen to delete for good has to be chosen again. And a copy that was damaged under its
      // name would count as a file that exists, or as an unchanged one.
      const { operation, on_conflict: rule } = job.transfer
      const isErase = operation === 'erase'
      const stays = ({ error }: TransferItem) =>
        error?.code === 'changed' && (isErase || (operation === 'copy' && (rule === 'skip' || rule === 'update')))
      const failed = job.items.filter((item) => item.state === 'failed')
      if (failed.length > 0 && failed.every(stays)) {
        throw new Failure('changed', isErase ? 'look at the trash, and choose there again what is to be deleted' : 'look at the file at the target, and delete it if it is no good')
      }
      for (const [n, item] of job.items.entries()) {
        if (item.state !== 'failed' || stays(item)) continue
        Object.assign(item, { state: 'queued', error: null, bytes: 0 })
        this.trash.setProblem(job.entries[n]?.id ?? '', null)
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
      const erased = job.transfer.operation === 'erase' ? this.erase(job, seconds) : 0
      if (!copy && job.transfer.operation !== 'erase') this.move(job)
      const finished = job.unread.length === 0 && !job.items.some((item) => open.includes(item.state))
      this.change(job, {
        erased: finished ? 0 : job.transfer.erased + erased,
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
  private finishMoves(job: Job): boolean {
    const { transfer, items, request, entries } = job
    let found = false
    for (const [n, item] of items.entries()) {
      if (item.state !== 'moving') continue
      found = true
      const wanted = item.target?.path
      Object.assign(item, this.trash.step(transfer, item, request.sources[n]))
      const given = item.target?.path
      if (wanted !== undefined && given !== undefined && given !== wanted) {
        warn(job, `"${nameOf(wanted)}" exists already there, so it is called "${nameOf(given)}" now.`, mostNewNames)
      }
      this.trash.setProblem(entries[n]?.id ?? '', item.error)
    }
    return found
  }

  /** Goes on with what has begun, and begins with everything in the next folders. Returns how many files and folders are gone. */
  private erase(job: Job, seconds: number): number {
    const most = erasedInASecond * seconds
    let left = most
    for (const [n, item] of job.items.entries()) {
      if (item.state !== 'erasing' || left <= 0) continue
      const { gone, end } = this.trash.erase(job.entries[n]?.id ?? '', item.source, left)
      left -= gone
      if (end) Object.assign(item, end)
      if (end?.state !== 'done' || item.kind !== 'folder') continue
      // What was chosen too and was inside of it has gone with it.
      for (const other of job.items) if (isBelow(item.source, other.source)) Object.assign(other, { state: 'done', error: null })
    }
    const folders = new Set<string>()
    for (const item of job.items) {
      if (item.state !== 'queued' && item.state !== 'erasing') continue
      const folder = `${item.source.connection}:${parentOf(item.source.path)}`
      if (!folders.has(folder) && folders.size === erasesAtOnce) continue
      folders.add(folder)
      item.state = 'erasing'
    }
    return most - left
  }

  /** Changes files of a transfer directly, to set up a certain situation. */
  edit(id: string, change: (item: TransferItem, index: number) => Partial<TransferItem> | null): void {
    const job = this.job(id)
    for (const [index, item] of job.items.entries()) Object.assign(item, change(item, index))
    this.change(job, {})
  }

  /** Changes a transfer itself, for the same purpose. */
  editTransfer(id: string, change: Partial<Transfer>): void {
    const job = this.job(id)
    if (change.warnings) job.warnings = [...change.warnings]
    this.change(job, change)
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
        const why = this.whyNotThere(job, place, true)
        if (why !== null) {
          this.add(job, place, { kind: 'folder', ...skipped(why) })
          continue
        }
        const into = join(place.into, place.name)
        for (const [name, child] of node.children) {
          const found = { source: { ...place.source, path: join(place.source.path, name) }, into, name }
          if (child.kind === 'folder' && isTrash(name)) continue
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
    if (target.kind !== 'folder' || job.transfer.on_conflict !== 'keep_both') return
    const name = freeName(place.name, target, node.kind === 'folder')
    if (name === place.name) return
    warn(job, `"${place.name}" exists already at the target, so the copy is called "${name}".`, mostNewNames)
    place.name = name
  }

  /** Why something cannot have its name at the target, whatever is in it. Otherwise null. */
  private whyNotThere({ transfer, target }: Job, { into, name }: Place, isFolder: boolean): string | null {
    const { type, tree } = this.disk.connection(target.connection)
    const folder = find(tree, into)
    if (folder?.kind !== 'folder' || transfer.on_conflict === 'keep_both') return null
    const there = folder.children.get(name)
    if (there) return isFolder && there.kind !== 'folder' ? `"${name}" exists already at the target` : null
    // An FTP server cannot say whether it ignores case.
    if (type !== 'ftp' || !isReplacing(transfer)) return null
    const other = [...folder.children.keys()].find((each) => each.toLowerCase() === name.toLowerCase())
    return other === undefined ? null : `the target has "${other}", and nobody can tell whether that is the same name for the server`
  }

  private add(job: Job, place: Place, more: Partial<TransferItem>): void {
    const target = { ...job.target, path: join(place.into, place.name) }
    const item = newItem(job.count++, place.source, target, { kind: 'file', ...more })
    job.items.push(item)
    if (item.state !== 'queued' || !isReplacing(job.transfer)) return
    const why = this.whyNotThere(job, place, false)
    if (why !== null) Object.assign(item, skipped(why))
    else if (job.names.has(target.path)) Object.assign(item, skipped(`another file of this transfer has the name "${place.name}" at the target already`))
    job.names.add(target.path)
  }

  private copy(job: Job, seconds: number): number {
    for (const item of job.items) {
      if (item.state === 'committing') this.commit(job, item)
      else if (item.state === 'verifying') item.state = 'committing'
    }
    let budget = job.rate * seconds
    let small = 60 // files in one step, because each of them costs time however small it is
    let compared = comparedInASecond * seconds
    const first = job.items.filter((item) => item.state === 'copying' || item.state === 'queued')
    for (const item of first) {
      if (budget <= 0 || small === 0 || compared-- <= 0) break
      if (item.state === 'queued' && isReplacing(job.transfer) && this.isLeftAlone(job, item)) continue
      small--
      item.state = 'copying'
      const part = Math.min(budget, (item.size ?? 0) - item.bytes)
      item.bytes += part
      budget -= part
      if (item.bytes >= (item.size ?? 0)) item.state = 'verifying'
    }
    job.items = job.items.filter(({ id }) => !job.unchanged.has(id))
    return job.rate * seconds - budget
  }

  /** Whether a copy that replaces does nothing with a file, because of what has its name. Then the item says why. */
  private isLeftAlone(job: Job, item: TransferItem): boolean {
    const { source, target } = item
    if (!target) return false
    const { type, tree, keepsTimes = true } = this.disk.connection(target.connection)
    const there = find(tree, target.path)
    const name = nameOf(target.path)
    if (!there) return false
    if (there.kind !== 'file') return settle(item, skipped(`"${name}" exists already at the target, and is not a file`))
    if (isSame(source, target)) return settle(item, skipped(`"${name}" is its own target`))
    if (isInTrash(target.path)) return settle(item, skipped(`"${name}" exists already in a trash, and nothing is replaced there`))
    const ours = this.look(source)
    const verdict = decide(job.transfer.on_conflict, ours, there, keepsTimes)
    if (verdict === 'unchanged') {
      job.unchanged.add(item.id)
      return true
    }
    if (verdict !== 'replace') {
      job.leftOut++
      return settle(item, skipped(whyLeftOut(verdict, name, ours, there)))
    }
    if (type !== 's3') return false
    const error = payload('cannot_move', `this connection cannot put "${name}" into a trash, so it cannot be replaced`)
    return settle(item, { state: 'failed', error, attempts: 1 })
  }

  /** What is at a place, or null if nobody can say it. */
  private look(place: Location): FakeNode | null {
    try {
      return this.disk.open(place)
    } catch (err) {
      if (err instanceof Failure) return null
      throw err
    }
  }

  private commit(job: Job, item: TransferItem): void {
    const root = this.disk.open(job.target)
    if (root.kind !== 'folder' || !item.target) return
    const { path } = item.target
    const folders = parentOf(path.slice(job.target.path.length).replace(/^\//, ''))
    const file = noFolder(root, folders)
    if (file !== null) {
      Object.assign(item, { state: 'failed', bytes: 0, error: payload('not_a_folder', `"${join(job.target.path, file)}" is a file`), attempts: 1 })
      return
    }
    const parent = makeFolder(root, folders)
    const wanted = nameOf(path)
    if (isReplacing(job.transfer)) {
      // What has the name can be something else than before the upload.
      const why = this.whyNotThere(job, { source: item.source, into: parentOf(path), name: wanted }, false)
      if (why !== null && settle(item, skipped(why))) return
      if (parent.children.has(wanted)) {
        if (this.isLeftAlone(job, item)) return
        this.trash.replace(job.transfer, item.target)
        job.replaced.add(item.id)
      }
    }
    if (parent.children.has(wanted) && job.transfer.on_conflict === 'skip') {
      Object.assign(item, { state: 'skipped', bytes: 0, error: payload('bad_request', `"${wanted}" exists already at the target`) })
      return
    }
    const name = freeName(wanted, parent)
    item.target = { ...item.target, path: join(parentOf(path), name) }
    // A copy has the time of the original, or else an update could never find anything unchanged.
    const { keepsTimes = true } = this.disk.connection(item.target.connection)
    const source = keepsTimes ? this.look(item.source) : null
    parent.children.set(name, { kind: 'file', size: item.size, mtime: source?.mtime ?? new Date().toISOString() })
    Object.assign(item, { state: 'done', verified: Number(item.id.slice(2)) % 3 ? 'hash:sha256' : 'readback' })
  }

  /** Files that are half copied start again from zero, as with the real engine. What the server is moving goes on. */
  private stop(job: Job, to: ItemState, change: Partial<Transfer>): void {
    const ends = (item: TransferItem) => open.includes(item.state) && item.state !== 'moving'
    for (const item of job.items) if (ends(item)) Object.assign(item, { state: to, bytes: 0 })
    this.change(job, { ...change, speed: 0, erased: 0 })
  }

  private change(job: Job, change: Partial<Transfer>): void {
    const files = { total: job.items.length, done: 0, skipped: 0, failed: 0, replaced: 0, unchanged: job.unchanged.size }
    const bytes = { total: 0, done: 0 }
    for (const item of job.items) {
      if (item.state === 'done' || item.state === 'skipped' || item.state === 'failed') files[item.state]++
      if (item.state === 'done' && job.replaced.has(item.id)) files.replaced++
      if (!isCopy(job.transfer)) continue // nothing goes through the engine
      bytes.total += item.size ?? 0
      bytes.done += item.bytes
    }
    const next = { ...job.transfer, files, bytes, warnings: warningsOf(job), ...change }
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
const isBelow = (above: Location, place: Location) => above.connection === place.connection && isWithin(above.path, place.path)
const hasEnded = ({ transfer: { state } }: Job) => state === 'finished' || state === 'cancelled'

/** Whether a transfer keeps an entry from being deleted for good. */
function isInTheWay({ transfer, takes, places }: Job, entry: Kept): boolean {
  if (takes.has(entry.id) || entry.transfer === transfer.id) return true
  // Everything that an erase needs is in the folder of its operation.
  return clash(placesOf({ operation: 'erase', sources: [], target: null, name: '', on_conflict: '' }, [entry]), places) !== undefined
}

/** Adds a warning to a transfer, once. If it has the `most` of them already, it is only counted. */
function warn(job: Job, warning: string, most = mostWarnings): void {
  if (job.warnings.includes(warning)) return
  if (job.warnings.length < most) job.warnings.push(warning)
  else job.moreWarnings++
}

/** The warnings of a transfer, with the numbers of what an update has left out and of what is not shown. */
function warningsOf({ warnings, leftOut, moreWarnings }: Job): string[] {
  const all = [...warnings]
  if (leftOut > 0) all.push(`Files that are newer at the target, or of which nobody can tell: ${leftOut}. They were not copied; the list of files names them.`)
  if (moreWarnings > 0) {
    all.push(`Warnings that are not shown here: ${moreWarnings}. The list of files has all new names, and the log of the engine all copies that could not be deleted.`)
  }
  return all
}

/** The first thing on the way to a folder that is none, or null. */
function noFolder(root: FakeFolder, path: string): string | null {
  const parts = path === '' ? [] : path.split('/')
  const above = parts.map((_, n) => parts.slice(0, n + 1).join('/'))
  return above.find((each) => (find(root, each)?.kind ?? 'folder') !== 'folder') ?? null
}

/** Gives an item its last state. */
function settle(item: TransferItem, change: Partial<TransferItem>): true {
  Object.assign(item, { bytes: 0, ...change })
  return true
}

const skipped = (message: string): Partial<TransferItem> => ({ state: 'skipped', error: payload('bad_request', message) })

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
