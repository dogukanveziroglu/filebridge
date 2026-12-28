import type { Fetch } from '../engine/client'
import type {
  AllTrash,
  Challenge,
  Code,
  Connection,
  Engine,
  Entry,
  EraseTrash,
  ForgetTrash,
  ForgottenTrash,
  Listing,
  Location,
  NewConnection,
  NewFolder,
  NewTransfer,
  Session,
  TrashFilter,
} from '../engine/types'
import type { HeldSession } from '../engine/session'
import { fromHex, toHex } from '../lib/hex'
import { Failure } from './fail'
import { forms, providers } from './providers'
import { checkName, join, makeFolder, nameOf, parentOf } from './moves'
import { FakeTransfers } from './transfers'
import { FakeTrash } from './trash'
import { type FakeNode, file, find, folder } from './tree'
import { connections, type FakeConnection } from './world'

const pageSize = 5_000

/** What can stand behind the question mark. Everything else is refused, as in the engine. */
const queries: Record<string, readonly string[]> = {
  'GET /connections/*/files': ['path', 'cursor'],
  'DELETE /connections/*': ['force'],
  'GET /transfers/*/items': ['state', 'cursor'],
  'GET /trash': ['connection', 'before', 'replaced', 'transfer', 'cursor'],
}

interface Request {
  method: string
  path: string[]
  query: URLSearchParams
  body: unknown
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
  }
  readonly connections: FakeConnection[] = connections()
  private readonly disk = {
    open: (place: Location) => this.open(place),
    connection: (id: string) => this.connection(id),
    emit: (event: string, data: object) => this.emit(event, data),
  }
  readonly trash = new FakeTrash(this.disk)
  readonly transfers = new FakeTransfers(this.disk, this.trash)
  private readonly tickets = new Map<string, string | null>()
  private readonly sessions = new Map<string, Required<HeldSession>>() // by the token
  private readonly challenges = new Map<string, { challenge: Challenge; connection: FakeConnection }>()
  private readonly streams = new Set<ReadableStreamDefaultController<Uint8Array>>()
  private count = 0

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
    this.breakStreams()
  }

  /** Lets the transfers go on by themselves. The result stops them. */
  run(): () => void {
    const clock = setInterval(() => this.transfers.step(0.5), 500)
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
        signal: init.signal ?? null,
      })
      if (body instanceof ReadableStream) return new Response(body, { status })
      return new Response(body === undefined ? null : JSON.stringify(body), { status })
    } catch (err) {
      if (!(err instanceof Failure)) throw err
      return new Response(JSON.stringify({ error: err.payload }), { status: err.status })
    }
  }

  private async answer(headers: Headers, request: Request): Promise<{ status: number; body?: unknown }> {
    const { method, path, query, body, signal } = request
    const route = `${method} /${path.map((part, n) => (n === 1 && path[0] !== 'ui' ? '*' : part)).join('/')}`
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

    switch (route) {
      case 'GET /engine':
        return { status: 200, body: this.info }
      case 'GET /events':
        return { status: 200, body: this.stream(signal) }
      case 'GET /providers':
        return { status: 200, body: providers }
      case 'GET /providers/*':
        return { status: 200, body: form(id) }
      case 'GET /connections':
        return { status: 200, body: this.connections.map(shown) }
      case 'POST /connections':
        return { status: 201, body: this.add(fields(body, 'label', 'type', 'root', 'options')) }
      case 'GET /connections/*':
        return { status: 200, body: shown(this.connection(id)) }
      case 'PATCH /connections/*':
        return { status: 200, body: this.change(id, fields(body, 'options').options) }
      case 'DELETE /connections/*':
        this.remove(id, query.get('force') === 'true')
        return { status: 204 }
      case 'POST /connections/*/check': {
        const { complete, warnings } = await this.list(id, '', null, signal)
        return { status: 200, body: { complete, warnings } }
      }
      case 'GET /connections/*/files':
        return { status: 200, body: await this.list(id, query.get('path') ?? '', query.get('cursor'), signal) }
      case 'POST /connections/*/folders':
        return { status: 201, body: this.addFolder(id, fields(body, 'path', 'parents') as unknown as NewFolder) }
      case 'POST /trust/*':
        this.trust(id, fields(body, 'decision').decision)
        return { status: 204 }
      case 'GET /transfers':
        return { status: 200, body: this.transfers.list() }
      case 'POST /transfers':
        return {
          status: 201,
          body: this.transfer(fields(body, 'operation', 'sources', 'target', 'target_has', 'name', 'on_conflict')),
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
      case 'POST /transfers/*/pause':
      case 'POST /transfers/*/resume':
      case 'POST /transfers/*/cancel':
      case 'POST /transfers/*/retry':
        return { status: 200, body: this.transfers.control(id, path[2] ?? '') }
      default:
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

  private add(request: Record<string, unknown>): Connection {
    const { label, type, root, options } = request as unknown as NewConnection
    if (label.trim() === '' || label.length > 100) {
      throw new Failure('option_invalid', 'the label must have 1 to 100 characters', { field: 'label' })
    }
    const { fields: all } = form(type)
    if (['drive', 'dropbox', 'onedrive', 'box'].includes(type)) {
      throw new Failure('setup_required', 'this provider needs a sign-in, which is not supported yet')
    }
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
    if (missing) throw new Failure('option_invalid', `the option "${missing.name}" is required`, { field: missing.name })

    const secret = (name: string) => all.some((each) => each.name === name && each.class === 'secret')
    const connection: FakeConnection = {
      id: `c_new${(++this.count).toString(36).padStart(9, 'a')}`,
      label,
      type,
      root,
      options: Object.fromEntries(
        Object.entries(options).map(([name, value]) => [name, secret(name) ? { set: true } : { value }]),
      ),
      built_in: false,
      created_at: new Date().toISOString(),
      tree: folder({ Documents: folder({ 'welcome.txt': file(400, 1) }), 'read me.txt': file(1_300, 1) }),
      ...(type === 'sftp' && {
        key: {
          address: `${options['host']}:${options['port'] || '22'}`,
          key_type: 'ssh-ed25519',
          fingerprint: 'SHA256:Zk4XwR8sNfUe1LdTq6BvYp3HjC0mGaO7iS5rKxEt2Wn',
        },
      }),
    }
    this.connections.push(connection)
    return shown(connection)
  }

  /** Takes new values for the user name and for secrets. Any password is the right one. */
  private change(id: string, options: unknown): Connection {
    const connection = this.connection(id)
    if (typeof options !== 'object' || options === null || connection.built_in) {
      throw new Failure('bad_request', 'there is nothing to change')
    }
    for (const [name, value] of Object.entries(options)) {
      const secret = form(connection.type).fields.some((each) => each.name === name && each.class === 'secret')
      if (!secret && name !== 'user') throw new Failure('option_denied', `the option "${name}" cannot be changed`, { field: name })
      if (value === '') throw new Failure('option_invalid', `the new value of "${name}" is empty`, { field: name })
      connection.options[name] = secret ? { set: true } : { value }
    }
    if (connection.fails?.[0] === 'remote_auth_failed') delete connection.fails
    return shown(connection)
  }

  private remove(id: string, force: boolean): void {
    if (this.connection(id).built_in) throw new Failure('bad_request', 'the built-in connection cannot be deleted')
    const transfer = this.transfers.using(id)
    if (transfer) throw new Failure('in_use', `the transfer ${transfer} uses this connection; cancel it or wait for its end`)
    const count = this.trash.countIn(id)
    if (count > 0 && !force) throw new Failure('in_use', `things that were deleted there are still in the trash: ${count}`)
    this.trash.forget(id)
    this.connections.splice(this.connections.indexOf(this.connection(id)), 1)
  }

  private transfer(request: Record<string, unknown>): object {
    const transfer = request as unknown as NewTransfer
    for (const place of [...transfer.sources, ...(transfer.target ? [transfer.target] : [])]) {
      this.connection(place.connection)
      checkPath(place.path)
    }
    return this.transfers.create(transfer)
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
  private filter({ connection, before, replaced, transfer }: TrashFilter): TrashFilter {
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
    }
  }

  private addFolder(connection: string, { path, parents = false }: NewFolder): Entry {
    const { type, tree } = this.connection(connection)
    checkPath(path)
    checkName(nameOf(path))
    if (type === 's3') {
      throw new Failure('bad_request', 'This storage has no empty folders. A folder appears with the first file in it.')
    }
    const above = parents ? makeFolder(tree, parentOf(path)) : this.open({ connection, path: parentOf(path) })
    if (above.kind !== 'folder') throw new Failure('not_a_folder', `"${parentOf(path)}" is not a folder`)
    const name = nameOf(path)
    const there = above.children.get(name)
    if (there && !(parents && there.kind === 'folder')) throw new Failure('exists', `"${name}" exists already`)
    const { mtime } = makeFolder(above, name)
    return { name, path, kind: 'folder', size: null, mtime }
  }

  /** The node at a place, without waiting for a slow folder. */
  private open({ connection: id, path }: Location): FakeNode {
    const connection = this.connection(id)
    checkPath(path)
    if (connection.key) {
      const challenge = this.challenge(connection, connection.key)
      throw new Failure(
        'trust_required',
        connection.key.old_fingerprint
          ? `the key of the server ${connection.key.address} has changed`
          : `the server ${connection.key.address} is not known yet`,
        { challenge },
      )
    }
    if (connection.fails) throw new Failure(...connection.fails)
    const node = find(connection.tree, path)
    if (!node) throw new Failure('path_not_found', `there is no "${path}"`)
    if (node.kind === 'folder' && node.trouble.fails) throw new Failure(...node.trouble.fails)
    return node
  }

  private async list(id: string, path: string, cursor: string | null, signal: AbortSignal | null): Promise<Listing> {
    const there = find(this.connection(id).tree, path)
    if (there?.kind === 'folder' && there.trouble.slow) await wait(there.trouble.slow * 1000, signal)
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
    if (open.challenge.old_fingerprint && decision === 'accept') {
      throw new Failure('trust_required', 'the key has changed', { challenge: open.challenge })
    }
    this.challenges.delete(id)
    delete open.connection.key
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

  private emit(event: string, data: object): void {
    const bytes = new TextEncoder().encode(`id: ${++this.count}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`)
    for (const stream of this.streams) stream.enqueue(bytes)
  }

  private breakStreams(): void {
    for (const stream of this.streams) stream.error(new TypeError('network error'))
    this.streams.clear()
  }
}

/** A connection without what only the fake engine may know. */
function shown(connection: FakeConnection): Connection {
  const { id, label, type, root, options, built_in, home, created_at } = connection
  return { id, label, type, root, options, built_in, ...(home !== undefined && { home }), created_at }
}

function form(type: string) {
  const known = forms.find((each) => each.type === type)
  if (known) return known
  const title = providers.find((each) => each.type === type)?.title
  if (title === undefined) throw new Failure('not_found', 'no such provider')
  const help = 'The fake engine does not have the real form of this provider.'
  const field = { help, default: '', required: true, advanced: false, only_choices: false }
  return {
    type,
    title,
    fields: [
      { ...field, name: 'user', kind: 'text' as const, class: 'plain' },
      { ...field, name: 'pass', kind: 'password' as const, class: 'secret' },
    ],
  }
}

/** The filter in an address, where everything is a text. What is neither true nor false stays one, and is refused. */
function filterIn(query: URLSearchParams): TrashFilter {
  const { replaced, ...rest } = Object.fromEntries(query)
  const known: Record<string, boolean> = { true: true, false: false }
  return { ...rest, ...(replaced !== undefined && { replaced: known[replaced] ?? (replaced as never) }) }
}

/** The body as an object. A field that the route does not know is refused, as in the engine. */
function fields<Name extends string>(body: unknown, ...names: Name[]): Partial<Record<Name, unknown>> {
  if (typeof body !== 'object' || body === null) throw new Failure('bad_request', 'a JSON object is required')
  for (const name of Object.keys(body)) {
    if (!(names as string[]).includes(name)) throw new Failure('bad_request', `unknown field "${name}"`)
  }
  return body
}

function checkPath(path: string): void {
  const wrong = path !== '' && path.split(/[/\\]/).some((part) => part === '' || part === '.' || part === '..')
  if (wrong || path.includes('\0')) throw new Failure('bad_request' satisfies Code, `"${path}" is not a valid path`)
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
