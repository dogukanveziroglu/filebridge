import { afterEach, beforeEach, expect, test } from 'vitest'
import type { EngineStore } from '../engine/store'
import type { NewTransfer, Transfer } from '../engine/types'
import { signedIn } from '../test/engine'
import type { FakeEngine } from './engine'
import { type FakeNode, file, find, folder } from './tree'

const media = 'c_w5t2hn6p3rzd' // copies what is deleted
const website = 'c_h8d3k6v9n2qs' // keeps versions
const photos = (path = '') => ({ connection: media, path: `photos${path}` })

let fake: FakeEngine
let store: EngineStore

beforeEach(async () => {
  ;({ fake, store } = await signedIn())
})
afterEach(() => store.stop())

const tree = (connection: string) => {
  const found = fake.connections.find(({ id }) => id === connection)
  if (!found) throw new Error('no such connection')
  return found.tree
}
const node = (connection: string, path: string): FakeNode | null => find(tree(connection), path)
const put = (connection: string, name: string, what: FakeNode) => void tree(connection).children.set(name, what)
const many = (count: number) => folder(Object.fromEntries(Array.from({ length: count }, (_, n) => [`${n}.jpg`, file(1_000)])))

/** Lets the fake engine finish a transfer. */
function end({ id }: Transfer): Transfer {
  for (let n = 0; n < 200 && fake.transfers.get(id).state === 'active'; n++) fake.transfers.step(1)
  return fake.transfers.get(id)
}
const run = async (request: NewTransfer) => end(await store.client.createTransfer(request))
const rename = (name: string): NewTransfer => ({ operation: 'move', sources: [photos()], target: { connection: media, path: '' }, name })
const problems = async ({ id }: Transfer) => (await store.client.transferItems(id)).items.map(({ error }) => error?.message)

/** The phases of a transfer until it stands still, each once. */
function phasesOf({ id }: Transfer): (string | null)[] {
  const seen: (string | null)[] = []
  for (let n = 0; n < 200 && seen.at(-1) !== null; n++) {
    fake.transfers.step(1)
    const phase = fake.transfers.get(id).objects?.phase ?? null
    if (phase !== seen.at(-1)) seen.push(phase)
  }
  return seen
}

test('a small thing gets its new name like everywhere, and a large one shows each phase', async () => {
  put(media, 'photos', folder({ 'a.jpg': file(5) }))
  expect(await run(rename('pictures'))).toMatchObject({ files: { done: 1 }, objects: null, warnings: [] })
  expect([node(media, 'photos'), node(media, 'pictures/a.jpg')?.kind]).toEqual([null, 'file'])

  put(media, 'photos', many(5_000))
  const large = await store.client.createTransfer(rename('large'))
  expect(phasesOf(large)).toEqual(['counting', 'copying', 'checking', 'removing', null])
  expect(end(large).files.done).toBe(1)
  expect((await store.client.transferItems(large.id)).items[0]).toMatchObject({ verified: 'server', size: 5_000_000 })
})

test('until the last copy is proven a cancellation takes everything back, and after that it goes to the end', async () => {
  const cancelIn = async (phase: string, name: string) => {
    put(media, 'photos', many(5_000))
    const { id } = await store.client.createTransfer(rename(name))
    for (let n = 0; n < 200 && fake.transfers.get(id).objects?.phase !== phase; n++) fake.transfers.step(1)
    fake.transfers.step(0.25)
    await store.client.controlTransfer(id, 'cancel')
    return fake.transfers.get(id)
  }
  const early = await cancelIn('copying', 'early')
  expect(early).toMatchObject({ state: 'cancelled', objects: { phase: 'undoing', done: 0 }, warnings: ['The copies of "photos" are being removed. The originals are all there.'] })
  expect(early.objects?.total).toBeGreaterThan(0)
  for (let n = 0; n < 10; n++) fake.transfers.step(1)
  expect(fake.transfers.get(early.id)).toMatchObject({ state: 'cancelled', objects: null, warnings: [], files: { done: 0 } })
  expect([node(media, 'photos')?.kind, node(media, 'early')]).toEqual(['folder', null])

  const late = await cancelIn('removing', 'late')
  expect(late).toMatchObject({ state: 'cancelled', objects: { phase: 'removing' }, warnings: ['All of "photos" is at its new place, and the originals are being removed.'] })
  for (let n = 0; n < 10; n++) fake.transfers.step(1)
  expect(fake.transfers.get(late.id)).toMatchObject({ state: 'cancelled', objects: null, warnings: [], files: { done: 1 } })
  expect([node(media, 'photos'), node(media, 'late')?.kind]).toEqual([null, 'folder'])
})

test('a pause stops everything, and what is copied by then is not copied again', async () => {
  put(media, 'photos', many(5_000))
  const { id } = await store.client.createTransfer(rename('pictures'))
  for (let n = 0; n < 4; n++) fake.transfers.step(1)
  const before = fake.transfers.get(id).objects
  expect(before).toMatchObject({ phase: 'copying', total: 5_000 })
  await store.client.controlTransfer(id, 'pause')
  for (let n = 0; n < 5; n++) fake.transfers.step(1)
  expect(fake.transfers.get(id)).toMatchObject({ state: 'paused', objects: null, warnings: ['Copies of "photos" can be at "pictures" already. The originals are all there.'] })
  await store.client.controlTransfer(id, 'resume')
  for (let n = 0; n < 20 && fake.transfers.get(id).objects?.phase !== 'copying'; n++) fake.transfers.step(1)
  expect(fake.transfers.get(id).objects?.done).toBeGreaterThanOrEqual(before?.done ?? Infinity)
  expect(end(fake.transfers.get(id)).files.done).toBe(1)
})

test('a deletion copies into the trash, or the bucket keeps it, and both come back', async () => {
  put(media, 'photos', folder({ 'a.jpg': file(5), b: folder({ 'c.jpg': file(7) }) }))
  put(website, 'photos', folder({ 'a.jpg': { ...file(5), earlier: 2 } }))
  await run({ operation: 'delete', sources: [photos()] })
  await run({ operation: 'delete', sources: [{ connection: website, path: 'photos' }] })
  const { entries, totals } = await store.client.trash()
  const [hidden, copied] = entries
  expect(copied).toMatchObject({ way: 'copy', path: 'photos', size: 12, objects: 2, until: null, earlier: { count: 0 } })
  expect(copied?.place).toMatch(/^\.filebridge-trash\/.*\/photos$/)
  expect(hidden).toMatchObject({ way: 'versions', path: 'photos', place: 'photos', size: 5, objects: 1, until_unknown: false, earlier: { count: 2, bytes: 10 } })
  expect(Date.parse(hidden?.until ?? '') - Date.parse(hidden?.deleted_at ?? '')).toBe(30 * 86_400_000)
  expect(totals).toMatchObject({ things: 2, bytes: 17, earlier: { count: 2, bytes: 10 } })
  expect([node(media, 'photos'), node(website, 'photos'), node(website, '.filebridge-trash')]).toEqual([null, null, null])

  end(await store.client.restoreTrash({ ids: entries.map(({ id }) => id) }))
  expect([node(media, 'photos/b/c.jpg')?.kind, node(website, 'photos/a.jpg')?.kind]).toEqual(['file', 'file'])
  expect((await store.client.trash()).entries).toEqual([])
})

test('what a bucket keeps comes back beside something new, and stays where it was if its folder gets another name', async () => {
  put(website, 'photos', folder({ 'a.jpg': file(5), 'b.jpg': file(6) }))
  await run({ operation: 'delete', sources: [{ connection: website, path: 'photos/a.jpg' }] })
  const [entry] = (await store.client.trash()).entries
  await run({ operation: 'move', sources: [{ connection: website, path: 'photos' }], target: { connection: website, path: '' }, name: 'pictures' })
  expect((await store.client.trash()).entries).toMatchObject([{ path: 'photos/a.jpg', place: 'photos/a.jpg' }])
  put(website, 'photos', folder({ 'a.jpg': file(9) }))
  const back = end(await store.client.restoreTrash({ ids: [entry?.id ?? ''] }))
  expect(back.warnings).toEqual(['"photos/a.jpg" exists again, so the old one came back as "photos/a (2).jpg".'])
  expect([node(website, 'photos/a.jpg'), node(website, 'photos/a (2).jpg')]).toMatchObject([{ size: 9 }, { size: 5 }])
})

test('deleting for good takes what is kept, except for what is locked', async () => {
  put(website, 'old.pdf', file(5))
  put(website, 'contract.pdf', { ...file(5), locked: '3 March 2031' })
  put(media, 'old.pdf', file(5))
  await run({ operation: 'delete', sources: ['old.pdf', 'contract.pdf'].map((path) => ({ connection: website, path })) })
  await run({ operation: 'delete', sources: [{ connection: media, path: 'old.pdf' }] })
  const ids = (await store.client.trash()).entries.map(({ id }) => id)
  const erased = end(await store.client.eraseTrash({ ids }))
  expect(erased.files).toMatchObject({ done: 2, failed: 1 })
  expect((await problems(erased)).filter(Boolean)).toEqual(['"contract.pdf" is locked by the bucket until 3 March 2031, so it stays'])
  expect((await store.client.trash()).entries).toMatchObject([{ path: 'contract.pdf', problem: { code: 'cannot_erase' } }])
  expect(node(media, '.filebridge-trash')).toBeNull()
})

test('the size before a deletion or a move, and why something cannot go', async () => {
  const { client } = store
  put(media, 'photos', many(5_000))
  put(website, 'photos', many(5_000))
  const size = (connection: string, wish: 'delete' | 'move', path = 'photos') => client.size(connection, { path, kind: 'folder', for: wish })
  expect(await size(media, 'delete')).toEqual({ way: 'copy', objects: 5_000, bytes: 5_000_000, complete: true, requests: 5_042, refused: null })
  // Only a deletion can do without copies.
  expect(await size(website, 'delete')).toMatchObject({ way: 'versions', objects: 0 })
  expect(await size(website, 'move')).toMatchObject({ way: 'copy', objects: 5_000 })
  expect(await size('local', 'delete', 'srv')).toMatchObject({ way: 'folder', objects: 0, refused: null })
  fake.mostCounted = 2_000
  expect(await size(media, 'move')).toMatchObject({ objects: 2_000, bytes: 2_000_000, complete: false })
  expect(await size(media, 'move', 'cold storage')).toMatchObject({ way: 'copy', refused: { code: 'cannot_move' } })
  expect(await problems(await run({ operation: 'delete', sources: [{ connection: media, path: 'cold storage' }] }))).toEqual([expect.stringMatching(/^"reel-1\.mov" is archived/)])
  expect(node(media, 'cold storage')?.kind).toBe('folder')
  await expect(client.size(media, { path: '../x', kind: 'folder', for: 'move' })).rejects.toMatchObject({ code: 'bad_request' })
})

test('a name that is taken is found before anything is copied', async () => {
  put(media, 'photos', many(5_000))
  put(media, 'pictures', folder({ 'x.jpg': file(1) }))
  const { id } = await store.client.createTransfer({ ...rename('pictures'), on_conflict: 'fail' })
  expect(phasesOf(fake.transfers.get(id))).toEqual(['counting', null])
  expect(fake.transfers.get(id)).toMatchObject({ files: { failed: 1 } })
  expect(await problems(fake.transfers.get(id))).toEqual(['"pictures" exists already at the target'])
})

test('a folder without a marker goes with the last thing in it, and one that somebody has made stays', async () => {
  const { client } = store
  const gone = (path: string) => ({ code: 'path_not_found', message: `there is no folder "${path}"; in an object store, a folder goes with the last thing in it` })
  const move = (from: string, to: string): NewTransfer => ({ operation: 'move', sources: [{ connection: media, path: from }], target: { connection: media, path: to } })
  put(media, 'a', folder({ b: folder({ 'c.txt': file(5) }) }))
  put(media, 'two', folder({ 'd.txt': file(5) }))
  await client.createFolder(media, { path: 'made' })
  await run(move('a/b/c.txt', 'two'))
  expect([node(media, 'a/b'), node(media, 'a')]).toEqual([null, null])
  await expect(client.files(media, 'a/b', null)).rejects.toMatchObject(gone('a/b'))

  const refused = await run(move('two/c.txt', 'a'))
  expect(refused).toMatchObject({ state: 'finished', files: { failed: 1 } })
  expect((await client.transferItems(refused.id)).items[0]?.error).toMatchObject({
    code: 'path_not_found',
    message: `the target cannot be used: ${gone('a').message}, so make it first`,
    details: { field: 'target' },
  })
  // A copy makes the folder again, as everywhere in an object store.
  await run({ sources: [{ connection: 'local', path: 'home/user/Documents/empty.txt' }], target: { connection: media, path: 'a/b' } })
  expect(node(media, 'a/b/empty.txt')?.kind).toBe('file')

  await run(move('two/c.txt', 'made'))
  await run(move('made/c.txt', 'two'))
  expect((await client.files(media, 'made', null)).entries).toEqual([])
  expect((await client.files(media, '', null)).complete).toBe(true)
  // Other servers keep an empty folder.
  await run({ operation: 'delete', sources: [{ connection: 'local', path: 'home/user/Pictures/2025 Mountains' }, { connection: 'local', path: 'home/user/Pictures/2024 Lisbon' }] })
  expect(node('local', 'home/user/Pictures')?.kind).toBe('folder')
})

test('the trash is something in a folder too, and what comes back brings its folder along', async () => {
  put(media, 'one', folder({ 'a.txt': file(5) }))
  put(website, 'one', folder({ 'a.txt': file(5) }))
  await run({ operation: 'delete', sources: [{ connection: media, path: 'one/a.txt' }] })
  await run({ operation: 'delete', sources: [{ connection: website, path: 'one/a.txt' }] })
  expect([node(media, 'one')?.kind, node(website, 'one')]).toEqual(['folder', null])
  const [hidden, copied] = (await store.client.trash()).entries
  end(await store.client.restoreTrash({ ids: [hidden?.id ?? ''] }))
  expect(node(website, 'one/a.txt')?.kind).toBe('file')
  end(await store.client.eraseTrash({ ids: [copied?.id ?? ''] }))
  expect(node(media, 'one')).toBeNull()
})

test('an active transfer says too what is on its way, and nothing comes back before the end of that', async () => {
  put(website, 'large', many(25_000))
  put(website, 'small', folder({ 'a.jpg': file(5) }))
  const { id } = await store.client.createTransfer({ operation: 'delete', sources: ['large', 'small'].map((path) => ({ connection: website, path })) })
  for (let n = 0; n < 60 && fake.transfers.get(id).warnings.length === 0; n++) fake.transfers.step(1)
  expect(fake.transfers.get(id)).toMatchObject({ state: 'active', files: { total: 2, done: 1 }, warnings: ['"large" is on its way to the trash.'] })
  const refusal = {
    code: 'in_use',
    message: 'nothing of this deletion can be put back yet, because "large" is still on its way to the trash; wait until that has ended, or resume it if it is paused',
    details: { transfer: id },
  }
  const ids = (await store.client.trash()).entries.map((entry) => entry.id)
  expect(ids).toHaveLength(1)
  for (const action of ['pause', 'cancel'] as const) {
    await expect(store.client.restoreTrash({ ids })).rejects.toMatchObject(refusal)
    await store.client.controlTransfer(id, action)
  }
  await expect(store.client.restoreTransfer(id)).rejects.toMatchObject(refusal)
  for (let n = 0; n < 10; n++) fake.transfers.step(1)
  expect(end(await store.client.restoreTransfer(id)).files.done).toBe(2)
})

test('it does not count that somebody can still stop another part of it', async () => {
  put(website, 'large', many(25_000))
  put(website, 'small', folder({ 'a.jpg': file(5) }))
  const later = Array.from({ length: 8 }, (_, n) => `later ${n}`)
  for (const name of later) put(website, name, many(25_000))
  const { id } = await store.client.createTransfer({ operation: 'delete', sources: ['small', 'large', ...later].map((path) => ({ connection: website, path })) })
  for (let n = 0; n < 60 && fake.transfers.get(id).warnings.length === 0; n++) fake.transfers.step(1)
  const { files, warnings } = fake.transfers.get(id)
  expect(files.done).toBe(1)
  expect(files.total - files.done).toBeGreaterThan(warnings.length)
  const ids = (await store.client.trash()).entries.map((entry) => entry.id)
  const message = expect.stringMatching(/^nothing of this deletion can be put back yet, because "(large|later \d)" is still on its way/) as string
  await expect(store.client.restoreTrash({ ids })).rejects.toMatchObject({ code: 'in_use', message, details: { transfer: id } })
})
