import { isBuilt } from '../../engine/lens'
import type { Connection } from '../../engine/types'
import { fold } from '../../lib/match'
import { nameOrder } from '../files/rows'
import { serverOf } from './texts'

// The commands have the same orders and the same rules, see cmd/filebridge/details.go.
export const orders = ['name', 'server', 'type', 'used'] as const
export type Order = (typeof orders)[number]

/** What the list leaves out. An empty text means nothing. */
export interface Filter {
  text: string
  /** The name of a group. */
  group: string
}
export const noFilter: Filter = { text: '', group: '' }

const compare = nameOrder(navigator.languages)
const emptyLast = (a: string, b: string) => Number(a === '') - Number(b === '') || compare(a, b)

/**
 * The same for two names of one group: only the case is different. The four Turkish i count as one letter, because they
 * are paired in another way there. The engine has the last word about it.
 */
export function groupKey(name: string): string {
  return name.trim().normalize('NFC').replaceAll(/[ıİI]/g, 'i').toLowerCase()
}

/** Each group once, by name. If it is spelled in two ways, the first one counts. */
export function groupsOf(names: Iterable<string>): string[] {
  const groups = new Map<string, string>()
  for (const name of names) if (!groups.has(groupKey(name))) groups.set(groupKey(name), name)
  return [...groups.values()].toSorted(compare)
}

/** The server without the user, or "" for a service that has only one. */
export function hostOf({ options }: Pick<Connection, 'options'>): string {
  const host = options['host']?.value
  if (host) return [host, options['port']?.value].filter(Boolean).join(':')
  const address = options['url']?.value || options['endpoint']?.value || ''
  return address.replace(/^[a-z][a-z\d+.-]*:\/\/(?:[^/?#]*@)?/i, '').replace(/[/?#].*$/, '')
}

const people = ['user', 'username', 'email', 'account']

// A note can have 10,000 characters, and every letter that somebody types asks for all of them.
const texts = new WeakMap<Connection, string>()

function textOf(connection: Connection): string {
  let text = texts.get(connection)
  if (text === undefined) {
    const { label, type, options, groups, note, builds_on: bases } = connection
    text = fold([label, type, serverOf(connection), ...bases.map(({ path }) => path), ...people.map((name) => options[name]?.value ?? ''), ...groups, note].join('\n'))
    texts.set(connection, text)
  }
  return text
}

/** The connections that the filter leaves, in an order for people. `nameOf` gives the name of a provider. */
export function arrange(
  all: readonly Connection[],
  { order, filter: { text, group }, fresh, nameOf }: { order: Order; filter: Filter; fresh: ReadonlySet<string> | undefined; nameOf: (type: string) => string },
): Connection[] {
  const words = fold(text).split(/\s+/).filter(Boolean)
  const wanted = groupKey(group)
  const valueOf = {
    name: () => '',
    server: hostOf,
    type: ({ type }: Connection) => nameOf(type),
    used: () => '',
  }[order]
  return all
    .filter((each) => {
      if (group !== '' && !each.groups.some((name) => groupKey(name) === wanted)) return false
      if (words.length === 0) return true
      const own = `${textOf(each)}\n${fold(nameOf(each.type))}`
      return words.every((word) => own.includes(word))
    })
    .map((connection) => ({
      connection,
      // The new ones come first: in a long list, nobody would see that they have come. Then this computer.
      place: fresh?.has(connection.id) ? 0 : connection.built_in ? 1 : 2,
      value: valueOf(connection),
      used: order === 'used' && connection.used_at !== null ? Date.parse(connection.used_at) : 0,
    }))
    .toSorted(
      (a, b) =>
        a.place - b.place ||
        b.used - a.used ||
        emptyLast(a.value, b.value) ||
        compare(a.connection.label, b.connection.label) ||
        (a.connection.id < b.connection.id ? -1 : 1),
    )
    .map(({ connection }) => connection)
}

/**
 * The same connections, with those that are built on others right below the first one that has their files. `below` has the ids of these. One whose
 * server the filter hides stays where it was. In a damaged store, some can be built on each other in a circle: they come last, and are below none.
 */
export function withBuilt(all: readonly Connection[]): { rows: Connection[]; below: ReadonlySet<string> } {
  const shown = new Set(all.map(({ id }) => id))
  const built = new Map<string, Connection[]>()
  for (const each of all) {
    const [server = ''] = each.servers
    if (isBuilt(each) && server !== each.id && shown.has(server)) built.set(server, [...(built.get(server) ?? []), each])
  }
  const below = new Set([...built.values()].flat().map(({ id }) => id))
  const rows = all.filter(({ id }) => !below.has(id)).flatMap((each) => [each, ...(built.get(each.id) ?? [])])
  const known = new Set(rows)
  const inACircle = all.filter((each) => !known.has(each))
  for (const { id } of inACircle) below.delete(id)
  return { rows: [...rows, ...inACircle], below }
}
