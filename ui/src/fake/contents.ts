import type { Checksum, Entry, Info, Location, Preview } from '../engine/types'
import { Failure, payload } from './fail'
import { nameOf } from './moves'
import type { FakeFile, FakeNode } from './tree'
import type { FakeVersions } from './versions'
import type { FakeConnection } from './world'

interface Disk {
  open: (place: Location) => FakeNode
}

const mostPicture = 20 * 2 ** 20
const first = 256 * 2 ** 10

/** What is in the files of the fake engine. It follows internal/engine/contents.go, but the name says what a file is, unless it has a content. */
export class FakeContents {
  /** Milliseconds that every look into a file takes, on top of `delay`. */
  pause = 0
  /** The paths that somebody has asked for, also if nobody has waited for the answer. */
  readonly asked: string[] = []
  private readonly disk: Disk
  private readonly versions: FakeVersions

  constructor(disk: Disk, versions: FakeVersions) {
    this.disk = disk
    this.versions = versions
  }

  async preview(connection: string, query: URLSearchParams, signal: AbortSignal | null): Promise<ArrayBuffer> {
    const path = query.get('path') ?? ''
    this.asked.push(path)
    await pauseFor(this.pause, signal)
    const version = query.get('version')
    const node = version === null ? this.file({ connection, path }, query) : this.version({ connection, path }, version)
    const [shown, content] = judge(nameOf(path), node)
    const head: Preview = { ...shown, size: node.size, mtime: node.mtime, bytes: content.length }
    const line = new TextEncoder().encode(`${JSON.stringify(head)}\n`)
    const all = new Uint8Array(line.length + content.length)
    all.set(line)
    all.set(content, line.length)
    return all.buffer
  }

  info({ id, type, root, builds_on }: Pick<FakeConnection, 'id' | 'type' | 'root'> & { builds_on?: unknown }, path: string): Info {
    const node = this.disk.open({ connection: id, path })
    const isOnDisk = type === 'local' || type === 'sftp'
    const isFile = node.kind === 'file'
    const encrypted = type === 'crypt' && builds_on !== undefined
    const entry: Entry = { name: nameOf(path) || 'All', path, kind: node.kind, size: isFile ? node.size : null, mtime: node.mtime }
    return {
      ...entry,
      shown: type === 'local' ? `/${path}` : [root.replace(/\/$/, ''), path].filter(Boolean).join('/'),
      leads_to: node.kind === 'link' ? '../elsewhere' : '',
      mode: isOnDisk ? (isFile ? 'rw-r--r--' : 'rwxr-xr-x') : '',
      owner: isOnDisk ? (type === 'local' ? 'ada' : '1000') : '',
      group: isOnDisk ? (type === 'local' ? 'ada' : '1000') : '',
      created: type === 's3' && isFile ? node.mtime : null,
      read: isOnDisk ? node.mtime : null,
      type: type === 's3' && isFile ? 'application/octet-stream' : '',
      hashes: type === 's3' && isFile ? { MD5: '9e107d9d372bb6826bd81d3542a419d6' } : {},
      more: type === 's3' && isFile ? { tier: 'STANDARD' } : {},
      encrypted,
    }
  }

  async checksum(connection: string, query: URLSearchParams, signal: AbortSignal | null): Promise<Checksum> {
    this.file({ connection, path: query.get('path') ?? '' }, query)
    await pauseFor(this.pause, signal)
    return { sha256: 'd7a8fbb307d7809469ca9abcb0082e4f8d5651e46d3cdb762d02d0bf37c9e592' }
  }

  private file(at: Location, query: URLSearchParams): FakeFile {
    const node = this.disk.open(at)
    if (node.kind !== 'file') throw new Failure('bad_request', `"${at.path}" is no file that anybody can read`, { field: 'path' })
    const [size, mtime] = [query.get('size'), query.get('mtime')]
    if ((size !== null && Number(size) !== node.size) || (mtime !== null && mtime !== node.mtime)) {
      throw new Failure('changed', 'the file is another one by now than the one that was listed')
    }
    return node
  }

  private version(at: Location, id: string): FakeFile {
    const one = this.versions.list(at).versions.find((each) => each.id === id)
    if (!one) throw new Failure('path_not_found', 'the service does not have this version any more; look at the list again')
    return { kind: 'file', size: one.size, mtime: one.time }
  }
}

type Shown = Omit<Preview, 'size' | 'mtime' | 'bytes'>

const nothing: Shown = { kind: 'nothing', format: '', width: 0, height: 0, moves: false, whole: true, refused: null }
const refuse = (message: string, format = ''): [Shown, Uint8Array] => [{ ...nothing, format, refused: payload('not_supported', message) }, new Uint8Array()]

function judge(name: string, { size, content }: FakeFile): [Shown, Uint8Array] {
  const end = /\.([^.]+)$/.exec(name)?.[1]?.toLowerCase() ?? ''
  if (size === 0) return refuse('this file is empty')
  if (content instanceof Uint8Array || (content === undefined && ['png', 'jpg', 'jpeg', 'gif', 'webp'].includes(end))) {
    if ((size ?? 0) > mostPicture) return refuse(`this picture is larger than ${mostPicture / 2 ** 20} MB, so it was not loaded for a preview`, 'png')
    return [{ ...nothing, kind: 'picture', format: 'png', width: 64, height: 48, moves: end === 'gif' }, content ?? landscape()]
  }
  const film = { mp4: 'a film', mov: 'a film', mkv: 'a film', mp3: 'a sound', pdf: 'a PDF document', zip: 'a ZIP archive, or a document that is packed like one' }[end]
  if (content === undefined && film !== undefined) return refuse(`this is ${film}, and filebridge shows only pictures and texts`, film)
  if (content === undefined && !['txt', 'md', 'log', 'html', 'svg', 'css', 'js', 'json', 'csv', 'conf', 'yml', 'sh', ''].includes(end)) {
    return refuse('filebridge does not know what this is; it is neither a PNG, JPEG, GIF or WebP picture nor a text in UTF-8 or UTF-16')
  }
  const line = `This is a line of ${name}.\n`
  const text = content ?? line.repeat(Math.ceil(Math.min(size ?? 0, first) / line.length))
  const bytes = new TextEncoder().encode(text)
  return [{ ...nothing, kind: 'text', format: 'UTF-8', whole: (size ?? 0) <= bytes.length }, bytes]
}

/** A real picture: a hill below a sun, 64 × 48 pixels. */
function landscape(): Uint8Array {
  const text = atob(
    'iVBORw0KGgoAAAANSUhEUgAAAEAAAAAwCAIAAAAuKetIAAABV0lEQVR42u3PSUsDQRQE4Pp1nv05QUQkiIiIiIiIiIiIiIgEiTHGGPd93y+e60d48jAgw8z4prP0vDxo+G7Nq65CqUrTMLRL0zBco2kY2aNpGK3TNJT3aRrGGjQN4wc0DRNN9oOf71KayyEmD6kus30k9xZTLeoS2kfkc0wfUVFu+4iQgJljKnIcICRg9oSKHAcICZg7pSLHAUIC5s+oyHGAkICFcypyHCAkYPGCihwHCAlYuqSu3PbyOZavqE5on3uLlWv2g8z2LodYvaFpWLulaVi/o2nYuKdp2HxgwQbKg4J207D1yGLIvRPcY7H9RN/aqh7nEo7KM73quP0fOR87L/Sk++px//2C6it96G37SOZHiN5qb+wVH9XjEt8h/lZ/Z5d8t0/3ROKt8cHOFFM9XRWZb81Puiu+ehyEt9YXZbrV8weYEAaEAWFAGBAGhAFhQBjQhV/tCAj8mnKifQAAAABJRU5ErkJggg==',
  )
  return Uint8Array.from(text, (char) => char.charCodeAt(0))
}

function pauseFor(ms: number, signal: AbortSignal | null): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason)
    const timer = setTimeout(resolve, ms)
    signal?.addEventListener('abort', () => {
      clearTimeout(timer)
      reject(signal.reason)
    })
  })
}
