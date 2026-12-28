import type { EngineClient } from '../../engine/client'
import type { TrashEntry } from '../../engine/types'

// An erase can find something else at the place of an entry. Whoever chooses that again, or a folder around it, has to read
// of it first: the engine takes the choice as the answer of somebody who has looked.

/** Whether something is at the place of an entry that nobody has chosen. */
export function hasNews({ problem }: Pick<TrashEntry, 'problem'>): boolean {
  return problem?.code === 'changed'
}

/** What a question says about the news of these entries, as the engine wants to hear it. */
export function readIn(entries: readonly TrashEntry[]): Record<string, string> {
  // The other problems would only make the request too large, after a disk was away for example.
  return Object.fromEntries(entries.filter(hasNews).map(({ id, problem }) => [id, problem?.message ?? '']))
}

/**
 * These entries as the engine has them, and apart from them everything inside of them that has news: nobody has chosen that. The
 * page can have read only a part of the list, so this reads all of it.
 */
export async function withNews(
  client: EngineClient,
  entries: readonly TrashEntry[],
): Promise<{ entries: TrashEntry[]; inside: TrashEntry[] }> {
  const all: TrashEntry[] = []
  for (const connection of new Set(entries.map((entry) => entry.connection))) {
    for (let cursor: string | null | undefined; cursor !== null; ) {
      const page = await client.trash({ connection, cursor: cursor ?? null })
      all.push(...page.entries)
      cursor = page.next
    }
  }
  const ids = new Set(entries.map(({ id }) => id))
  const chosen = all.filter(({ id }) => ids.has(id))
  const isInside = ({ connection, place }: TrashEntry) =>
    chosen.some((other) => other.holds > 0 && other.connection === connection && place.startsWith(`${other.place}/`))
  return { entries: chosen, inside: all.filter((entry) => !ids.has(entry.id) && hasNews(entry) && isInside(entry)) }
}
