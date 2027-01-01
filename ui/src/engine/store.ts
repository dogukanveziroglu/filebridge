import { EngineClient, type Fetch } from './client'
import { EngineError, isAbort, toEngineError } from './errors'
import { readEvents, type ServerEvent } from './events'
import { withPlace } from './places'
import { HandOvers } from './handover'
import { isProof, newNonce } from './proof'
import { type HeldSession, markUsed, type SessionStore, wasUsed } from './session'
import { isInTrash } from './trash'
import type {
  Change,
  Choose,
  ClearedTransfers,
  Connection,
  ConnectionChange,
  ConnectionCopy,
  Contact,
  Created,
  DoubleClick,
  Edit,
  EditAnswer,
  Edits,
  EndedEdit,
  Engine,
  EraseTrash,
  ForgetTrash,
  ForgottenTrash,
  ImportChoice,
  Job,
  JobChange,
  Location,
  NewConnection,
  NewCopy,
  NewEdit,
  NewJob,
  NewTransfer,
  NewVolume,
  RemovedChange,
  RemovedEdit,
  RemovedJob,
  RemovedTransfer,
  RemovedVolume,
  RetryChange,
  NewPause,
  Pause,
  UnsentRoom,
  Run,
  Shown,
  Speed,
  SpeedLimits,
  StartRun,
  Transfer,
  Unlock,
  Volume,
  VolumeChange,
} from './types'

/** Whether this page can work with the engine at the moment. */
export type Link =
  | { state: 'connecting' }
  | { state: 'online' }
  | { state: 'unreachable' }
  /** No session. `ended` is true if there was one; `error` is the answer that said so. */
  | { state: 'signed_out'; ended: boolean; error: EngineError | null }

/**
 * A value that is read from the engine. After a failed read, `data` can still hold what was
 * read before, but `error` is set. Never show a missing `data` as an empty list.
 */
export interface Loaded<T> {
  data: T | null
  error: EngineError | null
}

export interface State {
  link: Link
  engine: Loaded<Engine>
  connections: Loaded<Connection[]>
  /** Newest first. */
  transfers: Loaded<Transfer[]>
  /** The folders of connections that this computer shows, in no order. */
  volumes: Loaded<Volume[]>
  /** The connections of volumes that are not there any more. One that the list does not have can also be newer than the list. */
  gone: ReadonlySet<string>
  /** What programs have saved in volumes and what is not at the servers yet, the oldest first. */
  changes: Loaded<Change[]>
  /** The files of servers that are open in programs, the newest first. */
  edits: Loaded<Edit[]>
  /** What is still on this computer from files that are not open any more. */
  leftovers: Omit<Edits, 'edits'>
  /** The limits for the speed. */
  speed: Loaded<Speed>
  /** Whether everything is paused. */
  pause: Loaded<Pause>
  /** The room for the files in `changes`. */
  room: Loaded<UnsentRoom>
  /** Where the last window was. It is only read once, for the beginning of this one: null without an answer, and undefined before that. */
  shown: Shown | null | undefined
  /** The jobs that compare two folders, by name, and then the comparisons that nobody has saved. */
  jobs: Loaded<Job[]>
}

export interface StoreOptions {
  session: SessionStore
  fetch?: Fetch
  place?: typeof withPlace
  /** The waits in milliseconds, which tests make shorter. */
  retryFirst?: number
  retryMost?: number
  silence?: number
  engineEvery?: number
  hidden?: number
  news?: number
  pollEvery?: number
  pollHidden?: number
}

// The engine is gone, or something else than the engine has answered.
const lost: EngineError['code'][] = ['engine_unreachable', 'engine_stopping', 'bad_answer']
const helloLimit = 5_000

const nothing = { data: null, error: null }
const signedOut: State = {
  link: { state: 'signed_out', ended: false, error: null },
  engine: nothing,
  connections: nothing,
  transfers: nothing,
  volumes: nothing,
  gone: new Set(),
  changes: nothing,
  edits: nothing,
  leftovers: { left: [], strays: [], has_desktop: false },
  speed: nothing,
  pause: nothing,
  room: nothing,
  shown: undefined,
  jobs: nothing,
}

/**
 * The one copy of what the engine says about itself, the connections, the transfers, the volumes, the changes and the jobs.
 *
 * It keeps an event stream open and reads all of them again whenever the stream opens. Events
 * are only hints and the GET routes are the truth, so nothing depends on events that were
 * missed while there was no stream. A tab that nobody looks at gives its stream up, and one that
 * gets none reads all of them again and again (places.ts). Folders are not kept here: each view
 * reads its own.
 */
export class EngineStore {
  readonly client: EngineClient
  /** Files that are on their way from this page to the engine. That goes on whatever the user looks at. */
  readonly handOvers = new HandOvers(this)
  private state: State = signedOut
  private readonly listeners = new Set<() => void>()
  private readonly session: SessionStore
  private readonly place: typeof withPlace
  private readonly waits: Record<'first' | 'most' | 'silence' | 'engineEvery' | 'hidden' | 'news' | 'poll' | 'pollHidden', number>

  private running: AbortController | null = null
  private wake: () => void = () => {}
  // Those who wait for the end of the attempt that retryNow has asked for.
  private asked: (() => void)[] = []

  // The open event stream. It breaks with the engine, so nobody else can be at the address as
  // long as there is one. Without it, every request asks for a proof first.
  private stream: AbortController | null = null
  private proving: Promise<void> | null = null
  // True once the engine was away. That only matters if it gives no key for the proof.
  private wasAway = false

  // Events that have arrived while an answer was on its way, one list for each such request.
  private readonly recordings = new Set<ServerEvent[]>()
  // What events have said of changes, and null if one is gone. A program that copies a folder makes hundreds of them in a second, and
  // each by itself would draw the screens again.
  private readonly news = new Map<string, Change | null>()
  private newsTimer: ReturnType<typeof setTimeout> | undefined
  // Goes up with every change of the connections and with every list of them that arrives, so that
  // an answer that was asked for before is not taken for the truth.
  private connectionChanges = 0
  // The list of the connections that is on its way.
  private listing: { signal: AbortSignal; done: Promise<void> } | null = null
  private syncing: Promise<void> | null = null
  private syncAgain = false

  constructor(options: StoreOptions) {
    this.session = options.session
    this.place = options.place ?? withPlace
    this.waits = {
      first: options.retryFirst ?? 500,
      most: options.retryMost ?? 10_000,
      silence: options.silence ?? 45_000,
      engineEvery: options.engineEvery ?? 60_000,
      hidden: options.hidden ?? 10_000,
      news: options.news ?? 100,
      poll: options.pollEvery ?? 2_000,
      // Only so that the engine does not end the session, which it does after an hour.
      pollHidden: options.pollHidden ?? 600_000,
    }
    this.client = new EngineClient({
      token: () => this.session.get()?.token ?? null,
      prove: () => this.prove(),
      onRefused: (token, error) => {
        // The answer can be late and belong to a session that has been replaced meanwhile.
        if (token === (this.session.get()?.token ?? null)) this.signOut(error, true)
      },
      ...(options.fetch && { fetch: options.fetch }),
    })
  }

  getState = (): State => this.state

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  /**
   * Begins with the ticket from the address, or with the session that this tab already has. A
   * used ticket comes from the history of the browser and must not cost that session.
   */
  async start(ticket: string | null): Promise<void> {
    const signedIn = this.session.get() !== null
    if (signedIn && this.running === null) this.set({ link: { state: 'connecting' } })
    if (ticket !== null && !(signedIn && (await wasUsed(ticket)))) {
      await this.signIn(ticket).catch(() => {}) // the state has the error
    } else if (signedIn && this.running === null) this.connect()
  }

  /** Exchanges a ticket, or the code that "filebridge ui" shows, for a session. */
  async signIn(ticket: string): Promise<void> {
    this.signOut(null)
    this.set({ link: { state: 'connecting' } })
    try {
      if (await wasUsed(ticket)) {
        const message = 'this code was used in this browser before, and it works only once; get a new one with: filebridge ui'
        throw new EngineError({ code: 'unauthorized', message, retryable: false })
      }
      await markUsed(ticket)
      this.session.set(await this.client.signIn({ ticket }))
      this.wasAway = false
    } catch (err) {
      this.signOut(toEngineError(err))
      throw err
    }
    this.connect()
  }

  /** Ends all work and forgets everything that was read. */
  private signOut(error: EngineError | null, ended = false): void {
    this.running?.abort()
    this.running = null
    this.news.clear()
    this.session.set(null)
    this.set({ ...signedOut, link: { state: 'signed_out', ended, error } })
  }

  /** Stops the event stream. For the end of a test. */
  stop(): void {
    this.running?.abort()
    this.running = null
  }

  /**
   * Does not wait any longer before the next attempt to reach the engine. Returns when that
   * attempt is over, whatever came out of it.
   */
  retryNow = (): Promise<void> =>
    new Promise((resolve) => {
      this.asked.push(resolve)
      this.wake()
    })

  /** Reads everything again. Other programs can change connections, and no event tells it. */
  refresh = (): void => {
    if (this.state.link.state === 'online') void this.sync()
    this.wake() // a tab that is looked at again can have an event stream again
  }

  /** Asks the engine about itself once more, for example after the user has installed something. Returns when that is done. */
  readEngine = async (): Promise<void> => {
    const signal = this.running?.signal
    if (signal) await this.loadEngine(signal)
  }

  // Changes. Each one throws an EngineError when it fails and then changes nothing here.

  /** The recovery of an encrypted folder is only for the caller, so that no password stays here. */
  async createConnection(connection: NewConnection): Promise<Created> {
    const created = await this.merging(
      () => this.client.createConnection(connection),
      (answer) => {
        const { recovery: _, ...saved } = answer
        return [saved]
      },
    )
    if (connection.builds_on) void this.sync() // those below it have to say that something needs them now
    return created
  }

  /** Takes a connection into the list that a draft has saved. */
  async draftSaved(id: string): Promise<Connection> {
    return this.merging(() => this.client.connection(id), (saved) => [saved])
  }

  /** Saves what the user has chosen from the settings of another program. */
  async takeOver(importID: string, choice: ImportChoice): Promise<Connection[]> {
    const { connections } = await this.merging(() => this.client.takeOver(importID, choice), (answer) => answer.connections)
    return connections
  }

  async changeConnection(id: string, change: ConnectionChange): Promise<Connection> {
    return this.merging(() => this.client.changeConnection(id, change), (changed) => [changed])
  }

  async unlock(id: string, how: Unlock): Promise<Connection> {
    const vault = await this.merging(() => this.client.unlock(id, how), (changed) => [changed])
    void this.sync() // the folders that show it can be back
    return vault
  }

  /** The folders of this computer that show it are unmounted first. */
  async lock(id: string, anyway = false): Promise<Connection> {
    const vault = await this.merging(() => this.client.lock(id, { anyway }), (changed) => [changed])
    void this.sync()
    return vault
  }

  /** Takes back what the user has said about certificates. The next use of the connection asks again. */
  async distrust(id: string): Promise<void> {
    await this.client.distrust(id)
    this.changeConnections((all) => all.map((c) => (c.id === id ? { ...c, certificates: [] } : c)))
  }

  async copyConnection(id: string, copy: NewCopy): Promise<ConnectionCopy> {
    return this.merging(() => this.client.copyConnection(id, copy), (made) => [made.connection])
  }

  /** Its volumes go with it. The engine refuses it as long as one of them is not off. */
  async deleteConnection(id: string, force = false): Promise<void> {
    await this.client.deleteConnection(id, force)
    this.changeConnections((all) => all.filter((c) => c.id !== id).map((c) => (c.used_by.includes(id) ? { ...c, used_by: c.used_by.filter((each) => each !== id) } : c)))
    this.changeVolumes((all) => all.filter((volume) => volume.connection !== id))
  }

  /** Makes a volume, which is off at first. */
  createVolume = (volume: NewVolume): Promise<Volume> => this.replaying(() => this.client.createVolume(volume), this.putVolume)

  changeVolume = (id: string, change: Partial<VolumeChange>): Promise<Volume> =>
    this.replaying(() => this.client.changeVolume(id, { name: null, place: null, read_only: null, at_start: null, ...change }), this.putVolume)

  mountVolume = (id: string): Promise<Volume> => this.replaying(() => this.client.mountVolume(id), this.putVolume)

  /** With `force`, the folder goes also while programs use it. */
  unmountVolume = (id: string, force = false): Promise<Volume> =>
    this.replaying(() => this.client.unmountVolume(id, force), this.putVolume)

  /** Forgets a volume that is off. It touches no file. */
  async removeVolume(id: string): Promise<void> {
    await this.client.deleteVolume(id)
    this.dropVolume(id)
  }

  /** Sends a change again that has failed, was cut off or was deleted. `path` is another place for it, or empty. */
  retryChange = (id: string, how: Partial<RetryChange> = {}): Promise<Change> =>
    this.replaying(() => this.client.retryChange(id, { path: '', force: false, ...how }), this.putChange)

  /** Sends a copy of what a program is still writing. */
  sendChange = (id: string): Promise<Change> => this.replaying(() => this.client.sendChange(id), this.putChange)

  /** Deletes a change for good, but only the version that the user has seen. */
  async giveUpChange({ id, version }: Pick<Change, 'id' | 'version'>): Promise<void> {
    await this.client.giveUpChange(id, version)
    this.hear(id, null)
    this.takeNews()
  }

  startTransfer(transfer: NewTransfer): Promise<Transfer> {
    return this.replaying(() => this.client.createTransfer(transfer), this.putTransfer)
  }

  /** Lets the engine copy the files that this page has handed over. */
  sendDrop(id: string, files: number, signal: AbortSignal): Promise<Transfer> {
    return this.replaying(() => this.client.sendDrop(id, { files }, signal), this.putTransfer)
  }

  /** Brings back what a transfer has put into the trash. The result is another transfer. */
  restoreTransfer = (id: string): Promise<Transfer> =>
    this.replaying(() => this.client.restoreTransfer(id), this.putTransfer)

  /** Brings back some entries of the trash, with one transfer. */
  restoreTrash = (ids: string[]): Promise<Transfer> =>
    this.replaying(() => this.client.restoreTrash({ ids }), this.putTransfer)

  /** Deletes entries of the trash for good, with one transfer. Nobody can undo that. */
  eraseTrash = (what: EraseTrash): Promise<Transfer> =>
    this.replaying(() => this.client.eraseTrash(what), this.putTransfer)

  /** Takes entries off the list of the trash that have a problem. It touches no file. */
  forgetTrash = async (which: ForgetTrash): Promise<ForgottenTrash> => {
    const forgotten = await this.client.forgetTrash(which)
    void this.sync() // the transfers that have deleted them cannot put them back any more
    return forgotten
  }

  pauseTransfer = (id: string): Promise<Transfer> => this.control(id, 'pause')
  resumeTransfer = (id: string): Promise<Transfer> => this.control(id, 'resume')
  cancelTransfer = (id: string, signal?: AbortSignal): Promise<Transfer> => this.control(id, 'cancel', signal)
  /** Puts the failed files of a transfer back into the queue. */
  retryTransfer = (id: string): Promise<Transfer> => this.control(id, 'retry')

  /** Gives a copy a limit of its own, or takes it away with 0. */
  setTransferSpeed = (id: string, limit: number): Promise<Transfer> => this.replaying(() => this.client.setTransferSpeed(id, { limit }), this.putTransfer)

  /** Sets the limits for everything together. It turns them on if they were off. */
  setSpeed = (limits: SpeedLimits): Promise<Speed> => this.replaying(() => this.client.setSpeed(limits), this.putSpeed)
  /** Turns all limits off for so many seconds, or with 0 until `speedOn`. */
  speedOff = (seconds: number): Promise<Speed> => this.replaying(() => this.client.speedOff({ seconds }), this.putSpeed)
  /** Makes everything wait, or gives the pause another end. */
  pauseAll = (how: NewPause): Promise<Pause> => this.replaying(() => this.client.pauseAll(how), this.putPause)
  resumeAll = (): Promise<Pause> => this.replaying(() => this.client.resumeAll(), this.putPause)
  speedOn = (): Promise<Speed> => this.replaying(() => this.client.speedOn(), this.putSpeed)

  /** Takes a finished or cancelled transfer off the list. It never deletes a file. */
  async removeTransfer(id: string): Promise<void> {
    await this.client.deleteTransfer(id)
    this.dropTransfer(id)
  }

  /** Takes all transfers off the list that have finished without a problem. */
  async clearTransfers(): Promise<ClearedTransfers> {
    const cleared = await this.client.clearTransfers()
    void this.sync() // without an event stream, nobody says which ones they were
    return cleared
  }

  private control(id: string, action: 'pause' | 'resume' | 'cancel' | 'retry', signal?: AbortSignal): Promise<Transfer> {
    return this.replaying(() => this.client.controlTransfer(id, action, signal), this.putTransfer)
  }

  /** Without a name, it is the comparison of the same two folders again if there is one. */
  createJob = (job: NewJob): Promise<Job> => this.replaying(() => this.client.createJob(job), this.putJob)

  changeJob = (id: string, change: JobChange): Promise<Job> => this.replaying(() => this.client.changeJob(id, change), this.putJob)

  /** Forgets a job. It touches no file. */
  async removeJob(id: string): Promise<void> {
    await this.client.deleteJob(id)
    this.dropJob(id)
  }

  askAgain = (id: string): Promise<Job> => this.replaying(() => this.client.askAgain(id), this.putJob)

  /** Begins to read both folders of a job. */
  compare = (id: string): Promise<Run> => this.replaying(() => this.client.compare(id), this.putRun)

  choose = (run: string, choice: Choose): Promise<Run> => this.replaying(() => this.client.choose(run, choice), this.putRun)

  startRun = (run: string, answer: StartRun): Promise<Run> => this.replaying(() => this.client.startRun(run, answer), this.putRun)

  controlRun = (run: string, action: 'pause' | 'resume' | 'cancel'): Promise<Run> =>
    this.replaying(() => this.client.controlRun(run, action), this.putRun)

  giveUpRun = (run: string): Promise<Run> => this.replaying(() => this.client.giveUpRun(run), this.putRun)

  private connect(): void {
    this.running?.abort()
    this.running = new AbortController()
    this.set({ link: { state: 'connecting' } })
    void this.follow(this.running.signal)
  }

  /** Keeps up with the engine until the session ends. */
  private async follow(signal: AbortSignal): Promise<void> {
    let failures = 0
    const reached = () => {
      failures = 0
      this.attemptOver()
    }
    while (!signal.aborted) {
      try {
        if (!isHidden() && (await this.place(() => this.readStream(signal, reached)))) {
          if (!signal.aborted) this.wasAway = true
        } else {
          await this.poll(signal)
          reached()
          await this.pause(isHidden() ? this.waits.pollHidden : this.waits.poll, signal)
          continue
        }
      } catch (err) {
        if (signal.aborted) return
        // An engine that answers, but not with events, still works. Then the lists are read
        // at every attempt instead.
        if (err instanceof EngineError && !lost.includes(err.code)) {
          this.set({ link: { state: 'online' } })
          await this.sync()
        } else {
          if (!isAbort(err)) this.wasAway = true
          if (failures > 0) this.set({ link: { state: 'unreachable' } })
        }
      }
      this.attemptOver()
      if (signal.aborted) return
      await this.pause(Math.min(this.waits.first * 2 ** failures, this.waits.most), signal)
      failures++
    }
  }

  /** Reads everything once. It throws if the engine does not answer, as the event stream does. */
  private async poll(signal: AbortSignal): Promise<void> {
    const data = await this.client.engine(signal)
    if (signal.aborted) return
    this.set({ link: { state: 'online' }, engine: { data, error: null } })
    // Every request for the connections makes the engine ask for the key of a locked store, which
    // can be a window that asks the user for a password.
    if (data.store !== 'ready' && this.state.connections.error !== null) {
      await Promise.all([this.loadTransfers(signal), this.loadVolumes(signal), this.loadChanges(signal), this.loadJobs(signal)])
    } else await this.sync()
  }

  private attemptOver(): void {
    for (const done of this.asked.splice(0)) done()
  }

  /**
   * Makes sure that the engine is at the address, before the token goes there. The port can
   * have changed hands, and then the session ends here, with nothing sent. What is left is the
   * moment between the proof and the request: a page cannot ask for the same connection.
   */
  private prove(): Promise<void> {
    if (this.stream !== null) return Promise.resolve()
    this.proving ??= this.askForProof().finally(() => {
      this.proving = null
    })
    return this.proving
  }

  private async askForProof(): Promise<void> {
    const session = this.session.get()
    if (session === null) {
      throw new EngineError({ code: 'unauthorized', message: 'this page is not signed in', retryable: false })
    }
    const problem = await this.doubt(session)
    // Somebody can have signed in again meanwhile, and the answer was about the old session.
    if (this.session.get()?.token !== session.token) return this.askForProof()
    if (problem === null) return
    this.signOut(problem, true)
    throw problem
  }

  /** Why the program at the address cannot be taken for the engine of the session, or null. */
  private async doubt({ client, proof_key: key }: HeldSession): Promise<EngineError | null> {
    const message = 'the engine does not know this session any more'
    const ended = new EngineError({ code: 'unauthorized', message, retryable: false })
    if (!client || !key) return this.wasAway ? ended : null
    const nonce = newNonce()
    try {
      const { proof } = await this.client.hello(client, nonce, AbortSignal.timeout(helloLimit))
      if (await isProof(proof, key, nonce, window.location.host)) return null
    } catch (err) {
      const error = toEngineError(err)
      if (error.code === 'engine_unreachable') throw error
      if (error.code === 'not_found') return ended
    }
    return new EngineError({
      code: 'not_the_engine',
      message: `the program at ${window.location.host} could not prove that it is the engine that you signed in to`,
      retryable: false,
    })
  }

  /** Returns when the stream ends, after a long silence, and when nobody has looked at the tab for a while. */
  private async readStream(signal: AbortSignal, onOpen: () => void): Promise<void> {
    const attempt = new AbortController()
    const end = () => attempt.abort()
    signal.addEventListener('abort', end)
    // A connection that hangs, for example in an SSH tunnel, gives no error for minutes, and
    // the page would show old numbers. Opening a new stream now and then costs almost nothing.
    let timer = setTimeout(end, this.waits.silence)
    // There is no event for a new warning of the engine.
    const clock = setInterval(() => void this.loadEngine(attempt.signal), this.waits.engineEvery)
    let unseen: ReturnType<typeof setTimeout> | undefined
    const look = () => {
      clearTimeout(unseen)
      if (isHidden()) unseen = setTimeout(end, this.waits.hidden)
    }
    document.addEventListener('visibilitychange', look)
    look() // it can have been put aside a moment ago
    try {
      const body = await this.client.events(attempt.signal)
      this.stream = attempt
      // Everything is read again now. An answer that takes long, such as that of a mount, must not bring back what was before.
      for (const recording of this.recordings) recording.length = 0
      onOpen()
      this.set({ link: { state: 'online' } })
      // Only now, so that a change is either in the lists or comes as an event.
      void this.sync()
      const onBytes = () => {
        clearTimeout(timer)
        timer = setTimeout(end, this.waits.silence)
      }
      for await (const event of readEvents(body, onBytes)) {
        if (signal.aborted) return
        for (const recording of this.recordings) recording.push(event)
        this.apply(event)
      }
    } finally {
      if (this.stream === attempt) this.stream = null
      clearTimeout(timer)
      clearTimeout(unseen)
      clearInterval(clock)
      document.removeEventListener('visibilitychange', look)
      signal.removeEventListener('abort', end)
      attempt.abort()
    }
  }

  private pause(ms: number, signal: AbortSignal): Promise<void> {
    return new Promise((resolve) => {
      const go = () => {
        clearTimeout(timer)
        signal.removeEventListener('abort', go)
        resolve()
      }
      const timer = setTimeout(go, ms)
      signal.addEventListener('abort', go)
      this.wake = go
    })
  }

  private apply(event: ServerEvent): void {
    try {
      if (event.name === 'transfer') {
        const transfer: Transfer = JSON.parse(event.data)
        this.putTransfer(transfer)
      } else if (event.name === 'transfer_removed') {
        const removed: RemovedTransfer = JSON.parse(event.data)
        this.dropTransfer(removed.id)
      } else if (event.name === 'volume') {
        const volume: Volume = JSON.parse(event.data)
        this.putVolume(volume)
      } else if (event.name === 'volume_removed') {
        const removed: RemovedVolume = JSON.parse(event.data)
        this.dropVolume(removed.id)
      } else if (event.name === 'change') {
        const change: Change = JSON.parse(event.data)
        this.putChange(change)
      } else if (event.name === 'change_removed') {
        const removed: RemovedChange = JSON.parse(event.data)
        this.hear(removed.id, null)
      } else if (event.name === 'edit') {
        const edit: Edit = JSON.parse(event.data)
        this.putEdit(edit)
      } else if (event.name === 'edit_removed') {
        const removed: RemovedEdit = JSON.parse(event.data)
        this.dropEdit(removed.id)
        this.lookForLeftovers()
      } else if (event.name === 'contact') {
        const contact: Contact = JSON.parse(event.data)
        this.putContact(contact)
      } else if (event.name === 'speed') {
        const speed: Speed = JSON.parse(event.data)
        this.putSpeed(speed)
      } else if (event.name === 'pause') {
        const pause: Pause = JSON.parse(event.data)
        this.putPause(pause)
      } else if (event.name === 'room') {
        const room: UnsentRoom = JSON.parse(event.data)
        this.set({ room: { data: room, error: null } })
      } else if (event.name === 'job') {
        const job: Job = JSON.parse(event.data)
        this.putJob(job)
      } else if (event.name === 'job_removed') {
        const removed: RemovedJob = JSON.parse(event.data)
        this.dropJob(removed.id)
      } else if (event.name === 'run') {
        const run: Run = JSON.parse(event.data)
        this.putRun(run)
      } else if (event.name === 'resync') {
        void this.sync()
      }
    } catch {
      void this.sync() // the event cannot be read, but the lists can
    }
  }

  /** Reads everything. A call during another one makes that one run once more. */
  private sync(): Promise<void> {
    if (this.syncing) {
      this.syncAgain = true
      return this.syncing
    }
    if (!this.running) return Promise.resolve()
    this.syncing = this.syncOnce()
    return this.syncing
  }

  private async syncOnce(): Promise<void> {
    do {
      // Not once for the whole loop: a new session can begin in the middle of it.
      const signal = this.running?.signal
      if (!signal) break
      this.syncAgain = false
      await Promise.all([
        this.loadEngine(signal),
        this.loadConnections(signal),
        this.loadTransfers(signal),
        this.loadVolumes(signal),
        this.loadChanges(signal),
        this.loadEdits(signal),
        this.loadSpeed(signal),
        this.loadPause(signal),
        this.loadShown(signal),
        this.loadJobs(signal),
      ])
    } while (this.syncAgain)
    // At once, and not when the promise has settled: a call in between would find a reading that does not look for it any more.
    this.syncing = null
  }

  private async loadTransfers(signal: AbortSignal): Promise<void> {
    await this.replaying(
      () => this.client.transfers(signal),
      (data) => this.set({ transfers: { data, error: null } }),
    ).catch((err: unknown) => this.failed('transfers', err))
  }

  private async loadVolumes(signal: AbortSignal): Promise<void> {
    await this.replaying(
      () => this.client.volumes(signal),
      (data) => this.setVolumes({ data, error: null }),
    ).catch((err: unknown) => this.failed('volumes', err))
  }

  private async loadChanges(signal: AbortSignal): Promise<void> {
    await this.replaying(
      () => this.client.changes(signal),
      (data) => this.set({ changes: { data, error: null } }),
    ).catch((err: unknown) => this.failed('changes', err))
  }

  private async loadEdits(signal: AbortSignal): Promise<void> {
    await this.replaying(
      () => this.client.edits(signal),
      ({ edits, ...leftovers }) => this.set({ edits: { data: edits, error: null }, leftovers }),
    ).catch((err: unknown) => this.failed('edits', err))
  }

  /** No event tells of them, but they only come with the end of an edit, and go when one is back. */
  lookForLeftovers(): void {
    if (this.running) void this.loadEdits(this.running.signal)
  }

  private async loadSpeed(signal: AbortSignal): Promise<void> {
    await this.replaying(() => this.client.speed(signal), this.putSpeed).catch((err: unknown) => this.failed('speed', err))
  }

  private async loadPause(signal: AbortSignal): Promise<void> {
    await Promise.all([
      this.replaying(() => this.client.pause(signal), this.putPause).catch((err: unknown) => this.failed('pause', err)),
      this.replaying(
        () => this.client.unsentRoom(signal),
        (data) => this.set({ room: { data, error: null } }),
      ).catch((err: unknown) => this.failed('room', err)),
    ])
  }

  private async loadShown(signal: AbortSignal): Promise<void> {
    if (this.state.shown !== undefined) return
    const shown = await this.client.shown(signal).catch(() => null)
    if (!signal.aborted) this.set({ shown })
  }

  /** Opens a file of a server in a program of its computer. Each of these throws an EngineError when it fails. */
  newEdit = (edit: NewEdit): Promise<Edit> => this.replaying(() => this.client.newEdit(edit), this.putEdit)

  answerEdit = (id: string, answer: EditAnswer): Promise<Edit> =>
    this.replaying(
      () => this.client.answerEdit(id, answer),
      (edit) => this.putEdit(edit),
    )

  async endEdit(id: string, keep: Location | null = null): Promise<EndedEdit> {
    const ended = await this.client.endEdit(id, keep)
    this.dropEdit(id)
    return ended
  }

  /** What a double-click on a file does, for this window and for the next ones. */
  setDoubleClick(double_click: DoubleClick): void {
    const shown = { ...(this.state.shown ?? { left: null, right: null, active: 'left' as const }), double_click }
    this.set({ shown })
    this.keepShown(shown)
  }

  /**
   * Keeps for the next window what this one shows. The browser cannot do that: each start of the engine is another page for it, because the
   * port is another one. If it fails, the next window begins as the one before, and nobody has to hear of that.
   */
  keepShown(shown: Shown): void {
    if (this.running) void this.client.setShown(shown).catch(() => {})
  }

  private putPause = (data: Pause): void => this.set({ pause: { data, error: null } })
  private putSpeed = (data: Speed): void => this.set({ speed: { data, error: null } })

  private async loadJobs(signal: AbortSignal): Promise<void> {
    await this.replaying(
      () => this.client.jobs(signal),
      (data) => this.set({ jobs: { data, error: null } }),
    ).catch((err: unknown) => this.failed('jobs', err))
  }

  private async loadEngine(signal: AbortSignal): Promise<void> {
    try {
      const data = await this.client.engine(signal)
      if (!signal.aborted) this.set({ engine: { data, error: null } })
    } catch (err) {
      this.failed('engine', err)
    }
  }

  /** Reads the list of the connections. If it is on its way already, it can be too old for this call, so it is read once more. */
  private loadConnections(signal: AbortSignal): Promise<void> {
    if (this.listing?.signal === signal) {
      this.connectionChanges++
      return this.listing.done
    }
    const done = this.readConnections(signal).finally(() => {
      if (this.listing?.done === done) this.listing = null
    })
    this.listing = { signal, done }
    return done
  }

  private async readConnections(signal: AbortSignal): Promise<void> {
    for (;;) {
      const changes = this.connectionChanges
      const volumes = this.state.volumes.data ?? []
      const recording: ServerEvent[] = []
      this.recordings.add(recording)
      try {
        const data = await this.client.connections(signal)
        if (signal.aborted) return
        if (changes === this.connectionChanges) {
          this.connectionChanges++
          this.listing = null // whoever asks from here on needs another one
          const known = new Set(data.map(({ id }) => id))
          this.set({ connections: { data, error: null }, gone: new Set(volumes.map((each) => each.connection).filter((id) => !known.has(id))) })
          for (const event of recording) if (event.name === 'contact') this.apply(event) // as in `replaying`: the answer can be older
          return this.hasNewConnection() ? this.loadConnections(signal) : undefined
        }
      } catch (err) {
        if (signal.aborted) return
        if (changes === this.connectionChanges) {
          this.listing = null
          return this.failed('connections', err)
        }
      } finally {
        this.recordings.delete(recording)
      }
      // A change while the answer was on its way can be missing in it, so only the next one counts.
    }
  }

  private failed(what: 'engine' | 'connections' | 'transfers' | 'volumes' | 'changes' | 'edits' | 'speed' | 'pause' | 'room' | 'jobs', err: unknown): void {
    if (isAbort(err) || this.state.link.state === 'signed_out') return
    this.set({ [what]: { data: this.state[what].data, error: toEngineError(err) } })
  }

  /**
   * Applies an answer about transfers, volumes or changes, and then again the events that came while it was on
   * its way. Without that, an old answer could hide the last event of a transfer that has finished
   * in between, and no other event would correct it.
   */
  private async replaying<T>(ask: () => Promise<T>, apply: (answer: T) => void): Promise<T> {
    this.takeNews() // what is known by now is older than the answer
    const recording: ServerEvent[] = []
    const session = this.running
    this.recordings.add(recording)
    try {
      const answer = await ask()
      if (session !== null && session === this.running) {
        apply(answer)
        for (const event of recording) if (event.name !== 'resync') this.apply(event)
        this.takeNews()
      }
      return answer
    } finally {
      this.recordings.delete(recording)
    }
  }

  private putTransfer = (transfer: Transfer): void => {
    const { data, error } = this.state.transfers
    if (data === null) return // the list is on its way
    const before = data.find((t) => t.id === transfer.id)
    this.set({
      transfers: { data: before ? data.map((t) => (t.id === transfer.id ? transfer : t)) : [transfer, ...data], error },
    })
    // Others have put these things into the trash, and how many they still have there is old now. What a
    // server has begun can come to its end after a pause or a cancellation.
    const stands = transfer.state !== 'active' && (before?.state !== transfer.state || before.files.done !== transfer.files.done)
    const fromTrash = ['restore', 'erase'].includes(transfer.operation) || transfer.sources.some(({ path }) => isInTrash(path))
    const signal = this.running?.signal
    if (stands && fromTrash && signal) void this.loadTransfers(signal)
  }

  private putEdit = (edit: Edit): void => {
    const { data, error } = this.state.edits
    if (data === null || edit.id === '') return // the list is on its way, or it is a file of this computer
    const isKnown = data.some(({ id }) => id === edit.id)
    if (!isKnown && this.state.leftovers.left.length > 0) this.lookForLeftovers() // a program has saved one of them
    this.set({ edits: { data: isKnown ? data.map((each) => (each.id === edit.id ? edit : each)) : [edit, ...data], error } })
  }

  private dropEdit(id: string): void {
    const { data, error } = this.state.edits
    if (data?.some((each) => each.id === id)) this.set({ edits: { data: data.filter((each) => each.id !== id), error } })
  }

  private putContact(contact: Contact): void {
    const { data, error } = this.state.connections
    if (data?.some(({ id }) => id === contact.connection)) {
      this.set({ connections: { data: data.map((each) => (each.id === contact.connection ? { ...each, contact } : each)), error } })
    } else if (data && this.running) {
      void this.loadConnections(this.running.signal) // a command has added it, and there is no event for that
    }
  }

  private dropTransfer(id: string): void {
    const { data, error } = this.state.transfers
    if (data?.some((t) => t.id === id)) this.set({ transfers: { data: data.filter((t) => t.id !== id), error } })
  }

  /**
   * Takes connections from an answer into the list. Another request can have shown them already while the answer was on
   * its way, and then somebody can have changed or deleted them, so only a new list is right. Nothing else is waited for:
   * the connections are saved, and slow news about the transfers must not hold up the page.
   */
  private async merging<T>(ask: () => Promise<T>, connectionsOf: (answer: T) => Connection[]): Promise<T> {
    const changes = this.connectionChanges
    const answer = await ask()
    if (changes === this.connectionChanges) {
      const news = new Map(connectionsOf(answer).map((c) => [c.id, c]))
      this.changeConnections((all) => {
        const known = new Set(all.map(({ id }) => id))
        return [...all.map((c) => news.get(c.id) ?? c), ...[...news.values()].filter(({ id }) => !known.has(id))]
      })
    } else if (this.running) await this.loadConnections(this.running.signal)
    return answer
  }

  private putVolume = (volume: Volume): void =>
    this.changeVolumes((all) =>
      all.some(({ id }) => id === volume.id) ? all.map((each) => (each.id === volume.id ? volume : each)) : [...all, volume],
    )

  private dropVolume = (id: string): void => this.changeVolumes((all) => all.filter((each) => each.id !== id))

  private changeVolumes(change: (all: Volume[]) => Volume[]): void {
    const { data, error } = this.state.volumes
    if (data !== null) this.setVolumes({ data: change(data), error }) // otherwise the list is on its way
  }

  private setVolumes(volumes: Loaded<Volume[]>): void {
    this.set({ volumes })
    const signal = this.running?.signal
    if (signal && this.hasNewConnection()) void this.loadConnections(signal)
  }

  /** Whether a volume shows a connection that another program has made since the list was read. No event tells that. */
  private hasNewConnection(): boolean {
    const { connections, volumes, gone } = this.state
    if (connections.data === null || connections.error) return false
    const known = new Set(connections.data.map(({ id }) => id))
    return volumes.data?.some(({ connection }) => !known.has(connection) && !gone.has(connection)) ?? false
  }

  private putJob = (job: Job): void => {
    const { data, error } = this.state.jobs
    if (data !== null) this.set({ jobs: { data: inOrder([...data.filter(({ id }) => id !== job.id), job]), error } })
  }

  private dropJob(id: string): void {
    const { data, error } = this.state.jobs
    if (data?.some((job) => job.id === id)) this.set({ jobs: { data: data.filter((job) => job.id !== id), error } })
  }

  /** The list of the jobs has the newest run of each. News of an older one changes nothing there. */
  private putRun = (run: Run): void => {
    const { data, error } = this.state.jobs
    const isNewest = ({ id, last_run: last }: Job) => id === run.job && (last === null || last.id === run.id || Date.parse(last.started_at) <= Date.parse(run.started_at))
    if (data?.some(isNewest)) this.set({ jobs: { data: data.map((job) => (isNewest(job) ? { ...job, last_run: run } : job)), error } })
  }

  private putChange = (change: Change): void => this.hear(change.id, change)

  private hear(id: string, change: Change | null): void {
    this.news.set(id, change)
    this.newsTimer ??= setTimeout(this.takeNews, this.waits.news)
  }

  private takeNews = (): void => {
    clearTimeout(this.newsTimer)
    this.newsTimer = undefined
    const { data, error } = this.state.changes
    if (this.news.size > 0 && data !== null) { // otherwise the list is on its way
      const known = new Set(data.map(({ id }) => id))
      const others = [...this.news.values()].flatMap((change) => (change !== null && !known.has(change.id) ? change : []))
      const now = data.flatMap((each) => (this.news.has(each.id) ? (this.news.get(each.id) ?? []) : each))
      this.set({ changes: { data: [...now, ...others], error } })
    }
    this.news.clear()
  }

  private changeConnections(change: (all: Connection[]) => Connection[]): void {
    this.connectionChanges++
    const { data, error } = this.state.connections
    if (data !== null) this.set({ connections: { data: change(data), error } })
    else void this.sync()
  }

  private set(change: Partial<State>): void {
    this.state = { ...this.state, ...change }
    for (const listener of this.listeners) listener()
  }
}

/** As the engine sends them: by name, and then what nobody has saved, the newest first. */
function inOrder(jobs: Job[]): Job[] {
  return jobs.toSorted((a, b) => Number(a.name === '') - Number(b.name === '') || a.name.localeCompare(b.name, 'en') || b.created_at.localeCompare(a.created_at))
}

const isHidden = () => document.visibilityState === 'hidden'

/** True if the error means that only the user can bring a waiting transfer forward. */
export function needsUser(transfer: Transfer): boolean {
  return transfer.state === 'waiting' && transfer.reason !== null && !transfer.reason.retryable
}
