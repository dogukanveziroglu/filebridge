import type { ErrorPayload, Location, Source, TransferItem } from '../engine/types'
import { isTemporary, isTrash } from '../engine/trash'
import { formatCount } from '../lib/format'
import { Failure, payload } from './fail'
import { join, nameOf } from './moves'
import { type FakeFolder, type FakeNode, find } from './tree'
import type { FakeConnection } from './world'

// What a move to another connection knows about the things that were chosen, and when it lets them go to the
// trash. The rules are in docs/design/engine.md, "Moving between two connections".

/** One thing that was chosen. First it is copied, and then it goes to the trash beside its old place. */
export interface Original {
  /** What the list of files has when it has stayed, or when something in it was written at the last moment. */
  item: TransferItem
  /** What the client has shown of it. */
  asked: Source
  /** The number of the first row, that of the copy. */
  row: number
  state: 'waits' | 'queued' | 'leaving' | 'done' | 'failed'
  /** Nothing of it is copied: it cannot go, or its name is taken. The list of files says why. */
  out: boolean
  /** Where its copy is, and what everything in it was when it was read. */
  copy: Location | null
  seen: Contents
  /** The items of its files, and the folders of its copy. */
  files: TransferItem[]
  folders: string[]
  /** Those folders were made. */
  made: boolean
  /** The warning that its copy has another name. */
  renamed: string | null
  /** Its id in the trash. */
  entry: string | null
  /** It is in the trash, but nobody could look at it there. */
  unlooked: boolean
}

/** Paths inside of a thing, with the kind, and for files the size and the time. The thing itself is "". */
export type Contents = Map<string, string>

export function newOriginal(item: TransferItem, asked: Source, row: number): Original {
  const nothing = { copy: null, seen: new Map<string, string>(), files: [], folders: [], made: false, renamed: null, entry: null }
  return { item, asked, row, state: 'waits', out: false, unlooked: false, ...nothing }
}

/** Whether a folder is a trash of filebridge, and not only one that has a name like it. */
export function isRealTrash(name: string): boolean {
  return /^\.?filebridge-trash(-\d{4}-\d\d-\d\d_\d{6}_[a-z0-9]{12})?$/i.test(name)
}

/** Whether a trash with something in it is inside of a thing. It goes along, and is not copied. */
export function holdsTrash(node: FakeNode): boolean {
  return node.kind === 'folder' && [...node.children].some(([name, child]) => child.kind === 'folder' && (isRealTrash(name) ? child.children.size > 0 : holdsTrash(child)))
}

/** What a copy says about a folder that it leaves out because of its name. */
export const looksLikeTrash = (name: string) =>
  `"${name}" has a name that filebridge uses for its trash, so it was not copied; give it another name`

/** The kind of a thing, and for a file its size and time. The time of a folder changes with everything in it. */
export function noteOf(node: FakeNode): string {
  return node.kind === 'file' ? `file ${node.size} ${node.mtime}` : node.kind
}

/** Everything in a thing, without a trash. What cannot be read completely is never what it was before. */
export function contentsOf(node: FakeNode, path = '', found: Contents = new Map()): Contents {
  found.set(path, noteOf(node))
  if (node.kind !== 'folder') return found
  if (node.trouble.fails || node.trouble.warnings) found.set(path, 'unknown')
  for (const [name, child] of node.children) {
    if (!(child.kind === 'folder' && isRealTrash(name))) contentsOf(child, join(path, name), found)
  }
  return found
}

/** The same as one text, by which an erase knows that nothing was written since. */
export function sealOf(node: FakeNode): string {
  return JSON.stringify([...contentsOf(node)].toSorted(([a], [b]) => (a < b ? -1 : 1)))
}

const quote = (path: string) => `"${path}"`
/** Something inside of a thing, or for the empty path the thing itself. */
const inThing = (path: string, inside: string) => quote(inside === '' ? path : join(path, inside))

/** Throws if a thing that was chosen cannot go away from its place. Nothing of it is copied then. */
export function mayLeave(node: FakeNode, asked: Source, { type, tree }: FakeConnection): void {
  const { path } = asked
  const isOther =
    (asked.kind !== undefined && asked.kind !== node.kind) ||
    (node.kind === 'file' && ((asked.size !== undefined && asked.size !== node.size) || (asked.mtime !== undefined && asked.mtime !== node.mtime)))
  if (isOther) {
    throw new Failure('changed', `${quote(path)} is not the same any more as when it was chosen, so nothing was done with it; look at it and choose it again`)
  }
  if (node.kind === 'link' || node.kind === 'special') {
    const what = node.kind === 'link' ? 'a symbolic link, and only files and folders' : 'neither a file nor a folder, and only these'
    throw new Failure('cannot_move', `${quote(path)} is ${what} can go to another connection`)
  }
  if (type === 's3') {
    throw new Failure('cannot_move', 'this connection cannot have a trash, so nothing can be taken away from it; copy it, and delete the original with another program')
  }
  const above = find(tree, path.slice(0, Math.max(0, path.lastIndexOf('/'))))
  const stays = (above?.kind === 'folder' && above.trouble.stays) || whyItStays(node)
  if (stays) throw new Failure(stays[0], `${quote(path)} cannot be taken away from there, so nothing of it was copied: ${stays[1]}`)
  checkFile(node, path, path)
}

/** Why something in a thing cannot be taken away from its place, or undefined. */
export function whyItStays(node: FakeNode): FakeFolder['trouble']['stays'] {
  if (node.kind !== 'folder') return undefined
  return node.trouble.stays ?? [...node.children.values()].map(whyItStays).find((why) => why !== undefined)
}

/** Without its size and its time, nobody could tell later whether a file is still what was copied. */
function checkFile(node: FakeNode, path: string, chosen: string): void {
  if (node.kind !== 'file' || (node.size !== null && node.mtime !== null)) return
  const what = node.mtime === null ? `when ${quote(path)} was changed` : `how large ${quote(path)} is`
  throw new Failure('cannot_move', `the server does not say ${what}, so nobody could tell later whether it is still what was copied; copy ${quote(chosen)}, and then delete the original`)
}

/** Throws if something in a folder would not be copied, because then the folder cannot go. */
export function mayGo(folder: FakeFolder, path: string, chosen: string, { type }: FakeConnection): void {
  for (const [name, child] of folder.children) {
    const place = join(path, name)
    const why = whyLeftOut(name, place, child)
    if (why !== null) {
      const text = `nothing of ${quote(chosen)} was copied, because something in it cannot be: ${why.reason}. ${why.help}, and try again. If you copy the folder instead, that is left out, and only the original has it`
      throw new Failure('cannot_move', text, undefined, true)
    }
    checkFile(child, place, chosen)
  }
  const why = folder.trouble.warnings?.join('; ') ?? (type === 'ftp' ? 'An FTP server can leave entries out without saying so.' : null)
  if (why !== null) throw notAllOf(chosen, payload('cannot_move', `the folder ${quote(path)} could not be read completely: ${why}`))
}

/** Why nothing is copied of a thing of which nobody knows everything. */
export const notAllOf = (chosen: string, { code, message, details }: ErrorPayload) =>
  new Failure(code, `nobody can be sure that all of ${quote(chosen)} would be copied, so nothing of it was: ${message.replace(/\.$/, '')}. When that is solved, try again. If you copy it instead, something can be missing there that only the original has`, details)

/** Why something would not be copied, and what helps. A link with another name is still a link. */
function whyLeftOut(name: string, path: string, node: FakeNode): { reason: string; help: string } | null {
  const takeOut = 'Take it out of the folder'
  if (node.kind === 'link') return { reason: `${quote(path)} is a symbolic link`, help: takeOut }
  if (node.kind === 'foreign') return { reason: `${quote(path)} is not encrypted with the password of this folder`, help: takeOut }
  if (node.kind === 'special') return { reason: `${quote(path)} is neither a file nor a folder`, help: takeOut }
  if (node.kind === 'folder' && isTrash(name) && !isRealTrash(name)) {
    return { reason: `${quote(path)} has a name that filebridge uses for its trash`, help: 'Give it another name' }
  }
  return isTemporary(name) ? { reason: `${quote(path)} belongs to a copy that has not ended yet`, help: takeOut } : null
}

/** Why a thing stays because a part of it was not copied, or null. */
export function notCopied({ asked: { path }, files }: Original): Failure | null {
  const missing = files.filter(({ state }) => state !== 'done')
  const [first] = missing
  if (!first) return null
  const [were, those] = missing.length === 1 ? ['was', ''] : ['were', 'such as ']
  const what = `${formatCount(missing.length)} of the ${formatCount(files.length)} files in ${quote(path)}`
  return new Failure('not_copied', `${what} ${were} not copied, ${those}${quote(first.source.path)}, so all of ${quote(path)} stays where it is`)
}

/** The files and folders of a copy that are not at the target any more, or are something else there. */
export function goneFrom({ files, folders }: Original, { type, tree }: FakeConnection): { files: TransferItem[]; folders: string[] } {
  return {
    files: files.filter(({ target, size }) => {
      const there = target && find(tree, target.path)
      return there?.kind !== 'file' || there.size !== size
    }),
    // An object store has no empty folders.
    folders: type === 's3' ? [] : folders.filter((path) => find(tree, path)?.kind !== 'folder'),
  }
}

export function copyIsGone({ asked: { path }, folders }: Original, gone: { files: TransferItem[]; folders: string[] }): Failure {
  const [file, second] = gone.files
  const isFolder = folders.length > 0
  const from = quote(file?.source.path ?? '')
  const what = !file
    ? `the copy of the folder ${quote(gone.folders[0] ?? '')} is not at the target any more`
    : !isFolder
      ? `the copy of ${quote(path)} is not at the target any more, or has another size there`
      : second
        ? `${formatCount(gone.files.length)} files of ${quote(path)} are not at the target any more, or have another size there, such as ${from}`
        : `1 file of ${quote(path)} is not at the target any more, or has another size there, ${from}`
  return new Failure('not_copied', `${what}, so ${quote(path)} stays where it is. To copy ${second ? 'them' : 'it'} once more, try again`)
}

/** Why a thing stays because it is not what was copied, or null. */
export function whyDifferent({ asked: { path }, seen, copy }: Original, now: Contents): Failure | null {
  const [other] = [...now].find(([inside, note]) => seen.get(inside) !== note) ?? []
  if (other !== undefined) {
    // An update of a copy with another name would go into the folder of somebody else.
    const wayOut =
      nameOf(copy?.path ?? '') === nameOf(path)
        ? 'Copy it again with the rule that replaces older files (--update). If that leaves nothing out, look at the copy, and then delete the original'
        : 'Copy it once more, look at the new copy, and then delete the original'
    const what = other === '' ? `${quote(path)} was changed since it was copied, so it` : `${inThing(path, other)} is new, or was changed, since ${quote(path)} was copied, so ${quote(path)}`
    return new Failure('changed', `${what} stays where it is. ${wayOut}`)
  }
  const gone = [...seen.keys()].find((inside) => !now.has(inside))
  if (gone === undefined) return null
  return new Failure('changed', `${inThing(path, gone)} is not there any more since ${quote(path)} was copied, so ${quote(path)} stays where it is. The target still has that file. Look at the copy, and then delete the original`)
}

/** What was written at the last moment, seen in the trash, or null. What is missing there, the copy has. */
export function writtenLate({ asked: { path }, seen }: Original, now: Contents): Failure | null {
  const [late] = [...now].find(([inside, note]) => seen.get(inside) !== note) ?? []
  if (late === undefined) return null
  return new Failure('changed', `${quote(path)} went to the trash, but ${inThing(path, late)} was written at the last moment, and the target does not have that. Put ${quote(path)} back, and copy it again with the rule that replaces older files (--update)`)
}

/** Why a thing stays if the server refuses the rename. Everything of it is at the target by then. */
export const notLetGo = (path: string, why: string) =>
  new Failure('remote_denied', `everything of ${quote(path)} was copied, but it cannot be taken away from there, so it stays where it is: ${why}. Change its rights, and try again`)

/** Why another try of a move would do nothing. */
export const lookFirst = ({ item }: Original) => new Failure('changed', `somebody has to look at what has failed first: ${item.error?.message}`)

export const copyHasGone = (path: string) =>
  new Failure('changed', `${quote(path)} went to the trash, and its copy cannot be seen any more; the two connections may lead to the same place. Put ${quote(path)} back`)

export const notLookedAt = (path: string, { code, message, details }: ErrorPayload) =>
  new Failure(code, `${quote(path)} went to the trash, but nobody could look at it there, or at its copy: ${message}. Look at both before you delete it for good`, details)
