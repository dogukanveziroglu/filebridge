import { afterEach, beforeEach, expect, test } from 'vitest'
import type { EngineClient } from '../engine/client'
import type { EngineStore } from '../engine/store'
import type { Location, NewTransfer, Transfer } from '../engine/types'
import { signedIn } from '../test/engine'
import type { FakeEngine } from './engine'
import { compare } from './replace'
import { type FakeNode, file, files, find, folder, other } from './tree'

const backup = 'c_k3v7m2q9ab4x'
const media = 'c_w5t2hn6p3rzd' // an object store
const printShop = 'c_p2f6s3u7k4vb' // FTP
const local = (path: string): Location => ({ connection: 'local', path })
const there = (path: string): Location => ({ connection: backup, path })

let store: EngineStore
let fake: FakeEngine
let client: EngineClient
beforeEach(async () => {
  ;({ store, fake } = await signedIn())
  client = store.client
})
afterEach(() => store.stop())

const at = (time: string | null, size: number | null = 5) => ({ mtime: time, size })
const [early, late] = ['2026-01-02T03:04:05Z', '2026-01-02T03:04:06Z']

// The table of docs/design/engine.md, "When a file counts as changed".
test.each([
  ['the source is later, same size', at(late), at(early), 'replace'],
  ['the source is later, another size', at(late, 6), at(early), 'replace'],
  ['the same time, same size', at(late), at(late), 'unchanged'],
  ['the same time, another size', at(late, 6), at(late), 'replace'],
  ['the source is earlier, same size', at(early), at(late), 'newer'],
  ['the source is earlier, another size', at(early, 6), at(late), 'newer'],
  ['the time of the source is not known', at(null), at(late), 'unknown'],
  ['the time of the target is not known', at(late, 6), at(null), 'unknown'],
  ['neither time is known', at(null), at(null), 'unknown'],
  ['the same time, and one size is not known', at(late, null), at(late), 'unchanged'],
])('an update, %s', (_, source, target, verdict) => {
  expect(compare(source, target)).toEqual(verdict)
})

test.each([
  // The target has cut the time off, or rounded it.
  ['2026-01-02T03:04:05.900Z', '2026-01-02T03:04:05Z', 1000, 'unchanged'],
  ['2026-01-02T03:04:05.900Z', '2026-01-02T03:04:06Z', 1000, 'unchanged'],
  ['2026-01-02T03:04:05.900Z', '2026-01-02T03:04:04Z', 2000, 'unchanged'],
  // One whole step is a difference, and so is a part of one that the target cannot have made.
  ['2026-01-02T03:04:06Z', '2026-01-02T03:04:05Z', 1000, 'replace'],
  ['2026-01-02T03:04:05.900Z', '2026-01-02T03:04:05.100Z', 1000, 'replace'],
  ['2026-01-02T03:04:05.100Z', '2026-01-02T03:04:05.900Z', 1000, 'newer'],
  ['2026-01-02T03:04:05.900Z', '2026-01-02T03:04:05Z', 1, 'replace'],
])('%s is compared with %s in steps of %d ms', (source, target, step, verdict) => {
  expect(compare(at(source), at(target), step)).toEqual(verdict)
})

const node = ({ connection, path }: Location) => {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  return tree ? find(tree, path) : null
}
/** Puts something into a folder that exists. */
function put(place: Location, thing: FakeNode) {
  const name = place.path.slice(place.path.lastIndexOf('/') + 1)
  const above = node({ ...place, path: place.path.slice(0, -name.length - 1) })
  if (above?.kind !== 'folder') throw new Error(`there is no folder for ${place.path}`)
  above.children.set(name, thing)
}
const step = (count = 6) => {
  for (let n = 0; n < count; n++) fake.transfers.step(1)
}
/** Runs a transfer to its end. */
async function run(request: NewTransfer | Promise<Transfer>): Promise<Transfer> {
  const { id } = await ('sources' in request ? client.createTransfer(request) : request)
  step()
  return client.transfer(id)
}
const site = (rule: 'replace' | 'update'): NewTransfer => ({ sources: [local('srv/site')], target: there(''), on_conflict: rule })
const names = (place: Location) => {
  const found = node(place)
  return found?.kind === 'folder' ? [...found.children.keys()] : []
}
const sizeOf = (place: Location) => {
  const found = node(place)
  return found?.kind === 'file' ? found.size : undefined
}
const entries = async () => (await client.trash()).entries
const reasons = async ({ id }: Transfer) =>
  Object.fromEntries(
    (await client.transferItems(id)).items.map(({ source, state, error }) => [source.path.split('/').at(-1), [state, error?.message]]),
  )

/** A folder that both sides have. Only the target has the photo, and only the source has the page about.html. */
function twoSites() {
  const style = file(30, 9) // at one time, or a second can pass between two of them
  put(local('srv/site'), folder({ 'index.html': file(200, 1), 'style.css': { ...style }, css: folder({ 'a.css': file(7, 1) }), 'about.html': file(9, 1) }))
  put(there('site'), folder({ 'index.html': file(100, 9), 'style.css': { ...style }, css: folder({ 'a.css': file(6, 9) }), 'photo.jpg': file(1, 9) }))
}

test('every file gets its new version, the old ones are in the trash, and what only the target has stays', async () => {
  twoSites()
  const copy = await run(site('replace'))
  expect(copy).toMatchObject({ state: 'finished', in_trash: 0, warnings: [], files: { total: 4, done: 4, skipped: 0, failed: 0, replaced: 3, unchanged: 0 } })
  expect(names(there('site')).toSorted()).toEqual(['.filebridge-trash', 'about.html', 'css', 'index.html', 'photo.jpg', 'style.css'])
  expect(sizeOf(there('site/index.html'))).toBe(200)
  expect(sizeOf(there('site/css/a.css'))).toBe(7)
  // The new files have the times of the originals, or the next update could not tell anything.
  expect(node(there('site/index.html'))).toEqual(node(local('srv/site/index.html')))

  const old = await entries()
  expect(Object.fromEntries(old.map(({ path, size }) => [path, size]))).toEqual({ 'site/css/a.css': 6, 'site/index.html': 100, 'site/style.css': 30 })
  expect(old.every(({ replaced, transfer }) => replaced && transfer === copy.id)).toBe(true)
  expect(old.find(({ path }) => path === 'site/css/a.css')?.place).toMatch(/^site\/css\/\.filebridge-trash\/[\d_-]+a+\d\/a\.css$/)
  // Nobody can undo it in one step.
  await expect(client.restoreTransfer(copy.id)).rejects.toMatchObject({ code: 'bad_request', message: expect.stringContaining('this copy has replaced files') })
})

test('an update copies what has changed, and only counts the rest', async () => {
  twoSites()
  put(there('site/newer.txt'), file(1, 1))
  put(local('srv/site/newer.txt'), file(2, 9))
  put(there('site/unknown.txt'), file(1, null))
  put(local('srv/site/unknown.txt'), file(2, 9))
  const { id } = await client.createTransfer(site('update'))
  step(1)
  expect((await client.transferItems(id)).items.map(({ source }) => source.path)).not.toContain('srv/site/style.css')
  step()
  const update = await client.transfer(id)
  expect(update).toMatchObject({ files: { total: 5, done: 3, skipped: 2, failed: 0, replaced: 2, unchanged: 1 } })
  expect(update.warnings).toEqual(['Files that are newer at the target, or of which nobody can tell: 2. They were not copied; the list of files names them.'])
  expect(await reasons(update)).toMatchObject({
    'index.html': ['done', undefined],
    'newer.txt': ['skipped', expect.stringMatching(/^"newer\.txt" at the target is newer \(20[\d :-]+ there, 20[\d :-]+ here, in UTC\)$/)],
    'unknown.txt': ['skipped', '"unknown.txt" exists already at the target, and nobody can tell which of the two is newer'],
  })
  expect(sizeOf(there('site/newer.txt'))).toBe(1)

  // The next one has nothing to do.
  const again = await run(site('update'))
  expect(again.files).toEqual({ total: 2, done: 0, skipped: 2, failed: 0, replaced: 0, unchanged: 4 })
  expect(await entries()).toHaveLength(2)
})

test('an update that has nothing to do has no files at all', async () => {
  const same = files(50, (n) => `${n}.txt`, 10)
  put(local('srv/site'), folder({ ...same }))
  put(there('site'), folder({ ...same }))
  expect(await run(site('update'))).toMatchObject({ state: 'finished', bytes: { total: 0, done: 0 }, warnings: [], files: { total: 0, done: 0, unchanged: 50 } })
})

test.each(['replace', 'update'] as const)('only a file is replaced, and only by a file: %s', async (rule) => {
  put(local('srv/site'), folder({ a: file(1), b: file(1), c: folder({ 'x.txt': file(1) }), 'd.txt': file(1) }))
  put(there('site'), folder({ a: folder({ 'kept.txt': file(9) }), b: other('link'), c: file(9) }))
  const copy = await run(site(rule))
  expect(copy.files).toMatchObject({ done: 1, skipped: 3, failed: 0, replaced: 0 })
  expect(await reasons(copy)).toMatchObject({
    a: ['skipped', '"a" exists already at the target, and is not a file'],
    b: ['skipped', '"b" exists already at the target, and is not a file'],
    // Nothing of what is in the folder has a place there, and trying again would not change that.
    c: ['skipped', '"c" exists already at the target'],
  })
  // These were not left out because of their times.
  expect(copy.warnings).toEqual([])
  expect(names(there('site/a'))).toEqual(['kept.txt'])
  expect(sizeOf(there('site/c'))).toBe(9)
  expect(await entries()).toEqual([])
})

test('the target is looked at again right before a file is replaced', async () => {
  for (const name of ['folder', 'newer', 'gone']) put(local(`srv/${name}`), file(5, 1))
  for (const name of ['folder', 'newer', 'gone']) put(there(name), file(4, 9))
  const sources = ['folder', 'newer', 'gone'].map((name) => local(`srv/${name}`))
  const { id } = await client.createTransfer({ sources, target: there(''), on_conflict: 'update' })
  step(1)
  expect((await client.transferItems(id)).items.map(({ state }) => state)).toEqual(['verifying', 'verifying', 'verifying'])
  put(there('folder'), folder({ 'kept.txt': file(9) }))
  put(there('newer'), file(3, 0))
  const target = node(there(''))
  if (target?.kind === 'folder') target.children.delete('gone')
  step()
  const copy = await client.transfer(id)
  expect(copy.files).toMatchObject({ done: 1, skipped: 2, replaced: 0 })
  expect(names(there('folder'))).toEqual(['kept.txt'])
  expect(sizeOf(there('newer'))).toBe(3)
  expect(await entries()).toEqual([])
})

test('at an FTP server, nobody can tell whether another spelling is the same name', async () => {
  const shop = (path: string) => ({ connection: printShop, path })
  for (const name of ['Report.txt', 'cards.pdf', 'New.txt']) put(local(`srv/${name}`), file(5, 1))
  put(local('srv/Docs'), folder({ 'a.txt': file(1) }))
  put(shop('report.txt'), file(4, 9))
  put(shop('docs'), folder({ 'a.txt': file(2) }))
  const sources = ['Report.txt', 'cards.pdf', 'New.txt', 'Docs'].map((name) => local(`srv/${name}`))
  const copy = await run({ sources, target: shop(''), on_conflict: 'replace' })
  expect(copy.files).toMatchObject({ total: 4, done: 2, skipped: 2, replaced: 1 })
  expect(await reasons(copy)).toMatchObject({
    'Report.txt': ['skipped', 'the target has "report.txt", and nobody can tell whether that is the same name for the server'],
    Docs: ['skipped', 'the target has "docs", and nobody can tell whether that is the same name for the server'],
  })
  expect(names(shop(''))).not.toContain('Report.txt')
  expect(sizeOf(shop('docs/a.txt'))).toBe(2)
  // It can also have got there during the upload.
  const running = await client.createTransfer({ sources: [local('srv/New.txt')], target: shop('docs'), on_conflict: 'replace' })
  step(1)
  expect((await client.transferItems(running.id)).items).toMatchObject([{ state: 'verifying' }])
  put(shop('docs/new.txt'), file(3, 1))
  expect((await run(client.transfer(running.id))).files).toMatchObject({ done: 0, skipped: 1 })
  expect(names(shop('docs')).toSorted()).toEqual(['a.txt', 'new.txt'])
  // Another server says it, and a copy that keeps both needs no answer.
  put(there('report.txt'), file(4, 9))
  expect((await run({ sources: [local('srv/Report.txt')], target: there(''), on_conflict: 'replace' })).files).toMatchObject({ done: 1, replaced: 0 })
  expect((await run({ sources: [local('srv/Report.txt')], target: shop('') })).files).toMatchObject({ done: 1 })
})

test('the second source with a name does not take the file of the first one away', async () => {
  put(local('srv/one'), folder({ 'x.txt': file(1, 1) }))
  put(local('srv/two'), folder({ 'x.txt': file(2, 1) }))
  put(there('x.txt'), file(9, 9))
  const copy = await run({ sources: [local('srv/one/x.txt'), local('srv/two/x.txt')], target: there(''), on_conflict: 'replace' })
  expect(copy.files).toMatchObject({ total: 2, done: 1, skipped: 1, replaced: 1 })
  expect(sizeOf(there('x.txt'))).toBe(1)
  expect(await entries()).toMatchObject([{ path: 'x.txt', size: 9 }])
})

test('a file is never replaced by itself, and nothing gets into a trash', async () => {
  put(local('srv/x.txt'), file(1))
  expect(await run({ sources: [local('srv/x.txt')], target: local('srv'), on_conflict: 'replace' })).toMatchObject({ files: { skipped: 1, replaced: 0 } })
  put(local('srv/.filebridge-trash'), folder({ 'x.txt': file(2) }))
  expect(await run({ sources: [local('srv/x.txt')], target: local('srv/.filebridge-trash'), on_conflict: 'replace' })).toMatchObject({ files: { skipped: 1 } })
  expect(sizeOf(local('srv/.filebridge-trash/x.txt'))).toBe(2)
})

test('a server that cannot give files other names, or does not keep their times', async () => {
  put(local('srv/catalogue.sqlite'), file(5, 1))
  put(local('srv/cards.pdf'), file(5, 1))
  const copy = (name: string, connection: string, rule: 'replace' | 'update') =>
    run({ sources: [local(`srv/${name}`)], target: { connection, path: '' }, on_conflict: rule })
  expect(await reasons(await copy('catalogue.sqlite', media, 'replace'))).toEqual({
    'catalogue.sqlite': ['failed', 'this connection cannot put "catalogue.sqlite" into a trash, so it cannot be replaced'],
  })
  for (const [name, connection] of [['catalogue.sqlite', media], ['cards.pdf', printShop]] as const) {
    const update = await copy(name, connection, 'update')
    const noUpdate = expect.stringMatching(/^An update is not possible at this target, because it does not keep the times of files/)
    expect(update).toMatchObject({ files: { skipped: 1, unchanged: 0 }, warnings: [noUpdate, expect.stringMatching(/nobody can tell: 1\./)] })
    // It says so as well if every file is new.
    put(local(`srv/new ${connection}`), file(5, 1))
    expect(await copy(`new ${connection}`, connection, 'update')).toMatchObject({ files: { done: 1 }, warnings: [noUpdate] })
  }
  expect((await copy('cards.pdf', printShop, 'replace')).files).toMatchObject({ done: 1, replaced: 1 })
  expect(await entries()).toMatchObject([{ place: expect.stringMatching(/^filebridge-trash\//), replaced: true }])
})

test('an old version comes back beside the new one', async () => {
  twoSites()
  await run(site('replace'))
  const id = (await entries()).find(({ path }) => path === 'site/index.html')?.id ?? ''
  const back = await run(client.restoreTrash({ ids: [id] }))
  expect(back.warnings).toEqual(['"index.html" exists already there, so it is called "index (2).html" now.'])
  expect(sizeOf(there('site/index.html'))).toBe(200)
  expect(sizeOf(there('site/index (2).html'))).toBe(100)
  expect(await entries()).toHaveLength(2)
})

test('of very many warnings only the first ones are there, and the number of the others', async () => {
  const many = files(60, (n) => `${n}.txt`, 10)
  put(there('many'), folder({ ...many }))
  put(local('srv/many'), folder({ ...many }))
  const sources = Object.keys(many).map((name) => local(`srv/many/${name}`))
  const rest = expect.stringMatching(/^Warnings that are not shown here: 50\. The list of files has all new names/)
  const others = 'New names that are not shown here: 50. All of them are in the list of files.'
  const isNew = expect.stringMatching(/^"\d+\.txt" exists already at the target, so the copy is called "\d+ \(2\)\.txt"\.$/)
  const both = await client.createTransfer({ sources, target: there('many') })
  step(30)
  expect(await client.transfer(both.id)).toMatchObject({ warnings: [], notes: [...Array.from({ length: 10 }, () => isNew), others] })

  const copy = await client.createTransfer({ sources, target: there('many'), on_conflict: 'replace' })
  step(30)
  expect(await client.transfer(copy.id)).toMatchObject({ state: 'finished', warnings: [], files: { replaced: 60 } })
  const ids = (await entries()).map(({ id }) => id)
  const back = await client.restoreTrash({ ids })
  step(30)
  const { warnings } = await client.transfer(back.id)
  expect(warnings).toHaveLength(11)
  expect(warnings.at(-1)).toEqual(rest)
})

test('the list of the trash and its numbers can have only the old versions, or only the rest', async () => {
  twoSites()
  await run(site('replace'))
  await run({ operation: 'delete', sources: [there('site/photo.jpg')] })
  const page = async (replaced?: boolean) => await client.trash({ connection: backup, ...(replaced !== undefined && { replaced }) })
  expect((await page()).totals).toMatchObject({ things: 4, replaced: 3 })
  const [old, deleted] = [await page(true), await page(false)]
  expect(old.totals).toMatchObject({ things: 3, replaced: 3, bytes: 136 })
  expect(deleted.totals).toMatchObject({ things: 1, replaced: 0 })
  expect(deleted.entries.map(({ path }) => path)).toEqual(['site/photo.jpg'])

  // An erase of one of them never touches the other.
  await run(client.eraseTrash({ all: { replaced: true, seen: old.totals?.seen ?? '' } }))
  expect((await entries()).map(({ path }) => path)).toEqual(['site/photo.jpg'])
  await expect(fake.fetch('/v1/trash?replaced=maybe', { headers: { Authorization: `Bearer ${await token()}` } }).then((r) => r.json())).resolves.toMatchObject({
    error: { code: 'bad_request', details: { field: 'replaced' } },
  })
})

test('what an erase has found in the place of an old version is no old version', async () => {
  twoSites()
  await run(site('replace'))
  const [old] = await entries()
  if (!old) throw new Error('nothing was replaced')
  const versions = async () => (await client.versions(backup, old.path)).versions.filter(({ trash }) => trash !== '').map(({ id }) => id)
  expect(await versions()).toEqual([old.id])
  put(there(old.place), file(7, 1))
  await run(client.eraseTrash({ ids: [old.id] }))
  expect((await entries()).find(({ id }) => id === old.id)).toMatchObject({ size: 7, problem: { code: 'changed' } })
  expect(await versions()).toEqual([])
})

/** That of a session of its own. */
async function token(): Promise<string> {
  const answer = await fake.fetch('/v1/ui/session', { method: 'POST', body: JSON.stringify({ ticket: fake.ticket() }) })
  return ((await answer.json()) as { token: string }).token
}

test('old versions in a deleted folder go with the folder, and the numbers name them', async () => {
  twoSites()
  await run(site('replace'))
  await run({ operation: 'delete', sources: [there('site')] })
  const { totals } = await client.trash({ replaced: false })
  expect(totals).toMatchObject({ things: 1, replaced: 0, holds: 3 })
  await run(client.eraseTrash({ all: { replaced: false, seen: totals?.seen ?? '' } }))
  expect(await entries()).toEqual([])
})

test('a copy that replaces, and everything else at its place, are in the way of each other', async () => {
  twoSites()
  put(there('site/old.txt'), file(5, 9))
  await run({ operation: 'delete', sources: [there('site/old.txt')] })
  const [deleted] = await entries()
  const refused = (request: Promise<Transfer>, transfer: string) =>
    expect(request).rejects.toMatchObject({ code: 'in_use', details: { transfer } })
  const others: (() => Promise<Transfer>)[] = [
    () => client.createTransfer(site('update')),
    () => client.createTransfer({ ...site('replace'), on_conflict: 'keep_both' }),
    () => client.createTransfer({ sources: [there('site/css')], target: local('srv') }),
    () => client.createTransfer({ operation: 'move', sources: [there('site')], target: there('photos') }),
    () => client.createTransfer({ operation: 'delete', sources: [there('site/index.html')] }),
    () => client.restoreTrash({ ids: [deleted?.id ?? ''] }),
  ]
  const { id } = await client.createTransfer(site('replace'))
  for (const begin of others) await refused(begin(), id)
  await client.controlTransfer(id, 'cancel')
  for (const begin of others) {
    const first = await begin()
    await refused(client.createTransfer(site('replace')), first.id)
    await client.controlTransfer(first.id, 'cancel')
  }

  // Emptying the trash there is none of them, and neither is a copy to another place.
  await client.eraseTrash({ ids: [deleted?.id ?? ''] })
  await client.createTransfer(site('replace'))
  await client.createTransfer({ sources: [local('srv/backup')], target: there(''), on_conflict: 'replace' })
})

test('what a copy that still runs has replaced stays until it has ended', async () => {
  put(local('srv/site'), folder({ 'a.txt': file(1, 1), 'b.iso': file(900_000_000, 1) }))
  put(there('site'), folder({ 'a.txt': file(2, 9) }))
  const { id } = await client.createTransfer(site('replace'))
  step(4)
  const [old] = await entries()
  expect(old).toMatchObject({ path: 'site/a.txt', replaced: true })
  await expect(client.eraseTrash({ ids: [old?.id ?? ''] })).rejects.toMatchObject({ code: 'in_use', details: { transfer: id } })
  expect(await client.controlTransfer(id, 'cancel')).toMatchObject({ files: { done: 1, replaced: 1 } })
  await run(client.eraseTrash({ ids: [old?.id ?? ''] }))
  expect(await entries()).toEqual([])
})

test('what the engine refuses at once', async () => {
  twoSites()
  const refused = (request: NewTransfer, field: string) =>
    expect(client.createTransfer(request)).rejects.toMatchObject({ code: 'bad_request', details: { field } })
  // Only a copy can replace.
  for (const rule of ['replace', 'update'] as const) {
    await refused({ operation: 'move', sources: [there('site/index.html')], target: there('photos'), on_conflict: rule }, 'on_conflict')
  }
  // The first source would get the place of the second one.
  await refused({ sources: [local('srv/site'), there('site/css')], target: there(''), on_conflict: 'replace' }, 'sources')
  await refused({ sources: [local('srv/site'), there('site')], target: there(''), on_conflict: 'update' }, 'sources')
  // The target can take the two for one name.
  await refused({ sources: [local('srv/site'), there('SITE/css')], target: there(''), on_conflict: 'replace' }, 'sources')
  // It would replace files of its own.
  await refused({ sources: [there('site/site')], target: there(''), on_conflict: 'replace' }, 'sources')
  // What is in the root of a connection goes to the target itself, and not into a folder in it.
  await refused({ sources: [local(''), there('site/css')], target: there('site'), on_conflict: 'replace' }, 'sources')
  await refused({ sources: [local(''), there('site/css')], target: there('site'), on_conflict: 'update' }, 'sources')
})
