import type { Entry, Find, Hit, Location, NewWalk, Problem, Walk } from '../engine/types'
import { isTemporary, isTrash } from '../engine/trash'
import { fitting } from '../lib/match'
import { Failure, payload } from './fail'
import { join } from './moves'
import { find } from './tree'
import type { FakeConnection } from './world'

const [mostWalks, mostAtWork, mostHits, pageSize, mostProblems, namesPerPage] = [16, 4, 10_000, 500, 100, 1_000]

export interface WalkedDisk {
  connection: (id: string) => FakeConnection
  /** Throws what keeps everybody from the files of a connection. */
  reach: (connection: FakeConnection) => void
}

interface FakeWalk {
  /** What clients see, without its state and its hits. */
  numbers: Walk
  find: Find | null
  fits: (name: string) => boolean
  /** Where it begins. These do not count as folders. */
  starts: readonly Location[]
  /** The folders that are not read yet, the near ones first. */
  queue: Location[]
  hits: Hit[]
  /** How many hits were before these. */
  fetched: number
  mayCost: boolean
  /** Until when the next folder says nothing. */
  busyUntil: number | null
  end: 'done' | 'stopped' | null
}

/**
 * The searches and countings of the fake engine. They go on when somebody asks for them, as docs/design/browser.md has it:
 * one read of a folder after the other, and not four at once.
 */
export class FakeWalks {
  /** How many folders are read before each answer. */
  pace = Number.POSITIVE_INFINITY
  /** After so many requests to an object store, the user is asked. */
  mostRequests = 10_000
  /** Whether slow folders take their time. */
  hasSlowOnes = false
  readonly all: FakeWalk[] = []
  private readonly disk: WalkedDisk
  private count = 0

  constructor(disk: WalkedDisk) {
    this.disk = disk
  }

  start({ at, find: wanted, count = false }: NewWalk): Walk {
    if (!Array.isArray(at) || at.length === 0) throw new Failure('bad_request', 'name at least one folder', { field: 'at' })
    if ((wanted !== undefined) === count) throw new Failure('bad_request', 'send either find or count', { field: 'find' })
    for (const { connection } of at) this.disk.connection(connection)
    if (this.all.length >= mostWalks) {
      const over = this.all.findIndex((walk) => walk.end !== null && walk.hits.length === 0)
      if (over < 0) throw new Failure('in_use', `there are ${mostWalks} searches and countings already; stop one of them, or wait until one has ended`)
      this.all.splice(over, 1)
    }
    const numbers: Walk = {
      id: `w_${String(++this.count).padStart(12, 'a')}`,
      state: 'working',
      reason: null,
      folders: 0,
      files: 0,
      bytes: 0,
      requests: 0,
      unsized: 0,
      unknown: 0,
      unread: 0,
      problems: [],
      is_proven: true,
      hits: [],
      next: null,
    }
    const walk: FakeWalk = { numbers, find: wanted ?? null, fits: fitting(wanted?.name ?? ''), starts: at, queue: [...at], hits: [], fetched: 0, mayCost: false, busyUntil: null, end: null }
    this.all.push(walk)
    return this.view(walk)
  }

  get(id: string, cursor: string | null): Walk {
    const walk = this.find(id)
    const at = cursor === null ? 0 : Number(cursor)
    if (!Number.isInteger(at) || at < walk.fetched || at > walk.fetched + walk.hits.length) {
      throw new Failure('bad_request', 'unknown cursor', { field: 'cursor' })
    }
    walk.hits.splice(0, at - walk.fetched)
    walk.fetched = at
    if (this.hasTurn(walk)) for (let n = 0; n < this.pace && this.read(walk); n++);
    return this.view(walk)
  }

  goOn(id: string): void {
    const walk = this.find(id)
    if (this.asks(walk)) walk.mayCost = true
  }

  stop(id: string): void {
    const n = this.all.findIndex(({ numbers }) => numbers.id === id)
    if (n >= 0) this.all.splice(n, 1)
  }

  /** What happens to a walk whose server was away for ten minutes. */
  giveUp(): void {
    for (const walk of this.all) {
      const reason = this.shut(walk)
      if (walk.end !== null || !reason) continue
      for (const at of walk.queue) misses(walk, { ...at, error: reason })
      Object.assign(walk, { queue: [], end: 'stopped' })
      walk.numbers.reason = reason
    }
  }

  /** The engine has started again, or nobody has asked for five minutes. */
  forget(): void {
    this.all.length = 0
  }

  private find(id: string): FakeWalk {
    const walk = this.all.find(({ numbers }) => numbers.id === id)
    if (walk) return walk
    throw new Failure('not_found', 'this search or counting is over: it was stopped, nobody has asked for it for five minutes, or the engine was started again')
  }

  private isStore({ queue: [next] }: FakeWalk): boolean {
    return next !== undefined && this.disk.connection(next.connection).type === 's3'
  }

  private asks(walk: FakeWalk): boolean {
    return this.isStore(walk) && walk.numbers.requests >= this.mostRequests && !walk.mayCost
  }

  private hasTurn(walk: FakeWalk): boolean {
    return this.all.filter((each) => each.end === null && !this.asks(each) && !this.shut(each)).slice(0, mostAtWork).includes(walk)
  }

  /** Why the server of the next folder is not asked. */
  private shut({ queue: [next] }: FakeWalk): Problem['error'] | null {
    if (!next) return null
    try {
      this.disk.reach(this.disk.connection(next.connection))
      return null
    } catch (err) {
      if (err instanceof Failure) return err.payload
      throw err
    }
  }

  /** Reads the next folder. The result is false if there is none now. */
  private read(walk: FakeWalk): boolean {
    const { queue, numbers } = walk
    const [next] = queue
    if (!next) walk.end ??= 'done'
    if (!next || walk.hits.length >= mostHits || this.asks(walk) || this.shut(walk)) return false
    const { type, tree } = this.disk.connection(next.connection)
    const node = find(tree, next.path)
    const { slow = 0, fails, warnings = [] } = node?.kind === 'folder' ? node.trouble : {}
    if (this.hasSlowOnes && slow > 0) {
      walk.busyUntil ??= Date.now() + slow * 1000
      if (Date.now() < walk.busyUntil) return false
      walk.busyUntil = null
    }
    queue.shift()
    if (type === 's3') numbers.requests++
    if (node?.kind === 'file' && walk.find === null) {
      adds(walk, { size: node.size })
      return true
    }
    if (node?.kind !== 'folder') {
      const error = node ? payload('not_a_folder', `"${next.path}" is not a folder`) : payload('path_not_found', `there is no "${next.path}"`)
      misses(walk, { ...next, error })
      return true
    }
    if (fails) {
      misses(walk, { ...next, error: payload(...fails) })
      return true
    }
    if (!walk.starts.includes(next)) numbers.folders++
    if (type === 's3') numbers.requests += Math.floor(node.children.size / namesPerPage)
    if (type === 'ftp') numbers.is_proven = false
    else if (warnings.length > 0) misses(walk, { ...next, error: payload('remote_error', warnings.join('; ')) })
    for (const [name, child] of node.children) {
      if (child.kind === 'foreign') continue // no path leads to it
      if ((child.kind === 'folder' && isTrash(name)) || isTemporary(name) || (walk.find && !walk.find.hidden && name.startsWith('.'))) continue
      const entry: Entry = { name, path: join(next.path, name), kind: child.kind, size: child.kind === 'folder' ? null : child.size, mtime: child.mtime }
      if (child.kind === 'file') adds(walk, entry)
      if (child.kind === 'folder') queue.push({ connection: next.connection, path: entry.path })
      if (walk.find && walk.fits(name)) walk.hits.push({ ...entry, connection: next.connection })
    }
    if (queue.length === 0) walk.end = 'done'
    return true
  }

  private view(walk: FakeWalk): Walk {
    const { numbers, end } = walk
    const hits = walk.hits.slice(0, pageSize)
    const isOver = end !== null && hits.length === walk.hits.length
    const next = walk.find === null || isOver ? null : String(walk.fetched + hits.length)
    const common = { ...numbers, problems: [...numbers.problems], hits, next }
    if (end !== null) return { ...common, state: end }
    if (this.asks(walk)) return { ...common, state: 'asks' }
    const reason = this.shut(walk)
    if (reason) return { ...common, state: 'waiting', reason }
    if (this.hasTurn(walk)) return { ...common, state: 'working' }
    const text = `This waits until another search or counting has ended. ${mostAtWork} of them work at the same time.`
    return { ...common, state: 'waiting', reason: payload('in_use', text) }
  }
}

function adds({ numbers }: FakeWalk, { size }: Pick<Entry, 'size'>): void {
  numbers.files++
  if (size === null) numbers.unsized++
  else numbers.bytes += size
}

function misses({ numbers }: FakeWalk, problem: Problem): void {
  numbers.unread++
  if (numbers.problems.length < mostProblems) numbers.problems.push(problem)
}
