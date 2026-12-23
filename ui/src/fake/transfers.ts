import type { ItemState, Location, NewTransfer, Transfer, TransferItem, TransferItems } from '../engine/types'
import { Failure, payload } from './fail'
import type { FakeFolder, FakeNode } from './tree'

/** What the transfers need from the rest of the fake engine. */
export interface Disk {
  /** The node at a place. Throws a Failure where the real engine would answer with an error. */
  open(place: Location): FakeNode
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
  items: TransferItem[]
  /** What has not been read yet. */
  unread: Place[]
  /** Bytes per second while it runs. */
  rate: number
}

const atOnce = 4
const pageSize = 200
const open: ItemState[] = ['queued', 'copying', 'verifying', 'committing']

export const join = (folder: string, name: string) => (folder === '' ? name : `${folder}/${name}`)
const nameOf = (path: string) => path.slice(path.lastIndexOf('/') + 1)

/** Copies files between the trees of the fake engine. Nothing happens except in `step`. */
export class FakeTransfers {
  private jobs: Job[] = []
  private readonly disk: Disk
  private count = 0

  constructor(disk: Disk) {
    this.disk = disk
  }

  list(): Transfer[] {
    return this.jobs.map((job) => job.transfer)
  }

  get(id: string): Transfer {
    return this.job(id).transfer
  }

  items(id: string, state: string | null, cursor: string | null): TransferItems {
    const { items } = this.job(id)
    const from = cursor === null ? 0 : Number(cursor)
    const matching = state === null ? items : items.filter((item) => item.state === state)
    const next = from + pageSize
    return { items: matching.slice(from, next), next: next < matching.length ? String(next) : null }
  }

  create(request: NewTransfer, rate = 64_000_000): Transfer {
    if (request.sources.length === 0) throw new Failure('bad_request', 'sources must not be empty')
    this.count++
    const transfer: Transfer = {
      id: `t_${this.count.toString(36).padStart(12, 'a')}`,
      sources: request.sources,
      target: request.target,
      on_conflict: request.on_conflict ?? 'keep_both',
      state: 'active',
      reason: null,
      scanned: false,
      files: { total: 0, done: 0, skipped: 0, failed: 0 },
      bytes: { total: 0, done: 0 },
      speed: 0,
      eta: null,
      warnings: [],
      created_at: new Date().toISOString(),
      finished_at: null,
    }
    const unread = request.sources.map((source) => ({
      source,
      into: request.target.path,
      name: nameOf(source.path),
      chosen: true,
    }))
    this.jobs.unshift({ transfer, items: [], unread, rate })
    this.disk.emit('transfer', transfer)
    return transfer
  }

  control(id: string, action: string): Transfer {
    const job = this.job(id)
    const { state } = job.transfer
    const ended = state === 'finished' || state === 'cancelled'
    if (action === 'pause' && !ended) this.stop(job, 'queued', { state: 'paused', reason: null })
    if (action === 'resume' && state === 'paused') this.change(job, { state: 'active' })
    if (action === 'cancel' && !ended) {
      job.unread = []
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
        state !== 'finished' && state !== 'cancelled' && [target, ...sources].some((place) => place.connection === connection),
    )?.id
  }

  /** Lets time pass. */
  step(seconds: number): void {
    for (const job of this.jobs) {
      const { state } = job.transfer
      if (state !== 'active' && state !== 'waiting') continue
      try {
        this.disk.open(job.transfer.target)
        for (const { connection } of job.transfer.sources) this.disk.open({ connection, path: '' })
      } catch (err) {
        if (!(err instanceof Failure)) throw err
        if (state === 'active' || job.transfer.reason?.code !== err.payload.code) {
          this.stop(job, 'queued', { state: 'waiting', reason: err.payload })
        }
        continue
      }
      this.read(job)
      const copied = this.copy(job, seconds)
      const finished = job.unread.length === 0 && !job.items.some((item) => open.includes(item.state))
      this.change(job, {
        reason: null,
        scanned: job.unread.length === 0,
        state: finished ? 'finished' : 'active',
        speed: finished ? 0 : Math.round(copied / seconds),
        finished_at: finished ? new Date().toISOString() : null,
      })
    }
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
    const target = this.disk.open(job.transfer.target)
    if (target.kind !== 'folder' || job.transfer.on_conflict === 'skip') return
    const name = freeName(place.name, target, node.kind === 'folder')
    if (name === place.name) return
    const warning = `"${place.name}" exists already at the target, so the copy is called "${name}".`
    job.transfer = { ...job.transfer, warnings: [...job.transfer.warnings, warning] }
    place.name = name
  }

  private add(job: Job, place: Place, more: Partial<TransferItem>): void {
    job.items.push({
      id: `i_${job.items.length + 1}`,
      source: place.source,
      target: { ...job.transfer.target, path: join(place.into, place.name) },
      state: 'queued',
      size: null,
      bytes: 0,
      verified: '',
      error: null,
      attempts: 0,
      ...more,
    })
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
    const folder = this.disk.open(job.transfer.target)
    if (folder.kind !== 'folder') return
    const parent = makeFolders(folder, item.target.path.slice(job.transfer.target.path.length).replace(/^\//, ''))
    const wanted = nameOf(item.target.path)
    if (parent.children.has(wanted) && job.transfer.on_conflict === 'skip') {
      Object.assign(item, { state: 'skipped', bytes: 0, error: payload('bad_request', `"${wanted}" exists already at the target`) })
      return
    }
    const name = freeName(wanted, parent)
    item.target = { ...item.target, path: item.target.path.slice(0, -wanted.length) + name }
    parent.children.set(name, { kind: 'file', size: item.size, mtime: new Date().toISOString() })
    Object.assign(item, { state: 'done', verified: Number(item.id.slice(2)) % 3 ? 'hash:sha256' : 'readback' })
  }

  /** Files that are half copied start again from zero, as with the real engine. */
  private stop(job: Job, to: ItemState, change: Partial<Transfer>): void {
    for (const item of job.items) if (open.includes(item.state)) Object.assign(item, { state: to, bytes: 0 })
    this.change(job, { ...change, speed: 0 })
  }

  private change(job: Job, change: Partial<Transfer>): void {
    const files = { total: job.items.length, done: 0, skipped: 0, failed: 0 }
    const bytes = { total: 0, done: 0 }
    for (const item of job.items) {
      if (item.state === 'done' || item.state === 'skipped' || item.state === 'failed') files[item.state]++
      bytes.total += item.size ?? 0
      bytes.done += item.bytes
    }
    const next = { ...job.transfer, files, bytes, ...change }
    const running = next.state === 'active' && next.scanned && next.speed > 0
    next.eta = running ? Math.ceil((bytes.total - bytes.done) / next.speed) : null
    job.transfer = next
    this.disk.emit('transfer', next)
  }

  private job(id: string): Job {
    const job = this.jobs.find((each) => each.transfer.id === id)
    if (!job) throw new Failure('not_found', 'no such transfer')
    return job
  }
}

/** "report.pdf", or "report (2).pdf" if that name is taken. A folder has no ending. */
function freeName(name: string, { children }: FakeFolder, isFolder = false): string {
  const [, base = name, end = ''] = (isFolder ? null : /^(.+?)(\.[^.]*)?$/s.exec(name)) ?? []
  let free = name
  for (let n = 2; children.has(free); n++) free = `${base} (${n})${end}`
  return free
}

/** What becomes of something that cannot be copied. */
function refused(name: string, kind: 'link' | 'special'): Partial<TransferItem> {
  const what = kind === 'link' ? 'a symbolic link' : 'neither a file nor a folder'
  return { state: 'skipped', error: payload('bad_request', `"${name}" is ${what}, and only files and folders can be copied`) }
}

/** The folder of the file at `path`, made where it is missing. */
function makeFolders(root: FakeFolder, path: string): FakeFolder {
  let folder = root
  for (const name of path.split('/').slice(0, -1)) {
    let next = folder.children.get(name)
    if (next?.kind !== 'folder') {
      next = { kind: 'folder', mtime: new Date().toISOString(), children: new Map(), trouble: {} }
      folder.children.set(name, next)
    }
    folder = next
  }
  return folder
}
