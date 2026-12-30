import type { Drop, DropFolder, DropPiece, NewDrop, NewTransfer, SendDrop, Transfer } from '../engine/types'
import { isInTrash } from '../engine/trash'
import { formatBytes } from '../lib/format'
import { Failure } from './fail'
import { checkName, join, makeFolder, nameOf, parentOf } from './moves'
import { type FakeFolder, find, folder } from './tree'

const mostFiles = 100_000
const mostBytes = 4 << 20
/** The folder of the engine on this computer in which the files wait until they are copied. */
const incoming = 'home/user/filebridge/.incoming'

interface Held {
  request: NewDrop
  files: Map<number, DropPiece & { have: number }>
  /** By its path, as a server sees it that does not tell the case: the number of a file, or 0 for a folder. */
  taken: Map<string, number>
  tree: FakeFolder
}

export interface DropDisk {
  /** The disk of this computer. */
  tree: FakeFolder
  create: (request: NewTransfer, origin: string) => Transfer
  transfers: () => readonly Transfer[]
}

const key = (path: string) => path.normalize('NFC').toLowerCase()

/** What a page hands over to the fake engine. It keeps no content, only names, sizes and times. */
export class FakeDrops {
  /** How many bytes the disk of this computer still takes. */
  room = Number.POSITIVE_INFINITY
  private readonly open = new Map<string, Held>()
  private readonly disk: DropDisk
  private count = 0

  constructor(disk: DropDisk) {
    this.disk = disk
  }

  create(request: NewDrop): Drop {
    const { target, files, bytes, on_conflict: rule = 'keep_both' } = request
    const refuse = (field: string, message: string) => new Failure('bad_request', message, { field })
    if (!['keep_both', 'skip', 'replace', 'update'].includes(rule)) throw refuse('on_conflict', `unknown rule "${rule}"`)
    if (isInTrash(target.path)) throw refuse('target', `"${target.path}" is in a trash; choose another folder`)
    if (!(files >= 0 && files <= mostFiles)) throw refuse('files', `These are ${files} files, and a page can hand over ${mostFiles} at most.`)
    if (bytes > this.room) {
      throw new Failure('no_room', `These files have ${formatBytes(bytes)}, and there is only room for ${formatBytes(this.room)} on the disk of this computer, where filebridge keeps them until they are copied. Make room there, or open their folder in a pane and copy them from there.`)
    }
    const id = `d_fake_${(++this.count).toString(36).padStart(12, 'a')}`
    const tree = folder({}, {}, 0)
    makeFolder(this.disk.tree, incoming).children.set(id, tree)
    this.open.set(id, { request, files: new Map(), taken: new Map(), tree })
    return { id }
  }

  /** A piece of a file. `length` is all that is left of its content. */
  write(id: string, piece: DropPiece, length: number): void {
    const { request, files, taken, tree } = this.held(id)
    const { n, path, from, size, mtime } = piece
    if (!(n >= 1 && n <= request.files)) throw new Failure('bad_request', `the number of a file must be from 1 to ${request.files}`, { field: 'n' })
    if (length > mostBytes) throw new Failure('bad_request', `the request body is larger than ${mostBytes} bytes`)
    if (!(from >= 0 && from + length <= size)) throw new Failure('bad_request', `this piece is not in a file of ${size} bytes`, { field: 'size' })
    if (Number.isNaN(Date.parse(mtime))) throw new Failure('bad_request', 'mtime must be a time such as 2026-12-23T10:00:00Z', { field: 'mtime' })
    const old = files.get(n)
    if (old ? old.path !== path || old.size !== size || old.mtime !== mtime || from > old.have : from > 0) {
      throw new Failure('changed', `Something is missing in "${path}", or it is another file.`)
    }
    if (!old) this.isFree(taken, path)
    if (from + length > (old?.have ?? 0)) this.room -= from + length - (old?.have ?? 0)
    if (this.room < 0) {
      this.room = 0
      throw new Failure('no_room', 'The disk of this computer is full. Make room, and try it again.')
    }
    this.addFolders(taken, parentOf(path))
    taken.set(key(path), n)
    files.set(n, { ...piece, have: Math.max(old?.have ?? 0, from + length) })
    makeFolder(tree, parentOf(path)).children.set(nameOf(path), { kind: 'file', size, mtime })
  }

  makeFolder(id: string, { path }: DropFolder): void {
    const { taken, tree } = this.held(id)
    if (taken.get(key(path)) !== 0) this.isFree(taken, path)
    this.addFolders(taken, path)
    makeFolder(tree, path)
  }

  /** A second call gives the same transfer, because the page can have lost the answer. */
  send(id: string, { files: count }: SendDrop): Transfer {
    const sent = this.transferOf(id)
    if (sent) return sent
    const { request, files, tree } = this.held(id)
    const whole = [...files.values()].filter(({ have, size }) => have === size)
    if (whole.length !== count) throw new Failure('changed', `The page has handed over ${count} files, and ${whole.length} of them are here. Nothing was copied.`)
    for (const { path, have, size } of files.values()) {
      const above = have < size && find(tree, parentOf(path))
      if (above && above.kind === 'folder') above.children.delete(nameOf(path))
    }
    if (tree.children.size === 0) throw new Failure('bad_request', 'there is nothing in this drop', { field: 'files' })
    const { target, target_has, on_conflict = 'keep_both' } = request
    const sources = [...tree.children.keys()].map((name) => ({ connection: 'local', path: join(`${incoming}/${id}`, name) }))
    const transfer = this.disk.create({ sources, target, on_conflict, ...(target_has !== undefined && { target_has }) }, `drop:${id}`)
    this.open.delete(id)
    return transfer
  }

  remove(id: string): void {
    const sent = this.transferOf(id)
    if (sent) throw new Failure('in_use', 'These files are on their way already. Cancel their transfer instead.', { transfer: sent.id })
    this.open.delete(id)
    this.clean(id)
  }

  /** How many are still handed over for a connection. */
  for(connection: string): number {
    return [...this.open.values()].filter(({ request }) => request.target.connection === connection).length
  }

  /** What happens when a transfer has changed: its files are not needed any more, unless something has failed. */
  tidy({ origin, state, files }: Transfer): void {
    if (origin !== '' && (state === 'cancelled' || (state === 'finished' && files.failed === 0))) this.clean(origin.slice('drop:'.length))
  }

  /** What happens when the engine starts again. */
  forget(): void {
    for (const id of this.open.keys()) this.remove(id)
  }

  /** The names that are kept now. */
  get kept(): string[] {
    const all = find(this.disk.tree, incoming)
    return all?.kind === 'folder' ? [...all.children.keys()] : []
  }

  private clean(id: string): void {
    const all = find(this.disk.tree, incoming)
    if (all?.kind === 'folder') all.children.delete(id)
  }

  private held(id: string): Held {
    const held = this.open.get(id)
    if (!held) throw new Failure('not_found', 'The engine does not have these files any more. Choose them once more.')
    return held
  }

  private transferOf(id: string): Transfer | undefined {
    return this.disk.transfers().find(({ origin }) => origin === `drop:${id}`)
  }

  private isFree(taken: Held['taken'], path: string): void {
    for (const name of path.split('/')) checkName(name)
    for (let above = path; above !== ''; above = parentOf(above)) {
      const n = taken.get(key(above))
      if (n !== undefined && (n > 0 || above === path)) {
        throw new Failure('exists', `Something else in this drop has the name "${above}" already.`, { field: 'path' })
      }
    }
  }

  private addFolders(taken: Held['taken'], path: string): void {
    for (let each = path; each !== ''; each = parentOf(each)) taken.set(key(each), 0)
  }
}
