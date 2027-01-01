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
import { checkRequest, clash, freeName, isBetween, isCopy, isWithin, join, makeFolder, nameOf, parentOf, type Places, placesOf } from './moves'
import { goOn, isSealed, newRun, pendingText, progressIn, type Run, wayOf } from './objects'
import {
  contentsOf,
  copyHasGone,
  copyIsGone,
  goneFrom,
  holdsTrash,
  isRealTrash,
  lookFirst,
  looksLikeTrash,
  mayGo,
  mayLeave,
  newOriginal,
  notAllOf,
  notCopied,
  notLetGo,
  notLookedAt,
  noteOf,
  type Original,
  whyDifferent,
  writtenLate,
} from './originals'
import { decide, isReplacing, whyLeftOut } from './replace'
import { type FakeTrash, type Kept, shownPlace } from './trash'
import { type FakeFolder, type FakeNode, find, folder as newFolder } from './tree'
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
  /** Only for a move to another connection: the chosen thing that this is or belongs to. */
  original?: Original | undefined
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
  /** Only for a move to another connection: what was chosen. The items are those of the copy. */
  originals: Original[]
  /** What gets another place in an object store, by the ids of its items, until it is there or the copies are gone. */
  runs: Map<string, Run>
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
const originalsAtOnce = 4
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
const noEmptyFolders = 'The target has no real folders, so empty folders do not appear there.'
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
    const inTrash = this.trash.of(job.transfer.id)
    const originals = job.originals.length > 0 ? countOriginals(job.originals, inTrash) : null
    const { in_trash: before, originals: old } = job.transfer
    if (inTrash.length !== before || originals?.bytes !== old?.bytes || originals?.unclear !== old?.unclear) {
      job.transfer = { ...job.transfer, in_trash: inTrash.length, originals }
    }
    return job.transfer
  }

  items(id: string, state: string | null, cursor: string | null): TransferItems {
    const job = this.job(id)
    // An original has a line only when it has stayed, or when something in it was written at the last moment.
    const stayed = job.originals
      .filter((original) => original.state === 'failed')
      .map(({ item, entry }): TransferItem => {
        const { error } = item
        const trashed = this.trash.placeOf(entry)
        const isGone = entry !== null && trashed === null
        return { ...item, trashed, error: isGone && error ? { ...error, message: `${error.message} (it is not in the trash any more)` } : error }
      })
    const items = stayed.length === 0 ? job.items : [...stayed, ...job.items].toSorted((a, b) => Number(a.id.slice(2)) - Number(b.id.slice(2)))
    const from = cursor === null ? 0 : Number(cursor)
    const matching = state === null ? items : items.filter((item) => item.state === state)
    const next = from + pageSize
    return { items: matching.slice(from, next), next: next < matching.length ? String(next) : null }
  }

  create(request: NewTransfer, rate = 64_000_000, origin = ''): Transfer {
    checkRequest(request, (id) => this.disk.connection(id))
    const { operation = 'copy', sources, target, name = '', on_conflict: rule } = request
    return this.begin(request, {
      operation,
      sources: sources.map(({ connection, path }) => ({ connection, path })),
      target: target ?? null,
      name,
      on_conflict: operation === 'delete' ? '' : (rule ?? (name === '' ? 'keep_both' : 'fail')),
      folders: [...(target ? [target] : []), ...(operation === 'copy' ? [] : sources.map(folderOf))],
      origin,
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
    this.refuseTooEarly(id)
    const ids = this.trash.of(id).map((entry) => entry.id)
    if (ids.length === 0) throw new Failure('bad_request', 'this transfer has nothing in the trash')
    const rest = ids.filter((each) => !this.jobs.some((job) => !hasEnded(job) && job.takes.has(each)))
    return this.restoreTrash(rest.length === 0 ? ids : rest)
  }

  restoreTrash(ids: readonly string[]): Transfer {
    if (ids.length === 0) throw new Failure('bad_request', 'ids must not be empty', { field: 'ids' })
    const entries = this.trash.withIds(ids)
    const part = entries.find(({ incomplete, way }) => incomplete && way !== 'versions')
    if (part) throw new Failure('changed', `"${nameOf(part.path)}" cannot be put back any more, because a part of it may be gone`)
    const other = this.jobs.find((job) => !hasEnded(job) && ids.some((id) => job.takes.has(id)))
    if (other) {
      const what = other.transfer.operation === 'erase' ? 'some of it is being deleted for good' : 'some of it is on its way back already'
      throw new Failure('in_use', what, { transfer: other.transfer.id })
    }
    for (const { transfer } of entries) this.refuseTooEarly(transfer)
    return this.beginInTrash('restore', entries)
  }

  /**
   * Refuses to put back what a deletion in an object store has done as long as it still brings something to the trash that
   * nobody can stop. Otherwise only a part would come back, and the rest would get to the trash after that.
   */
  private refuseTooEarly(id: string): void {
    const job = this.jobs.find(({ transfer }) => transfer.id === id)
    if (job?.transfer.operation !== 'delete') return
    const goesOn = (item: TransferItem) => {
      const run = job.runs.get(item.id)
      return run !== undefined && isSealed(run)
    }
    const late = job.items.find(goesOn)
    if (!late) return
    const why = `nothing of this deletion can be put back yet, because "${late.source.path}" is still on its way to the trash`
    throw new Failure('in_use', `${why}; wait until that has ended, or resume it if it is paused`, { transfer: id })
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
    const things = entries.map((entry) => ({ connection: entry.connection, path: shownPlace(entry) }))
    const isErase = operation === 'erase'
    // At least one of each connection, because others find it by them.
    const isShown = ({ connection }: Location, n: number) => n < placesShown || old.findIndex((each) => each.connection === connection) === n
    const what = { operation, sources: isErase ? old.filter(isShown) : old, target: null, name: '', on_conflict: '' }
    const transfer = this.begin({ sources: things }, { ...what, folders: isErase ? [] : entries.map(folderOf) }, entries)
    for (const { id } of entries) this.trash.tryAgain(id)
    return transfer
  }

  private begin(
    request: NewTransfer,
    what: Pick<Transfer, 'operation' | 'sources' | 'target' | 'name' | 'on_conflict' | 'folders'> & { origin?: string },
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
      origin: '',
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
      objects: null,
      speed: 0,
      eta: null,
      speed_limit: 0,
      warnings: [],
      notes: [],
      created_at: new Date().toISOString(),
      finished_at: null,
    }
    const target = what.target ?? { connection: '', path: '' }
    const takes = new Set(entries.map(({ id }) => id))
    const seen = { names: new Set<string>(), replaced: new Set<string>(), unchanged: new Set<string>(), leftOut: 0 }
    const said = { warnings: [], moreWarnings: 0 }
    const job: Job = { transfer, target, items: [], count: 0, unread: [], rate, request, entries, takes, places, originals: [], runs: new Map(), ...seen, ...said }
    if (what.on_conflict === 'update' && this.disk.connection(target.connection).keepsTimes === false) warn(job, noUpdate)
    if (isBetween(what)) {
      job.originals = request.sources.map((asked) => {
        const row = job.count++
        const { connection, path, kind = null } = asked
        return newOriginal(newItem(job.count++, { connection, path }, null, { kind }), asked, row)
      })
      job.unread = job.originals.map((original) => chosenPlace(job, original))
      job.transfer = { ...transfer, originals: countOriginals(job.originals, []) }
    } else if (copy) {
      job.unread = what.sources.map((source) => ({ source, into: target.path, name: what.name || nameOf(source.path), chosen: true }))
    } else {
      job.items = request.sources.map(({ connection, path, kind }, n) => {
        const source = { connection, path }
        return newItem(n, source, this.placeFor(job, source, n), { kind: kind ?? entries[n]?.kind ?? null, size: entries[n]?.size ?? null })
      })
    }
    this.jobs.unshift(job)
    this.disk.emit('transfer', job.transfer)
    return job.transfer
  }

  /** Where something goes that is not copied. A delete says it only when the thing is there, and an erase never. */
  private placeFor({ transfer, target, entries }: Job, source: Location, n: number): Location | null {
    if (transfer.operation === 'delete' || transfer.operation === 'erase') return null
    const path = entries[n]?.path ?? join(target.path, transfer.name || nameOf(source.path))
    return { connection: source.connection, path }
  }

  limit(id: string, limit: number): Transfer {
    const job = this.job(id)
    job.transfer = { ...job.transfer, speed_limit: limit }
    this.disk.emit('transfer', job.transfer)
    return job.transfer
  }

  control(id: string, action: string): Transfer {
    const job = this.job(id)
    const { state } = job.transfer
    const ended = state === 'finished' || state === 'cancelled'
    // Whoever pauses a transfer that misses something in the target folder says that this is right.
    // A move to another connection takes no such yes, because the originals go away after it.
    if (action === 'pause' && job.transfer.reason?.code === 'path_not_found' && job.originals.length === 0) delete job.request.target_has
    if (action === 'pause' && !ended) this.stop(job, 'queued', { state: 'paused', reason: null })
    if (action === 'resume' && state === 'paused') this.change(job, { state: 'active' })
    if (action === 'cancel' && !ended) {
      job.unread = []
      this.stop(job, 'cancelled', { state: 'cancelled', reason: null, finished_at: new Date().toISOString() })
    }
    if (action === 'retry' && job.originals.length > 0) return this.retryOriginals(job)
    if (action === 'retry' && state !== 'cancelled') {
      // What is not what somebody has chosen to delete for good has to be chosen again. And a copy that was damaged under its
      // name would count as a file that exists, or as an unchanged one.
      const { operation } = job.transfer
      const isErase = operation === 'erase'
      const stays = (item: TransferItem) => (isErase && item.error?.code === 'changed') || (operation === 'copy' && isDamaged(job, item))
      const failed = job.items.filter((item) => item.state === 'failed')
      if (failed.length > 0 && failed.every(stays)) {
        throw isErase ? new Failure('changed', 'look at the trash, and choose there again what is to be deleted') : lookAtCopy()
      }
      for (const [n, item] of job.items.entries()) {
        if (item.state !== 'failed' || stays(item)) continue
        Object.assign(item, { state: 'queued', error: null, bytes: 0 })
        this.trash.tryAgain(job.entries[n]?.id ?? '')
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
    const fine = this.list().filter(
      ({ state, files, warnings, originals }) =>
        state === 'finished' && files.failed === 0 && warnings.length === 0 && !originals?.failed && !originals?.unclear,
    )
    for (const { id } of fine) this.remove(id)
    return fine.length
  }

  /** The ids of the transfers that have not ended and need a connection. */
  using(connection: string): string[] {
    const uses = ({ state, sources, target }: Transfer) =>
      state !== 'finished' && state !== 'cancelled' && [target, ...sources].some((place) => place?.connection === connection)
    return this.list().filter(uses).map(({ id }) => id)
  }

  /** Lets time pass. */
  step(seconds: number): void {
    for (const job of this.jobs) {
      const { state } = job.transfer
      if (state !== 'active' && state !== 'waiting') {
        // A step that the server has begun is finished, whatever the user has said meanwhile.
        const hasFinished = [this.finishMoves(job, seconds), this.undo(job, seconds), this.finishOriginals(job)]
        if (hasFinished.includes(true)) this.change(job, {})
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
      // Of a move, everything is read before the first copy. So nothing has arrived of what cannot go.
      const isReading = job.originals.length > 0 && job.unread.length > 0
      if (!isReading) this.makeFolders(job)
      const copied = copy && !isReading ? this.copy(job, seconds) : 0
      this.finishOriginals(job)
      this.takeAway(job)
      const erased = job.transfer.operation === 'erase' ? this.erase(job, seconds) : 0
      if (!copy && job.transfer.operation !== 'erase') this.move(job, seconds)
      const finished = isCopied(job) && !job.originals.some((original) => original.state === 'queued' || original.state === 'leaving')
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
  private checkPlaces({ transfer: { target, sources }, request, originals, items }: Job): void {
    for (const { connection } of sources) this.disk.open({ connection, path: '' })
    const folder = target && this.targetOf(target)
    const { target_has: has } = request
    const isGone = has !== undefined && folder?.kind === 'folder' && !folder.children.has(has)
    if (isGone && originals.length > 0) {
      // What has arrived shows that it is the right folder.
      if (items.some(({ state }) => state === 'done')) return
      const message = `"${has}" is not in the target folder any more, so another disk or none may be mounted; if the folder is the right one, cancel the move and ask for it again`
      throw new Failure('path_not_found', message)
    }
    if (isGone) {
      throw new Failure('path_not_found', `"${has}" is not in the target folder any more, so its disk may not be mounted`)
    }
  }

  /** What is at the target. An object store has a folder at every free name, because a copy can go there. */
  private targetOf(target: Location): FakeNode {
    const isStore = this.disk.connection(target.connection).type === 's3'
    return (isStore ? this.open(target) : this.disk.open(target)) ?? newFolder()
  }

  /** What has begun is done in the next step, so that one can see it. */
  private move(job: Job, seconds: number): void {
    this.finishMoves(job, seconds)
    const free = movesAtOnce - job.items.filter(({ state }) => state === 'moving').length
    for (const item of job.items.filter(({ state }) => state === 'queued').slice(0, free)) item.state = 'moving'
  }

  /** Returns false if there was nothing to finish. */
  private finishMoves(job: Job, seconds: number): boolean {
    const { transfer, items, request, entries } = job
    let found = false
    for (const [n, item] of items.entries()) {
      if (item.state !== 'moving') continue
      found = true
      if (this.isInStore(item) && !this.relocate(job, n, item, seconds)) continue
      job.runs.delete(item.id)
      const wanted = item.target?.path
      Object.assign(item, this.trash.step(transfer, item, request.sources[n], entries[n]?.id))
      const given = item.target?.path
      if (wanted !== undefined && given !== undefined && given !== wanted) {
        const text = entries[n]?.hidden
          ? `"${wanted}" exists again, so the old one came back as "${given}".`
          : `"${nameOf(wanted)}" exists already there, so it is called "${nameOf(given)}" now.`
        warn(job, text, mostNewNames)
      }
      this.trash.setProblem(entries[n]?.id ?? '', item.error)
    }
    return found
  }

  /** Goes on with something in an object store. True when only its new place is left to be written down. */
  private relocate({ transfer, request, entries, runs }: Job, n: number, item: TransferItem, seconds: number): boolean {
    let run = runs.get(item.id)
    if (!run) {
      const entry = entries[n]
      try {
        const node = this.trash.look(transfer, item, request.sources[n], entry?.id)
        if (!node) return true
        const hides = entry ? entry.hidden !== null : wayOf(this.disk.connection(item.source.connection), transfer.operation) === 'versions'
        run = newRun(hides ? 'versions' : 'copy', node)
      } catch (err) {
        if (!(err instanceof Failure)) throw err
        Object.assign(item, { state: 'failed', error: err.payload, attempts: item.attempts + 1 })
        this.trash.setProblem(entry?.id ?? '', err.payload)
        return false
      }
      runs.set(item.id, run)
    }
    return goOn(run, seconds)
  }

  private isInStore({ source }: TransferItem): boolean {
    return this.disk.connection(source.connection).type === 's3'
  }

  /** How far a transfer is with what it does in object stores, or null if it does nothing there now. */
  private objectsIn({ items, runs }: Job, state: Transfer['state']): Transfer['objects'] {
    if (state !== 'active' && state !== 'cancelled') return null
    const isBegun = (item: TransferItem) => runs.has(item.id) || (item.state === 'moving' && this.isInStore(item))
    return progressIn(items.filter(isBegun).map(({ id }) => runs.get(id) ?? null))
  }

  /** Takes the copies away that a cancelled transfer has made. Returns false if there are none. */
  private undo({ runs }: Job, seconds: number): boolean {
    const undoing = [...runs].filter(([, { phase }]) => phase === 'undoing')
    for (const [id, run] of undoing) if (goOn(run, seconds)) runs.delete(id)
    return undoing.length > 0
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
        if (place.original) {
          this.readForMove(job, place, place.original)
          continue
        }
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
          if (child.kind === 'folder' && isTrash(name)) {
            if (!isRealTrash(name)) this.add(job, found, { kind: 'folder', ...skipped(looksLikeTrash(name)) })
          } else if (child.kind === 'folder') job.unread.push(found)
          else this.add(job, found, child.kind === 'file' ? { size: child.size } : refused(name, child.kind))
        }
      } catch (err) {
        if (!(err instanceof Failure)) throw err
        if (place.original) this.leaveOut(job, place.original, { state: 'failed', error: err.payload, attempts: 1 })
        else this.add(job, place, { state: 'failed', error: err.payload, attempts: 1 })
      }
    }
  }

  /** Reads a thing that goes to another connection, or a folder in it. Throws if the thing cannot go, so that nothing of it is copied. */
  private readForMove(job: Job, place: Place, original: Original): void {
    if (original.out) return
    const server = this.disk.connection(place.source.connection)
    const chosen = original.asked.path
    const node = this.openOrRefuse(place, chosen)
    if (place.chosen) {
      mayLeave(node, original.asked, server)
      const target = this.targetOf(job.target)
      const names = new Set(target.kind === 'folder' ? target.children.keys() : [])
      if (job.transfer.on_conflict === 'skip' && names.has(place.name)) {
        this.leaveOut(job, original, { kind: node.kind, state: 'skipped', error: payload('exists', `"${place.name}" exists already at the target`) })
        return
      }
      for (const { copy } of job.originals) if (copy) names.add(nameOf(copy.path))
      const name = freeName(place.name, { children: names }, node.kind === 'folder')
      if (name !== place.name) {
        original.renamed = `"${place.name}" exists already at the target, so the copy is called "${name}".`
        warn(job, original.renamed, mostNewNames)
        place.name = name
      }
      original.copy = { ...job.target, path: join(place.into, name) }
    }
    const inside = place.source.path.slice(chosen.length + 1)
    original.seen.set(inside, noteOf(node))
    if (node.kind !== 'folder') {
      original.files.push(this.add(job, place, { size: node.kind === 'file' ? node.size : null }, original.row))
      return
    }
    mayGo(node, place.source.path, chosen, server)
    const into = join(place.into, place.name)
    original.folders.push(into)
    for (const [name, child] of node.children) {
      if (child.kind === 'folder' && isRealTrash(name)) continue
      const found = { source: { ...place.source, path: join(place.source.path, name) }, into, name, original }
      if (child.kind === 'folder') {
        job.unread.push(found)
        continue
      }
      original.seen.set(join(inside, name), noteOf(child))
      original.files.push(this.add(job, found, { size: child.kind === 'file' ? child.size : null }))
    }
  }

  private openOrRefuse({ source, chosen: isChosen }: Place, chosen: string): FakeNode {
    try {
      return this.disk.open(source)
    } catch (err) {
      if (!(err instanceof Failure) || isChosen) throw err
      throw notAllOf(chosen, err.payload)
    }
  }

  /** Takes everything of a chosen thing out of the transfer again. Only one line stays, which says why. */
  private leaveOut(job: Job, original: Original, why: Partial<TransferItem>): void {
    const own = new Set(original.files)
    job.items = job.items.filter((item) => !own.has(item))
    job.unread = job.unread.filter((place) => place.original !== original)
    job.warnings = job.warnings.filter((warning) => warning !== original.renamed)
    Object.assign(original, newOriginal(original.item, original.asked, original.row), { out: true })
    const { source } = original.item
    job.items.push(newItem(original.row, source, { ...job.target, path: join(job.target.path, nameOf(source.path)) }, why))
    // Others can have it at once.
    job.places = placesOf({ ...job.transfer, sources: stillThere(job) }, [])
  }

  private makeFolders(job: Job): void {
    for (const original of job.originals) {
      const { type, tree } = this.disk.connection(job.target.connection)
      if (original.made) continue
      original.made = true
      const { folders, files } = original
      if (type !== 's3') for (const path of folders) makeFolder(tree, path)
      else if (folders.some((path) => !files.some(({ target }) => target && isWithin(path, target.path)))) warn(job, noEmptyFolders)
    }
  }

  /** The second half of a move to another connection: it begins when nothing is left to copy. */
  private takeAway(job: Job): void {
    for (const original of job.originals.filter(({ state }) => state === 'queued').slice(0, originalsAtOnce)) {
      try {
        this.letGo(job, original)
      } catch (err) {
        this.fail(original, err)
      }
    }
    if (!isCopied(job)) return
    for (const original of job.originals) {
      // If the copy of a single file has failed, that line says why, and the original has none.
      const isOver = original.out || (original.folders.length === 0 && original.files.some(({ state }) => state !== 'done'))
      if (original.state === 'waits' && !isOver) original.state = 'queued'
    }
  }

  /** Looks at the copy and at the original once more, and then puts the original into the trash. */
  private letGo(job: Job, original: Original): void {
    const { asked, copy, item } = original
    const missing = notCopied(original)
    if (missing) throw missing
    const gone = goneFrom(original, this.disk.connection(job.target.connection))
    if (gone.files.length > 0 || gone.folders.length > 0) {
      const reason = copyIsGone(original, gone)
      original.made = false
      for (const file of gone.files) {
        const error = payload('not_copied', 'it was copied, but it is not at the target any more, or has another size there')
        Object.assign(file, { state: 'failed', bytes: 0, verified: '', error, attempts: 1 })
      }
      throw reason
    }
    const node = this.open(item.source)
    if (!node || !copy) throw new Failure('path_not_found', `"${asked.path}" is not at its place any more, so nothing was taken away. Its copy is at "${copy?.path}"`)
    const different = whyDifferent(original, contentsOf(node))
    if (different) throw different
    if (node.kind === 'folder' && node.trouble.refuses) throw notLetGo(asked.path, node.trouble.refuses)
    Object.assign(item, { kind: node.kind, size: node.kind === 'file' ? node.size : null })
    const { id, along } = this.trash.takeOriginal(job.transfer, item.source, copy)
    Object.assign(original, { state: 'leaving', entry: id })
    if (along > 0) {
      const things = along === 1 ? '1 thing in it that was there already. It was not copied.' : `${along} things in it that were there already. They were not copied.`
      warn(job, `"${written(asked)}" went to the trash with ${things}`)
    } else if (holdsTrash(node)) {
      warn(job, `"${written(asked)}" went to the trash with a trash in it that was there already. What is in that was not copied.`)
    }
  }

  /** What a server has begun comes to its end, whatever the user has said meanwhile. Returns false if there was nothing. */
  private finishOriginals(job: Job): boolean {
    const leaving = job.originals.filter(({ state }) => state === 'leaving')
    for (const original of leaving) {
      try {
        this.lookOnceMore(job, original)
      } catch (err) {
        this.fail(original, err)
      }
      this.trash.arrived(original.entry ?? '')
    }
    return leaving.length > 0
  }

  /** The last look, in the trash: what was written during the rename is nowhere else. */
  private lookOnceMore(job: Job, original: Original): void {
    const { asked, entry, copy } = original
    const place = this.trash.placeOf(entry)
    original.unlooked = false
    try {
      // An object store does not show a folder in which nothing is.
      const isShown = original.folders.length === 0 || this.disk.connection(job.target.connection).type !== 's3'
      if (copy && isShown && !this.open(copy)) throw copyHasGone(asked.path)
      const node = place && this.open(place)
      if (!node) {
        // Most servers do not show a link that leads nowhere from there.
        const text = `"${asked.path}" was moved to "${place?.path}", but cannot be seen there`
        warn(job, `${text}.`)
        this.trash.setProblem(entry ?? '', payload('changed', text))
      } else {
        const late = writtenLate(original, contentsOf(node))
        if (late) throw late
        this.trash.prove(entry ?? '')
      }
      original.state = 'done'
    } catch (err) {
      if (!(err instanceof Failure) || err.payload.code === 'changed') throw err
      original.unlooked = true
      throw notLookedAt(asked.path, err.payload)
    }
  }

  private fail(original: Original, err: unknown): void {
    if (!(err instanceof Failure)) throw err
    original.state = 'failed'
    Object.assign(original.item, { state: 'failed', error: err.payload, attempts: original.item.attempts + 1 })
    this.trash.setProblem(original.entry ?? '', err.payload)
  }

  /** What is at a place, or null if there is nothing. Every other error is thrown. */
  private open(place: Location): FakeNode | null {
    try {
      return this.disk.open(place)
    } catch (err) {
      if (err instanceof Failure && err.payload.code === 'path_not_found') return null
      throw err
    }
  }

  /** Copies what has failed, reads again what could not go, and looks once more at the originals that have stayed. */
  private retryOriginals(job: Job): Transfer {
    if (job.transfer.state === 'cancelled') return job.transfer
    const failed = job.items.filter((item) => item.state === 'failed' && !isDamaged(job, item))
    const isRefused = ({ out, row }: Original) => out && failed.some(({ id }) => id === `i_${row + 1}`)
    const again = job.originals.filter((original) => isRefused(original) || (original.state === 'failed' && (original.entry === null || original.unlooked)))
    // An original that has only stayed because of its files goes as soon as those are copied, and not before.
    const canHelp = failed.length > 0 || again.some(({ item }) => item.error?.code !== 'not_copied')
    if (!canHelp && job.items.some((item) => isDamaged(job, item))) throw lookAtCopy()
    if (failed.length === 0 && again.length === 0) {
      const late = job.originals.find((original) => original.state === 'failed')
      if (late) throw lookFirst(late)
      return job.transfer
    }
    const unread = again.filter(isRefused)
    for (const original of unread) original.out = false
    const places = placesOf({ ...job.transfer, sources: stillThere(job) }, [])
    for (const other of this.jobs) {
      const place = other === job || hasEnded(other) ? undefined : clash(places, other.places)
      if (!place) continue
      for (const original of unread) original.out = true
      throw new Failure('in_use', `another transfer still works with "${nameOf(place.path)}"`, { transfer: other.transfer.id })
    }
    job.places = places
    for (const original of again) {
      if (unread.includes(original)) {
        job.items = job.items.filter(({ id }) => id !== `i_${original.row + 1}`)
        job.unread.push(chosenPlace(job, original))
      } else {
        original.state = original.unlooked ? 'leaving' : 'waits'
        this.trash.setProblem(original.entry ?? '', null)
      }
    }
    for (const item of failed) Object.assign(item, { state: 'queued', error: null, bytes: 0 })
    this.change(job, { scanned: job.unread.length === 0, ...(job.transfer.state === 'finished' && { state: 'active', finished_at: null }) })
    return job.transfer
  }

  /** Something that the user has selected gets another name if the target has the same, and a warning. */
  private rename(job: Job, place: Place, node: FakeNode): void {
    const target = this.targetOf(job.target)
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

  private add(job: Job, place: Place, more: Partial<TransferItem>, row = job.count++): TransferItem {
    const target = { ...job.target, path: join(place.into, place.name) }
    const item = newItem(row, place.source, target, { kind: 'file', ...more })
    job.items.push(item)
    if (item.state !== 'queued' || !isReplacing(job.transfer)) return item
    const why = this.whyNotThere(job, place, false)
    if (why !== null) Object.assign(item, skipped(why))
    else if (job.names.has(target.path)) Object.assign(item, skipped(`another file of this transfer has the name "${place.name}" at the target already`))
    job.names.add(target.path)
    return item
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
    if (this.targetOf(job.target).kind === 'folder') makeFolder(this.disk.connection(job.target.connection).tree, job.target.path)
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
    // Inside of a folder that is moved, which is always a new one, the rule means nothing.
    const isInside = job.originals.some((original) => original.folders.length > 0 && original.files.includes(item))
    if (parent.children.has(wanted) && job.transfer.on_conflict === 'skip' && !isInside) {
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
    const isCancelled = to === 'cancelled'
    // In an object store, whatever is not sealed can be taken back, and a pause stops everything.
    const canEnd = (item: TransferItem) => {
      const run = job.runs.get(item.id)
      return this.isInStore(item) && !(isCancelled && run && isSealed(run))
    }
    const ends = (item: TransferItem) => open.includes(item.state) && (item.state !== 'moving' || canEnd(item))
    for (const [id, run] of job.runs) {
      if (isSealed(run)) {
        // What is paused then goes on to its end.
        const item = job.items.find((each) => each.id === id)
        if (isCancelled && item?.state === 'queued') item.state = 'moving'
      } else if (!isCancelled) Object.assign(run, { phase: 'counting', done: 0 })
      else if (run.copied === 0) job.runs.delete(id)
      else Object.assign(run, { phase: 'undoing', total: run.copied, done: 0 })
    }
    for (const item of job.items) if (ends(item)) Object.assign(item, { state: to, bytes: 0 })
    for (const original of job.originals) if (original.state === 'queued') original.state = 'waits'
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
    const originals = job.originals.length > 0 ? countOriginals(job.originals, this.trash.of(job.transfer.id)) : null
    const present = change.state ?? job.transfer.state
    const next = { ...job.transfer, files, bytes, originals, objects: this.objectsIn(job, present), ...saidOf(job, this.pendingIn(job, present)), ...change }
    const running = next.state === 'active' && next.scanned && next.speed > 0
    next.eta = running ? Math.ceil((bytes.total - bytes.done) / next.speed) : null
    job.transfer = next
    this.disk.emit('transfer', this.shown(job))
  }

  /**
   * What is on its way in an object store, also while the transfer goes on. Of a move to another connection that does not go
   * on just now, what it still finds out about originals.
   */
  private pendingIn(job: Job, state: Transfer['state']): string[] {
    const { originals, items, runs } = job
    const begun = items.flatMap((item) => {
      const run = runs.get(item.id)
      return run && (isSealed(run) || run.copied > 0) ? [pendingText(run, item, state !== 'cancelled')] : []
    })
    if (begun.length > 0 || state === 'active') return begun
    return originals
      .filter((original) => original.state === 'leaving')
      .map(
        ({ asked, entry }) =>
          `It is not known yet whether "${written(asked)}" got to the trash as it was copied. That is found out as soon as possible. Until then, look for it at its old place and at "${this.trash.placeOf(entry)?.path}".`,
      )
  }

  private job(id: string): Job {
    const job = this.jobs.find((each) => each.transfer.id === id)
    if (!job) throw new Failure('not_found', 'no such transfer')
    return job
  }
}

/** Whether nothing is left to read or to copy. */
const isCopied = ({ unread, items }: Job) => unread.length === 0 && !items.some((item) => open.includes(item.state))

const chosenPlace = (job: Job, original: Original): Place => {
  const { source } = original.item
  return { source, into: job.target.path, name: nameOf(source.path), chosen: true, original }
}

/** What a move still needs: neither what stays anyway, nor what has gone already. */
const stillThere = ({ originals }: Job) => originals.filter(({ out, entry }) => !out && entry === null).map(({ item }) => item.source)

function countOriginals(originals: readonly Original[], inTrash: readonly Kept[]): Transfer['originals'] {
  const count = (state: Original['state']) => originals.filter((each) => each.state === state).length
  return {
    total: originals.length,
    done: count('done'),
    failed: count('failed'),
    unclear: inTrash.filter(({ unclear }) => unclear).length,
    bytes: inTrash.reduce((sum, { unclear, held, size }) => sum + (unclear ? 0 : (held ?? size ?? 0)), 0),
  }
}

const isSame = (a: Location, b: Location) => a.connection === b.connection && a.path === b.path
const isBelow = (above: Location, place: Location) => above.connection === place.connection && isWithin(above.path, place.path)
/** The server has damaged a copy, and another try would leave that there as a file that exists, or as an unchanged one. */
const isDamaged = ({ transfer: { on_conflict: rule } }: Job, { state, error }: TransferItem) =>
  state === 'failed' && error?.code === 'changed' && (rule === 'skip' || rule === 'update')
const lookAtCopy = () => new Failure('changed', 'look at the file at the target, and delete it if it is no good')
const hasEnded = ({ transfer: { state } }: Job) => state === 'finished' || state === 'cancelled'

/** Whether a transfer keeps an entry from being deleted for good. */
function isInTheWay({ transfer, takes, places }: Job, entry: Kept): boolean {
  if (takes.has(entry.id) || entry.transfer === transfer.id) return true
  // Everything that an erase needs is in the folder of its operation.
  return clash(placesOf({ operation: 'erase', sources: [], target: null, name: '', on_conflict: '' }, [entry]), places) !== undefined
}

/** A path as the engine writes it in a text: those of this computer have a slash in front. */
const written = ({ connection, path }: Location) => (connection === 'local' ? `/${path}` : path)

/** Adds a warning to a transfer, once. If it has the `most` of them already, it is only counted. */
function warn(job: Job, warning: string, most = mostWarnings): void {
  if (job.warnings.includes(warning)) return
  if (job.warnings.length < most) job.warnings.push(warning)
  else job.moreWarnings++
}

const isNewName = (warning: string) => / exists already (?:at the target, so the copy is|there, so it is) called /.test(warning)

/** The warnings of a transfer, with the numbers of what an update has left out and of what is not shown. With `keep_both`, new names are only notes. */
function saidOf({ transfer, warnings, leftOut, moreWarnings }: Job, pending: string[]): Pick<Transfer, 'warnings' | 'notes'> {
  const isChosen = transfer.on_conflict === 'keep_both'
  const notes = isChosen ? warnings.filter(isNewName) : []
  const all = isChosen ? warnings.filter((warning) => !isNewName(warning)) : [...warnings]
  if (leftOut > 0) all.push(`Files that are newer at the target, or of which nobody can tell: ${leftOut}. They were not copied; the list of files names them.`)
  if (moreWarnings > 0 && isChosen && warnings.length < mostWarnings - mostNewNames) {
    notes.push(`New names that are not shown here: ${moreWarnings}. All of them are in the list of files.`)
  } else if (moreWarnings > 0) {
    all.push(`Warnings that are not shown here: ${moreWarnings}. The list of files has all new names, and the log of the engine all copies that could not be deleted.`)
  }
  return { warnings: [...all, ...pending], notes }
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
    resumed_at: null,
    verified: '',
    error: null,
    attempts: 0,
    ...more,
  }
}

/** What becomes of something that cannot be copied. */
function refused(name: string, kind: 'link' | 'special' | 'foreign'): Partial<TransferItem> {
  if (kind === 'foreign') return { kind, state: 'skipped', error: payload('bad_request', `"${name}" is not encrypted with the password of this folder, so it was left out.`) }
  const what = kind === 'link' ? 'a symbolic link' : 'neither a file nor a folder'
  return { kind, state: 'skipped', error: payload('bad_request', `"${name}" is ${what}, and only files and folders can be copied`) }
}
