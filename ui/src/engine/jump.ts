import type { Challenge, Connection } from './types'

/** Whether a connection only leads to other servers, such as a bastion. It has no files to show. */
export function isOnlyAWay({ type }: Pick<Connection, 'type'>): boolean {
  return type === 'ssh'
}

/** The connections through which one is reached, from the outside in: the first is the one that this computer signs in to. */
export function wayTo(connection: Pick<Connection, 'options'>, all: readonly Connection[]): Connection[] {
  return follow(connection, (id) => all.find((each) => each.id === id))
}

/** All that a connection needs for its files: the way to it, and if it is built on others those below with their ways. */
export function neededBy(connection: Connection, all: readonly Connection[]): Connection[] {
  const find = (id: string) => all.find((each) => each.id === id)
  return [...new Set([...follow(connection, find), ...under(connection, find)])]
}

/** The connections that need this one, also through others in between: they are reached through it, or built on it. */
export function dependentsOf(id: string, all: readonly Connection[]): readonly Connection[] {
  return waysOf(all).get(id)?.dependents ?? []
}

/**
 * Where a connection stands: those on the way to it, as in `wayTo`, those that need it, and if it is built on others all that it
 * needs itself.
 */
export interface Ways {
  way: readonly Connection[]
  dependents: readonly Connection[]
  below: readonly Connection[]
}

/** The ways of all connections at once, by the id. A list that looks for each of them on its own is slow with a thousand servers. */
export function waysOf(all: readonly Connection[]): ReadonlyMap<string, Ways> {
  const known = new Map(all.map((each) => [each.id, each]))
  const find = (id: string) => known.get(id)
  const ways = new Map(all.map((each) => [each.id, { way: follow(each, find), below: under(each, find), dependents: [] as Connection[] }]))
  for (const each of all) {
    const { way = [], below = [] } = ways.get(each.id) ?? {}
    for (const { id } of new Set([...way, ...below])) if (id !== each.id) ways.get(id)?.dependents.push(each)
  }
  return ways
}

/** All that a connection needs which is built on others: those below, and the ways to them. */
function under({ builds_on: bases }: Connection, find: (id: string) => Connection | undefined): Connection[] {
  const found = new Set<Connection>()
  const look = (id: string) => {
    const next = find(id)
    if (!next || found.has(next)) return
    found.add(next)
    for (const each of follow(next, find)) found.add(each)
    for (const { connection } of next.builds_on) look(connection)
  }
  for (const { connection } of bases) look(connection)
  return [...found]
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

/**
 * Whether the server has shown something else before: another key, a certificate that the user has accepted, or one that this computer has
 * trusted. Somebody else can answer there now, so nobody may say yes out of habit, and only "replace" is a yes.
 */
export const isAnother = ({ old_fingerprint: old, certificate }: Challenge): boolean => old !== undefined || certificate?.question?.word !== undefined

/**
 * Whether the answer to one question is that to another one too: they are about the key of the same server on the same way. The same address can
 * be another server behind another one, and the answer about a certificate counts for one connection.
 */
export function asksTheSame(one: Challenge, other: Challenge): boolean {
  return one.certificate === undefined && other.certificate === undefined && placeOf(one) === placeOf(other)
}

const placeOf = (challenge: Challenge) => [askedServer(challenge), ...(challenge.via ?? []).map(({ address }) => address)].join(' ')
