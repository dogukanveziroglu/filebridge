import type { Fetch } from '../engine/client'
import { givesNoFiles } from '../engine/errors'
import { dependentsOf, isAnother, isOnlyAWay, wayTo } from '../engine/jump'
import { encryptedAround, isBuilt } from '../engine/lens'
import { askingTypes, canSignInAgain, refusesClient, usesBrowser } from '../engine/signin'
import type {
  AllTrash,
  AtSignIn,
  Challenge,
  Check,
  Code,
  Connection,
  ConnectionChange,
  ConnectionCopy,
  Created,
  Details,
  DraftAddress,
  DraftAnswer,
  DropFolder,
  Engine,
  Entry,
  EraseTrash,
  ErrorPayload,
  Shown,
  Field,
  ForgetTrash,
  ForgottenTrash,
  Hop,
  ImportChoice,
  ImportEntry,
  Listing,
  Location,
  NewConnection,
  NewCopy,
  NewDraft,
  NewDrop,
  NewExport,
  NewFile,
  NewFolder,
  NewImport,
  NewLink,
  NewLook,
  NewTransfer,
  NewVolume,
  NewWalk,
  Provider,
  Reference,
  RetryChange,
  SaveVersion,
  SendDrop,
  Session,
  SignInAnswer,
  Size,
  NewNotices,
  NewPause,
  Notices,
  PageInFront,
  Pause,
  UnsentRoom,
  Speed,
  SpeedLimits,
  Transfer,
  Unlock,
  TrashFilter,
  VolumeChange,
} from '../engine/types'
import type { HeldSession } from '../engine/session'
import { fromHex, toHex } from '../lib/hex'
import { addressOf, readAddress } from './addresses'
import { FakeChanges } from './changes'
import { FakeContents } from './contents'
import { cleanLabel, tidy } from './details'
import { FakeDrafts } from './drafts'
import { FakeDrops } from './drops'
import { FakeEdits } from './edits'
import { Failure, payload } from './fail'
import { exportOf } from './exports'
import { FakeImports } from './imports'
import { FakeJobs } from './jobs'
import { forms, providers } from './providers'
import { FakeLenses } from './lenses'
import { FakeLinks } from './links'
import { checkName, join, makeFolder, nameOf, parentOf } from './moves'
import { noFolder, sizeOf, wayOf } from './objects'
import { FakeTransfers } from './transfers'
import { SignIns } from './signins'
import { FakeTrash } from './trash'
import { type FakeNode, file, find, folder } from './tree'
import { FakeVersions } from './versions'
import { FakeVolumes } from './volumes'
import { FakeWalks } from './walks'
import { mayBePublic, type Plan, planOf } from './where'
import { connections, type FakeConnection, noDetails } from './world'

const pageSize = 5_000

/** What can stand behind the question mark. Everything else is refused, as in the engine. */
const queries: Record<string, readonly string[]> = {
  'GET /connections/*/files': ['path', 'cursor'],
  'GET /connections/*/size': ['path', 'kind', 'for'],
  'GET /connections/*/links': ['path', 'kind'],
  'GET /links': ['connection', 'path'],
  'GET /connections/*/versions': ['path'],
  'GET /connections/*/preview': ['path', 'size', 'mtime', 'version'],
  'GET /connections/*/info': ['path', 'kind'],
  'GET /connections/*/checksum': ['path', 'size', 'mtime'],
  'DELETE /connections/*': ['force'],
  'GET /transfers/*/items': ['state', 'cursor'],
  'DELETE /changes/*': ['version'],
  'DELETE /edits/*': ['connection', 'keep'],
  'GET /walks/*': ['cursor'],
  'PUT /drops/*/content': ['n', 'path', 'from', 'size', 'mtime'],
  'GET /trash': ['connection', 'before', 'replaced', 'transfer', 'run', 'cursor'],
  'GET /transfers': ['run'],
  'GET /runs': ['job', 'cursor'],
  'GET /runs/*/entries': ['group', 'to', 'folder', 'state', 'cursor'],
}

interface Request {
  method: string
  path: string[]
  query: URLSearchParams
  body: unknown
  /** How long a body is that is no JSON, or null. */
  length: number | null
  signal: AbortSignal | null
}

/**
 * An engine in the browser, for work on the screens and for tests. It answers like the routes
 * in docs/design/engine.md and is as strict as they are, but everything in it is made up.
 *
 * `fetch` takes the place of window.fetch. In "npm run dev -- --mode fake", the browser
 * console has it as `fake`.
 */
export class FakeEngine {
  /** Milliseconds that every answer takes. */
  delay = 0
  /** How many files of an object store are counted before something is deleted or moved. The rest takes too long. */
  mostCounted = 1_000_000
  /** While true, nothing answers and the event streams break. */
  #offline = false
  readonly info: Engine = {
    api: 1,
    engine_version: '0.1.0-fake',
    rclone_version: 'v1.76.1',
    pid: 4242,
    started_at: new Date().toISOString(),
    store: 'ready',
    warnings: [
      'The key that protects your connections is in a plain file. Anyone who can read that file can read your passwords.',
    ],
    volumes: { problem: null, folder: '/home/user/filebridge', only_read: '', closes_files: false, makes_folders: false, drives: null },
  }
  readonly connections: FakeConnection[] = connections()
  /** A vault being created in another window cannot be removed, even with force. */
  readonly makingVaults = new Set<string>()
  readonly lenses = new FakeLenses({ connections: this.connections, reach: (connection) => this.reach(connection) })
  private readonly disk = {
    open: (place: Location) => this.open(place),
    connection: (id: string) => this.connection(id),
    emit: (event: string, data: object) => this.emit(event, data),
  }
  readonly trash = new FakeTrash(this.disk)
  readonly transfers = new FakeTransfers(this.disk, this.trash)
  readonly drafts = new FakeDrafts({
    check: (body) => {
      if (form(body.type ?? '').builds_on) throw new Failure('bad_request', 'a connection that is built on others needs no draft', { field: 'type' })
      this.checkNew(body)
    },
    save: (body, extra) => this.saveTyped({ ...body, options: { ...body.options, ...extra } }).id,
    refuses: ({ connection: id, options = {} }) => {
      if (options['client_id'] === 'wrong') return payload('remote_auth_failed', 'there is no such client', { field: 'client_id' })
      const fails = id === undefined ? undefined : this.connection(id).fails
      return fails && refusesClient({ code: fails[0], details: fails[2] }) && !hasClient(options) ? payload(...fails) : undefined
    },
    renew: (body) => {
      const connection = this.connection(body.connection ?? '')
      this.takeNew(connection, this.plan(connection, body))
      if (usesBrowser(connection.type) && canSignInAgain(connection)) connection.options['token'] = { set: true }
    },
    saved: (body) => {
      const connection = this.connection(body.connection ?? '')
      const { options } = this.plan(connection, body)
      const old = Object.entries(connection.options).map(([name, { value, set }]) => [name, value ?? (set ? 'secret' : '')] as const)
      return { type: connection.type, label: connection.label, options: { ...Object.fromEntries(old), ...options } }
    },
  })
  readonly imports = new FakeImports({
    connections: () => this.connections,
    add: (entry, label, trusted, buildsOn) => this.addImported(entry, label, trusted, buildsOn),
  })
  readonly signIns = new SignIns(() => {
    this.volumes.tell()
    this.changes.tell()
  })
  lastShown: Shown = { left: null, right: null, active: 'left' }
  atSignIn: AtSignIn = { on: false, file: '', notes: [] }
  notices: Notices = { show: 'all', names: false, problem: '' }
  /** What pages have said about themselves. */
  readonly inFront: PageInFront[] = []
  pause: Pause = { paused: false, since: null, until: null }
  room: UnsentRoom = { used: 0, most: 10_000_000_000, is_low: false }
  speed: Speed = { up: 0, down: 0, times: [], off: false, until: null, now: { up: 0, down: 0 }, changes: null }
  readonly volumes = new FakeVolumes({
    connections: this.connections,
    support: this.info.volumes,
    serversOf: (connection) => this.lenses.serversOf(connection),
    checkVault: (at) => this.lenses.checkVault(at),
    reach: (connection) => this.reach(connection),
    emit: (event, data) => this.emit(event, data),
  })
  readonly changes = new FakeChanges({
    connections: this.connections,
    reach: (connection) => this.reach(connection),
    emit: (event, data) => this.emit(event, data),
  })
  readonly edits = new FakeEdits({
    connections: this.connections,
    checkVault: (at) => this.lenses.checkVault(at),
    reach: (connection) => this.reach(connection),
    emit: (event, data) => this.emit(event, data),
  })
  readonly links = new FakeLinks((id) => this.connection(id))
  readonly drops = new FakeDrops({
    tree: this.connection('local').tree,
    create: (request, origin) => this.transfer(request, origin),
    transfers: () => this.transfers.list(),
  })
  readonly jobs = new FakeJobs({
    connections: this.connections,
    reach: (connection) => this.reach(connection),
    emit: (event, data) => this.emit(event, data),
    trash: this.trash,
    exposes: (place) => encryptedAround(place, this.connections) !== undefined,
  })
  readonly walks = new FakeWalks({ connection: (id) => this.connection(id), reach: (connection) => this.reach(connection) })
  readonly versions = new FakeVersions(this.disk, this.trash)
  readonly contents = new FakeContents(this.disk, this.versions)
  private readonly tickets = new Map<string, string | null>()
  private readonly sessions = new Map<string, Required<HeldSession>>() // by the token
  private readonly challenges = new Map<string, { challenge: Challenge; connection: FakeConnection }>()
  private readonly streams = new Set<ReadableStreamDefaultController<Uint8Array>>()
  private count = 0
  private places = 1

  get offline(): boolean {
    return this.#offline
  }

  set offline(offline: boolean) {
    this.#offline = offline
    if (offline) this.breakStreams()
  }

  /** A one-time code, as "filebridge ui" makes it. */
  ticket(): string {
    // Not a number: the browser remembers the used ones, also when the page is loaded again.
    const ticket = `FAKE-${randomHex(8).toUpperCase()}`
    this.tickets.set(ticket, null)
    return ticket
  }

  /** What happens when the engine starts again: no session is valid any more. */
  endSessions(): void {
    this.sessions.clear()
    this.walks.forget()
    this.drops.forget()
    this.drafts.forget()
    this.imports.expire()
    for (const each of this.connections) each.where = `w_${++this.places}`
    this.breakStreams()
  }

  /** Lets the transfers and the unsent files go on by themselves, and tries the servers of the volumes. The result stops all of it. */
  run(): () => void {
    const clock = setInterval(() => {
      this.transfers.step(0.5)
      this.volumes.tell()
      this.changes.step()
      this.edits.step()
      this.jobs.step(0.5)
    }, 500)
    return () => clearInterval(clock)
  }

  fetch: Fetch = async (url, init) => {
    await wait(this.delay, init.signal)
    if (this.offline) throw new TypeError('Failed to fetch')
    const { pathname, searchParams } = new URL(url, 'http://127.0.0.1')
    try {
      const { status, body } = await this.answer(new Headers(init.headers), {
        method: init.method ?? 'GET',
        path: pathname.split('/').slice(2).map(decodeURIComponent),
        query: searchParams,
        body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined,
        length: init.body && typeof init.body !== 'string' ? (init.body as ArrayBuffer).byteLength : null,
        signal: init.signal ?? null,
      })
      if (body instanceof ReadableStream || body instanceof ArrayBuffer) return new Response(body, { status })
      return new Response(body === undefined ? null : JSON.stringify(body), { status })
    } catch (err) {
      if (!(err instanceof Failure)) throw err
      return new Response(JSON.stringify({ error: err.payload }), { status: err.status })
    }
  }

  private async answer(headers: Headers, request: Request): Promise<{ status: number; body?: unknown }> {
    const { method, path, query, body, length, signal } = request
    const route = `${method} /${path.map((part, n) => (n === 1 && path[0] !== 'ui' && path[0] !== 'speed' && !(path[0] === 'changes' && part === 'room') && !(path[0] === 'edits' && part === 'show') ? '*' : part)).join('/')}`
    const id = path[1] ?? ''
    if (route === 'POST /ui/session') return { status: 201, body: this.signIn(fields(body, 'ticket').ticket) }
    if (route === 'GET /hello') return { status: 200, body: await this.hello(query.get('client'), query.get('nonce')) }
    const token = headers.get('Authorization')?.replace('Bearer ', '')
    if (token === undefined || !this.sessions.has(token)) {
      throw new Failure('unauthorized', 'a valid token is required in the Authorization header')
    }
    const allowed = queries[route] ?? []
    for (const name of query.keys()) {
      if (!allowed.includes(name)) throw new Failure('bad_request', `unknown query parameter "${name}"`)
    }
    if (length !== null && (route !== 'PUT /drops/*/content' || headers.get('Content-Type') !== 'application/octet-stream')) {
      throw new Failure('bad_request', 'the body has another type than this route takes')
    }

    switch (route) {
      case 'GET /engine':
        return { status: 200, body: this.info }
      case 'GET /at-sign-in':
        return { status: 200, body: this.atSignIn }
      case 'PUT /at-sign-in': {
        const { on } = fields(body, 'on')
        if (typeof on !== 'boolean') throw new Failure('bad_request', 'on is missing', { field: 'on' })
        if (this.atSignIn.problem && !this.atSignIn.can_repair) throw new Failure('changed', `this was not changed: ${this.atSignIn.problem}`)
        this.atSignIn = { on, file: on ? '/home/ada/.config/systemd/user/filebridge.service' : '', notes: this.atSignIn.notes }
        return { status: 200, body: this.atSignIn }
      }
      case 'GET /shown':
        return { status: 200, body: this.lastShown }
      case 'PUT /shown':
        this.lastShown = { double_click: this.lastShown.double_click, ...fields(body, 'left', 'right', 'active', 'double_click') } as unknown as Shown
        return { status: 204, body: null }
      case 'GET /speed':
        return { status: 200, body: this.speed }
      case 'PUT /speed':
        return { status: 200, body: this.limit({ ...(fields(body, 'up', 'down', 'times') as unknown as SpeedLimits), off: false, until: null }) }
      case 'POST /speed/off': {
        const seconds = Number(fields(body, 'seconds')['seconds'])
        return { status: 200, body: this.limit({ off: true, until: seconds === 0 ? null : new Date(Date.now() + seconds * 1000).toISOString() }) }
      }
      case 'POST /speed/on':
        return { status: 200, body: this.limit({ off: false, until: null }) }
      case 'GET /notices':
        return { status: 200, body: this.notices }
      case 'PUT /notices': {
        this.notices = { ...this.notices, ...(fields(body, 'show', 'names') as unknown as NewNotices) }
        this.emit('notices', this.notices)
        return { status: 200, body: this.notices }
      }
      case 'PUT /front':
        this.inFront.push(fields(body, 'page', 'front') as unknown as PageInFront)
        return { status: 204, body: null }
      case 'GET /pause':
        return { status: 200, body: this.pause }
      case 'POST /pause': {
        const { seconds = 0, until = '' } = fields(body, 'seconds', 'until') as NewPause
        const end = new Date(Date.now() + seconds * 1000)
        if (until !== '') {
          const [hour = 0, minute = 0] = until.split(':').map(Number)
          end.setHours(hour, minute, 0, 0)
          if (end.getTime() <= Date.now()) end.setDate(end.getDate() + 1)
        }
        return { status: 200, body: this.setPause({ paused: true, since: new Date().toISOString(), until: seconds === 0 && until === '' ? null : end.toISOString() }) }
      }
      case 'DELETE /pause':
        return { status: 200, body: this.setPause({ paused: false, since: null, until: null }) }
      case 'GET /changes/room':
        return { status: 200, body: this.room }
      case 'GET /events':
        return { status: 200, body: this.stream(signal) }
      case 'GET /providers':
        return { status: 200, body: providers }
      case 'GET /providers/*':
        return { status: 200, body: form(id) }
      case 'GET /connections':
        return { status: 200, body: this.connections.map((each) => this.shown(each)) }
      case 'POST /connections':
        return { status: 201, body: this.add(fields(body, 'label', 'type', 'root', 'start', 'options', 'builds_on', 'make_password', 'remember', 'new_vault') as Partial<NewConnection>) }
      case 'GET /connections/*':
        return { status: 200, body: this.shown(this.connection(id)) }
      case 'POST /connections/*/recovery':
        throw new Failure('bad_request', 'a web page gets no password; the command line on this computer shows it')
      case 'POST /connections/*/unlock': {
        this.lenses.unlock(this.connection(id), fields(body, 'password', 'remember', 'finish_new') as unknown as Unlock)
        this.volumes.tell()
        return { status: 200, body: this.shown(this.connection(id)) }
      }
      case 'POST /connections/*/lock':
        return { status: 200, body: this.lock(this.connection(id), fields(body, 'anyway')['anyway'] === true) }
      case 'POST /encryption/*':
        if (id !== 'look') break
        return { status: 200, body: this.look(fields(body, 'connection', 'path', 'password', 'password2', 'options') as unknown as NewLook) }
      case 'PATCH /connections/*':
        return { status: 200, body: this.change(id, notNull(fields(body, 'label', 'note', 'groups', 'start', 'download_to', ...leading))) }
      case 'POST /connections/*/copies':
        return { status: 201, body: this.copy(id, notNull(fields(body, 'label', 'note', 'groups', 'start', 'download_to', ...leading))) }
      case 'POST /exports':
        return { status: 200, body: exportOf(fields(body, 'connections', 'users', 'notes') as unknown as NewExport, this.connections) }
      case 'POST /addresses':
        return { status: 200, body: readAddress(String(fields(body, 'address').address), this.connections) }
      case 'DELETE /connections/*':
        this.remove(id, query.get('force') === 'true')
        return { status: 204 }
      case 'POST /connections/*/check': {
        if (isOnlyAWay(this.connection(id))) {
          this.reach(this.connection(id))
          return { status: 200, body: { complete: true, warnings: [] } }
        }
        const { complete, warnings } = await this.list(id, '', null, signal)
        const connection = this.connection(id)
        const way = wayOf(connection, 'delete')
        const days = way === 'versions' ? (connection.versions?.days ?? null) : null
        const conditions = way === 'folder' ? null : (connection.conditions ?? null)
        const encryption = this.lenses.stateOf(connection)
        return { status: 200, body: { complete, warnings, trash: way, days, conditions, encryption } satisfies Check }
      }
      case 'GET /connections/*/size':
        return { status: 200, body: this.size(id, query) }
      case 'GET /connections/*/links':
        checkPath(query.get('path') ?? '')
        return { status: 200, body: this.links.at(id, query.get('path') ?? '', query.get('kind') ?? '') }
      case 'POST /connections/*/links': {
        const link = fields(body, 'path', 'kind', 'opens', 'ends') as Partial<NewLink>
        checkPath(link.path ?? '')
        return { status: 201, body: this.links.make(id, link) }
      }
      case 'GET /connections/*/versions':
        checkPath(query.get('path') ?? '')
        return { status: 200, body: this.versions.list({ connection: id, path: query.get('path') ?? '' }) }
      case 'GET /connections/*/preview':
        checkPath(query.get('path') ?? '')
        return { status: 200, body: await this.contents.preview(id, query, signal) }
      case 'GET /connections/*/info':
        checkPath(query.get('path') ?? '')
        checkKind(query.get('kind') ?? '')
        return { status: 200, body: this.contents.info(this.connection(id), query.get('path') ?? '') }
      case 'GET /connections/*/checksum':
        checkPath(query.get('path') ?? '')
        return { status: 200, body: await this.contents.checksum(id, query, signal) }
      case 'POST /connections/*/versions/save': {
        const version = fields(body, 'path', 'version', 'folder', 'name') as Partial<SaveVersion>
        checkPath(version.path ?? '')
        await wait(this.versions.pause, signal)
        return { status: 201, body: this.versions.save(id, version) }
      }
      case 'GET /links':
        return { status: 200, body: this.links.list(query.get('connection'), query.get('path')) }
      case 'GET /connections/*/files':
        return { status: 200, body: this.used(await this.list(id, query.get('path') ?? '', query.get('cursor'), signal), id) }
      case 'POST /connections/*/folders':
        return { status: 201, body: this.addFolder(id, fields(body, 'path', 'parents') as unknown as NewFolder) }
      case 'POST /connections/*/files':
        return { status: 201, body: this.addFile(id, fields(body, 'path') as unknown as NewFile) }
      case 'POST /drafts':
        return { status: 201, body: this.drafts.create(fields(body, 'label', 'type', 'start', 'connection', ...leading) as NewDraft) }
      case 'GET /drafts/*':
        return { status: 200, body: this.drafts.get(id) }
      case 'POST /drafts/*/answer':
        return { status: 200, body: this.drafts.answer(id, fields(body, 'step', 'answer') as unknown as DraftAnswer) }
      case 'POST /drafts/*/address':
        return { status: 200, body: this.drafts.paste(id, fields(body, 'step', 'address') as unknown as DraftAddress) }
      case 'POST /drafts/*/retry':
        return { status: 200, body: this.drafts.retry(id, Number(fields(body, 'step').step)) }
      case 'DELETE /drafts/*':
        this.drafts.remove(id)
        return { status: 204 }
      case 'DELETE /connections/*/certificates':
        this.connection(id).certificates = []
        return { status: 204 }
      case 'POST /connections/*/sign-in':
        return { status: 200, body: this.signIns.begin(this.connection(id)) }
      case 'GET /sign-ins/*':
        return { status: 200, body: this.signIns.get(id) }
      case 'POST /sign-ins/*/answer':
        return { status: 200, body: this.signIns.answer(id, fields(body, 'step', 'answers') as unknown as SignInAnswer) }
      case 'DELETE /sign-ins/*':
        this.signIns.end(id)
        return { status: 204 }
      case 'POST /trust/*':
        this.trust(id, fields(body, 'decision').decision)
        return { status: 204 }
      case 'GET /imports/*':
        return { status: 200, body: id === 'sources' ? this.imports.sources : this.imports.get(id) }
      case 'POST /imports':
        return { status: 201, body: this.imports.create(fields(body, 'source', 'data', 'files', 'password', 'without_password') as unknown as NewImport) }
      case 'POST /imports/*/connections': {
        const { entries } = fields(body, 'entries') as unknown as ImportChoice
        for (const each of entries) fields(each, 'key', 'label', 'secrets', 'use_agent', 'trust')
        return { status: 201, body: { connections: this.imports.take(id, { entries }) } }
      }
      case 'DELETE /imports/*':
        this.imports.remove(id)
        return { status: 204 }
      case 'GET /transfers':
        return { status: 200, body: query.has('run') ? this.jobs.partsOf(query.get('run') ?? '') : this.transfers.list() }
      case 'POST /transfers':
        return {
          status: 201,
          body: this.transfer(fields(body, 'operation', 'sources', 'target', 'target_has', 'name', 'on_conflict', 'unencrypted') as unknown as NewTransfer),
        }
      case 'POST /transfers/*/restore':
        return { status: 201, body: this.transfers.restore(id) }
      case 'GET /trash':
        return { status: 200, body: this.trash.page(this.filter(filterIn(query)), query.get('cursor')) }
      case 'POST /trash/*':
        if (id === 'restore') return { status: 201, body: this.transfers.restoreTrash(fields(body, 'ids').ids as string[]) }
        if (id === 'erase') return { status: 201, body: this.erase(fields(body, 'ids', 'holds', 'marks', 'all') as EraseTrash) }
        if (id === 'forget') return { status: 200, body: this.forget(fields(body, 'ids', 'missing', 'connection') as ForgetTrash) }
        break
      case 'POST /transfers/*':
        if (id !== 'clear') break
        return { status: 200, body: { removed: this.transfers.clear() } }
      case 'GET /transfers/*':
        return { status: 200, body: this.transfers.get(id) }
      case 'DELETE /transfers/*':
        this.transfers.remove(id)
        return { status: 204 }
      case 'GET /transfers/*/items':
        return { status: 200, body: this.transfers.items(id, query.get('state'), query.get('cursor')) }
      case 'PUT /transfers/*/speed':
        return { status: 200, body: this.transfers.limit(id, Number(fields(body, 'limit')['limit'])) }
      case 'POST /transfers/*/pause':
      case 'POST /transfers/*/resume':
      case 'POST /transfers/*/cancel':
      case 'POST /transfers/*/retry':
        return { status: 200, body: this.transfers.control(id, path[2] ?? '') }
      case 'POST /walks':
        return { status: 201, body: this.walk(fields(body, 'at', 'find', 'count') as unknown as NewWalk) }
      case 'GET /walks/*':
        return { status: 200, body: this.walks.get(id, query.get('cursor')) }
      case 'POST /walks/*/go_on':
        this.walks.goOn(id)
        return { status: 204 }
      case 'DELETE /walks/*':
        this.walks.stop(id)
        return { status: 204 }
      case 'POST /drops': {
        const drop = fields(body, 'target', 'target_has', 'on_conflict', 'files', 'bytes') as unknown as NewDrop
        this.connection(drop.target.connection)
        checkPath(drop.target.path)
        return { status: 201, body: this.drops.create(drop) }
      }
      case 'PUT /drops/*/content': {
        const [n = 0, from = 0, size = 0] = ['n', 'from', 'size'].map((name) => Number(query.get(name)))
        checkPath(query.get('path') ?? '', 'path')
        this.drops.write(id, { n, path: query.get('path') ?? '', from, size, mtime: query.get('mtime') ?? '' }, length ?? 0)
        return { status: 204 }
      }
      case 'POST /drops/*/folders': {
        const made = fields(body, 'path') as unknown as DropFolder
        checkPath(made.path, 'path')
        this.drops.makeFolder(id, made)
        return { status: 204 }
      }
      case 'POST /drops/*/send':
        return { status: 201, body: this.drops.send(id, fields(body, 'files') as unknown as SendDrop) }
      case 'DELETE /drops/*':
        this.drops.remove(id)
        return { status: 204 }
      case 'GET /volumes':
        return { status: 200, body: this.volumes.list() }
      case 'POST /volumes':
        return { status: 201, body: this.addVolume(fields(body, 'connection', 'path', 'name', 'place', 'read_only', 'at_start') as Partial<NewVolume>) }
      case 'GET /volumes/*':
        return { status: 200, body: this.volumes.get(id) }
      case 'PATCH /volumes/*':
        return { status: 200, body: this.volumes.change(id, fields(body, 'name', 'place', 'read_only', 'at_start') as Partial<VolumeChange>) }
      case 'DELETE /volumes/*':
        this.removeVolume(id)
        return { status: 204 }
      case 'POST /volumes/*/mount':
        return { status: 200, body: this.used(await this.volumes.mount(id), this.volumes.get(id).connection) }
      case 'POST /volumes/*/unmount':
        return { status: 200, body: await this.volumes.unmount(id, fields(body, 'force').force === true) }
      case 'GET /edits':
        return { status: 200, body: this.edits.all() }
      case 'POST /edits':
        return { status: 201, body: this.edits.create(fields(body, 'connection', 'path', 'read_only', 'start')) }
      case 'POST /edits/show':
        this.edits.show(fields(body, 'file')['file'])
        return { status: 204, body: null }
      case 'GET /edits/*':
        return { status: 200, body: this.edits.get(id) }
      case 'POST /edits/*/open':
        this.edits.open(id)
        return { status: 204, body: null }
      case 'POST /edits/*/answer':
        return { status: 200, body: this.edits.answer(id, fields(body, 'question', 'choice', 'seen')) }
      case 'DELETE /edits/*':
        return { status: 200, body: this.edits.end(id, query.get('connection') === null ? null : (query.get('keep') ?? '')) }
      case 'GET /changes':
        return { status: 200, body: this.changes.list() }
      case 'GET /changes/*':
        return { status: 200, body: this.changes.get(id) }
      case 'POST /changes/*/retry':
        return { status: 200, body: this.retryChange(id, fields(body, 'path', 'force') as Partial<RetryChange>) }
      case 'POST /changes/*/send':
        return { status: 200, body: this.changes.send(id) }
      case 'POST /changes/*/save':
        return { status: 201, body: this.saveChange(id, fields(body, 'connection', 'path') as Partial<Location>) }
      case 'DELETE /changes/*': {
        const version = query.get('version') ?? ''
        if (!/^\d+$/.test(version)) throw new Failure('bad_request', 'version must be the number that the change has', { field: 'version' })
        this.changes.giveUp(id, Number(version))
        return { status: 204 }
      }
      default: {
        const answer = this.jobs.answer(route, id, path[2] ?? '', query, (...known) => fields(route === 'POST /runs/*/cancel' ? (body ?? {}) : body, ...known))
        if (answer) return answer
      }
    }
    throw new Failure('bad_request', 'no such route')
  }

  private signIn(ticket: unknown): Session {
    const used = typeof ticket === 'string' ? this.tickets.get(ticket) : undefined
    if (typeof ticket !== 'string' || used === undefined) {
      throw new Failure('unauthorized', 'this is not a valid sign-in code')
    }
    if (used !== null) {
      this.sessions.delete(used)
      throw new Failure(
        'unauthorized',
        'this sign-in code was used before, so the web screens that it opened are signed out; get a new one with: filebridge ui',
      )
    }
    const session = { client: `s_${++this.count}`, token: `fake_${randomHex(8)}`, proof_key: randomHex(32) }
    this.tickets.set(ticket, session.token)
    this.sessions.set(session.token, session)
    return session
  }

  private async hello(client: string | null, nonce: string | null): Promise<object> {
    if (!/^[0-9a-f]{64}$/.test(nonce ?? '')) throw new Failure('bad_request', 'the nonce must be 32 bytes in hex')
    const session = [...this.sessions.values()].find((each) => each.client === client)
    if (!session) throw new Failure('not_found', 'unknown client')
    const hmac = { name: 'HMAC', hash: 'SHA-256' }
    const key = await crypto.subtle.importKey('raw', fromHex(session.proof_key), hmac, false, ['sign'])
    const question = new TextEncoder().encode(`filebridge-hello-v1\n${nonce}\n${window.location.host}`)
    const proof = toHex(new Uint8Array(await crypto.subtle.sign('HMAC', key, question)))
    return { product: 'filebridge', api: 1, proof }
  }

  private connection(id: string): FakeConnection {
    const connection = this.connections.find((each) => each.id === id)
    if (!connection) throw new Failure('not_found', 'no such connection')
    return connection
  }

  private look(asked: NewLook): object {
    checkPath(asked.path)
    return this.lenses.look(asked)
  }

  private lock(connection: FakeConnection, anyway: boolean): Connection {
    const { vault, label, id } = connection
    if (!vault) throw new Failure('bad_request', `“${label}” is no vault, so it cannot be locked`)
    const inUse = this.transfers.list().some((each) => each.state === 'active' && (each.target?.connection === id || each.sources.some((source) => source.connection === id)))
    if (inUse && !anyway) throw new Failure('in_use', `A transfer still uses “${label}”. Wait for its end, or lock the vault anyway: then it waits until you unlock it.`)
    connection.vault = { ...vault, locked: true }
    return this.shown(connection)
  }

  private add(request: Partial<NewConnection>): Created {
    if (request.new_vault && request.type !== 'cryptomator') throw new Failure('bad_request', 'Only Cryptomator can create a new vault.')
    this.checkNew(request)
    if (request.builds_on || form(request.type ?? '').builds_on) return this.build(request)
    if (askingTypes.includes(request.type ?? '')) {
      throw new Failure('setup_required', 'this provider needs a sign-in or asks questions; use a draft')
    }
    return this.saveTyped(request)
  }

  /** A connection on folders of others. Only the answer to this has the password of an encrypted one. */
  private build(request: Partial<NewConnection>): Created {
    for (const { path } of request.builds_on ?? []) checkPath(path)
    const { recovery, ...made } = this.lenses.make(request, form(request.type ?? ''))
    const { label = '', type = '' } = request
    return { ...this.saveBuilt({ label, type, ...made }), ...(recovery && { recovery }) }
  }

  private saveBuilt(made: Pick<FakeConnection, 'label' | 'type' | 'options' | 'builds_on' | 'secret' | 'vault'> & { note?: string }): Connection {
    const [base] = made.builds_on
    const can = made.vault && base && this.lenses.canWriteVault(base) ? ['vault_write'] : []
    const more = { id: this.newID(), ...noDetails, root: '', built_in: false, counts: false, can, created_at: new Date().toISOString() }
    const connection = this.lenses.withFiles({ ...more, ...made })
    this.connections.push(connection)
    return this.shown(connection)
  }

  private newID = () => `c_new${(++this.count).toString(36).padStart(9, 'a')}`

  /** Refuses what is wrong before anybody is asked anything. */
  private checkNew({ label = '', type = '', start = '', options = {}, make_public: agreed }: NewDraft): void {
    cleanLabel(label)
    tidy({ id: '', type }, { start }, [])
    const { fields: all, builds_on: bases } = form(type)
    for (const [name, value] of Object.entries(options)) {
      const field = all.find((each) => each.name === name)
      if (!field) throw new Failure('option_invalid', `there is no option "${name}"`, { field: name })
      const off = value === '' || value === 'false'
      if (field.class === 'managed' || (!off && ['exec', 'weakens', 'reference'].includes(field.class))) {
        throw new Failure('option_denied', `the option "${name}" is not allowed`, { field: name })
      }
    }
    const applies = (filter = '') =>
      filter === '' || filter.replace('!', '').split(',').includes(options['provider'] ?? '') !== filter.startsWith('!')
    const missing = all.find((each) => each.required && each.default === '' && applies(each.provider) && !options[each.name])
    if (missing && !bases) throw new Failure('option_invalid', `the option "${missing.name}" is required`, { field: missing.name })
    this.checkJump(options)
    mayBePublic(options, agreed)
  }

  /** A new connection cannot be on its own way, so there is no circle to look for. */
  private checkJump({ jump = '', socks_proxy: socks = '', http_proxy: http = '' }: Record<string, string>): void {
    if (jump === '') return
    const refuse = (why: string) => new Failure('option_invalid', why, { field: 'jump' })
    const hop = this.connections.find(({ id }) => id === jump)
    if (!hop) throw refuse(`no connection has the id "${jump}"`)
    if (!['sftp', 'ssh'].includes(hop.type)) throw refuse(`"${hop.label}" is no SSH server, so no other server can be reached through it`)
    if (socks || http) throw refuse('a server is reached either through another connection or through a proxy')
  }

  /** Saves what somebody has typed. The description is the note. */
  private saveTyped({ label = '', type = '', root = '', start = '', options: { description = '', ...options } = {} }: NewDraft): Connection {
    const { fields: all } = form(type)
    const secret = (name: string) => all.some((each) => each.name === name && each.class === 'secret') || name.endsWith('token')
    const hidden = Object.entries(options).map(([name, value]) => [name, secret(name) ? { set: true } : { value }] as const)
    return this.save({ label, type, root, start, options: Object.fromEntries(hidden), note: description.trimEnd() }, false)
  }

  private addImported({ type, root, options, note, needs }: ImportEntry, label: string, trusted: boolean, buildsOn: Reference[]): Connection {
    const filled = Object.fromEntries(needs.map((name) => [name, { set: true }]))
    const made = { label, type, options: { ...options, ...filled }, note }
    if (buildsOn.length === 0) return this.save({ ...made, root }, trusted)
    // Nobody has tried its password yet.
    const secret = type === 'crypt' && { secret: { password: 'open sesame', password2: '', options: {}, isSettled: false } }
    return this.saveBuilt({ ...made, builds_on: buildsOn, ...secret })
  }

  /** A new connection. An SSH server has a key that nobody has approved, unless it is trusted already. */
  private save(from: Pick<Connection, 'label' | 'type' | 'root' | 'options'> & { note?: string; start?: string }, trusted: boolean): Connection {
    const connection: FakeConnection = {
      id: this.newID(),
      ...noDetails,
      ...from,
      built_in: false,
      counts: from.type === 's3',
      can: from.type === 's3' && from.options.access_key_id ? ['links'] : [],
      created_at: new Date().toISOString(),
      tree: folder({ Documents: folder({ 'welcome.txt': file(400, 1) }), 'read me.txt': file(1_300, 1) }),
      ...(['sftp', 'ssh'].includes(from.type) && !trusted && { key: newKey(from) }),
    }
    this.connections.push(connection)
    return this.shown(connection)
  }

  /** Takes what a person has chosen for a connection, and where it leads, all or nothing. */
  private change(id: string, change: ConnectionChange): Connection {
    const connection = this.connection(id)
    if (connection.built_in) throw new Failure('bad_request', 'the built-in connection cannot be changed')
    const { where: _, same_files: __, make_public: ___, ...named } = change
    if (Object.keys(named).length === 0) throw new Failure('bad_request', 'there is nothing to change', { field: 'options' })
    if (isBuilt(connection)) return this.changeBuilt(connection, change)
    const chosen = tidy(connection, change, this.connections)
    const plan = this.plan(connection, change)
    if (plan.asks) throw new Failure('setup_required', 'this provider needs a sign-in or asks questions; use a draft')
    if (change.options || change.root !== undefined) this.takeNew(connection, plan)
    Object.assign(connection, chosen, change.root !== undefined && { root: change.root })
    return this.shown(connection)
  }

  /** Where one leads that is built on others never changes, and of its options only the password of an encrypted folder. */
  private changeBuilt(connection: FakeConnection, change: ConnectionChange): Connection {
    const { root, options, where } = change
    if (root) throw new Failure('option_invalid', 'this connection begins at the folder on which it is built; leave the root out', { field: 'root' })
    const chosen = tidy(connection, change, this.connections)
    const other = Object.keys(options ?? {}).find((name) => connection.type !== 'crypt' || !['password', 'password2'].includes(name))
    if (other !== undefined) throw new Failure('option_denied', `the option "${other}" cannot change, because files were written with it`, { field: other })
    if (options) {
      if (where === undefined) throw new Failure('bad_request', 'a new secret needs the field where, as it is in the connection that somebody has looked at', { field: 'where' })
      if (where !== connection.where) throw new Failure('changed', 'This connection leads to another server or user now. Look at it again.')
      this.lenses.correct(connection, options)
      this.volumes.tell()
      this.changes.tell()
    }
    Object.assign(connection, chosen)
    return this.shown(connection)
  }

  private plan(connection: FakeConnection, change: ConnectionChange | NewDraft, isCopy = false): Plan {
    return planOf(connection, form(connection.type), change, () => (isCopy ? undefined : this.dependsOn(connection.id)))
  }

  /** What names places in a connection, or nothing. */
  private dependsOn(id: string): Details | undefined {
    const { jobs, comparisons, runs: [run] } = this.jobs.uses(id)
    const using = [...jobs, ...comparisons]
    const uses = {
      transfers: this.transfers.using(id).length + this.drops.for(id),
      unfinished: 0,
      in_trash: this.trash.countIn(id),
      unsent: this.changes.list().filter(({ connection, state }) => connection === id && state !== 'kept').length,
      links: this.links.list(id, null).length,
      ...(using.length > 0 && { jobs: using.length }),
    }
    // Also those that are off: their files and those that wait for them are there.
    const volumes = this.volumes.list().filter((each) => each.connection === id).map((each) => each.id)
    const behind = dependentsOf(id, this.connections).map((each) => each.id)
    return Object.values(uses).some((n) => n > 0) || volumes.length + behind.length > 0 ? { uses, volumes, connections: behind, ...(using.length > 0 && { jobs: using }), ...(run && { run }) } : undefined
  }

  /** A second connection like one that is there. At Box and Jottacloud, only one can hold the sign-in. */
  private copy(id: string, { label = '', ...change }: Partial<NewCopy>): ConnectionCopy {
    const from = this.connection(id)
    if (from.built_in) throw new Failure('bad_request', 'the built-in connection cannot be duplicated')
    const { root } = change
    const chosen = { ...tidy(from, change, this.connections), label: cleanLabel(label) }
    if (isBuilt(from)) {
      if (root) throw new Failure('option_invalid', 'this connection begins at the folder on which it is built; leave the root out', { field: 'root' })
      const second = this.lenses.withFiles({ ...from, id: this.newID(), ...chosen, created_at: new Date().toISOString(), used_at: null })
      this.connections.push(second)
      return { connection: this.shown(second), notes: [] }
    }
    const isMoved = root !== undefined && root !== from.root
    if (isMoved && root !== '' && isOnlyAWay(from)) {
      throw new Failure('bad_request', 'this connection has no folders, because it only leads to other servers; leave the root out', { field: 'root' })
    }
    const plan = this.plan(from, change, true)
    if (plan.asks) throw new Failure('setup_required', 'this provider needs a sign-in or asks questions; use a draft')
    const { token, ...others } = from.options
    const isAlone = ['box', 'jottacloud'].includes(from.type) && token !== undefined
    const made: FakeConnection = {
      ...from,
      id: this.newID(),
      options: { ...(isAlone ? others : from.options) },
      ...(isMoved && { root, start: '' }),
      ...chosen,
      created_at: new Date().toISOString(),
      used_at: null,
      certificates: [],
      asks_person: false,
    }
    if (change.options) this.takeNew(made, plan)
    this.connections.push(made)
    const message = 'The sign-in stays with the first connection, because only one can use it. Sign in to the new one.'
    return { connection: this.shown(made), notes: isAlone ? [{ code: 'sign_in_later', field: 'token', message }] : [] }
  }

  /** Notes that somebody uses these connections, at most once a minute, and passes on what they got for it. */
  private used<T>(answer: T, ...ids: string[]): T {
    for (const connection of this.connections) {
      if (connection.built_in || !ids.includes(connection.id)) continue
      if (connection.used_at === null || Date.now() - Date.parse(connection.used_at) >= 60_000) connection.used_at = new Date().toISOString()
    }
    return answer
  }

  /** Any password is the right one. The secret of the last client id does not belong to another one, and another server has another key. */
  private takeNew(connection: FakeConnection, { options, elsewhere, moves }: Plan): void {
    if (options['client_id'] !== undefined && options['client_id'] !== connection.options['client_id']?.value) delete connection.options['client_secret']
    for (const [name, value] of Object.entries(options)) {
      if (value === '') delete connection.options[name]
      else connection.options[name] = isSecret(connection.type, name) ? { set: true } : { value }
    }
    if (elsewhere) this.leadsElsewhere(connection)
    connection.contact = noDetails.contact
    if (moves || connection.fails?.[0] === 'remote_auth_failed') delete connection.fails
    if (moves && ['sftp', 'ssh'].includes(connection.type)) connection.key = newKey(connection)
    if (moves) connection.certificates = []
    this.volumes.tell() // the engine tries at once after a new password
    this.changes.tell()
  }

  /** Gives a connection another mark, and with it those that are built on it. */
  private leadsElsewhere(connection: FakeConnection): void {
    connection.where = `w_${++this.places}`
    for (const each of this.connections) if (each.builds_on.some((base) => base.connection === connection.id)) this.leadsElsewhere(each)
  }

  private remove(id: string, force: boolean): void {
    if (this.connection(id).built_in) throw new Failure('bad_request', 'the built-in connection cannot be deleted')
    if (this.makingVaults.has(id)) throw new Failure('in_use', 'wait until filebridge has finished creating this vault')
    if (!force && this.connection(id).vault?.pending) {
      throw new Failure('in_use', 'creation of this vault is unfinished. Removing the connection leaves the files in place and loses the ability to finish creating it', { connection: id })
    }
    const dependents = dependentsOf(id, this.connections)
    if (dependents.length > 0) {
      const names = dependents.map(({ label }) => `“${label}”`).join(', ')
      throw new Failure('in_use', `other connections need this one: ${names}; delete them first`, { connections: dependents.map((each) => each.id) })
    }
    const volumes = this.volumes.using(id)
    if (volumes.length > 0) throw new Failure('in_use', 'this connection is used as a folder; unmount that first', { volumes })
    const { jobs, runs: [run] } = this.jobs.uses(id)
    if (jobs.length > 0) throw new Failure('in_use', `${jobs.length === 1 ? 'a job compares' : `${jobs.length} jobs compare`} a folder of this connection; remove ${jobs.length === 1 ? 'it' : 'them'} first`, { jobs })
    if (run) throw new Failure('in_use', 'a comparison with a folder of this connection has not ended yet; cancel it first', { run })
    this.edits.mustBeNone(this.connection(id))
    this.changes.mustBeNone(this.connection(id).label, ({ connection }) => connection === id)
    const transfers = this.drops.for(id)
    if (transfers > 0) {
      const uses = { transfers, unfinished: 0, in_trash: 0, unsent: 0, links: 0 }
      throw new Failure('in_use', 'a page is still handing files over that go to this connection; wait for the end of that, or cancel it there', { uses })
    }
    const [transfer] = this.transfers.using(id)
    if (transfer) throw new Failure('in_use', `the transfer ${transfer} uses this connection; cancel it or wait for its end`)
    const count = this.trash.countIn(id)
    if (count > 0 && !force) throw new Failure('in_use', `things that were deleted there are still in the trash: ${count}`)
    this.trash.forget(id)
    this.volumes.forget(id)
    this.changes.forgetKept({ connection: id, path: '' }, this.volumes.list())
    this.links.forget(id)
    this.connections.splice(this.connections.indexOf(this.connection(id)), 1)
  }

  private addVolume(volume: Partial<NewVolume>): object {
    checkPath(volume.path ?? '')
    return this.volumes.create(volume)
  }

  private removeVolume(id: string): void {
    const volume = this.volumes.get(id)
    if (volume.state === 'off') this.changes.mustBeNone(volume.name, (change) => change.volume === id)
    this.volumes.remove(id)
    this.changes.forgetKept(volume, this.volumes.list())
  }

  private retryChange(id: string, how: Partial<RetryChange>): object {
    checkPath(how.path ?? '')
    return this.changes.retry(id, how)
  }

  private saveChange(id: string, place: Partial<Location>): object {
    checkPath(place.path ?? '')
    return this.changes.save(id, place)
  }

  private walk(walk: NewWalk): object {
    for (const { path } of walk.at) checkPath(path)
    // The screens send no more than that. Without a filter, nobody could see that this one ignores it.
    if (walk.find) fields(walk.find, 'name', 'hidden')
    return this.walks.start(walk)
  }

  private transfer(transfer: NewTransfer, origin = ''): Transfer {
    for (const place of [...transfer.sources, ...(transfer.target ? [transfer.target] : [])]) {
      this.connection(place.connection)
      checkPath(place.path)
    }
    this.lenses.mayGoTo(transfer)
    const { sources, target, name } = transfer
    const into = target ? sources.map(({ path }) => ({ connection: target.connection, path: join(target.path, name || nameOf(path)) })) : []
    this.changes.mustNotMeet([...sources, ...into])
    return this.used(this.transfers.create(transfer, undefined, origin), ...[...transfer.sources, transfer.target].map((place) => place?.connection ?? ''))
  }

  private erase({ ids, holds, marks, all }: EraseTrash): object {
    const chosen = { ...(ids && { ids }), ...(holds && { holds }), ...(marks && { marks }) }
    if (all === undefined) return this.transfers.eraseTrash(chosen)
    const { seen } = fields(all, 'connection', 'before', 'replaced', 'transfer', 'seen') as AllTrash
    return this.transfers.eraseTrash({ ...chosen, all: { ...this.filter(all), seen } })
  }

  private forget(which: ForgetTrash): ForgottenTrash {
    this.filter(which)
    return this.transfers.forgetTrash(which)
  }

  /** What chooses entries of the trash. A script with an empty variable must not mean all connections. */
  private filter({ connection, before, replaced, transfer, run }: TrashFilter): TrashFilter {
    if (connection === '') throw new Failure('bad_request', 'connection must not be empty', { field: 'connection' })
    // It can be off the list of transfers by now.
    if (transfer === '') throw new Failure('bad_request', 'transfer must not be empty', { field: 'transfer' })
    if (connection !== undefined) this.connection(connection)
    if (before !== undefined && Number.isNaN(Date.parse(before))) {
      throw new Failure('bad_request', `"${before}" is not a time`, { field: 'before' })
    }
    if (replaced !== undefined && typeof replaced !== 'boolean') {
      throw new Failure('bad_request', 'replaced must be true or false', { field: 'replaced' })
    }
    return {
      ...(connection !== undefined && { connection }),
      ...(before !== undefined && { before }),
      ...(replaced !== undefined && { replaced }),
      ...(transfer !== undefined && { transfer }),
      ...(run !== undefined && { run }),
    }
  }

  private addFolder(connection: string, { path, parents = false }: NewFolder): Entry {
    const { tree } = this.connection(connection)
    checkPath(path)
    checkName(nameOf(path))
    this.changes.mustNotMeet([{ connection, path }], true)
    this.lenses.mustNotBePast('path', { connection, path })
    const above = parents ? makeFolder(tree, parentOf(path)) : this.open({ connection, path: parentOf(path) })
    if (above.kind !== 'folder') throw new Failure('not_a_folder', `"${parentOf(path)}" is not a folder`)
    const name = nameOf(path)
    const there = above.children.get(name)
    if (there && !(parents && there.kind === 'folder')) throw new Failure('exists', `"${name}" exists already`)
    const made = makeFolder(above, name)
    made.marker = true
    const { mtime } = made
    return { name, path, kind: 'folder', size: null, mtime }
  }

  private addFile(connection: string, { path }: NewFile): Entry {
    checkPath(path)
    checkName(nameOf(path))
    this.changes.mustNotMeet([{ connection, path }])
    this.lenses.mustNotBePast('path', { connection, path })
    const above = this.open({ connection, path: parentOf(path) })
    if (above.kind !== 'folder') throw new Failure('not_a_folder', `"${parentOf(path)}" is not a folder`)
    const name = nameOf(path)
    if (above.children.has(name)) throw new Failure('exists', `there is already something called "${name}" in this folder`, { field: 'path' })
    const made = file(0, 0)
    above.children.set(name, made)
    return { name, path, kind: 'file', size: 0, mtime: made.mtime }
  }

  private size(id: string, query: URLSearchParams): Size {
    const [path, operation] = ['path', 'for'].map((name) => query.get(name) ?? '')
    const kind = checkKind(query.get('kind') ?? '')
    if (operation !== 'delete' && operation !== 'move') throw new Failure('bad_request', 'for must be delete or move', { field: 'for' })
    this.open({ connection: id, path: '' })
    checkPath(path ?? '')
    return sizeOf(this.connection(id), path ?? '', kind, operation, this.mostCounted)
  }

  /** The node at a place, without waiting for a slow folder. */
  private open({ connection: id, path }: Location): FakeNode {
    const connection = this.connection(id)
    checkPath(path)
    if (isOnlyAWay(connection)) {
      throw new Failure('bad_request', `"${connection.label}" only leads to other servers, and filebridge can use no files there`)
    }
    if (isBuilt(connection)) this.lenses.reachAt({ connection: id, path })
    else this.visit(connection)
    this.lenses.mustOpen({ connection: id, path })
    const node = find(connection.tree, path)
    if (!node) throw new Failure('path_not_found', `there is no "${path}"`)
    if (node.kind === 'folder' && node.trouble.fails) throw new Failure(...node.trouble.fails)
    return node
  }

  /** Goes to a server for some work there, and notes how that was. */
  private visit(target: FakeConnection): void {
    const at = new Date().toISOString()
    const hear = (failure: ErrorPayload | null) => {
      for (const each of isBuilt(target) ? this.lenses.serversOf(target) : [target]) {
        if (each.built_in) continue
        const isNews = each.contact.failure?.code !== failure?.code || (!failure && !each.contact.answered_at)
        each.contact = failure ? { ...each.contact, failed_at: at, failure } : { connection: each.id, answered_at: at, failed_at: null, failure: null }
        if (isNews) this.emit('contact', { ...each.contact, connection: each.id })
      }
    }
    try {
      this.reach(target)
      hear(null)
    } catch (err) {
      if (err instanceof Failure && ['remote_unreachable', 'remote_timeout', 'remote_auth_failed', 'trust_required', 'code_required'].includes(err.payload.code)) hear(err.payload)
      throw err
    }
  }

  /** Goes to a server, from the outside in. Each one is asked for its key first, and then for the sign-in. */
  private reach(target: FakeConnection): void {
    if (isBuilt(target)) {
      for (const server of this.lenses.serversOf(target)) this.lenses.reach(server)
      this.lenses.mustOpen({ connection: target.id, path: '' })
      return
    }
    const via: Hop[] = []
    for (const { id } of [...wayTo(target, this.connections), target]) {
      const { key, fails, label, options } = this.connection(id)
      if (key) {
        const challenge = { ...this.challenge(this.connection(id), key), ...(via.length > 0 && { via: [...via] }) }
        const text = key.certificate
          ? `this computer does not trust the certificate of ${key.address}. ${(key.certificate.why ?? []).join(' ')}`
          : key.old_fingerprint
            ? `the key of the server ${key.address} has changed`
            : `the server ${key.address} is not known yet`
        throw new Failure('trust_required', text, { challenge, ...(id !== target.id && { connection: id }) })
      }
      const { asks } = this.connection(id)
      if (asks && !asks.isIn) {
        const text = `“${label}” wants something at the sign-in that only you have, such as a one-time code; sign in to it`
        throw new Failure('code_required', text, { sign_in: id, asked: asks.text, ...(id !== target.id && { connection: id }) })
      }
      if (fails && id === target.id) throw new Failure(...fails)
      // Without SFTP, it still leads to others.
      if (fails && givesNoFiles({ code: fails[0], message: fails[1] })) continue
      if (fails?.[0] === 'remote_auth_failed') {
        const text = fails[2]?.asked === undefined ? `the jump server "${label}" refused the sign-in: unable to authenticate` : fails[1]
        throw new Failure('remote_auth_failed', text, { ...fails[2], connection: id })
      }
      if (fails) throw new Failure(fails[0], `the jump server "${label}" cannot be reached: ${fails[1]}`, { connection: id })
      via.push({ connection: id, label, address: `${options['host']?.value}:${options['port']?.value || '22'}` })
    }
  }

  /** A connection without what only the fake engine may know. */
  private shown(connection: FakeConnection): Connection {
    const { id, label, type, root, options, note, groups, start, download_to, where, built_in, can, home, created_at, builds_on, used_at } = connection
    const servers = this.lenses.serversOf(connection)
    const address = addressOf(connection)
    const seen = { id, label, type, root, options, note, groups, start, download_to, where, built_in, counts: !connection.vault && servers.some((each) => each.counts), can: connection.vault?.locked ? [] : can, address }
    const users = dependentsOf(id, this.connections).map((each) => each.id)
    return { ...seen, ...(home !== undefined && { home }), ...(connection.vault && { vault: connection.vault }), created_at, builds_on, used_by: built_in ? [] : users, servers: servers.map((each) => each.id), certificates: connection.certificates, asks_person: connection.asks !== undefined, used_at, contact: { ...connection.contact, connection: id } }
  }

  private async list(id: string, path: string, cursor: string | null, signal: AbortSignal | null): Promise<Listing> {
    const { type, tree } = this.connection(id)
    const there = find(tree, path)
    if (there?.kind === 'folder' && there.trouble.slow) await wait(there.trouble.slow * 1000, signal)
    if (type === 's3' && !there) {
      this.open({ connection: id, path: '' })
      checkPath(path)
      throw new Failure('path_not_found', noFolder(path))
    }
    const node = this.open({ connection: id, path })
    if (node.kind !== 'folder') throw new Failure('not_a_folder', `"${path}" is not a folder`)
    const from = cursor === null ? 0 : Number(cursor)
    const all = [...node.children]
    const entries = all.slice(from, from + pageSize).map(([name, child]): Entry => {
      const size = child.kind === 'folder' ? null : child.size
      return { name, path: join(path, name), kind: child.kind, size, mtime: child.mtime }
    })
    const warnings = node.trouble.warnings ?? []
    const next = from + pageSize < all.length ? String(from + pageSize) : null
    return { entries, complete: warnings.length === 0, warnings, next }
  }

  private challenge(connection: FakeConnection, key: NonNullable<FakeConnection['key']>): Challenge {
    for (const { challenge, connection: other } of this.challenges.values()) {
      if (other === connection && Date.parse(challenge.expires_at) > Date.now()) return challenge
    }
    const expires = new Date(Date.now() + 10 * 60_000).toISOString()
    const challenge = { ...key, id: `h_${++this.count}`, expires_at: expires }
    this.challenges.set(challenge.id, { challenge, connection })
    return challenge
  }

  private trust(id: string, decision: unknown): void {
    const open = this.challenges.get(id)
    if (!open || Date.parse(open.challenge.expires_at) <= Date.now()) {
      throw new Failure('not_found', 'no such challenge, or it is too old')
    }
    if (decision !== 'accept' && decision !== 'replace') throw new Failure('bad_request', 'unknown decision')
    if (isAnother(open.challenge) && decision === 'accept') {
      throw new Failure('trust_required', 'the key has changed', { challenge: open.challenge })
    }
    this.challenges.delete(id)
    const { certificate } = open.challenge
    if (certificate) {
      const { why: _, question: __, ...accepted } = certificate
      open.connection.certificates = [{ ...accepted, accepted_at: new Date().toISOString() }]
    }
    delete open.connection.key
    this.volumes.tell()
    this.changes.tell()
  }

  private stream(signal: AbortSignal | null): ReadableStream<Uint8Array> {
    let controller: ReadableStreamDefaultController<Uint8Array>
    const stream = new ReadableStream<Uint8Array>({
      start: (created) => {
        controller = created
        this.streams.add(controller)
      },
      cancel: () => void this.streams.delete(controller),
    })
    signal?.addEventListener('abort', () => {
      if (this.streams.delete(controller)) controller.error(new DOMException('aborted', 'AbortError'))
    })
    return stream
  }

  /** Nothing waits here because of it. */
  setPause(pause: Pause): Pause {
    this.pause = pause
    this.emit('pause', pause)
    return pause
  }

  setRoom(room: UnsentRoom): void {
    this.room = room
    this.emit('room', room)
  }

  /** The hours of the day change nothing here. */
  private limit(change: Partial<Speed>): Speed {
    const next = { ...this.speed, ...change }
    this.speed = { ...next, now: next.off ? { up: 0, down: 0 } : { up: next.up, down: next.down } }
    this.emit('speed', this.speed)
    return this.speed
  }

  private emit(event: string, data: object): void {
    if (event === 'transfer') this.drops.tidy(data as Transfer)
    const bytes = new TextEncoder().encode(`id: ${++this.count}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`)
    for (const stream of this.streams) stream.enqueue(bytes)
  }

  private breakStreams(): void {
    for (const stream of this.streams) stream.error(new TypeError('network error'))
    this.streams.clear()
  }
}

/** What says where a connection leads, see `ConnectionChange`. */
const leading = ['root', 'options', 'where', 'same_files', 'make_public'] as const

const newKey = ({ options: { host, port } }: Pick<Connection, 'options'>) => ({
  address: `${host?.value}:${port?.value || '22'}`,
  key_type: 'ssh-ed25519',
  fingerprint: 'SHA256:Zk4XwR8sNfUe1LdTq6BvYp3HjC0mGaO7iS5rKxEt2Wn',
})

const isSecret = (type: string, name: string) => form(type).fields.some((each) => each.name === name && each.class === 'secret')

function form(type: string): Provider {
  const known = forms.find((each) => each.type === type)
  if (known) return known
  const title = providers.find((each) => each.type === type)?.title
  if (title === undefined) throw new Failure('not_found', 'no such provider')
  const help = 'The fake engine does not have the real form of this provider.'
  const field = { help, default: '', required: true, advanced: false, only_choices: false }
  if (usesBrowser(type)) return { type, title, fields: [...signInFields(), ...(needed[type] ?? [])] }
  if (type === 'seafile') {
    const twice = { ...field, name: '2fa', kind: 'bool' as const, class: 'plain', required: false, default: 'false' }
    return { type, title, fields: [{ ...field, name: 'url', kind: 'text', class: 'url' }, ...account(field), twice] }
  }
  return { type, title, fields: account(field) }
}

/** The filter in an address, where everything is a text. What is neither true nor false stays one, and is refused. */
function filterIn(query: URLSearchParams): TrashFilter {
  const { replaced, ...rest } = Object.fromEntries(query)
  const known: Record<string, boolean> = { true: true, false: false }
  return { ...rest, ...(replaced !== undefined && { replaced: known[replaced] ?? (replaced as never) }) }
}

function account(field: Omit<Field, 'name' | 'kind' | 'class'>): Field[] {
  return [
    { ...field, name: 'user', kind: 'text', class: 'plain' },
    { ...field, name: 'pass', kind: 'password', class: 'secret' },
  ]
}

/** What every service with a sign-in in the browser has. */
function signInFields(): Field[] {
  const field = { kind: 'text' as const, default: '', required: false, advanced: true, only_choices: false }
  return [
    { ...field, name: 'client_id', help: 'OAuth Client Id.\n\nLeave blank normally.', advanced: false, class: 'plain' },
    { ...field, name: 'client_secret', help: 'OAuth Client Secret.\n\nLeave blank normally.', advanced: false, class: 'secret' },
    { ...field, name: 'token', help: 'OAuth Access Token as a JSON blob.', class: 'secret' },
    { ...field, name: 'auth_url', help: 'Auth server URL.\n\nLeave blank to use the provider defaults.', class: 'url' },
    { ...field, name: 'token_url', help: 'Token server url.\n\nLeave blank to use the provider defaults.', class: 'url' },
  ]
}

// What the engine requires before the sign-in, although rclone does not.
const needed: Record<string, Field[]> = {
  kdrive: [
    { name: 'drive_id', kind: 'text', help: 'ID of the kDrive to use.', default: '', required: true, advanced: false, class: 'plain', only_choices: false },
  ],
  zoho: [
    {
      name: 'region',
      kind: 'choice',
      help: 'Zoho region to connect to.',
      default: '',
      required: true,
      advanced: false,
      class: 'plain',
      only_choices: true,
      choices: [
        { value: 'com', help: 'United states / Global' },
        { value: 'eu', help: 'Europe' },
      ],
    },
  ],
}

const hasClient = (options: Record<string, string>) => ['client_id', 'client_secret'].some((name) => options[name])

/** The body as an object. A field that the route does not know is refused, as in the engine. */
function fields<Name extends string>(body: unknown, ...names: Name[]): Partial<Record<Name, unknown>> {
  if (typeof body !== 'object' || body === null) throw new Failure('bad_request', 'a JSON object is required')
  for (const name of Object.keys(body)) {
    if (!(names as string[]).includes(name)) throw new Failure('bad_request', `unknown field "${name}"`)
  }
  return body
}

/** The body, if nothing in it is null: that could mean to leave a value alone, or to take it away. */
function notNull(body: object): object {
  const name = Object.entries(body).find(([, value]) => value === null)?.[0]
  if (name !== undefined) throw new Failure('bad_request', `"${name}" must not be null; leave it out`)
  return body
}

function checkPath(path: string, field?: string): void {
  const wrong = path !== '' && path.split(/[/\\]/).some((part) => part === '' || part === '.' || part === '..')
  if (wrong || path.includes('\0')) throw new Failure('bad_request' satisfies Code, `"${path}" is not a valid path`, field === undefined ? undefined : { field })
}

function checkKind(kind: string): '' | 'file' | 'folder' {
  if (kind === '' || kind === 'file' || kind === 'folder') return kind
  throw new Failure('bad_request', 'kind must be file or folder; leave it out if nobody knows', { field: 'kind' })
}

function randomHex(bytes: number): string {
  return toHex(crypto.getRandomValues(new Uint8Array(bytes)))
}

function wait(ms: number, signal: AbortSignal | null | undefined): Promise<void> {
  return new Promise((resolve, reject) => {
    const abort = () => {
      clearTimeout(timer)
      reject(signal?.reason)
    }
    const done = () => {
      signal?.removeEventListener('abort', abort)
      resolve()
    }
    if (signal?.aborted) {
      reject(signal.reason)
      return
    }
    const timer = setTimeout(done, ms)
    signal?.addEventListener('abort', abort)
  })
}
