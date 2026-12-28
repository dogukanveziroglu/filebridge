import { keyOfName } from '../../engine/handover'
import { isTemporary, isTrash } from '../../engine/trash'
import type { Entry, Location, NewTransfer, Source } from '../../engine/types'
import { formatCount } from '../../lib/format'
import { isWithin } from '../../lib/paths'
import { visibleText } from '../../lib/text'
import { isReplacing } from '../transfers/words'
import { nameOf, parentOf, placeText, samePlace, stepsTo } from './place'
import type { Row } from './rows'
import type { Rule, SafeRule } from './saved'

/** The rows that somebody wants to copy, move or delete. */
export interface Picked {
  /** The folder of the list. If that shows what a search has found, the rows are in it or anywhere below. */
  from: Location
  rows: readonly Row[]
  /** True if everything was selected, but not everything has been read yet, or found. */
  partial?: boolean | 'search'
}

/** What to do with them. */
export type Task =
  | { operation: 'copy'; target: Location; onConflict: Rule }
  /** A second copy of each, beside it. */
  | { operation: 'copy'; target: null }
  /** Nothing is ever replaced by a move. `seen` are the entries of the target folder that are known, without those that are on their way out. */
  | { operation: 'move'; target: Location; onConflict: SafeRule; seen: readonly Entry[] }
  | { operation: 'delete' }

export const verbs: Record<Task['operation'], { plain: string; past: string; subject: string }> = {
  copy: { plain: 'copy', past: 'copied', subject: 'The copy' },
  move: { plain: 'move', past: 'moved', subject: 'The move' },
  delete: { plain: 'delete', past: 'deleted', subject: 'The deletion' },
}

/** Without those that go along with a folder among them. A search finds a folder and what is in it, and nothing must go or count twice. */
export function withoutNested(rows: readonly Row[]): readonly Row[] {
  let own = known.get(rows)
  if (!own) known.set(rows, (own = leaveNested(rows)))
  return own
}

// Everything that is dragged asks for it with each move of the pointer, and that can be 10,000 hits.
const known = new WeakMap<readonly Row[], readonly Row[]>()

function leaveNested(rows: readonly Row[]): readonly Row[] {
  const folders = new Set(rows.filter(({ entry, problem }) => entry.kind === 'folder' && problem === null).map(({ entry }) => entry.path))
  return folders.size === 0 ? rows : rows.filter(({ entry }) => !stepsTo(parentOf(entry.path)).some((above) => folders.has(above)))
}

/** The folder that something is in. What a search has found is not directly in the folder of the list. */
const folderOf = (from: Location, { path }: Entry): Location => ({ ...from, path: parentOf(path) })

/** Whether all of it is directly in a folder already. */
export function areIn({ from, rows }: Picked, target: Location): boolean {
  const own = withoutNested(rows)
  return own.length > 0 && own.every(({ entry }) => samePlace(folderOf(from, entry), target))
}

/** Each folder needs a transfer of its own for second copies, and nobody could follow very many. */
const mostFolders = 100

/** Why this cannot be done with these rows, or null if it can. */
export function refusal(picked: Picked, task: Pick<Task, 'operation'> & { target?: Location | null }): string | null {
  const { from, partial } = picked
  const { plain, past } = verbs[task.operation]
  const { target } = task
  const isMove = task.operation === 'move'
  // A copy beside the original gets another name.
  if (isMove && target && areIn(picked, target)) return 'The files are in this folder already.'
  if (partial) {
    const verb = plain.slice(0, 1).toUpperCase() + plain.slice(1)
    return `You have selected everything, but ${partial === 'search' ? 'the search still goes on' : 'this folder is still being read'}. ${verb} it when the list is complete.`
  }
  const rows = withoutNested(picked.rows)
  const folders = target === null ? new Set(rows.map(({ entry }) => parentOf(entry.path))).size : 0
  if (folders > mostFolders) return `These are in ${formatCount(folders)} folders, and second copies can be made in ${mostFolders} at a time. Select fewer.`
  // They would only get other names there.
  const there = isMove && target ? rows.find(({ entry }) => samePlace(folderOf(from, entry), target)) : undefined
  if (there) return `"${visibleText(there.entry.name)}" is in this folder already. Leave it out to move the others.`
  const itself =
    from.connection === target?.connection &&
    rows.find(({ entry }) => entry.kind === 'folder' && isWithin(entry.path, target.path))
  return itself ? `The folder "${visibleText(itself.entry.name)}" cannot be ${past} into itself.` : null
}

/**
 * A row as the engine is asked for it. What the list has shown of it goes along with a move or a
 * delete: if something else has the name when the transfer begins, the engine leaves that alone. The
 * time of a folder stays out of it. It changes with everything that comes and goes inside, also when
 * filebridge puts something into the trash there, and the folder is still the same.
 */
export function sourceOf({ connection }: Location, { path, kind, size, mtime }: Entry): Source {
  const time = kind === 'folder' ? null : mtime
  return { connection, path, kind, ...(size !== null && { size }), ...(time !== null && { mtime: time }) }
}

/**
 * The name of something in the target folder. The engine looks for it before it moves anything,
 * because without it the folder can be the empty one below a disk that is not mounted. Folders come
 * first: they stay longer than files. The engine knows no name of what is foreign, and would wait for it for ever.
 */
export function targetHas(seen: readonly Entry[]): string | undefined {
  const good = seen.filter(({ name, kind, path_b64: raw }) => kind !== 'foreign' && raw === undefined && !isTrash(name) && !isTemporary(name))
  return (good.find(({ kind }) => kind === 'folder') ?? good[0])?.name
}

// The engine takes bodies up to 1 MiB, and 20,000 files with long names are more than that.
const mostBytes = 1_000_000

/**
 * The requests for a task: one for each folder that gets something, or a few if there are very many files. Rows that the engine
 * cannot be asked for exactly are not in them. Taking another file with the same name instead,
 * and calling that done, would be worse than leaving it out.
 */
export function requestsFor(
  { from, rows }: Picked,
  task: Task,
  limit = mostBytes,
): { requests: NewTransfer[]; leftOut: Row[] } {
  const encoder = new TextEncoder()
  const requests: NewTransfer[] = []
  /** The last request for each place, and how much it can still take. */
  const last = new Map<string, { request: NewTransfer; room: number }>()
  const has = task.operation === 'move' ? targetHas(task.seen) : undefined
  const own = withoutNested(rows)
  for (const { entry, problem } of own) {
    if (problem !== null) continue
    const source = task.operation === 'copy' ? { connection: from.connection, path: entry.path } : sourceOf(from, entry)
    const bytes = encoder.encode(JSON.stringify(source)).length + 1
    const goal = goalOf(task, folderOf(from, entry))
    const key = `${goal.target && placeText(goal.target)} ${goal.on_conflict}`
    let to = last.get(key)
    if (!to || bytes > to.room) {
      to = { request: { operation: task.operation, sources: [], ...goal, ...(has !== undefined && { target_has: has }) }, room: limit }
      last.set(key, to)
      requests.push(to.request)
    }
    to.request.sources.push(source)
    to.room -= bytes
  }
  return { requests, leftOut: own.filter(({ problem }) => problem !== null) }
}

/**
 * Why these requests cannot be sent together, or null. Within one transfer, the engine leaves out the second of two things with one name. But if
 * they are in two, the one that replaces files could take what the other has just brought, or make a second copy of the wrong file.
 */
export function clashOf(requests: readonly NewTransfer[]): string | null {
  const brought = new Map<string, { request: NewTransfer; replaces: boolean }>()
  for (const request of requests) {
    const { target, operation, on_conflict: rule, sources } = request
    if (!target || !rule || requests.length === 1) continue
    const replaces = isReplacing({ operation: operation ?? 'copy', on_conflict: rule })
    for (const { path } of sources) {
      const key = `${placeText(target)} ${keyOfName(nameOf(path))}`
      const other = brought.get(key)
      if (other && other.request !== request && (other.replaces || replaces)) {
        return `You have selected two with the name "${visibleText(nameOf(path))}", and one could replace the other. Copy them one after the other.`
      }
      brought.set(key, { request, replaces })
    }
  }
  return null
}

/** Where something in `folder` goes, and what happens if its name is taken there. */
function goalOf(task: Task, folder: Location): Pick<NewTransfer, 'target' | 'on_conflict'> {
  const { operation } = task
  if (operation === 'delete') return {}
  // In its own folder, a copy can only be a second one, whatever is chosen for names that exist.
  if (operation === 'copy' && (task.target === null || samePlace(task.target, folder))) return { target: folder, on_conflict: 'keep_both' }
  return { target: task.target, on_conflict: task.onConflict }
}

/** What to tell the user about rows that were left out. */
export function leftOutText(rows: readonly Row[], operation: Task['operation']): string {
  const [first] = rows
  if (!first) return ''
  const { plain, past } = verbs[operation]
  const name = `"${visibleText(first.entry.name)}"`
  const what = rows.length === 1 ? `${name} was not ${past}` : `${name} and ${rows.length - 1} more were not ${past}`
  const why = [
    rows.some(({ problem }) => problem === 'bytes') &&
      `filebridge can ${plain} names that are not valid text only with the folder that they are in`,
    rows.some(({ problem }) => problem === 'twice') &&
      'filebridge cannot tell entries with the same name in one folder apart',
  ].filter((part) => part !== false)
  return `${what}: ${why.join(', and ')}.`
}

/** What is wrong with a new name, or null. `others` are the names that the folder has. */
export function nameProblem(name: string, others: ReadonlySet<string>): string | null {
  if (name.trim() === '') return 'Type a name.'
  if (name.includes('/')) return 'A name cannot contain a slash.'
  if (name === '.' || name === '..') return 'This name has a meaning of its own in every folder.'
  if (isTrash(name)) return 'filebridge needs this name for its trash.'
  if (isTemporary(name)) return 'filebridge uses such names for copies that are not finished.'
  return others.has(name) ? nameTaken : null
}

export const nameTaken = 'There is already something with this name here.'
