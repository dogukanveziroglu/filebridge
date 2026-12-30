import { unlessAborted } from '../lib/abort'
import { EngineError, isAbort, isUnsure, toEngineError } from './errors'
import type { EngineStore } from './store'
import type { DropPiece, NewDrop, OnConflict, Transfer } from './types'

/** What somebody has given to this page. It gets the content of files, and never learns where they are. */
export interface Given {
  files: readonly { path: string; file: File }[]
  /** Folders without files. The others come with what is in them. */
  folders: readonly string[]
  lost: readonly Lost[]
}

/** Something that is not copied. */
export interface Lost {
  path: string
  why: string
}

export interface HandOver {
  id: number
  state: 'working' | 'failed' | 'cancelled' | 'sent'
  /** How many files go to the engine, and their size. What is lost on the way does not count any more. */
  files: number
  bytes: number
  /** How many bytes the engine has. */
  handed: number
  /** Why it does not go on at the moment, or why it has failed. */
  error: EngineError | null
  lost: readonly Lost[]
  /** Files that have another name now, because two of them had the same one. */
  renamed: readonly { path: string; name: string }[]
  hasFolders: boolean
  /** Only of one that was sent. */
  transfer: Transfer | null
  /** True if it has ended without an answer, so that the engine can copy the files all the same. */
  mayRun: boolean
  cancel: () => void
}

/** The largest piece that the engine takes, and one that comes through a very slow line within the minute that it has. */
const [largest, smallest] = [4 << 20, 64 << 10]
/** For the next try, after one that has failed. */
const smaller = (size: number) => Math.max(smallest, size / 2)
/** The browser does not give out a file that was changed after somebody has chosen it. */
export const unreadable = 'it was changed or cannot be read'

/** The piece of a file that the page has read last, and where it begins. */
type Read = { from: number; bytes: ArrayBuffer }

/** Something cannot go, for the reason in the message. */
class LeftOut extends Error {}

interface Work {
  id: number
  drop: string
  signal: AbortSignal
  /** How large the next piece is. */
  size: number
  freeName: (path: string) => string
  // They grow by themselves: a new list for each of 100,000 files would take a minute.
  lost: Lost[]
  renamed: { path: string; name: string }[]
}

/**
 * Files on their way from this page to the engine, which copies them from there. It goes on without a component, because the user can
 * look at another screen meanwhile. But it ends with the page, so the browser asks before it closes that.
 */
export class HandOvers {
  /** Milliseconds: from the first to the longest pause before another try, and how long a request can take, also the one that ends it. */
  readonly waits = { first: 500, longest: 5_000, answer: 90_000, end: 10_000 }
  private readonly engine: EngineStore
  private readonly listeners = new Set<() => void>()
  private all: readonly HandOver[] = []
  private count = 0
  private told = 0

  constructor(engine: EngineStore) {
    this.engine = engine
  }

  get = (): readonly HandOver[] => this.all

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => void this.listeners.delete(listener)
  }

  /** `there` are the names in the target, see freeNames. */
  begin(to: Omit<NewDrop, 'files' | 'bytes'>, { files, folders, lost }: Given, there: readonly string[] = []): void {
    const stop = new AbortController()
    const one: HandOver = {
      id: ++this.count,
      state: 'working',
      files: files.length,
      bytes: files.reduce((sum, { file }) => sum + file.size, 0),
      handed: 0,
      error: null,
      lost,
      renamed: [],
      hasFolders: folders.length > 0 || files.some(({ path }) => path.includes('/')),
      transfer: null,
      mayRun: false,
      cancel: () => stop.abort(),
    }
    // Why another one has failed stays until somebody has read it. So does one that was sent, until the screen has taken it over.
    this.set([one, ...this.all.filter(({ state, mayRun }) => state !== 'cancelled' || mayRun)])
    void this.run(one, to, { files, folders, lost }, freeNames(there, to.on_conflict), stop.signal)
  }

  /** Takes one off the list that has ended. */
  forget(id: number): void {
    this.set(this.all.filter((one) => one.id !== id))
  }

  private async run({ id, bytes }: HandOver, to: Omit<NewDrop, 'files' | 'bytes'>, given: Given, freeName: Work['freeName'], signal: AbortSignal): Promise<void> {
    const { client } = this.engine
    let drop: string | null = null
    let isAsked = false
    try {
      // Only once: the engine would keep room for each of them.
      ;({ id: drop } = await client.createDrop({ ...to, files: given.files.length, bytes }, signal))
      const work: Work = { id, drop, signal, size: largest, freeName, lost: [...given.lost], renamed: [] }
      const { files, folders } = await this.hand(work, given)
      if (files + folders === 0) throw new LeftOut()
      isAsked = true
      const transfer = await this.insist(work, (limited) => this.engine.sendDrop(work.drop, files, limited))
      this.change(id, { state: 'sent', transfer, error: null })
    } catch (err) {
      const transfer = drop === null ? null : await this.giveUp(drop, signal.aborted)
      const error = signal.aborted || err instanceof LeftOut ? null : toEngineError(err)
      if (transfer) this.change(id, { state: 'sent', transfer, error: null })
      else this.change(id, { state: signal.aborted ? 'cancelled' : 'failed', error, mayRun: isAsked && transfer === undefined })
    }
  }

  /** Ends a drop: null if the engine has heard it, and undefined if not. If it was sent already, the result is its transfer. */
  private async giveUp(drop: string, isCancelled: boolean): Promise<Transfer | null | undefined> {
    try {
      await this.engine.client.deleteDrop(drop, AbortSignal.timeout(this.waits.end))
      return null
    } catch (err) {
      const id = toEngineError(err).details?.transfer
      if (id === undefined) return undefined
      const limit = AbortSignal.timeout(this.waits.end)
      return (isCancelled ? this.engine.cancelTransfer(id, limit) : this.engine.client.transfer(id, limit)).catch(() => undefined)
    }
  }

  /** Returns how much of it the engine has completely. */
  private async hand(work: Work, given: Given): Promise<{ files: number; folders: number }> {
    const whole = { files: 0, folders: 0 }
    for (const path of given.folders) {
      const make = (limited: AbortSignal) => this.engine.client.makeDropFolder(work.drop, { path }, limited)
      if (await this.orLose(work, path, () => this.insist(work, make))) whole.folders++
    }
    for (const [index, { path, file }] of given.files.entries()) {
      const before = this.find(work.id).handed
      if (await this.orLose(work, path, () => this.handFile(work, index + 1, path, file))) whole.files++
      else {
        const { files, bytes } = this.find(work.id)
        this.change(work.id, { files: files - 1, bytes: bytes - file.size, handed: before }, false)
      }
    }
    return whole
  }

  /** Notes what is wrong with one file or folder. The others go on. */
  private async orLose(work: Work, path: string, action: () => Promise<void>): Promise<boolean> {
    try {
      await action()
      return true
    } catch (err) {
      if (work.signal.aborted) throw err
      const { code, message, details } = toEngineError(err)
      const isAboutIt = err instanceof LeftOut || code === 'exists' || (code === 'bad_request' && details?.field !== undefined)
      if (!isAboutIt) throw err
      work.lost.push({ path, why: message })
      this.change(work.id, { lost: work.lost }, false)
      return false
    }
  }

  private async handFile(work: Work, n: number, path: string, file: File): Promise<void> {
    const about = { n, size: file.size, mtime: new Date(file.lastModified).toISOString() }
    const before = this.find(work.id).handed
    // Each piece is read once for all of its tries. The disk can be gone before the engine has said that it has the last one, and then it
    // would have a file more than the page.
    const read: Read = { from: -1, bytes: new ArrayBuffer(0) }
    let name = work.freeName(path)
    let from = 0
    // The engine can take more names for the same one than this page.
    for (let tries = 3; ; ) {
      try {
        from = await this.insist(work, (limited) => this.handPiece(work, { ...about, path: name, from }, file, read, limited))
      } catch (err) {
        if (toEngineError(err).code !== 'exists' || from > 0 || --tries === 0) throw err
        name = work.freeName(path)
        continue
      }
      this.change(work.id, { handed: before + from }, false)
      if (from === file.size) break
    }
    if (name === path) return
    work.renamed.push({ path, name })
    this.change(work.id, { renamed: work.renamed }, false)
  }

  /** Returns where the next piece begins. */
  private async handPiece(work: Work, piece: DropPiece, file: File, read: Read, signal: AbortSignal): Promise<number> {
    const to = Math.min(piece.size, piece.from + work.size)
    const length = to - piece.from
    // What was read for a larger piece still counts after only the beginning of it has got an answer.
    const isRead = read.from >= 0 && read.from <= piece.from && to <= read.from + read.bytes.byteLength
    if (!isRead) {
      // Read first: as the body of a request, a file that is gone looks like an engine that is gone.
      const reading = file.slice(piece.from, to).arrayBuffer().catch(() => null)
      const bytes = await unlessAborted(reading, signal).catch((err: unknown) => {
        if (isAbort(err)) throw err
        work.size = smaller(work.size)
        throw new EngineError({ code: 'remote_timeout', message: 'the disk with this file does not answer', retryable: true })
      })
      if (bytes?.byteLength !== length) throw new LeftOut(unreadable)
      Object.assign(read, { from: piece.from, bytes })
    }
    const begin = piece.from - read.from
    try {
      await this.engine.client.sendPiece(work.drop, piece, read.bytes.byteLength === length ? read.bytes : read.bytes.slice(begin, begin + length), signal)
    } catch (err) {
      const { code, message, details } = toEngineError(err)
      const isSlow = code === 'bad_request' && details?.field === undefined && work.size > smallest
      work.size = smaller(work.size)
      // On a slow line, not all of it has arrived in time.
      throw isSlow ? new EngineError({ code: 'remote_timeout', message, retryable: true }) : err
    }
    work.size = Math.min(largest, work.size * 2)
    return to
  }

  /** Asks until there is an answer, and as long as another try can help. All that is asked like this can be asked twice. */
  private async insist<T>({ id, signal }: Work, ask: (limited: AbortSignal) => Promise<T>): Promise<T> {
    for (let pause = this.waits.first; ; pause = Math.min(2 * pause, this.waits.longest)) {
      const limited = new AbortController()
      const stop = () => limited.abort()
      const timer = setTimeout(() => limited.abort(new DOMException('no answer in time', 'TimeoutError')), this.waits.answer)
      signal.addEventListener('abort', stop)
      try {
        signal.throwIfAborted()
        const answer = await ask(limited.signal)
        if (this.find(id).error !== null) this.change(id, { error: null })
        return answer
      } catch (err) {
        const error = toEngineError(err)
        // Somebody can make room meanwhile, and another transfer can still have the names at the target. The engine would forget files
        // of which it has heard nothing for ten minutes.
        const canHelp = isUnsure(error) || error.retryable || error.code === 'no_room' || error.code === 'in_use'
        if (signal.aborted || !canHelp) throw err
        this.change(id, { error })
      } finally {
        clearTimeout(timer)
        signal.removeEventListener('abort', stop)
      }
      await new Promise<void>((resolve) => {
        setTimeout(resolve, pause)
        signal.addEventListener('abort', () => resolve(), { once: true })
      })
    }
  }

  private find(id: number): HandOver {
    const one = this.all.find((each) => each.id === id)
    if (!one) throw new Error('nobody can forget it before its end')
    return one
  }

  /** Without news, there are only other numbers, and very many of them. */
  private change(id: number, change: Partial<HandOver>, isNews = true): void {
    this.set(this.all.map((one) => (one.id === id ? { ...one, ...change } : one)), isNews)
  }

  private set(all: readonly HandOver[], isNews = true): void {
    this.all = all
    if (all.some(({ state }) => state === 'working')) window.addEventListener('beforeunload', stay)
    else window.removeEventListener('beforeunload', stay)
    if (!isNews && performance.now() - this.told < 100) return
    this.told = performance.now()
    for (const listener of this.listeners) listener()
  }
}

/** The browser asks whether the page can go. */
const stay = (event: Event) => event.preventDefault()

/** Two names that differ only in their case are the same one for many servers. */
export const keyOfName = (name: string) => name.normalize('NFC').toLowerCase()

/**
 * Gives every file a name of its own. The second "report.pdf" is called "report (2).pdf", or "report (3).pdf" if that is `there`, because
 * the question about names in use has not named it. Nobody knows what is in a folder that is there. So unless both are kept, the
 * second file for one is left out, and with "skip" also the second one with a name that is there: it would arrive under the other one.
 */
function freeNames(there: readonly string[], rule: OnConflict = 'keep_both'): (path: string) => string {
  const others = new Set(there.map(keyOfName))
  const last = new Map<string, number>()
  return (path) => {
    const begin = path.lastIndexOf('/') + 1
    const [, base = '', end = ''] = /^(.+?)(\.[^.]*)?$/s.exec(path.slice(begin)) ?? []
    const first = keyOfName(path)
    if (last.has(first) && rule !== 'keep_both') {
      if (begin > 0 && others.has(first.split('/', 1)[0] ?? '')) throw new LeftOut('another file has the same name, and its folder is there already')
      if (rule === 'skip' && others.has(first)) throw new LeftOut('its name is in use, and another file has it too')
    }
    let name = path
    let n = last.get(first) ?? 1
    while (last.has(keyOfName(name)) || (name !== path && others.has(keyOfName(name)))) name = `${path.slice(0, begin)}${base} (${++n})${end}`
    last.set(first, n)
    last.set(keyOfName(name), name === path ? n : 1)
    return name
  }
}
