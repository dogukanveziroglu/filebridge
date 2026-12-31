import { expect, test } from 'vitest'
import type { Connection } from '../../engine/types'
import { noDetails } from '../../fake/world'
import { arrange, groupKey, groupsOf, hostOf, noFilter, type Order, withBuilt } from './order'

const made = (id: string, rest: Partial<Connection> & { host?: string } = {}): Connection => {
  const { host, ...own } = rest
  return {
    id,
    label: id,
    type: 'sftp',
    root: '',
    options: host === undefined ? {} : { host: { value: host } },
    ...noDetails,
    built_in: false,
    counts: false,
    can: [],
    created_at: null,
    ...own,
  }
}
const local = made('local', { label: 'This computer', type: 'local', built_in: true })
const kinds: Record<string, string> = { sftp: 'SFTP', s3: 'S3', drive: 'Google Drive', local: 'Local disk' }
const nameOf = (type: string) => kinds[type] ?? type
const inOrder = (order: Order, all: Connection[], fresh?: ReadonlySet<string>) => arrange(all, { order, filter: noFilter, fresh, nameOf }).map(({ id }) => id)
const found = (text: string, all: Connection[], group = '') => arrange(all, { order: 'name', filter: { text, group }, fresh: undefined, nameOf }).map(({ id }) => id)

test('this computer is always the first one, and names are sorted as people do it', () => {
  const all = ['nas 10', 'NAS 9', 'zebra', 'Apple', 'çelik', 'Dora'].map((label) => made(label))
  expect(inOrder('name', [...all, local])).toEqual(['local', 'Apple', 'çelik', 'Dora', 'NAS 9', 'nas 10', 'zebra'])
  // What has just come is above everything, or nobody would see it.
  expect(inOrder('name', [...all, local], new Set(['zebra']))[0]).toBe('zebra')
})

test('what an order says nothing about comes last', () => {
  const all = [
    made('a', { type: 'drive' }),
    made('b', { host: '192.0.2.10', used_at: '2026-12-01T10:00:00Z' }),
    made('c', { host: '192.0.2.9', type: 's3', used_at: '2026-12-01T10:00:00.5Z' }),
    made('d', { options: { url: { value: 'https://me@cloud.example.com/dav' } } }),
    local,
  ]
  expect(inOrder('server', all)).toEqual(['local', 'c', 'b', 'd', 'a'])
  expect(inOrder('type', all)).toEqual(['local', 'a', 'c', 'b', 'd'])
  expect(inOrder('used', all)).toEqual(['local', 'c', 'b', 'a', 'd'])
})

test('the server is sorted without the user in front of it', () => {
  const host = (options: Record<string, string>) => hostOf({ options: Object.fromEntries(Object.entries(options).map(([name, value]) => [name, { value }])) })
  expect(host({ host: 'nas.example', user: 'anna', port: '2222' })).toBe('nas.example:2222')
  expect(host({ url: 'https://anna@cloud.example:8443/dav?x=1' })).toBe('cloud.example:8443')
  expect(host({ endpoint: 's3.example.com' })).toBe('s3.example.com')
  expect(host({ endpoint: 'http://[2001:db8::1]:9000' })).toBe('[2001:db8::1]:9000')
  expect(host({ provider: 'AWS' })).toBe('')
})

test('the search looks at everything that a person knows about a connection', () => {
  const all = [
    made('nas', { label: 'Büro NAS', host: 'nas.example', note: 'Şifre dolapta\nIn the cellar', groups: ['İstanbul'] }),
    made('cloud', { type: 'drive' }),
    made('dav', { options: { url: { value: 'https://cloud.example.com' }, user: { value: 'anna' }, pass: { set: true } } }),
  ]
  const words = ['buro', 'BÜRO', 'nas.example', 'sifre', 'cellar', 'istanbul', 'ISTANBUL', 'nas cellar', 'sftp nas']
  expect(words.filter((text) => found(text, all).join() !== 'nas')).toEqual([])
  expect(found('google', all)).toEqual(['cloud'])
  expect(found('anna', all)).toEqual(['dav'])
  expect(found('nas nowhere', all)).toEqual([])
  expect(found('   ', all)).toHaveLength(3)
})

test('a group has one name, whatever the case, also in Turkish', () => {
  expect(new Set(['Istanbul', 'İSTANBUL', 'ıstanbul', ' istanbul '].map(groupKey)).size).toBe(1)
  // An ü as one character and as two.
  expect(groupKey('\u00fcber')).toBe(groupKey('u\u0308ber'))
  // Other letters are other groups.
  expect(groupKey('Çalışma')).not.toBe(groupKey('Calisma'))
  expect(groupsOf(['Work', 'home', 'work', 'Home', 'Ölçüm'])).toEqual(['home', 'Ölçüm', 'Work'])
  const all = [made('a', { groups: ['Work', 'Home'] }), made('b', { groups: ['Home'] }), made('c')]
  expect(found('', all, 'HOME')).toEqual(['a', 'b'])
  expect(found('b', all, 'Home')).toEqual(['b'])
})

test('what is built on another one stands right below the first that has its files, as long as that is in the list', () => {
  const nas = made('nas', { servers: ['nas'] })
  const on = (id: string, ...servers: string[]) => made(id, { type: 'alias', servers, builds_on: servers.map((connection) => ({ connection, path: 'Fotoğraflar/2024' })) })
  const all = [on('album', 'nas'), made('cloud', { servers: ['cloud'] }), nas, on('both', 'cloud', 'nas'), on('on this disk', 'local'), local]
  const listed = (some: Connection[]) => {
    const { rows, below } = withBuilt(arrange(some, { order: 'name', filter: noFilter, fresh: undefined, nameOf }))
    return rows.map(({ id }) => (below.has(id) ? `- ${id}` : id))
  }
  expect(listed(all)).toEqual(['local', '- on this disk', 'cloud', '- both', 'nas', '- album'])
  // The filter hides its server.
  expect(listed(all.filter(({ id }) => id !== 'nas'))).toEqual(['local', '- on this disk', 'album', 'cloud', '- both'])
  expect(found('fotograflar', all)).toEqual(['album', 'both', 'on this disk'])
  // Two that a damaged store has built on each other, and one on them. The engine names the other one as their server.
  expect(listed([...all, on('one', 'two'), on('two', 'one'), on('three', 'two')])).toEqual(['local', '- on this disk', 'cloud', '- both', 'nas', '- album', 'one', 'three', 'two'])
})
