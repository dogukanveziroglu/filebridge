import { afterEach, beforeEach, expect, test } from 'vitest'
import type { EngineClient } from '../engine/client'
import type { EngineStore } from '../engine/store'
import type { NewTransfer, Transfer } from '../engine/types'
import { signedIn } from '../test/engine'
import type { FakeEngine } from './engine'
import { file, find } from './tree'

const documents = 'home/user/Documents'
const backup = 'c_k3v7m2q9ab4x'
const local = (path: string) => ({ connection: 'local', path })

let store: EngineStore
let fake: FakeEngine
let client: EngineClient
beforeEach(async () => {
  ;({ store, fake } = await signedIn())
  client = store.client
})
afterEach(() => store.stop())

const names = async (path: string, connection = 'local') =>
  (await client.files(connection, path, null)).entries.map(({ name }) => name)

/** Runs a transfer to its end. */
async function run(request: NewTransfer | Promise<Transfer>): Promise<Transfer> {
  const { id } = await ('sources' in request ? client.createTransfer(request) : request)
  for (let n = 0; n < 4; n++) fake.transfers.step(1)
  return client.transfer(id)
}
const reasons = async ({ id }: Transfer) => (await client.transferItems(id)).items.map(({ error }) => error?.code)

test('a move takes things away from where they were', async () => {
  const moved = await run({ operation: 'move', sources: [local(`${documents}/empty.txt`), local(`${documents}/Contracts`)], target: local('srv') })
  expect(moved).toMatchObject({
    state: 'finished',
    files: { total: 2, done: 2 },
    bytes: { total: 0 },
    folders: [local('srv'), local(documents)],
  })
  expect(await names('srv')).toEqual(['backup', 'empty.txt', 'Contracts'])
  expect(await names(documents)).not.toContain('empty.txt')
  expect(await names('srv/Contracts')).toHaveLength(38)
})

test('a name that is taken is never replaced', async () => {
  const [one, other] = ['Budget 2026.xlsx', 'Budget 2026 (2).xlsx']
  const rename = { operation: 'move' as const, sources: [local(`${documents}/${one}`)], target: local(documents), name: other }
  expect(await reasons(await run(rename))).toEqual(['exists'])
  expect(await run({ ...rename, on_conflict: 'skip' })).toMatchObject({ files: { skipped: 1 } })
  expect(await names(documents)).toEqual(expect.arrayContaining([one, other]))
  await run({ ...rename, on_conflict: 'keep_both' })
  expect(await names(documents)).toContain('Budget 2026 (2) (2).xlsx')
  await run({ ...rename, sources: [local(`${documents}/empty.txt`)], name: 'full.txt' })
  expect(await names(documents)).toContain('full.txt')
})

test('what was deleted is in the trash beside its old place, and comes back', async () => {
  const at = Date.now()
  const deleted = await run({ operation: 'delete', sources: [local(`${documents}/empty.txt`), local(`${documents}/Contracts`)] })
  expect(deleted).toMatchObject({ target: null, on_conflict: '', in_trash: 2, folders: [local(documents)] })
  const { entries, next } = await client.trash({ connection: 'local' })
  expect(next).toBeNull()
  expect(entries.map(({ path, kind, size, restoring }) => [path, kind, size, restoring])).toEqual([
    [`${documents}/Contracts`, 'folder', null, false],
    [`${documents}/empty.txt`, 'file', 0, false],
  ])
  expect(entries[0]?.place).toMatch(/^home\/user\/Documents\/\.filebridge-trash\/[\d_-]+a+1\/Contracts$/)
  expect(Date.parse(entries[0]?.deleted_at ?? '')).toBeGreaterThanOrEqual(at)
  expect((await client.transferItems(deleted.id)).items[0]?.trashed).toEqual(local(entries[1]?.place ?? ''))
  expect((await client.trash({ connection: backup })).entries).toEqual([])

  const id = entries[1]?.id ?? ''
  const wish = client.restoreTrash({ ids: [id] })
  await wish
  expect((await client.trash()).entries.map(({ restoring }) => restoring)).toEqual([false, true])
  await expect(client.restoreTrash({ ids: [id] })).rejects.toMatchObject({ code: 'in_use' })
  expect(await run(wish)).toMatchObject({ operation: 'restore', target: null, folders: [local(documents)] })
  expect(await names(documents)).toContain('empty.txt')
  expect((await client.transfer(deleted.id)).in_trash).toBe(1)

  // Its place is taken meanwhile.
  const folder = find(fake.connections[0]?.tree ?? never(), documents)
  if (folder?.kind === 'folder') folder.children.set('Contracts', file(1))
  await run(client.restoreTransfer(deleted.id))
  expect(await names(documents)).toEqual(expect.arrayContaining(['Contracts', 'Contracts (2)']))
  expect(await names(documents)).not.toContain('.filebridge-trash')
  await expect(client.restoreTransfer(deleted.id)).rejects.toMatchObject({ code: 'bad_request' })
})

function never(): never {
  throw new Error('there is no such connection')
}

test('a way back is there after a rename of the folder, a cancelled restore and a cleared list', async () => {
  await run({ operation: 'delete', sources: [local(`${documents}/Projects/website/README.md`)] })
  await run({ operation: 'move', sources: [local(`${documents}/Projects`)], target: local(documents), name: 'Work' })
  const deleted = await run({ operation: 'delete', sources: [local(`${documents}/Work/website`)] })
  const restore = await client.restoreTransfer(deleted.id)
  await client.controlTransfer(restore.id, 'cancel')
  await client.clearTransfers()
  const { entries } = await client.trash()
  expect(entries.map(({ path }) => path)).toEqual([`${documents}/Work/website`, `${documents}/Work/website/README.md`])
  for (const { id } of entries) await run(client.restoreTrash({ ids: [id] }))
  expect(await names(`${documents}/Work/website`)).toEqual(['src', 'package.json', 'README.md'])
  expect((await client.trash()).entries).toEqual([])
})

test('two transfers do not take the same thing, in whatever order they come', async () => {
  const copy = { sources: [local(`${documents}/Projects/website`)], target: { connection: backup, path: '' } }
  const { id } = await client.createTransfer(copy)
  const remove = { operation: 'delete' as const, sources: [local(`${documents}/projects`)] }
  await expect(client.createTransfer(remove)).rejects.toMatchObject({ code: 'in_use', details: { transfer: id } })
  await client.controlTransfer(id, 'cancel')
  const second = await client.createTransfer({ operation: 'delete', sources: [local(`${documents}/Projects`)] })
  await expect(client.createTransfer(copy)).rejects.toMatchObject({ code: 'in_use', details: { transfer: second.id } })
  await expect(client.restoreTransfer(second.id)).rejects.toMatchObject({ code: 'in_use' })
})

test('something else with the same name is left alone', async () => {
  const mtime = '2020-01-01T00:00:00Z'
  const sources = [
    { ...local(`${documents}/empty.txt`), kind: 'file' as const, size: 0, mtime },
    { ...local(`${documents}/Contracts`), kind: 'file' as const },
    local(`${documents}/nothing`),
  ]
  const transfer = await run({ operation: 'delete', sources })
  expect(await reasons(transfer)).toEqual(['changed', 'changed', 'path_not_found'])
  expect(await names(documents)).toEqual(expect.arrayContaining(['empty.txt', 'Contracts']))
})

test('a target folder without what was seen in it makes a move wait', async () => {
  const { id } = await client.createTransfer({
    operation: 'move',
    sources: [local(`${documents}/empty.txt`)],
    target: local('media/usb'),
    target_has: 'photos',
  })
  fake.transfers.step(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'waiting', reason: { code: 'path_not_found' } })
  await client.createFolder('local', { path: 'media/usb/photos' })
  for (let n = 0; n < 3; n++) fake.transfers.step(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'finished', files: { done: 1 } })
})

test('whoever has emptied the target folder says so with a pause', async () => {
  const { id } = await client.createTransfer({ operation: 'move', sources: [local(`${documents}/empty.txt`)], target: local('media/usb'), target_has: 'photos' })
  fake.transfers.step(1)
  await client.controlTransfer(id, 'resume')
  fake.transfers.step(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'waiting' })
  await client.controlTransfer(id, 'pause')
  await client.controlTransfer(id, 'resume')
  for (let n = 0; n < 2; n++) fake.transfers.step(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'finished', files: { done: 1 } })
})

test('a step that has begun is finished after a cancellation, and no other one begins', async () => {
  const sources = Array.from({ length: 9 }, (_, n) => local(`${documents}/Contracts/${n}`))
  const contracts = find(fake.connections[0]?.tree ?? never(), `${documents}/Contracts`)
  if (contracts?.kind === 'folder') for (let n = 0; n < 9; n++) contracts.children.set(String(n), file(1))
  const { id } = await client.createTransfer({ operation: 'delete', sources })
  fake.transfers.step(1)
  expect(await client.controlTransfer(id, 'cancel')).toMatchObject({ state: 'cancelled', files: { done: 0 } })
  for (let n = 0; n < 3; n++) fake.transfers.step(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'cancelled', files: { total: 9, done: 8 }, in_trash: 8 })
  expect((await client.transferItems(id, { state: 'cancelled' })).items).toHaveLength(1)
})

test('what the engine refuses at once', async () => {
  const move = { operation: 'move' as const, sources: [local(`${documents}/empty.txt`)], target: local('srv') }
  const refused = async (request: NewTransfer, field: string) =>
    await expect(client.createTransfer(request)).rejects.toMatchObject({ code: 'bad_request', details: { field } })
  await refused({ ...move, sources: [local(documents)], target: local(`${documents}/Projects`) }, 'target')
  await refused({ ...move, name: 'a/b' }, 'name')
  await refused({ ...move, name: '.filebridge-trash' }, 'name')
  await refused({ ...move, sources: [...move.sources, local(`${documents}/Contracts`)], name: 'x' }, 'name')
  for (const path of ['', 'home', 'home/user', 'srv/.filebridge-trash/2026/a']) {
    await refused({ operation: 'delete', sources: [local(path)] }, 'sources')
  }
  await refused({ operation: 'delete', sources: move.sources, target: local('srv') }, 'target')
  await refused({ sources: move.sources, target: local('srv'), on_conflict: 'fail' }, 'on_conflict')
  await refused({ operation: 'restore', sources: move.sources }, 'operation')
})

test('a new folder, also in an object store', async () => {
  expect(await client.createFolder('local', { path: 'srv/a new one' })).toMatchObject({ name: 'a new one', path: 'srv/a new one', kind: 'folder' })
  await expect(client.createFolder('local', { path: 'srv/backup' })).rejects.toMatchObject({ code: 'exists' })
  await expect(client.createFolder('local', { path: 'srv/x/y' })).rejects.toMatchObject({ code: 'path_not_found' })
  await client.createFolder('local', { path: 'srv/x/y', parents: true })
  await client.createFolder('local', { path: 'srv/x/y', parents: true })
  expect(await client.createFile('local', { path: 'srv/x/a.txt' })).toMatchObject({ name: 'a.txt', path: 'srv/x/a.txt', kind: 'file', size: 0 })
  for (const path of ['srv/x/a.txt', 'srv/x/y']) await expect(client.createFile('local', { path })).rejects.toMatchObject({ code: 'exists' })
  await expect(client.createFile('local', { path: 'srv/nothing/a.txt' })).rejects.toMatchObject({ code: 'path_not_found' })
  await expect(client.createFile('local', { path: 'srv/x/a.txt/b' })).rejects.toMatchObject({ code: 'not_a_folder' })
  await expect(client.createFile('local', { path: 'srv/fb-x.partial' })).rejects.toMatchObject({ code: 'bad_request' })
  expect(await names('srv/x')).toEqual(['y', 'a.txt'])
  const media = 'c_w5t2hn6p3rzd'
  expect(await client.createFolder(media, { path: 'x' })).toMatchObject({ path: 'x', kind: 'folder' })
  await expect(client.createFolder(media, { path: 'masters' })).rejects.toMatchObject({ code: 'exists' })
})

test('a connection with something in its trash is deleted only with force', async () => {
  await run({ operation: 'delete', sources: [{ connection: backup, path: 'daily' }] })
  await expect(client.deleteConnection(backup)).rejects.toMatchObject({ code: 'in_use' })
  await client.deleteConnection(backup, true)
  expect((await client.trash()).entries).toEqual([])
})
