import { isTemporary, isTrash } from '../../engine/trash'
import type { Entry, Location, NewTransfer, Source } from '../../engine/types'
import { isWithin } from '../../lib/paths'
import { visibleText } from '../../lib/text'
import { samePlace } from './place'
import type { Row } from './rows'
import type { Rule, SafeRule } from './saved'

/** The rows of one folder that somebody wants to copy, move or delete. */
export interface Picked {
  from: Location
  rows: readonly Row[]
  /** True if everything was selected, but not everything has been read yet. */
  partial?: boolean
}

/** What to do with them. */
export type Task =
  | { operation: 'copy'; target: Location; onConflict: Rule }
  /** Nothing is ever replaced by a move. `seen` are the entries of the target folder that are known, without those that are on their way out. */
  | { operation: 'move'; target: Location; onConflict: SafeRule; seen: readonly Entry[] }
  | { operation: 'delete' }

export const verbs: Record<Task['operation'], { plain: string; past: string; subject: string }> = {
  copy: { plain: 'copy', past: 'copied', subject: 'The copy' },
  move: { plain: 'move', past: 'moved', subject: 'The move' },
  delete: { plain: 'delete', past: 'deleted', subject: 'The deletion' },
}

/** Why this cannot be done with these rows, or null if it can. */
export function refusal({ from, rows, partial }: Picked, task: Pick<Task, 'operation'> & { target?: Location }): string | null {
  const { plain, past } = verbs[task.operation]
  const { target } = task
  // A copy beside the original gets another name.
  if (task.operation === 'move' && target && samePlace(from, target)) return 'The files are in this folder already.'
  if (partial) {
    const verb = plain.slice(0, 1).toUpperCase() + plain.slice(1)
    return `You have selected everything, but this folder is still being read. ${verb} it when the list is complete.`
  }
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
 * first: they stay longer than files.
 */
export function targetHas(seen: readonly Entry[]): string | undefined {
  const good = seen.filter(({ name, path_b64: raw }) => raw === undefined && !isTrash(name) && !isTemporary(name))
  return (good.find(({ kind }) => kind === 'folder') ?? good[0])?.name
}

// The engine takes bodies up to 1 MiB, and 20,000 files with long names are more than that.
const mostBytes = 1_000_000

/**
 * The requests for a task: one, or a few if there are very many files. Rows that the engine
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
  let room = 0
  for (const { entry, problem } of rows) {
    if (problem !== null) continue
    const source = task.operation === 'copy' ? { connection: from.connection, path: entry.path } : sourceOf(from, entry)
    const bytes = encoder.encode(JSON.stringify(source)).length + 1
    let request = requests.at(-1)
    if (!request || bytes > room) {
      request = emptyRequest(task)
      requests.push(request)
      room = limit
    }
    request.sources.push(source)
    room -= bytes
  }
  return { requests, leftOut: rows.filter(({ problem }) => problem !== null) }
}

function emptyRequest(task: Task): NewTransfer {
  const { operation } = task
  if (operation === 'delete') return { operation, sources: [] }
  const { target, onConflict } = task
  const has = operation === 'move' ? targetHas(task.seen) : undefined
  return { operation, sources: [], target, ...(has !== undefined && { target_has: has }), on_conflict: onConflict }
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
