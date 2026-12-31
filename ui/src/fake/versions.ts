import type { ErrorPayload, FileVersion, FileVersions, Location, SavedVersion, SaveVersion } from '../engine/types'
import { Failure, payload } from './fail'
import { freeName, join, nameOf } from './moves'
import type { FakeTrash } from './trash'
import { type FakeFile, type FakeNode, file } from './tree'
import type { FakeConnection } from './world'

const mostVersions = 1000
const day = 86_400_000

interface Server {
  open: (place: Location) => FakeNode
  connection: (id: string) => FakeConnection
}

/** The old versions of files. It follows internal/engine/versions.go and what that asks S3 and a Nextcloud. */
export class FakeVersions {
  /** Milliseconds that a version is on its way, on top of `delay`. */
  pause = 0
  private readonly server: Server
  private readonly trash: FakeTrash
  /** For files of which the server says no time. Everybody who asks gets the same one. */
  private readonly began = Date.now()

  constructor(server: Server, trash: FakeTrash) {
    this.server = server
    this.trash = trash
  }

  list(at: Location): FileVersions {
    if (at.path === '') throw new Failure('bad_request', 'only files have old versions; choose one', { field: 'path' })
    const ours = this.trash.oldVersions(at)
    const found = this.kept(at, ours.length > 0)
    const [now, old] = [found.versions.filter(({ current }) => current), found.versions.filter(({ current }) => !current)]
    // Without others, the order in which they were replaced is known.
    const mixed = old.length === 0 ? ours : [...old, ...ours].toSorted((a, b) => Date.parse(b.time ?? '') - Date.parse(a.time ?? ''))
    const all = [...now, ...mixed]
    return { ...found, versions: all.slice(0, mostVersions), complete: all.length <= mostVersions }
  }

  /** Saves a version on this computer. It replaces nothing. */
  save(connection: string, { path = '', version = '', folder = '', name }: Partial<SaveVersion>): SavedVersion {
    const { download_to: downloadTo } = this.server.connection(connection)
    const [to, target] = this.folderFor(folder || downloadTo || '/home/user/Downloads')
    // The list also has what filebridge has replaced at a server that was not asked. Its content is there.
    this.server.open({ connection, path: '' })
    const one = this.list({ connection, path }).versions.find(({ id }) => id === version)
    if (!one) throw new Failure('path_not_found', 'the service does not have this version any more; look at the list again')
    if (one.deleted) {
      throw new Failure('bad_request', 'the file was deleted then, so there is nothing to save; choose another version', { field: 'version' })
    }
    const free = freeName(name ?? savedAs(nameOf(path), one.time), target)
    target.children.set(free, { ...file(one.size), mtime: one.time })
    return { file: `/${join(to, free)}` }
  }

  private folderFor(folder: string) {
    const refuse = (message: string) => new Failure('path_not_found', message, { field: 'folder' })
    if (!folder.startsWith('/')) throw new Failure('bad_request', 'the folder must be a whole path on this computer, which begins with /', { field: 'folder' })
    const path = folder.slice(1)
    let node: FakeNode
    try {
      node = this.server.open({ connection: 'local', path })
    } catch (err) {
      if (!(err instanceof Failure) || err.payload.code !== 'path_not_found') throw err
      throw refuse(`the folder "${folder}" does not exist on this computer; make it, or choose another one`)
    }
    if (node.kind !== 'folder') throw refuse(`"${folder}" is no folder; choose another one`)
    return [path, node] as const
  }

  /** What the service has. `hasOurs` says whether there is something to show without it. */
  private kept(at: Location, hasOurs: boolean): FileVersions {
    const { type, versions } = this.server.connection(at.connection)
    const none = (refused: ErrorPayload): FileVersions => ({ versions: [], complete: true, kept: '', days: null, refused })
    if (type !== 's3' && type !== 'webdav') {
      return none(payload('not_supported', 'so far, filebridge can only ask S3 and Nextcloud for old versions'))
    }
    let node: FakeNode
    try {
      node = this.server.open(at)
    } catch (err) {
      if (!(err instanceof Failure) || err.payload.code !== 'path_not_found') throw err
      const gone = payload('path_not_found', `there is no file "${at.path}"${type === 's3' ? ', and no old version of one' : ''}`)
      if (hasOurs) return none(gone)
      throw new Failure(gone.code, gone.message)
    }
    if (node.kind !== 'file') throw new Failure('bad_request', `"${at.path}" is a folder, and only files have old versions`, { field: 'path' })
    const isKept = type === 'webdav' || versions !== undefined
    return { versions: this.versionsOf(node), complete: true, kept: isKept ? 'yes' : 'no', days: versions?.days ?? null, refused: null }
  }

  /** Makes up the versions that a file has had, the newest first. A file with many of them was deleted once in between. */
  private versionsOf({ size, mtime, earlier = 0 }: FakeFile): FileVersion[] {
    const last = mtime === null ? this.began - day : Date.parse(mtime)
    return Array.from({ length: earlier + 1 }, (_, n) => {
      const deleted = earlier > 9 && n === 3
      return {
        id: `v${earlier - n}-${size}`,
        trash: '',
        size: deleted || size === null ? null : Math.round(size * 0.97 ** (n % 40)),
        time: new Date(last - n * 1.7 * day).toISOString(),
        current: n === 0,
        deleted,
      }
    })
  }
}

/** "report (2026-12-01 10.30.15).txt" */
function savedAs(name: string, time: string | null): string {
  if (time === null) return name
  const at = new Date(time)
  const two = (n: number) => String(n).padStart(2, '0')
  const date = [at.getFullYear(), two(at.getMonth() + 1), two(at.getDate())].join('-')
  const [, base = name, end = ''] = /^(.+?)(\.[^.]*)?$/s.exec(name) ?? []
  return `${base} (${date} ${[at.getHours(), at.getMinutes(), at.getSeconds()].map(two).join('.')})${end}`
}
