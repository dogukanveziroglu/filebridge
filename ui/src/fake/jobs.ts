import type {
  AskAgain,
  Brake,
  BrakeKind,
  CancelRun,
  Choose,
  Code,
  ErrorPayload,
  Job,
  JobChange,
  JobCheck,
  Location,
  NewJob,
  NewRun,
  Run,
  RunBy,
  RunChoice,
  RunEntries,
  RunEntry,
  RunGroup,
  RunResult,
  Runs,
  SideFacts,
  StartRun,
  Transfer,
} from '../engine/types'
import { isOnlyAWay } from '../engine/jump'
import { isOnlyRead } from '../engine/lens'
import { canErase } from '../engine/trash'
import { inOneDirection, sideNames } from '../engine/jobs'
import { type Asked, brakesOf, changedSince, countGroups, decide, findRenames, isGoing, isHeld, isSamePrint, type Line, type Look, look, newLook, type Print, type Row, settle } from './compare'
import { Failure, payload } from './fail'
import { dropEmpty, isWithin, join, makeFolder, nameOf, parentOf } from './moves'
import { patternOf, readPatterns } from './patterns'
import type { FakeTrash } from './trash'
import { type FakeFolder, type FakeNode, find } from './tree'
import type { FakeConnection } from './world'

const [runsPage, entriesPage, mostNever] = [50, 200, 200]
const groups: readonly RunGroup[] = ['new', 'changed', 'moved', 'returns', 'kind', 'older', 'other_changed', 'gone', 'only_there', 'conflict', 'unclear', 'left']
const choices: readonly RunChoice[] = ['nothing', 'do', 'leave', 'never', 'a', 'b', 'both', 'newer', 'same', 'read']
const states: readonly RunEntry['state'][] = ['open', 'given', 'done', 'failed', 'left']
const brakes: readonly BrakeKind[] = ['other_side', 'empty', 'no_room', 'many_deleted', 'many_replaced', 'went_back', 'emptied_folder']
/** How many things of a run a server is asked for at the same time. */
const atOnce = 5
/** The errors that no time heals. */
const asksSomebody: readonly Code[] = ['remote_auth_failed', 'wrong_password', 'locked', 'wrong_vault', 'trust_required', 'code_required', 'setup_required', 'store_locked', 'store_wrong_key', 'store_uninitialised', 'store_damaged']

/** The rows of a plan. Those of a very large one are made only when somebody reads them. */
interface Rows {
  readonly length: number
  at(n: number): RunEntry | undefined
}

/** A run with all that the fake engine knows about it. */
export interface FakeRun {
  /** What clients see. */
  shown: Run
  /** The whole plan, by path. */
  rows: Row[]
  /** In the place of `rows`, for a plan that is too large for the memory. */
  many?: Rows & { choose: (choice: Choose) => void }
  /** `reading` compares the content of files. */
  stage: 'looking' | 'reading' | 'ready' | 'working' | 'ended'
  found: Look
  walker: Generator<{ folder: string; known: number; slow: number }> | null
  /** For how many seconds more the folder is read that comes now. */
  busy: number
  answers: Map<BrakeKind, 'accept' | 'hold'>
  /** What waits for the answer to a brake. */
  held: Set<Row>
  /** The job as it was when the run began. */
  asked: Asked
  /** How often somebody has chosen something. */
  choices: number
  needsYou: number
  /** Nothing was copied, because the original has no file at all. */
  isEmpty?: boolean
  parts: Transfer[]
  /** What a server was asked for, and nobody has got an answer. */
  unheard: Row[]
}

/** A job as the engine has it right after somebody has made it. */
export function newJob(id: string, asked: NewJob, now: Date): Job {
  return {
    ...asked,
    id,
    a_name: '',
    b_name: '',
    seen: false,
    paused: false,
    next_run: null,
    last_run: null,
    last_complete: null,
    needs: '',
    needs_you: 0,
    created_at: now.toISOString(),
  }
}

/** A run that has just begun, and has read nothing yet. */
export function newRun(id: string, job: Job, by: RunBy, now: Date): FakeRun {
  const asked = { mode: job.mode, leave_out: [...job.leave_out], with_system_files: job.with_system_files, may_delete: job.may_delete }
  const found = newLook({ asked })
  return {
    rows: [],
    stage: 'looking',
    found,
    walker: null,
    busy: 0,
    answers: new Map(),
    held: new Set(),
    asked,
    choices: 0,
    needsYou: 0,
    parts: [],
    unheard: [],
    shown: {
      id,
      job: job.id,
      by,
      mode: job.mode,
      state: 'looking',
      result: '',
      reason: null,
      waits_since: null,
      unanswered: null,
      look: { folders: 0, folders_known: 1, unread: 0, files_a: 0, files_b: 0, newest_a: null, newest_b: null, equal: 0, now: '', now_names: 0, now_since: null, left_out: found.leftOut },
      groups: [],
      brakes: [],
      bytes: { total: 0, done: 0 },
      steps: { total: 0, done: 0, failed: 0 },
      room_a: null,
      room_b: null,
      seen: '',
      notes: [],
      started_at: now.toISOString(),
      ended_at: null,
    },
  }
}

interface World {
  connections: readonly FakeConnection[]
  /** Goes to a server, and throws what it answers. */
  reach: (connection: FakeConnection) => void
  emit: (event: string, data: object) => void
  trash: FakeTrash
  /** Whether a folder has files of an encrypted one as they are stored. */
  exposes: (place: Location) => boolean
}

/** The jobs of the fake engine. Its routes are those of docs/design/sync.md, section 9. */
export class FakeJobs {
  readonly jobs: Job[] = []
  /** The oldest first. */
  readonly runs: FakeRun[] = []
  /** Whether the engine does not keep some older runs any more. */
  olderGone = false
  /** What each step can do: so many folders are read, so many things are changed, so many bytes are copied. */
  pace = { folders: 40, things: 60, bytes: 1_500_000_000 }
  /** How much room is left at a side, by the connection. */
  readonly room = new Map<string, number>()
  /** A disk is another one than the job knows, or the user is, until somebody says that this is right. By the job. */
  readonly elsewhere = new Map<string, Pick<Brake, 'side' | 'folder'>[]>()
  /** Whether two files of one size have the same content. */
  isSameContent: (path: string) => boolean = () => true
  now: () => Date = () => new Date()

  private readonly memory = new Map<string, Map<string, Line>>()
  private readonly held = new Map<string, Brake[]>()
  private readonly world: World
  private count = 0

  constructor(world: World) {
    this.world = world
  }

  /** Answers a request, or returns undefined if there is no such route. */
  answer(route: string, id: string, what: string, query: URLSearchParams, body: (...known: string[]) => object): { status: number; body?: unknown } | undefined {
    const options = ['name', 'mode', 'leave_out', 'with_system_files', 'keep_both', 'may_delete', 'schedule', 'keep']
    switch (route) {
      case 'GET /jobs':
        return { status: 200, body: this.list() }
      case 'POST /jobs':
        return { status: 201, body: this.add(asNew(body('a', 'b', ...options))) }
      case 'POST /jobs/*':
        if (id !== 'check') return undefined
        return { status: 200, body: this.check(asNew(body('a', 'b', ...options))) }
      case 'GET /jobs/*':
        return { status: 200, body: this.view(this.job(id)) }
      case 'PATCH /jobs/*':
        return { status: 200, body: this.change(id, body(...options)) }
      case 'DELETE /jobs/*': {
        const waits = this.runsOf(this.job(id).id).find(({ shown }) => shown.unanswered !== null)
        if (query.get('give_up') === 'true' && waits) this.giveUp(waits)
        this.remove(id)
        return { status: 204 }
      }
      case 'POST /jobs/*/pause':
      case 'POST /jobs/*/resume':
        this.job(id).paused = what === 'pause'
        return { status: 200, body: this.tell(this.job(id)) }
      case 'POST /jobs/*/ask':
        return { status: 200, body: this.ask(id, body('paths')) }
      case 'POST /jobs/*/compare':
        return { status: 201, body: this.compare(id, (body('unseen') as NewRun).unseen) }
      case 'GET /runs':
        return { status: 200, body: this.pageOfRuns(query.get('job'), query.get('cursor')) }
      case 'GET /runs/*':
        return { status: 200, body: this.show(this.run(id)) }
      case 'GET /runs/*/entries':
        return { status: 200, body: this.entries(id, query) }
      case 'POST /runs/*/choose':
        return { status: 200, body: this.choose(id, body('ids', 'group', 'to', 'folder', 'choice') as Choose) }
      case 'POST /runs/*/start':
        return { status: 200, body: this.start(id, body('seen', 'accept', 'hold') as StartRun) }
      case 'POST /runs/*/pause':
      case 'POST /runs/*/resume':
        return { status: 200, body: this.control(id, what) }
      case 'POST /runs/*/cancel':
        return { status: 200, body: (body('give_up') as Partial<CancelRun>).give_up ? this.giveUp(this.run(id)) : this.control(id, what) }
      default:
        return undefined
    }
  }

  list(): Job[] {
    const all = this.jobs.toSorted((x, y) => Number(x.name === '') - Number(y.name === '') || x.name.localeCompare(y.name, 'en') || y.created_at.localeCompare(x.created_at))
    return all.map((each) => this.view(each))
  }

  /** The ids of the saved jobs, of the comparisons that nobody has saved, and of the runs that have not ended, with a side in a connection. */
  uses(connection: string): { jobs: string[]; comparisons: string[]; runs: string[] } {
    const using = this.jobs.filter(({ a, b }) => a.connection === connection || b.connection === connection)
    const ids = new Set(using.map(({ id }) => id))
    return {
      jobs: using.filter(({ name }) => name !== '').map(({ id }) => id),
      comparisons: using.filter(({ name }) => name === '').map(({ id }) => id),
      runs: this.runs.filter((run) => run.stage !== 'ended' && ids.has(run.shown.job)).map(({ shown }) => shown.id),
    }
  }

  /** The parts of a run, for `GET /transfers?run=`. */
  partsOf(id: string): Transfer[] {
    return this.run(id).parts
  }

  private job(id: string): Job {
    const job = this.jobs.find((each) => each.id === id)
    if (!job) throw new Failure('not_found', `there is no job ${id}`)
    return job
  }

  private run(id: string): FakeRun {
    const run = this.runs.find(({ shown }) => shown.id === id)
    if (!run || !this.jobs.some((job) => job.id === run.shown.job)) throw new Failure('not_found', `there is no run ${id}`)
    return run
  }

  private runsOf(job: string): FakeRun[] {
    return this.runs.filter(({ shown }) => shown.job === job)
  }

  private connection(id: string): FakeConnection | undefined {
    return this.world.connections.find((each) => each.id === id)
  }

  /** How sentences call the two sides. */
  private names(job: Pick<Job, 'a' | 'b'>): { a: string; b: string } {
    return sideNames(job, this.world.connections)
  }

  private called(job: Job): string {
    const { a, b } = this.names(job)
    return job.name || `${a} and ${b}`
  }

  private view(job: Job): Job {
    const runs = this.runsOf(job.id)
    const last = runs.at(-1)
    const ended = runs.findLast(({ stage, shown }) => stage === 'ended' && shown.result !== 'cancelled')
    const complete = runs.findLast(({ shown }) => shown.result === 'done' || shown.result === 'needs_you')
    const needsYou = ended?.needsYou ?? 0
    const reason = last?.stage === 'ended' ? null : (last?.shown.reason ?? null)
    const waits = reason !== null && asksSomebody.includes(reason.code)
    const { a, b } = this.names(job)
    return {
      ...job,
      a_name: a,
      b_name: b,
      last_run: last ? this.show(last) : null,
      last_complete: complete?.shown.ended_at ?? null,
      needs_you: needsYou,
      needs: waits ? 'waits' : ended?.shown.result === 'stopped' ? 'stopped' : ended?.isEmpty ? 'empty' : needsYou > 0 ? 'entries' : '',
    }
  }

  private show({ shown, stage, choices: chosen }: FakeRun): Run {
    return { ...shown, look: { ...shown.look, left_out: shown.look.left_out.map((each) => ({ ...each })) }, seen: stage === 'ready' ? `${shown.id}.${chosen}` : '' }
  }

  /** Tells the pages about a job, and returns it as they see it. */
  private tell(job: Job): Job {
    const view = this.view(job)
    this.world.emit('job', view)
    return view
  }

  private tellRun(run: FakeRun): Run {
    const shown = this.show(run)
    this.world.emit('run', shown)
    const job = this.jobs.find(({ id }) => id === shown.job)
    if (job) this.tell(job)
    return shown
  }

  private refuse(n: NewJob): void {
    const wrong = (field: string, message: string) => new Failure('bad_request', message, { field })
    if (n.name !== n.name.trim() || /\p{Cc}/u.test(n.name)) throw wrong('name', 'a name neither begins nor ends with a space, and has no line breaks')
    if (Array.from(n.name).length > 100) throw wrong('name', 'a name has at most 100 characters')
    if (n.mode === 'both' || n.mode === 'merge') throw wrong('mode', 'changes can only go in one direction yet: copy or mirror')
    if (n.mode !== 'copy' && n.mode !== 'mirror') throw wrong('mode', 'mode must be copy or mirror')
    if (n.keep_both) throw wrong('keep_both', 'both versions can only be kept if changes go in both directions, and that is not possible yet')
    if (n.schedule !== null) throw wrong('schedule', 'no job runs by itself yet')
    if (n.keep !== null) throw wrong('keep', 'no old version goes by itself yet')
    if (n.may_delete !== null && n.may_delete < 1) throw wrong('may_delete', 'the limit must be a number of files, from 1 on; leave it out for the usual ones')
    readPatterns(n.leave_out)
  }

  private mayBe(n: Pick<NewJob, 'a' | 'b'>): void {
    const wrong = (field: string, message: string) => new Failure('bad_request', message, { field })
    for (const field of ['a', 'b'] as const) {
      const { connection: id, path } = n[field]
      if (id === '' || `/${path}/`.includes('//') === (path !== '')) throw wrong(field, 'each side needs a connection, and a path without empty names that neither begins nor ends with /')
      const connection = this.connection(id)
      if (!connection) throw new Failure('not_found', 'no such connection', { field })
      if (isOnlyAWay(connection)) throw wrong(field, `“${connection.label}” only leads to other servers, and filebridge can use no files there`)
      if (connection.builds_on.length > 1 && path === '') throw wrong(field, `“${connection.label}” shows several folders side by side; choose one of them`)
      if (/(^|\/)\.?filebridge-trash(\/|-|$)/.test(path)) throw wrong(field, 'nothing in a trash can be compared')
    }
    const [a, b] = [this.servers(n.a), this.servers(n.b)]
    const meet = a.some((one) => b.some((other) => one.connection === other.connection && (isWithin(one.path, other.path) || isWithin(other.path, one.path))))
    const names = this.names(n)
    if (meet) throw wrong('b', `“${names.a}” and “${names.b}” are the same folder, or one is inside of the other`)
    if (this.world.exposes(n.b)) throw wrong('b', `in “${names.b}” there are the files of an encrypted folder as they are stored; choose the connection that shows them`)
  }

  /** A place and those that it stands for in the connections below. */
  private servers(at: Location): Location[] {
    const [base, ...others] = this.connection(at.connection)?.builds_on ?? []
    if (!base || others.length > 0) return [at]
    return [at, ...this.servers({ connection: base.connection, path: [base.path, at.path].filter(Boolean).join('/') })]
  }

  private factsOf({ connection: id }: Location): SideFacts {
    const connection = this.connection(id)
    const type = connection?.type ?? ''
    const writes = !isOnlyRead(type)
    const isStore = connection?.counts ?? false
    return {
      writes,
      replaces: writes,
      deletes: writes,
      erases: canErase([type]),
      proves: type !== 'ftp' && type !== 'http',
      sees: isStore ? 'stamp' : connection?.keepsTimes === false ? 'size' : 'time',
      keeps_times: connection?.keepsTimes !== false,
      ignore_case: type === 'smb',
      folders: !isStore,
    }
  }

  private check(n: NewJob): JobCheck {
    this.refuse(n)
    this.mayBe(n)
    for (const field of ['a', 'b'] as const) {
      const connection = this.connection(n[field].connection)
      try {
        if (connection) this.world.reach(connection)
      } catch (err) {
        if (err instanceof Failure) throw new Failure(err.payload.code, err.payload.message, { ...err.payload.details, field })
        throw err
      }
    }
    const [a, b, names] = [this.factsOf(n.a), this.factsOf(n.b), this.names(n)]
    const warnings: string[] = []
    if (!b.writes) warnings.push(`${names.b} cannot be written, so it gets nothing.`)
    for (const other of this.jobs) {
      if (other.name === '' || other.name.toLowerCase() === n.name.toLowerCase()) continue
      const isMet = (one: Location, two: Location) => one.connection === two.connection && (isWithin(one.path, two.path) || isWithin(two.path, one.path))
      if (isMet(n.b, other.b)) warnings.push(`“${other.name}” changes the same folder in ${names.b}. Each of the two jobs can undo what the other has done.`)
      else if (isMet(n.a, other.b) && isMet(n.b, other.a)) warnings.push(`“${other.name}” copies from ${names.b} to ${names.a}. Each of the two jobs can undo what the other has done.`)
    }
    if (n.mode === 'mirror' && !a.proves) warnings.push(`${names.a} does not say what is gone, so this job never deletes anything in ${names.b}.`)
    for (const [facts, name] of [[a, names.a], [b, names.b]] as const) {
      if (facts.sees === 'size') warnings.push(`A change that keeps the size of a file cannot be seen on ${name}.`)
    }
    if (!b.erases && b.replaces) warnings.push(`Old versions in ${names.b} can only be deleted with another program, so they become more and more.`)
    return { a, b, warnings: [...warnings, 'Rights, owners and links are not copied.'] }
  }

  private isFree(name: string, except?: Job): void {
    if (this.jobs.some((job) => job !== except && job.name.toLowerCase() === name.toLowerCase())) {
      throw new Failure('exists', `there is already a job with the name “${name}”`, { field: 'name' })
    }
  }

  add(n: NewJob): Job {
    this.refuse(n)
    this.mayBe(n)
    if (!this.factsOf(n.b).writes) throw new Failure('cannot_write', `nothing can be written in “${this.names(n).b}”`, { field: 'b' })
    if (n.name !== '') this.isFree(n.name)
    const isSamePlace = (one: Location, other: Location) => one.connection === other.connection && one.path === other.path
    const old = n.name === '' ? this.jobs.find((job) => job.name === '' && isSamePlace(job.a, n.a) && isSamePlace(job.b, n.b)) : undefined
    if (old) return this.giveOptions(old, n)
    const job = newJob(`j_${String(++this.count).padStart(12, '0')}`, n, this.now())
    this.jobs.push(job)
    this.memory.set(job.id, new Map())
    return this.tell(job)
  }

  private giveOptions(job: Job, now: NewJob): Job {
    const open = this.runsOf(job.id).find(({ stage }) => stage !== 'ended')
    if (open && open.stage !== 'ready') throw this.atWork(open, job)
    const isMore = job.mode !== now.mode || (now.with_system_files && !job.with_system_files) || job.leave_out.some((line) => !now.leave_out.includes(line)) || (job.may_delete ?? 0) < (now.may_delete ?? 0) || (job.may_delete === null) !== (now.may_delete === null)
    Object.assign(job, now, { seen: job.seen && !isMore })
    return this.tell(job)
  }

  private change(id: string, change: JobChange): Job {
    const job = this.job(id)
    const { a, b, name, mode, leave_out, with_system_files, keep_both, may_delete, schedule, keep } = job
    const now: NewJob = { a, b, name, mode, leave_out, with_system_files, keep_both, may_delete, schedule, keep, ...change }
    this.refuse(now)
    if (now.name === '' && job.name !== '') throw new Failure('bad_request', 'a job needs a name', { field: 'name' })
    if (now.name !== '') this.isFree(now.name, job)
    return this.giveOptions(job, now)
  }

  private remove(id: string): void {
    const job = this.job(id)
    const open = this.runsOf(id).find(({ stage }) => stage !== 'ended')
    if (open && open.stage !== 'ready') throw this.atWork(open, job)
    this.jobs.splice(this.jobs.indexOf(job), 1)
    this.memory.delete(id)
    this.held.delete(id)
    this.world.emit('job_removed', { id })
  }

  private atWork({ shown }: FakeRun, job: Job): Failure {
    const text = shown.unanswered !== null ? 'is ending, and waits for a server that has not answered yet. Try again when it has ended, or end it without waiting if that server never comes back.'
      : shown.state === 'paused' ? 'was paused in the middle of its work. Go on with that, or cancel it.' : 'is at work. Wait for the end of that, or cancel it.'
    return new Failure('in_use', `“${this.called(job)}” ${text}`, { run: shown.id })
  }

  private ask(id: string, { paths }: AskAgain): Job {
    if (paths?.length === 0) throw new Failure('bad_request', 'name at least one path, or leave paths out for all of them', { field: 'paths' })
    const job = this.job(id)
    const lines = this.memory.get(id) ?? new Map<string, Line>()
    for (const [path, line] of lines) if (line.isLeft && (paths?.includes(path) ?? true)) lines.delete(path)
    return this.tell(job)
  }

  compare(id: string, isUnseen = false): Run {
    const job = this.job(id)
    this.mayBe(job)
    const open = this.runsOf(id).find(({ stage }) => stage !== 'ended')
    if (open && open.stage !== 'ready') throw this.atWork(open, job)
    if (open) this.end(open, 'cancelled')
    const run = newRun(`r_${String(++this.count).padStart(12, '0')}`, job, isUnseen ? 'script' : 'person', this.now())
    this.runs.push(run)
    return this.tellRun(run)
  }

  private pageOfRuns(job: string | null, cursor: string | null): Runs {
    if (job === '') throw new Failure('bad_request', 'the id of the job is empty; leave it out for the runs of all jobs', { field: 'job' })
    if (job !== null) this.job(job)
    const all = this.runs.filter(({ shown }) => (job === null ? this.jobs.some(({ id }) => id === shown.job) : shown.job === job)).toReversed()
    const from = cursor === null ? 0 : all.findIndex(({ shown }) => shown.id === cursor) + 1
    const page = all.slice(from, from + runsPage)
    const answer = { runs: page.map((run) => this.show(run)), next: from + runsPage < all.length ? (page.at(-1)?.shown.id ?? null) : null, older_gone: this.olderGone }
    return answer
  }

  private entries(id: string, query: URLSearchParams): RunEntries {
    const run = this.run(id)
    const known: [name: string, all: readonly string[]][] = [['group', groups], ['to', ['a', 'b']], ['state', states]]
    for (const [name, all] of known) {
      const value = query.get(name)
      if (value !== null && !all.includes(value)) throw new Failure('bad_request', `there is no ${name} "${value}"`, { field: name })
    }
    const [group, to, folder, state] = ['group', 'to', 'folder', 'state'].map((name) => query.get(name))
    const cursor = query.get('cursor')
    if (cursor !== null && !/^[1-9]\d*$/.test(cursor)) throw new Failure('bad_request', 'this cursor is not from an earlier page', { field: 'cursor' })
    const rows: Rows = run.many ?? run.rows.map(({ shown }) => shown).filter(({ group: own }) => own !== '' || run.stage === 'looking')
    const found: RunEntry[] = []
    let n = Number(cursor ?? 0)
    for (; n < rows.length && found.length < entriesPage; n++) {
      const row = rows.at(n)
      if (!row) break
      const shown = run.stage === 'ended' && ['open', 'given'].includes(row.state) ? { ...row, state: 'left' as const } : row
      const isIn = !folder || shown.path.startsWith(`${folder}/`)
      if ((!group || shown.group === group) && (!to || shown.to === to) && isIn && (!state || shown.state === state)) found.push(run.stage === 'looking' ? { ...shown, group: '', step: '', to: '', choices: [], choice: 'nothing' } : shown)
    }
    return { entries: found, next: n < rows.length ? String(n) : null }
  }

  private choose(id: string, asked: Choose): Run {
    const { ids, group, to, folder, choice } = asked
    if ((ids === undefined) === !group) throw new Failure('bad_request', 'send either ids or group')
    if (ids?.length === 0) throw new Failure('bad_request', 'name at least one entry of the plan', { field: 'ids' })
    if (ids && (to || folder)) throw new Failure('bad_request', 'to and folder go only with group')
    if (group && !groups.includes(group)) throw new Failure('bad_request', `there is no group "${group}"`, { field: 'group' })
    if (!choices.includes(choice)) throw new Failure('bad_request', `there is no choice "${choice}"`, { field: 'choice' })
    if (choice === 'newer') throw new Failure('bad_request', 'the newer one of each can only be used if changes go in both directions, and that is not possible yet', { field: 'choice' })
    const run = this.run(id)
    const job = this.job(run.shown.job)
    if (run.stage === 'ended') throw new Failure('changed', 'this comparison has ended; compare again')
    if (run.stage === 'looking') throw new Failure('changed', 'the comparison has not ended yet, so there is no plan to begin or to change')
    if (run.stage === 'working') throw this.atWork(run, job)
    if (run.many) run.many.choose(asked)
    else this.chooseRows(run, job, asked)
    run.choices++
    if (choice === 'read') Object.assign(run, { stage: 'reading' })
    if (!run.rows.some(({ shown }) => shown.choice === 'read') && run.stage === 'reading') run.stage = 'ready'
    this.counts(run, job)
    return this.tellRun(run)
  }

  private chooseRows(run: FakeRun, job: Job, { ids, group, to, folder, choice }: Choose): void {
    const takes = ({ shown }: Row) => shown.state === 'open' && shown.choices.includes(choice)
    const chosen = ids
      ? ids.map((id) => {
          const row = run.rows.find(({ shown }) => shown.id === id)
          if (!row) throw new Failure('bad_request', `this plan has no entry "${id}"`, { field: 'ids' })
          if (!takes(row)) throw new Failure('bad_request', `"${row.shown.path}" cannot be answered with "${choice}"`, { field: 'choice' })
          return row
        })
      : run.rows.filter((row) => takes(row) && row.shown.group === group && (!to || row.shown.to === to) && (!folder || row.shown.path.startsWith(`${folder}/`)))
    if (chosen.length === 0) throw new Failure('bad_request', `nothing of this can be answered with "${choice}"`, { field: 'choice' })
    if (choice === 'never') {
      if (chosen.length > mostNever) throw new Failure('bad_request', `at most ${mostNever} files and folders can be left out for good at the same time; leave out the folder with them, or write a pattern into the rules of the job`, { field: 'choice' })
      const lines = chosen.map(({ shown }) => patternOf(shown.path))
      job.leave_out = [...new Set([...job.leave_out, ...lines.filter((line) => !lines.some((other) => line.startsWith(`${other}/`)))])]
    } else {
      const lines = new Set(chosen.filter(({ shown }) => shown.choice === 'never').map(({ shown }) => patternOf(shown.path)))
      job.leave_out = job.leave_out.filter((line) => !lines.has(line))
      const around = choice === 'leave' || choice === 'nothing' ? undefined : run.rows.find(({ shown }) => shown.kind === 'folder' && shown.choice === 'never' && !chosen.some((row) => row.shown === shown) && chosen.some((row) => row.shown.path.startsWith(`${shown.path}/`)))
      if (around) throw new Failure('bad_request', `the folder “${nameOf(around.shown.path)}” is left out for good, so nothing in it can be taken in by itself; take in the folder first`, { field: 'choice' })
    }
    for (const row of chosen) {
      row.shown.choice = choice
      row.leftWith = ''
    }
    // A choice for a folder is one for all that is in it. Whoever takes it back takes back only what was left out with it.
    for (const { shown, b } of chosen) {
      if (shown.kind !== 'folder' && b?.kind !== 'folder') continue
      for (const row of run.rows) {
        if (!row.shown.path.startsWith(`${shown.path}/`)) continue
        if (choice === 'leave' || choice === 'never') {
          if (!row.shown.choices.includes('leave') || ['leave', 'never'].includes(row.shown.choice)) continue
          row.shown.choice = choice === 'never' && row.shown.choices.includes('never') ? 'never' : 'leave'
          row.leftWith = shown.id
        } else if (row.leftWith === shown.id) {
          row.shown.choice = row.shown.choices[0] ?? 'nothing'
          row.leftWith = ''
        }
      }
    }
    settle(run.rows, run.found.holds)
  }

  /** The numbers and the brakes of a plan. */
  private counts(run: FakeRun, job: Job): void {
    if (run.many) return
    const { shown } = run
    shown.groups = countGroups(run.rows)
    const isLine = ({ shown: { step, group, kind } }: Row) => step === 'copy' && (kind !== 'folder' || group === 'kind')
    shown.bytes = { total: run.rows.reduce((sum, row) => sum + (isLine(row) ? row.shown.bytes : 0), 0), done: 0 }
    shown.steps = { total: run.rows.filter(isGoing).length, done: 0, failed: 0 }
    shown.room_a = this.room.get(job.a.connection) ?? null
    shown.room_b = this.room.get(job.b.connection) ?? null
    const others = (this.elsewhere.get(job.id) ?? []).map((where): Brake => {
      const brake: Brake = { kind: 'other_side', ...where, files: 0, of: 0, held: false }
      return { ...brake, files: run.rows.filter((row) => isHeld(row, brake)).length }
    })
    const a = this.tree(job.a)
    shown.brakes = [...others, ...brakesOf(run.rows, run.found, { a, asked: run.asked, lines: this.memory.get(job.id) ?? new Map<string, Line>() }, shown.room_b, this.held.get(job.id) ?? [])]
    if (shown.by !== 'person') this.holdBack(run)
  }

  /** Counts the files that a brake holds as not done. The rows keep their step, and the totals stay as they are. */
  private holdBack(run: FakeRun): void {
    const held = run.shown.brakes.filter(({ kind }) => run.answers.get(kind) !== 'accept')
    run.held = new Set(run.rows.filter((row) => held.some((brake) => isHeld(row, brake))))
    for (const { shown } of run.held) {
      const sum = run.shown.groups.find(({ group, to }) => group === shown.group && to === shown.to)
      if (sum && (shown.kind !== 'folder' || shown.group === 'kind')) sum.undone++
    }
  }

  /** Begins a plan as somebody does who accepts everything in it. */
  startNow(id: string): Run {
    const { shown, choices: chosen } = this.run(id)
    return this.start(id, { seen: `${id}.${chosen}`, accept: [...new Set(shown.brakes.map(({ kind }) => kind))] })
  }

  private start(id: string, { seen, accept = [], hold = [] }: StartRun): Run {
    if (!seen) throw new Failure('bad_request', 'seen is missing; it comes with the plan that the user has seen', { field: 'seen' })
    for (const [field, kinds] of [['accept', accept], ['hold', hold]] as const) {
      for (const kind of kinds) {
        if (!brakes.includes(kind)) throw new Failure('bad_request', `there is no brake "${kind}"`, { field })
        if (field === 'hold' && accept.includes(kind)) throw new Failure('bad_request', `"${kind}" is accepted and held at the same time`, { field })
      }
    }
    const run = this.run(id)
    const job = this.job(run.shown.job)
    if (run.stage === 'ended') throw new Failure('changed', 'this comparison has ended; compare again')
    if (run.stage === 'looking' || run.stage === 'reading') throw new Failure('changed', 'the comparison has not ended yet, so there is no plan to begin or to change')
    if (run.stage === 'working') throw this.atWork(run, job)
    if (seen !== `${id}.${run.choices}`) throw new Failure('changed', 'the plan is not the one that was shown any more; look at it once more')
    const kinds = run.shown.brakes.map(({ kind }) => kind)
    for (const [field, some] of [['accept', accept], ['hold', hold]] as const) {
      const other = some.find((kind) => !kinds.includes(kind))
      if (other) throw new Failure('bad_request', `nothing in this plan waits for the answer to "${other}"`, { field })
    }
    const isForAll = ({ kind, held }: Brake) => kind === 'no_room' || kind === 'other_side' || (kind === 'empty' && !held)
    const all = run.shown.brakes.find((brake) => hold.includes(brake.kind) && isForAll(brake))
    if (all) throw new Failure('bad_request', `"${all.kind}" is about the whole run here, so it can only be accepted`, { field: 'hold' })
    const open = run.shown.brakes.filter(({ kind }) => !accept.includes(kind) && !hold.includes(kind))
    if (open.length > 0) throw new Failure('needs_answer', 'something in this plan looks like an accident, and nobody has said yet what to do about it', { brakes: open })
    for (const kind of accept) run.answers.set(kind, 'accept')
    for (const kind of hold) run.answers.set(kind, 'hold')
    if (accept.includes('other_side')) this.elsewhere.delete(job.id)
    this.held.set(job.id, run.shown.brakes.filter(({ kind }) => hold.includes(kind)))
    this.holdBack(run)
    job.seen ||= run.shown.by === 'person'
    run.stage = 'working'
    run.shown.state = 'working'
    return this.tellRun(run)
  }

  private control(id: string, action: string): Run {
    const run = this.run(id)
    const { shown } = run
    if (action === 'pause' && !['ready', 'ended'].includes(run.stage) && shown.state !== 'paused') {
      Object.assign(shown, { state: 'paused', reason: null, waits_since: this.now().toISOString() })
      run.parts = []
    } else if (action === 'resume' && shown.state === 'paused') {
      Object.assign(shown, { state: run.stage === 'working' ? 'working' : 'looking', waits_since: null })
    } else if (action === 'cancel' && run.stage !== 'ended') {
      if (run.stage === 'working' && shown.reason !== null && run.parts.length > 0) this.waitsForAnswers(run)
      else this.end(run, 'cancelled')
    }
    return this.tellRun(run)
  }

  /** What was asked of a server that is away now can still happen there, so the run does not end yet. */
  private waitsForAnswers(run: FakeRun): void {
    if (run.shown.unanswered !== null) return
    const step = run.parts[0]?.operation
    run.unheard = run.rows.filter((row) => row.shown.state === 'open' && row.shown.step === step && !run.held.has(row)).slice(0, atOnce)
    const count = (is: (row: Row) => boolean) => run.unheard.filter(is).length
    const { b } = this.job(run.shown.job)
    run.parts = run.parts.map((part) => ({ ...part, state: 'cancelled' }))
    Object.assign(run.shown, {
      reason: payload('in_use', 'Nobody knows yet whether the last things that the server was asked for have happened.'),
      unanswered: {
        servers: [this.connection(b.connection)?.label ?? ''],
        renames: count(({ shown }) => shown.step === 'move'),
        deletions: count(({ shown }) => shown.step === 'delete'),
        replacements: count(({ shown, b: old }) => shown.step === 'copy' && old !== null),
        copies: count(({ shown, b: old }) => shown.step === 'copy' && old === null),
      },
    })
  }

  /** Ends such a run without an answer. Nobody knows what has become of the last things. */
  private giveUp(run: FakeRun): Run {
    if (run.stage === 'ended') return this.show(run)
    if (run.shown.unanswered === null) throw new Failure('changed', 'this run was not cancelled, so it waits for its work and not only for an answer; cancel it first')
    const { b } = this.job(run.shown.job)
    for (const { shown } of run.unheard) {
      Object.assign(shown, { state: 'failed', error: payload('remote_error', `nobody knows whether this has happened; look for “${shown.path}” in “${join(b.path, shown.path)}” and in the trash there: the run was ended without waiting for an answer of the server`) })
      run.shown.steps.failed++
    }
    this.end(run, 'cancelled')
    return this.tellRun(run)
  }

  private tree({ connection, path }: Location): FakeFolder {
    const root = this.connection(connection)?.tree
    const node = root && find(root, path)
    if (!node) throw new Failure('path_not_found', `there is no "${path}"`)
    if (node.kind !== 'folder') throw new Failure('not_a_folder', `"${path}" is not a folder`)
    return node
  }

  /** Lets all runs go on for some seconds. */
  step(seconds = 1): void {
    for (const run of this.runs) {
      if (['ready', 'ended'].includes(run.stage) || run.shown.state === 'paused' || run.many) continue
      const job = this.jobs.find(({ id }) => id === run.shown.job)
      if (!job) continue
      try {
        for (const { connection: id } of [job.a, job.b]) {
          const connection = this.connection(id)
          if (connection) this.world.reach(connection)
        }
        if (run.shown.unanswered !== null) {
          this.end(run, 'cancelled')
          this.tellRun(run)
          continue
        }
        Object.assign(run.shown, { reason: null, waits_since: null })
        if (run.stage === 'looking') this.looks(run, job, seconds)
        else if (run.stage === 'reading') this.reads(run, job)
        else this.works(run, job)
      } catch (err) {
        if (!(err instanceof Failure)) throw err
        const { code } = err.payload
        if (['path_not_found', 'not_a_folder', 'bad_request', 'not_found'].includes(code)) this.end(run, 'stopped', err.payload)
        else if (run.shown.unanswered === null) {
          run.shown.waits_since ??= this.now().toISOString()
          run.shown.reason = err.payload
          run.parts = run.parts.map((part) => ({ ...part, state: 'waiting', reason: err.payload }))
        }
      }
      this.tellRun(run)
    }
  }

  /** Lets one run go on until it waits for somebody or has ended. */
  finish(id: string): Run {
    const run = this.run(id)
    for (let n = 0; n < 5_000 && !['ready', 'ended'].includes(run.stage) && run.shown.reason === null && run.shown.state !== 'paused'; n++) this.step(60)
    return this.show(run)
  }

  private looks(run: FakeRun, job: Job, seconds: number): void {
    const { shown, found, asked } = run
    const names = this.names(job)
    const lines = this.memory.get(job.id) ?? new Map<string, Line>()
    const keepsTimes = [job.a, job.b].every((side) => this.factsOf(side).keeps_times)
    const sides = { a: this.tree(job.a), b: this.tree(job.b), asked, lines, keepsTimes, proves: this.factsOf(job.a).proves, names }
    run.walker ??= look(sides, found, { a: job.a.path, b: job.b.path })
    for (let n = 0; n < this.pace.folders; n++) {
      if (run.busy > 0) {
        run.busy -= seconds
        const { look: progress } = shown
        progress.now_since ??= this.now().toISOString()
        progress.now_names += Math.round(3_000 * seconds)
        if (run.busy > 0) break
      }
      const next = run.walker.next()
      const isEnd = next.done === true
      const known = isEnd ? shown.look.folders_known : next.value.known
      Object.assign(shown.look, {
        folders: isEnd ? known : shown.look.folders + (n > 0 || shown.look.folders > 0 ? 1 : 0),
        folders_known: known,
        files_a: found.files.a,
        files_b: found.files.b,
        newest_a: found.newest.a,
        newest_b: found.newest.b,
        equal: found.equal,
        ...(isEnd || next.value.slow === 0 ? { now: '', now_names: 0, now_since: null } : { now: next.value.folder }),
      })
      if (isEnd) {
        this.plans(run, job, sides)
        return
      }
      run.busy = next.value.slow
    }
  }

  private plans(run: FakeRun, job: Job, { a, b, names }: { a: FakeFolder; b: FakeFolder; names: { a: string; b: string } }): void {
    const { shown, found, asked } = run
    // What is the same is a fact, also if nobody begins the run.
    const memory = this.memory.get(job.id)
    for (const [path, line] of found.same) memory?.set(path, line)
    found.rows = findRenames(found)
    run.rows = found.rows.toSorted((one, other) => compareFolders(parentOf(one.shown.path), parentOf(other.shown.path)) || compareFolders(nameOf(one.shown.path), nameOf(other.shown.path)))
    if (shown.by !== 'person') for (const row of run.rows) if (row.asks) row.own.choices = []
    settle(run.rows, found.holds)
    const both = [...a.children.keys()].some((name) => b.children.has(name))
    for (const [here, name, other] of [[a, names.a, job.b.path], [b, names.b, job.a.path]] as const) {
      const wanted = nameOf(other)
      if (!both && here.children.get(wanted)?.kind === 'folder') shown.notes.push(`“${name}” has a folder “${wanted}”. Did you mean that one?`)
    }
    for (const [folder, side] of [[a, names.a], [b, names.b]] as const) for (const warning of folder.trouble.warnings ?? []) shown.notes.push(`“/”: its list in ${side} is not complete: ${warning}`)
    if ([a, b].some(({ trouble }) => trouble.warnings !== undefined)) found.unread.push('') // no row says it, and it needs somebody
    run.shown.look.unread = found.unread.length
    run.stage = 'ready'
    shown.state = 'ready'
    this.counts(run, job)
    // Nothing to do is an end, and so is a run without a person.
    if (run.rows.length === 0) this.end(run)
    else if (shown.by !== 'person') {
      if (shown.brakes.some(({ kind, held }) => kind === 'no_room' || kind === 'other_side' || (kind === 'empty' && !held))) this.end(run, 'stopped')
      else Object.assign(run, { stage: 'working', shown: { ...shown, state: 'working' } })
    } else if (asked.mode === 'copy' && run.rows.every(({ shown: { choices: some } }) => some.length === 0)) this.end(run)
  }

  /** Compares the content of files that somebody has asked about. */
  private reads(run: FakeRun, job: Job): void {
    run.shown.state = 'looking'
    const some = run.rows.filter(({ shown }) => shown.choice === 'read').slice(0, 4)
    for (const row of some) {
      const { shown } = row
      if (this.isSameContent(shown.path)) {
        this.memory.get(job.id)?.set(shown.path, { a: printOf(row.a), b: printOf(row.b) })
        run.rows = run.rows.filter((each) => each !== row)
        run.shown.look.equal++
        continue
      }
      const d = decide(row.line ? 'changed' : 'new', row.line ? 'changed' : 'new', row, run.asked.mode === 'mirror', 'differs')
      row.own = { group: d.group, choices: d.choices.filter((each) => each !== 'read') }
      Object.assign(shown, row.own, { choice: d.choices[0] ?? 'nothing' })
    }
    settle(run.rows, run.found.holds)
    if (!run.rows.some(({ shown }) => shown.choice === 'read')) {
      run.stage = 'ready'
      run.shown.state = 'ready'
      run.choices++
    }
    this.counts(run, job)
    if (run.rows.length === 0) this.end(run)
  }

  /** Does what the plan says, in the order of the engine: folders, renames, copies, deletions. */
  private works(run: FakeRun, job: Job): void {
    const turn = ({ shown: { step, kind, group } }: Row) => (step === 'delete' ? 3 : step === 'move' ? 1 : kind === 'folder' && group !== 'kind' ? 0 : 2)
    const open = run.rows.filter((row) => row.shown.state === 'open' && isGoing(row) && !run.held.has(row)).toSorted((x, y) => turn(x) - turn(y))
    const [first] = open
    if (!first) {
      this.end(run)
      return
    }
    const now = open.filter((row) => turn(row) === turn(first))
    this.parts(run, job, now)
    let { things, bytes } = this.pace
    for (const row of now) {
      if (things-- <= 0 || bytes <= 0) break
      bytes -= row.shown.bytes
      this.does(run, job, row)
    }
  }

  private does(run: FakeRun, job: Job, row: Row): void {
    const { shown } = row
    const names = this.names(job)
    const [a, b] = [this.connection(job.a.connection), this.connection(job.b.connection)]
    if (!a || !b) return
    const at = (side: 'a' | 'b', path: string) => (job[side].path === '' ? path : join(job[side].path, path))
    const [pathA, pathB] = [at('a', shown.path), at('b', shown.path)]
    const [nowA, nowB] = [find(a.tree, pathA), find(b.tree, at('b', shown.step === 'move' ? shown.from : shown.path))]
    const fails = (error: ErrorPayload) => {
      Object.assign(shown, { state: 'failed', error })
      run.shown.steps.failed++
      if (row.whole === '') for (const each of run.rows) if (each.whole === shown.id) Object.assign(each.shown, { state: 'failed', error })
    }
    const isAsBefore = (now: FakeNode | null, then: FakeNode | null) => isSamePrint(printOf(now), printOf(then))
    if (shown.step === 'delete' && nowA !== null) return fails(payload('changed', `“${nameOf(shown.path)}” is in ${names.a} again, so it stays in ${names.b}`))
    if (!isAsBefore(nowB, row.b)) return fails(nowB === null ? payload('changed', `“${nameOf(shown.path)}” is not in ${names.b} any more`) : changedSince(row, names))
    if (shown.step !== 'delete' && !isAsBefore(nowA, row.a)) return fails(payload('changed', `“${nameOf(shown.path)}” was changed in ${names.a} after the comparison`))
    const time = this.now().toISOString()
    const parent = makeFolder(b.tree, parentOf(pathB))
    const toTrash = (node: FakeNode, isReplaced: boolean) => {
      parent.children.delete(nameOf(pathB))
      return this.world.trash.put(job.b.connection, pathB, node, time, isReplaced, run.shown.id)
    }
    if (shown.step === 'delete' && nowB) shown.trash = toTrash(nowB, false)
    if (shown.step === 'move' && nowB) {
      const old = find(b.tree, parentOf(at('b', shown.from)))
      if (old?.kind === 'folder') old.children.delete(nameOf(shown.from))
      parent.children.set(nameOf(pathB), nowB)
    }
    if (shown.step === 'copy' && nowA) {
      if (nowB) shown.trash = toTrash(nowB, shown.group !== 'kind')
      if (nowA.kind === 'folder') makeFolder(b.tree, pathB)
      else parent.children.set(nameOf(pathB), { ...nowA, ...(b.keepsTimes === false && nowA.mtime !== null && { mtime: time }) })
      if (nowA.kind === 'file') run.shown.bytes.done += shown.bytes
    }
    if (b.counts && shown.step === 'delete') dropEmpty(b.tree, parentOf(pathB))
    shown.state = 'done'
    run.shown.steps.done++
    for (const each of run.rows) if (each.whole === shown.id) each.shown.state = 'done'
  }

  /** What is at work now, as a transfer that no other list has. */
  private parts(run: FakeRun, job: Job, rows: readonly Row[]): void {
    const { shown } = run
    const [first] = rows
    if (!first) return
    const step = first.shown.step
    const isCopy = step === 'copy'
    const some = rows.slice(0, 1000)
    const known = run.parts[0]
    const isSame = known?.id === `t_${shown.id}_${step}`
    const total = isSame ? known.files.total : some.length
    const bytes = isCopy ? { total: isSame ? known.bytes.total : some.reduce((sum, row) => sum + row.shown.bytes, 0), done: 0 } : { total: 0, done: 0 }
    if (isCopy) bytes.done = Math.max(0, bytes.total - rows.reduce((sum, row) => sum + row.shown.bytes, 0))
    run.parts = [
      {
        id: `t_${shown.id}_${step}`,
        operation: isCopy ? 'copy' : step === 'move' ? 'move' : 'delete',
        origin: `run:${shown.id}`,
        sources: [], // the run has the names
        target: step === 'delete' ? null : job.b,
        name: '',
        on_conflict: '',
        folders: [job.b],
        in_trash: 0,
        erased: 0,
        state: 'active',
        reason: null,
        scanned: true,
        files: { total, done: Math.max(0, total - rows.length), skipped: 0, failed: 0, replaced: 0, unchanged: 0 },
        bytes,
        originals: null,
        objects: null,
        speed_limit: 0,
        speed: isCopy ? 118_000_000 : 0,
        eta: isCopy ? Math.ceil((bytes.total - bytes.done) / 118_000_000) : null,
        warnings: [],
        notes: [],
        created_at: shown.started_at,
        finished_at: null,
      },
    ]
  }

  /** Ends a run and writes down what both sides have now. Without a result, it has come there by itself. */
  private end(run: FakeRun, result?: RunResult, reason: ErrorPayload | null = null): void {
    const { shown } = run
    const memory = this.memory.get(shown.job)
    const hasWorked = run.stage === 'working'
    for (const { shown: row, a, b } of hasWorked ? run.rows : []) {
      if (row.state === 'done') {
        if (row.step === 'delete') memory?.delete(row.path)
        else memory?.set(row.path, { a: printOf(a), b: this.printAt(run, row.path) })
        if (row.from) memory?.delete(row.from)
      } else if (row.choice === 'same') memory?.set(row.path, { a: printOf(a), b: printOf(b) })
      else if (row.choice === 'leave' && !['new', 'returns', 'moved'].includes(row.group)) memory?.set(row.path, { a: printOf(a), b: printOf(b), isLeft: true })
    }
    const waits = ({ shown: row, whole }: Row) => whole === '' && (row.state === 'failed' || (row.state !== 'done' && row.group !== '' && row.choices.length > 0 && !['leave', 'never', 'same'].includes(row.choice)))
    if (result === undefined) {
      const { mode, look: read, groups: found } = shown
      run.needsYou = run.rows.filter(waits).length + run.found.unread.length
      run.isEmpty = mode === 'copy' && read.files_a === 0 && read.folders > 0 && run.found.unread.length === 0 && (read.files_b > 0 || found.some(({ files }) => files > 0))
    }
    run.stage = 'ended'
    run.parts = []
    Object.assign(shown, { state: 'ended', result: result ?? (run.needsYou > 0 || run.isEmpty ? 'needs_you' : 'done'), reason, waits_since: null, unanswered: null, ended_at: this.now().toISOString() })
  }

  private printAt(run: FakeRun, path: string): Print | null {
    const { b } = this.job(run.shown.job)
    const root = this.connection(b.connection)?.tree
    return root ? printOf(find(root, b.path === '' ? path : join(b.path, path))) : null
  }

  /** Makes a saved job with a plan of so many files that no list can have all of them. */
  addMany(n: number, asked: NewJob): FakeRun {
    const job = newJob(`j_${String(++this.count).padStart(12, '0')}`, asked, this.now())
    this.jobs.push(job)
    this.memory.set(job.id, new Map())
    const run = newRun(`r_${String(++this.count).padStart(12, '0')}`, job, 'person', this.now())
    const [size, perFolder] = [240_000, 500]
    const changed = new Map<number, RunChoice>()
    const many: FakeRun['many'] = {
      length: n,
      at: (at) => {
        const path = `${String(Math.floor(at / perFolder)).padStart(6, '0')}/file ${String(at % perFolder).padStart(3, '0')}.raw`
        const choice = changed.get(at) ?? 'do'
        const side: RunEntry['a'] = { path, kind: 'file', size, mtime: job.created_at }
        const what = { kind: 'file', group: 'new', to: 'b', from: '', a: side, b: null, files: 0, bytes: size, along: 0, state: 'open', error: null, trash: '' } as const
        return { id: `e_${at + 1}`, path, ...what, step: choice === 'do' ? 'copy' : 'none', choices: ['do', 'leave', 'never'], choice }
      },
      choose: ({ ids, folder, choice }) => {
        const all = ids ? ids.map((id) => Number(id.slice(2)) - 1) : Array.from({ length: folder ? perFolder : n }, (_, at) => (folder ? Number(folder) * perFolder + at : at))
        for (const at of all) if (choice === 'do') changed.delete(at)
        else changed.set(at, choice)
        const undone = changed.size
        Object.assign(run.shown, { groups: [{ group: 'new', to: 'b', files: n, bytes: n * size, undone }], bytes: { total: (n - undone) * size, done: 0 }, steps: { total: n - undone, done: 0, failed: 0 } })
      },
    }
    many.choose({ ids: [], choice: 'do' })
    Object.assign(run, { many, stage: 'ready' })
    Object.assign(run.shown, { state: 'ready', look: { ...run.shown.look, folders: Math.ceil(n / perFolder), folders_known: Math.ceil(n / perFolder), files_a: n, newest_a: job.created_at } })
    this.runs.push(run)
    this.tellRun(run)
    return run
  }
}

const printOf = (node: FakeNode | null): Print | null =>
  node?.kind === 'file' ? { kind: 'file', size: node.size, mtime: node.mtime } : node?.kind === 'folder' ? { kind: 'folder', size: null, mtime: null } : null

const compareFolders = (one: string, other: string) => (one.toLowerCase() < other.toLowerCase() ? -1 : one.toLowerCase() > other.toLowerCase() ? 1 : 0)

/** What a request leaves out has the value that the engine takes for it. */
function asNew(body: object): NewJob {
  const nowhere = { connection: '', path: '' }
  return { name: '', a: nowhere, b: nowhere, ...inOneDirection, leave_out: [], with_system_files: false, may_delete: null, ...body }
}
