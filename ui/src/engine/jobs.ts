import { visibleText } from '../lib/text'
import type { Connection, Job, Location, NewJob, Run, RunGroup, Side } from './types'

/** What a job has of the fields that only later slices use, see docs/design/sync.md, section 12. */
export const inOneDirection = { mode: 'copy', keep_both: false, schedule: null, keep: null } as const satisfies Partial<NewJob>

export const otherSide = (side: Side): Side => (side === 'a' ? 'b' : 'a')

const labelOf = (id: string, connections: readonly Connection[] | null) => connections?.find((each) => each.id === id)?.label ?? 'Unknown connection'

/** A path of this computer as people write it. On Windows, it begins with a drive. */
const onThisComputer = (path: string) => (/^[a-z]:$/i.test(path) ? `${path}/` : /^[a-z]:\//i.test(path) ? path : `/${path}`)

/**
 * How sentences call the two sides, by the same rule as internal/jobs/sides.go: by the last name of the folder and by the connection. If both
 * would have one name, by the whole paths. The names are safe to show.
 */
export function sideNames({ a, b }: Record<Side, Location>, connections: readonly Connection[] | null): Record<Side, string> {
  const short = ({ connection, path }: Location) => {
    const name = path.slice(path.lastIndexOf('/') + 1)
    if (connection === 'local') return name === '' ? '/' : name
    const label = labelOf(connection, connections)
    return name === '' ? `all of ${label}` : `${name} (${label})`
  }
  const long = ({ connection, path }: Location) => (connection === 'local' ? onThisComputer(path) : `${labelOf(connection, connections)}:${path}`)
  for (const nameOf of [short, long]) if (nameOf(a) !== nameOf(b)) return { a: visibleText(nameOf(a)), b: visibleText(nameOf(b)) }
  return { a: visibleText(`${a.connection}:${a.path}`), b: visibleText(`${b.connection}:${b.path}`) } // two connections with one name
}

/** The groups whose files go away or get another content if their step is done. */
export const deletes: ReadonlySet<RunGroup> = new Set(['gone', 'only_there'])
export const replaces: ReadonlySet<RunGroup> = new Set(['changed', 'older', 'other_changed', 'unclear'])

/** Whether a run is at work, or could go on. A plan that waits for a person is in nobody's way. */
export const isAtWork = ({ state }: Pick<Run, 'state'>): boolean => state === 'looking' || state === 'working' || state === 'paused'

/**
 * The runs that have changed something and have ended or were paused after that, as one text. Whoever shows what is in a folder or in the trash reads it again
 * with another text: the transfers of a run are in no list, and tell nothing.
 */
export const workedText = (jobs: readonly Job[]): string =>
  jobs
    .flatMap(({ last_run: run }) => (run !== null && (run.state === 'ended' || run.state === 'paused') && run.steps.done + run.steps.failed > 0 ? `${run.id} ${run.state} ${run.steps.done}` : []))
    .join()

/** Whether a run waits for something that only the user can do. */
export const waitsForUser = ({ state, reason }: Pick<Run, 'state' | 'reason'>): boolean => state !== 'ended' && reason !== null && !reason.retryable && reason.code !== 'in_use'

/**
 * The jobs that need somebody. A comparison that nobody has saved is only among them while it waits for something, such as a password: what it has
 * left is over with it.
 */
export const needing = (jobs: readonly Job[] | null): readonly Job[] => (jobs ?? []).filter(({ name, needs }) => needs === 'waits' || (name !== '' && needs !== ''))
