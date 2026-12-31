import type { ErrorPayload, LinkOffer, LinksAt, MadeLink, NewLink, SharedLink } from '../engine/types'
import { isInTrash } from '../engine/trash'
import { Failure } from './fail'
import { isWithin } from './moves'
import { find } from './tree'
import type { FakeConnection } from './world'

const longest = 7 * 86_400

/** The links to files in S3. It follows internal/links, internal/rcl/share/s3.go and internal/engine/services.go. */
export class FakeLinks {
  /** What the service answers to the first visit of a new link, if it does not open the file. */
  refuses: ErrorPayload | null = null
  private readonly connection: (id: string) => FakeConnection
  private held: MadeLink[] = []
  private count = 0

  constructor(connection: (id: string) => FakeConnection) {
    this.connection = connection
  }

  /** The newest first. An address is in no list. */
  list(connection: string | null, path: string | null): MadeLink[] {
    if (connection !== null) this.connection(connection)
    const isThere = (link: MadeLink) => path === null || isWithin(path, link.path) || isWithin(link.path, path)
    this.held = this.held.filter(({ ends }) => ends === null || Date.parse(ends) > Date.now())
    return this.held.filter((link) => (connection === null || link.connection === connection) && isThere(link))
  }

  at(id: string, path: string, kind: string): LinksAt {
    const none = { opens: [], longest: 0, must_end: false, key_ends: false, removable: false, pays: false }
    let offer: LinkOffer
    try {
      offer = this.offer(id, path, kind)
    } catch (err) {
      if (!(err instanceof Failure) || err.payload.code !== 'not_supported') throw err
      return { offer: { ...none, refused: err.payload }, links: [], known: false }
    }
    const links = this.list(id, path).filter((link) => link.path === path)
    return { offer, links: links.map((link) => ({ id: link.id, address: '', path, opens: 'anyone', ends: link.ends, warnings: [] })), known: false }
  }

  make(id: string, { path = '', kind, opens = '', ends = null }: Partial<NewLink>): SharedLink {
    const offer = this.offer(id, path, kind ?? '')
    if (!offer.opens.includes(opens)) throw new Failure('bad_request', 'say who can open the link; here that can be: anyone', { field: 'opens' })
    if (ends === null) {
      throw new Failure('not_supported', 'a link of this connection has to have an end; say until when it shall work', { field: 'ends' })
    }
    const now = Date.now()
    const most = now + longest * 1000
    if (Date.parse(ends) <= now) throw new Failure('bad_request', 'the link would have ended already; choose a later time', { field: 'ends' })
    if (Date.parse(ends) > most + 600_000) {
      throw new Failure('not_supported', 'a link of this connection can work for at most 7 days; choose an earlier end', { field: 'ends' })
    }
    if (this.refuses) throw new Failure(this.refuses.code, this.refuses.message)
    // A signature counts whole seconds, and the link never works for longer than somebody wants.
    const end = new Date(Math.floor(Math.min(Date.parse(ends), most) / 1000) * 1000).toISOString()
    const { options } = this.connection(id)
    const server = options['endpoint']?.value ?? 'https://s3.example.net'
    const isHere = new URL(server).hostname === 'localhost'
    const link: MadeLink = {
      id: `l_new${(++this.count).toString(36).padStart(9, 'a')}`,
      connection: id,
      path,
      kind: 'file',
      ends: end,
      removable: false,
      created_at: new Date(now).toISOString(),
    }
    this.held.unshift(link)
    const warnings = [
      ...(offer.pays ? [] : [`This link only works ${isHere ? 'on this computer' : 'inside of your network'}.`]),
      ...(server.startsWith('http://') && !isHere ? ['Everybody on the way can read the file.'] : []),
    ]
    const address = `${server}/${path.split('/').map(encodeURIComponent).join('/')}?until=${end}&made-up=${this.count}`
    return { id: link.id, address, path, opens, ends: end, warnings }
  }

  forget(connection: string): void {
    this.held = this.held.filter((link) => link.connection !== connection)
  }

  private offer(id: string, path: string, kind: string): LinkOffer {
    const { type, can, tree, options } = this.connection(id)
    const refuse = (why: string) => new Failure('not_supported', why)
    if (type !== 's3') throw refuse('so far, filebridge can only make links to files in S3')
    if (!can.includes('links')) throw refuse('this connection has no access key, and without one nobody can make a link')
    if (path === '') throw refuse('a whole connection cannot be shared; choose a file in it')
    if (isInTrash(path)) throw refuse(`"${path}" is in the trash; put it back, and then share it`)
    const node = find(tree, path)
    if (kind === 'folder' || (kind === '' && node?.kind === 'folder')) {
      throw refuse(`S3 has no links to folders; share the files in "${path}" one by one, or pack them into one file`)
    }
    if (node?.kind !== 'file') throw new Failure('path_not_found', `there is no file "${path}"`)
    const { hostname } = new URL(options['endpoint']?.value ?? 'https://s3.example.net')
    return {
      refused: null,
      opens: ['anyone'],
      longest,
      must_end: true,
      key_ends: options['session_token'] !== undefined,
      removable: false,
      pays: hostname.includes('.'),
    }
  }
}
