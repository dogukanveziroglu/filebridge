import { afterEach, beforeEach, expect, test } from 'vitest'
import type { EngineClient } from '../engine/client'
import type { EngineStore } from '../engine/store'
import type { EraseTrash, Location, NewTransfer, Transfer, TrashTotals } from '../engine/types'
import { signedIn } from '../test/engine'
import type { FakeEngine } from './engine'
import { daysAgo, file, files, find, folder } from './tree'

const documents = 'home/user/Documents'
const backup = 'c_k3v7m2q9ab4x'
const team = 'c_7yq4d2xj5mce'
const local = (path: string): Location => ({ connection: 'local', path })

let store: EngineStore
let fake: FakeEngine
let client: EngineClient
beforeEach(async () => {
  ;({ store, fake } = await signedIn())
  client = store.client
})
afterEach(() => store.stop())

/** Runs a transfer to its end. */
async function run(request: NewTransfer | Promise<Transfer>): Promise<Transfer> {
  const { id } = await ('sources' in request ? client.createTransfer(request) : request)
  for (let n = 0; n < 6; n++) fake.transfers.step(1)
  return client.transfer(id)
}
const remove = (...sources: Location[]) => run({ operation: 'delete', sources })
const entries = async () => (await client.trash()).entries
const names = async () => (await entries()).map(({ path }) => path.split('/').at(-1))
const idOf = async (name: string) => (await entries()).find(({ path }) => path.endsWith(name))?.id ?? ''
const node = (path: string, connection = 'local') => {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  return tree ? find(tree, path) : null
}
const totals = async (connection?: string): Promise<TrashTotals> => {
  const page = await client.trash({ connection: connection ?? null })
  if (!page.totals) throw new Error('the first page has no totals')
  return page.totals
}
const erase = (...ids: string[]) => client.eraseTrash({ ids })
const errors = async ({ id }: Transfer) => (await client.transferItems(id)).items.map(({ error }) => error?.code)

test('what is deleted for good is gone, with the empty folders of the trash, and nothing else is', async () => {
  const deleted = await remove(local(`${documents}/empty.txt`), local(`${documents}/Contracts`), local(`${documents}/Projects`))
  const erased = await run(erase(await idOf('empty.txt'), await idOf('Contracts')))
  expect(erased).toMatchObject({
    operation: 'erase',
    state: 'finished',
    files: { total: 2, done: 2 },
    sources: [local(`${documents}/empty.txt`), local(`${documents}/Contracts`)],
    target: null,
    on_conflict: '',
    folders: [],
    in_trash: 0,
    erased: 0,
  })
  expect((await client.transferItems(erased.id)).items[0]).toMatchObject({
    source: local(expect.stringMatching(/\/\.filebridge-trash\/[^/]+\/empty\.txt$/)),
    target: null,
    trashed: null,
    size: 0,
  })
  expect(await names()).toEqual(['Projects'])
  // The one that has put them there cannot bring them back any more.
  expect((await client.transfer(deleted.id)).in_trash).toBe(1)
  expect(node(`${documents}/.filebridge-trash`)).not.toBeNull()
  await run(erase(await idOf('Projects')))
  expect(node(`${documents}/.filebridge-trash`)).toBeNull()
  expect(node(`${documents}/Budget 2026.xlsx`)).not.toBeNull()
})

test('the first page has the numbers of everything that matches, and an erase of all takes just that', async () => {
  await remove(local(`${documents}/Budget 2026.xlsx`), local(`${documents}/Contracts`))
  await remove({ connection: backup, path: 'photos' })
  expect(await totals()).toMatchObject({ things: 3, bytes: 48_220, unsized: 2, left: 0, holds: 0 })
  const { seen, ...numbers } = await totals('local')
  expect(numbers).toEqual({ things: 2, replaced: 0, bytes: 48_220, unsized: 1, left: 0, holds: 0, earlier: { count: 0, bytes: 0 } })
  await run(client.eraseTrash({ all: { connection: 'local', seen } }))
  expect(await names()).toEqual(['photos'])
})

test('what the user has not seen counted stays', async () => {
  await remove(local(`${documents}/Contracts`))
  const { seen } = await totals()
  await remove(local(`${documents}/empty.txt`))
  await run(client.eraseTrash({ all: { seen } }))
  expect(await names()).toEqual(['empty.txt'])

  // This one was there before, but nobody could count it.
  await remove(local(`${documents}/Projects`))
  const back = await client.restoreTrash({ ids: [await idOf('empty.txt')] })
  const old = await totals()
  expect(old).toMatchObject({ things: 1, left: 1 })
  await client.controlTransfer(back.id, 'cancel')
  await expect(client.eraseTrash({ all: { seen: old.seen } })).rejects.toMatchObject({ code: 'changed' })
  expect(await totals()).toMatchObject({ things: 2, left: 0 })
})

test('something that was left out when the user has counted does not go in the place of something else', async () => {
  await remove(local(`${documents}/Contracts`))
  await remove(local(`${documents}/empty.txt`))
  await remove(local(`${documents}/Projects`))
  const back = await client.restoreTrash({ ids: [await idOf('empty.txt')] })
  await client.controlTransfer(back.id, 'pause')
  const old = await totals()
  expect(old).toMatchObject({ things: 2, left: 1 })
  // Less than the user has seen is no question.
  await run(client.restoreTrash({ ids: [await idOf('Contracts')] }))
  await client.controlTransfer(back.id, 'cancel')
  await expect(client.eraseTrash({ all: { seen: old.seen } })).rejects.toMatchObject({ code: 'changed' })
  expect(await names()).toEqual(['Projects', 'empty.txt'])
  await run(client.restoreTrash({ ids: [await idOf('empty.txt')] }))
  await run(client.eraseTrash({ all: { seen: old.seen } }))
  expect(await names()).toEqual([])
})

test('only the time before another one', async () => {
  fake.trash.put('local', `${documents}/old.txt`, file(5), daysAgo(40))
  fake.trash.put('local', `${documents}/new.txt`, file(7), daysAgo(2))
  const which = { connection: 'local', before: daysAgo(30) }
  const { entries: old, totals: numbers } = fake.trash.page(which, null)
  expect(old.map(({ path }) => path)).toEqual([`${documents}/old.txt`])
  expect(numbers).toMatchObject({ things: 1, bytes: 5 })
  await run(client.eraseTrash({ all: { ...which, seen: numbers?.seen ?? '' } }))
  expect(await names()).toEqual(['new.txt'])
})

test('what was deleted from a folder before goes with the folder', async () => {
  await remove(local(`${documents}/Contracts/Contract 2020-001.pdf`))
  await remove(local(`${documents}/Contracts`))
  await remove(local(`${documents}/empty.txt`))
  expect((await entries()).map(({ holds }) => holds)).toEqual([0, 1, 0])
  await run(erase(await idOf('Contracts')))
  expect(await names()).toEqual(['empty.txt'])
})

test('an entry that was chosen together with the folder around it is done with that', async () => {
  await remove(local(`${documents}/Contracts/Contract 2020-001.pdf`))
  await remove(local(`${documents}/Contracts`))
  expect(await run(client.eraseTrash({ all: { seen: (await totals()).seen } }))).toMatchObject({ files: { total: 1, done: 1 } })
  expect(await entries()).toEqual([])
})

test('a copy of a folder leaves out its trash, so that can be emptied meanwhile', async () => {
  await remove(local(`${documents}/empty.txt`))
  const { id } = await run({ operation: 'copy', sources: [local(documents)], target: { connection: backup, path: 'photos' } })
  const { items } = await client.transferItems(id)
  expect(items.length).toBeGreaterThan(0)
  expect(items.filter(({ source }) => source.path.includes('trash'))).toEqual([])
})

test('a large folder takes its time, and a pause or a cancellation keeps what is left', async () => {
  fake.trash.put('local', 'srv/cache', folder(files(5000, (n) => `${n}`, 10)), daysAgo(3))
  const { id } = await erase(await idOf('cache'))
  fake.transfers.step(1)
  expect((await client.transferItems(id)).items[0]?.state).toBe('erasing')
  expect((await entries())[0]).toMatchObject({ erasing: true, restoring: false, incomplete: false })
  fake.transfers.step(1)
  expect(await client.transfer(id)).toMatchObject({ erased: 1000, files: { total: 1, done: 0 } })
  expect((await entries())[0]).toMatchObject({ erasing: true, incomplete: true })

  await client.controlTransfer(id, 'pause')
  fake.transfers.step(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'paused', erased: 0 })
  expect((await entries())[0]).toMatchObject({ erasing: true })
  await client.controlTransfer(id, 'cancel')
  const [entry] = await entries()
  expect(entry).toMatchObject({ erasing: false, incomplete: true, problem: null })
  expect(node(entry?.place ?? '')).toMatchObject({ children: { size: 4000 } })
  // It is not what it was, so it cannot come back, but it can be deleted.
  await expect(client.restoreTrash({ ids: [entry?.id ?? ''] })).rejects.toMatchObject({ code: 'changed' })
  await run(erase(entry?.id ?? ''))
  expect(await entries()).toEqual([])
})

test('a part that cannot be deleted stays, and its transfer cannot put the folder back', async () => {
  const contracts = node(`${documents}/Contracts`)
  if (contracts?.kind !== 'folder') throw new Error('there are no contracts')
  const locked = folder({}, { fails: ['remote_denied', 'permission denied'] })
  contracts.children.set('locked', locked)
  const deleted = await remove(local(`${documents}/Contracts`))
  const erased = await run(erase(await idOf('Contracts')))
  expect(erased).toMatchObject({ state: 'finished', files: { done: 0, failed: 1 } })
  expect(await entries()).toMatchObject([
    {
      incomplete: true,
      problem: {
        code: 'remote_denied',
        message: '1 of its files and folders could not be deleted, the first one is "Contracts/locked": permission denied. The rest is gone.',
      },
    },
  ])
  expect((await client.transfer(deleted.id)).in_trash).toBe(0)
  await expect(client.restoreTransfer(deleted.id)).rejects.toMatchObject({ code: 'bad_request' })

  delete locked.trouble.fails
  await client.controlTransfer(erased.id, 'retry')
  expect((await entries())[0]).toMatchObject({ erasing: true, problem: null })
  for (let n = 0; n < 3; n++) fake.transfers.step(1)
  expect(await client.transfer(erased.id)).toMatchObject({ files: { done: 1, failed: 0 } })
  expect(await entries()).toEqual([])
})

test('another try leaves alone what is not what was chosen', async () => {
  await remove(local(`${documents}/empty.txt`))
  const [entry] = await entries()
  const place = entry?.place ?? ''
  const above = node(place.slice(0, place.lastIndexOf('/')))
  if (above?.kind === 'folder') above.children.set('empty.txt', file(5))
  const erased = await run(erase(entry?.id ?? ''))
  expect(await errors(erased)).toEqual(['changed'])
  await expect(client.controlTransfer(erased.id, 'retry')).rejects.toMatchObject({ code: 'changed' })
  expect(node(place)).toMatchObject({ size: 5 })
  await run(erase(entry?.id ?? ''))
  expect(node(place)).toBeNull()
})

test('nobody can say that something is gone while the folder of its operation is missing', async () => {
  await remove(local('media/usb'), local('srv/backup'))
  const media = node('media')
  if (media?.kind === 'folder') media.children.delete('.filebridge-trash')
  const srv = node('srv/.filebridge-trash')
  const [operation] = srv?.kind === 'folder' ? srv.children.values() : []
  // Here the folder is there, and only the thing is not.
  if (operation?.kind === 'folder') operation.children.clear()
  const [missing, gone] = [await idOf('usb'), await idOf('backup')]
  expect(await errors(await run(erase(missing, gone)))).toEqual(['path_not_found', undefined])
  expect(await entries()).toMatchObject([{ id: missing, incomplete: false, problem: { code: 'path_not_found' } }])
})

test('over WebDAV, a file goes and a folder stays', async () => {
  await remove({ connection: team, path: 'Shared' }, { connection: team, path: 'Minutes/Week 01.md' })
  expect(await errors(await run(erase(await idOf('Shared'), await idOf('Week 01.md'))))).toEqual(['cannot_erase', undefined])
  expect(await entries()).toMatchObject([{ incomplete: false, problem: { code: 'cannot_erase' } }])
  await run(client.restoreTrash({ ids: [await idOf('Shared')] }))
  expect(node('Shared', team)).not.toBeNull()
})

test('something else in the place of an entry stays until somebody chooses it again', async () => {
  await remove(local(`${documents}/empty.txt`))
  const [entry] = await entries()
  const operation = node(entry?.place.replace(/\/empty\.txt$/, '') ?? '')
  if (operation?.kind === 'folder') operation.children.set('empty.txt', file(12))
  expect(await errors(await run(erase(entry?.id ?? '')))).toEqual(['changed'])
  expect(await entries()).toMatchObject([{ size: 12, problem: { code: 'changed' } }])
  await run(erase(entry?.id ?? ''))
  expect(await entries()).toEqual([])
})

test('what is not certain is only deleted if somebody chooses it, and never while it is at its old place too', async () => {
  await remove(local(`${documents}/empty.txt`))
  await remove(local(`${documents}/Contracts`))
  fake.trash.edit(() => ({ unclear: true }))
  expect(await totals()).toMatchObject({ things: 0, left: 2 })
  await expect(client.eraseTrash({ all: { seen: (await totals()).seen } })).rejects.toMatchObject({ code: 'in_use' })
  const old = node(documents)
  if (old?.kind === 'folder') old.children.set('Contracts', folder())
  expect(await errors(await run(erase(await idOf('Contracts'), await idOf('empty.txt'))))).toEqual(['changed', undefined])
  // It is only at its old place, so it is not in the trash.
  const trash = node(`${documents}/.filebridge-trash`)
  if (trash?.kind === 'folder') trash.children.forEach((each) => each.kind === 'folder' && each.children.clear())
  expect(await run(erase(await idOf('Contracts')))).toMatchObject({ files: { skipped: 1 } })
  expect(await entries()).toEqual([])
})

test('what is beside something that is being deleted has to wait, and nobody says that it is deleted too', async () => {
  await remove(local(`${documents}/Contracts`), local(`${documents}/empty.txt`))
  const contracts = await idOf('Contracts')
  await erase(contracts)
  await expect(erase(contracts)).rejects.toMatchObject({ code: 'in_use', message: '"Contracts" is being deleted for good' })
  await expect(erase(await idOf('empty.txt'))).rejects.toMatchObject({ code: 'in_use', message: '"empty.txt" is still in use by another transfer' })
})

test('an erase and other transfers do not take the same things', async () => {
  await remove(local(`${documents}/Contracts`))
  await remove(local(`${documents}/empty.txt`))
  const contracts = await idOf('Contracts')
  const place = (await entries()).find(({ id }) => id === contracts)?.place ?? ''
  const refused = (request: Promise<Transfer>, transfer: string) =>
    expect(request).rejects.toMatchObject({ code: 'in_use', details: { transfer } })

  const { id } = await erase(contracts)
  await refused(erase(contracts), id)
  await refused(client.restoreTrash({ ids: [contracts] }), id)
  await refused(client.createTransfer({ operation: 'move', sources: [local(documents)], target: local('srv') }), id)
  await refused(client.createTransfer({ sources: [local(place)], target: local('srv') }), id)
  // A copy of the folder leaves the trash out.
  const copy = await client.createTransfer({ sources: [local(documents)], target: { connection: backup, path: '' } })
  await client.controlTransfer(id, 'cancel')
  expect(await totals()).toMatchObject({ things: 2, left: 0 })
  await client.controlTransfer(copy.id, 'cancel')

  const out = await client.createTransfer({ sources: [local(place)], target: local('srv') })
  await refused(erase(contracts), out.id)
  expect(await totals()).toMatchObject({ things: 1, left: 1 })
  await run(client.eraseTrash({ all: { seen: (await totals()).seen } }))
  expect(await names()).toEqual(['Contracts'])
})

test('an erase of very many things names only the first ones, and one of each connection', async () => {
  for (let n = 0; n < 150; n++) fake.trash.put('local', `srv/${n}`, file(1), daysAgo(9))
  await remove({ connection: backup, path: 'photos' })
  const ids = (await entries()).map(({ id }) => id).toReversed()
  const { id, sources, files: count } = await erase(...ids)
  expect(count.total).toBe(151)
  expect(sources).toHaveLength(101)
  expect(sources.at(-1)).toEqual({ connection: backup, path: 'photos' })
  await expect(client.deleteConnection(backup, true)).rejects.toMatchObject({ code: 'in_use' })
  await client.controlTransfer(id, 'cancel')
})

test('entries with a problem can be taken off the list, one by one or all that are missing', async () => {
  await remove(local('media/usb'), local('srv/backup'), local(`${documents}/empty.txt`))
  const [empty, usb, srv] = [await idOf('empty.txt'), await idOf('usb'), await idOf('backup')]
  await expect(client.forgetTrash({ ids: [empty] })).rejects.toMatchObject({ code: 'bad_request' })
  const missing = { code: 'path_not_found' as const, message: 'gone', retryable: false }
  fake.trash.edit(({ id }) => (id === empty ? {} : { problem: missing }))
  const { id } = await client.restoreTrash({ ids: [usb] })
  await expect(client.forgetTrash({ ids: [usb] })).rejects.toMatchObject({ code: 'in_use' })
  await client.controlTransfer(id, 'cancel')
  // Whoever asks for the way back has a new try before him.
  await expect(client.forgetTrash({ ids: [usb] })).rejects.toMatchObject({ code: 'bad_request' })
  // It is the last time that somebody says where it is.
  const place = expect.stringMatching(/^srv\/\.filebridge-trash\/[^/]+\/backup$/)
  expect(await client.forgetTrash({ missing: true, connection: 'local' })).toMatchObject({ removed: 1, entries: [{ id: srv, path: 'srv/backup', place }] })
  expect((await entries()).map((entry) => entry.id)).not.toContain(srv)
  expect(node('srv/.filebridge-trash')).not.toBeNull()
  // Somebody else was faster, and that is no error.
  expect(await client.forgetTrash({ ids: [srv] })).toEqual({ removed: 0, entries: [] })
})

test('a page goes on where the one before has ended, also if entries have gone meanwhile', async () => {
  for (let n = 0; n < 250; n++) fake.trash.put('local', `srv/${n}`, file(1), daysAgo(9))
  const first = await client.trash()
  expect(first.entries).toHaveLength(200)
  await run(client.eraseTrash({ ids: first.entries.slice(0, 100).map(({ id }) => id) }))
  const { entries: rest, next } = await client.trash({ cursor: first.next })
  expect(rest.map(({ path }) => path)).toEqual(Array.from({ length: 50 }, (_, n) => `srv/${49 - n}`))
  expect(next).toBeNull()
})

test('nothing goes along with a chosen entry that the user has not seen', async () => {
  await remove(local(`${documents}/empty.txt`))
  await remove(local(documents))
  const id = await idOf('Documents')
  for (const holds of [{}, { [id]: 0 }, { x_99: 5 }]) {
    await expect(client.eraseTrash({ ids: [id], holds })).rejects.toMatchObject({ code: 'changed' })
  }
  expect(await names()).toEqual(['Documents', 'empty.txt'])
  await run(client.eraseTrash({ ids: [id], holds: { [id]: 1 } }))
  expect(await names()).toEqual([])
})

test('what the engine refuses at once', async () => {
  await remove(local(`${documents}/empty.txt`))
  const { seen } = await totals()
  const refused = (what: EraseTrash, code = 'bad_request') => expect(client.eraseTrash(what)).rejects.toMatchObject({ code })
  await refused({})
  await refused({ ids: [] })
  await refused({ ids: [await idOf('empty.txt')], all: { seen } })
  await refused({ holds: {}, all: { seen } })
  await refused({ all: { seen: '' } })
  // A script with an empty variable must not mean all of them.
  await refused({ all: { connection: '', seen } })
  await refused({ all: { connection: 'c_nothing', seen } }, 'not_found')
  await refused({ all: { connection: backup, seen } })
  await refused({ ids: ['x_99'] }, 'not_found')
  await refused({ all: { seen, replaced: 'true' } as never })
  await refused({ all: { seen, kind: 'file' } as never })
  await expect(client.trash({ connection: 'c_nothing' })).rejects.toMatchObject({ code: 'not_found' })
  await expect(client.trash({ connection: '' })).rejects.toMatchObject({ code: 'bad_request' })
  await expect(client.forgetTrash({})).rejects.toMatchObject({ code: 'bad_request' })
  expect(await names()).toEqual(['empty.txt'])
})
