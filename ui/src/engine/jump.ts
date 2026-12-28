import type { Challenge, Connection } from './types'

/** Whether a connection only leads to other servers, such as a bastion. It has no files to show. */
export function isOnlyAWay({ type }: Pick<Connection, 'type'>): boolean {
  return type === 'ssh'
}

/** The connections through which one is reached, from the outside in: the first is the one that this computer signs in to. */
export function wayTo(connection: Pick<Connection, 'options'>, all: readonly Connection[]): Connection[] {
  return follow(connection, (id) => all.find((each) => each.id === id))
}

/** The connections that are reached through this one, also through others in between. */
export function dependentsOf(id: string, all: readonly Connection[]): readonly Connection[] {
  return waysOf(all).get(id)?.dependents ?? []
}

/** Where a connection stands: those on the way to it, as in `wayTo`, and those that are reached through it. */
export interface Ways {
  way: readonly Connection[]
  dependents: readonly Connection[]
}

/** The ways of all connections at once, by the id. A list that looks for each of them on its own is slow with a thousand servers. */
export function waysOf(all: readonly Connection[]): ReadonlyMap<string, Ways> {
  const known = new Map(all.map((each) => [each.id, each]))
  const ways = new Map(all.map((each) => [each.id, { way: follow(each, (id) => known.get(id)), dependents: [] as Connection[] }]))
  for (const each of all) {
    for (const { id } of ways.get(each.id)?.way ?? []) if (id !== each.id) ways.get(id)?.dependents.push(each)
  }
  return ways
}

function follow({ options }: Pick<Connection, 'options'>, find: (id: string) => Connection | undefined): Connection[] {
  const way = new Set<Connection>()
  let next = find(options['jump']?.value ?? '')
  // The engine allows no circle, but a list that is read in the middle of a change could look like one.
  while (next && !way.has(next)) {
    way.add(next)
    next = find(next.options['jump']?.value ?? '')
  }
  return [...way].toReversed()
}

/** The server that a question is about. Its address can have the way in it too, which `via` says better. */
export function askedServer({ address, via = [] }: Challenge): string {
  return via.length > 0 ? address.replace(/ via .*$/, '') : address
}

/** Whether two questions are about the same server on the same way. The same address can be another server behind another one. */
export function asksTheSame(one: Challenge, other: Challenge): boolean {
  return placeOf(one) === placeOf(other)
}

const placeOf = (challenge: Challenge) => [askedServer(challenge), ...(challenge.via ?? []).map(({ address }) => address)].join(' ')
