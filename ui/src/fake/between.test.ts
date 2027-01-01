import { afterEach, beforeEach, expect, test } from 'vitest'
import type { EngineClient } from '../engine/client'
import type { EngineStore } from '../engine/store'
import type { NewTransfer, Transfer, TransferItem } from '../engine/types'
import { signedIn } from '../test/engine'
import type { FakeEngine } from './engine'
import { payload } from './fail'
import { type FakeFolder, type FakeNode, file, files, find, folder, other } from './tree'

const documents = 'home/user/Documents'
const backup = 'c_k3v7m2q9ab4x'
const media = 'c_w5t2hn6p3rzd'
const team = 'c_7yq4d2xj5mce'
const printShop = 'c_p2f6s3u7k4vb'
const local = (path: string) => ({ connection: 'local', path })
const there = (path: string) => ({ connection: backup, path })

let store: EngineStore
let fake: FakeEngine
let client: EngineClient
beforeEach(async () => {
  ;({ store, fake } = await signedIn())
  client = store.client
})
afterEach(() => store.stop())

const node = (connection: string, path: string): FakeNode | null => {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  return tree ? find(tree, path) : null
}
function dir(connection: string, path: string): FakeFolder {
  const found = node(connection, path)
  if (found?.kind !== 'folder') throw new Error(`no folder ${path}`)
  return found
}
const put = (path: string, what: FakeNode, connection = 'local') => {
  const slash = path.lastIndexOf('/')
  dir(connection, path.slice(0, Math.max(0, slash))).children.set(path.slice(slash + 1), what)
}
const move = (paths: readonly string[], more: Partial<NewTransfer> = {}) =>
  client.createTransfer({ operation: 'move', sources: paths.map(local), target: there(''), ...more })
const steps = (count: number) => {
  for (let n = 0; n < count; n++) fake.transfers.step(1)
}
/** Goes on until nothing is left to copy, and the next step looks at the originals. */
async function untilCopied({ id }: Transfer): Promise<void> {
  for (let n = 0; n < 50; n++) {
    const { scanned, files: count } = await client.transfer(id)
    if (scanned && count.total > 0 && count.done + count.skipped + count.failed === count.total) return
    steps(1)
  }
  throw new Error('it does not come to the end of the copy')
}
async function end({ id }: Transfer): Promise<Transfer> {
  steps(20)
  return client.transfer(id)
}
const itemsOf = async ({ id }: Transfer) => (await client.transferItems(id)).items
const failed = async ({ id }: Transfer): Promise<TransferItem[]> => (await client.transferItems(id, { state: 'failed' })).items
const reason = async (transfer: Transfer) => (await failed(transfer))[0]?.error
/** Where the first original of a move is, also if nobody has looked at it there yet. */
const placeOf = ({ id }: Transfer) => fake.trash.placesOf(id)[0] ?? ''
const entries = async (transfer?: string) => (await client.trash(transfer === undefined ? {} : { transfer })).entries

test('everything is copied, and then the originals are in the trash beside their old place', async () => {
  const moved = await end(await move([`${documents}/empty.txt`, `${documents}/Contracts`]))
  expect(moved).toMatchObject({
    operation: 'move',
    state: 'finished',
    files: { total: 39, done: 39, failed: 0 },
    originals: { total: 2, done: 2, failed: 0, bytes: moved.bytes.total },
    in_trash: 2,
    folders: [there(''), local(documents)],
    warnings: [],
  })
  expect(moved.bytes).toEqual({ total: expect.any(Number), done: moved.bytes.total })
  expect(node(backup, 'Contracts/Contract 2020-001.pdf')).toEqual(expect.objectContaining({ kind: 'file' }))
  expect(node('local', `${documents}/Contracts`)).toBeNull()
  expect((await itemsOf(moved)).every(({ target }) => target !== null)).toBe(true) // no line for an original that went
  const [contracts, empty] = await entries(moved.id)
  expect(contracts).toMatchObject({ kind: 'folder', size: moved.bytes.total, unproven: false, moved_to: there('Contracts'), replaced: false, problem: null, transfer: moved.id })
  expect(contracts).not.toHaveProperty('seal')
  expect(contracts?.place).toMatch(/^home\/user\/Documents\/\.filebridge-trash\/[^/]+\/Contracts$/)
  expect(empty).toMatchObject({ kind: 'file', size: 0, moved_to: there('empty.txt') })
})

test('the numbers tell both halves apart, and an original goes only after the last copy', async () => {
  const { id } = await move([`${documents}/Contracts`])
  expect(await client.transfer(id)).toMatchObject({ scanned: false, originals: { total: 1, done: 0, failed: 0, bytes: 0 } })
  await untilCopied({ id } as Transfer)
  expect(await client.transfer(id)).toMatchObject({ state: 'active', originals: { done: 0 }, in_trash: 0 })
  expect(node('local', `${documents}/Contracts`)).not.toBeNull()
  steps(1)
  // It is in the trash, but nobody has looked at it there. So no number and no list has it.
  expect(node('local', `${documents}/Contracts`)).toBeNull()
  expect(await client.transfer(id)).toMatchObject({ state: 'active', originals: { done: 0, bytes: 0 }, in_trash: 0 })
  expect(await client.trash()).toMatchObject({ entries: [], totals: { things: 0, left: 0 } })
  steps(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'finished', originals: { done: 1 }, in_trash: 1 })
})

test('what the engine refuses at once', async () => {
  await client.createTransfer({ operation: 'delete', sources: [local(`${documents}/empty.txt`)] })
  steps(2)
  const [deleted] = await entries()
  const cases: [Partial<NewTransfer>, string, string][] = [
    [{ sources: [local(`${documents}/Contracts`), { connection: media, path: 'masters' }] }, 'sources', 'everything that goes to another connection has to come from one connection; use one transfer for each'],
    [{ sources: [local(deleted?.place ?? '')] }, 'sources', `"${deleted?.place}" is in a trash; put it back first, or copy it`],
    [{ sources: [local(`${documents}/.filebridge-trash`)] }, 'sources', `"${documents}/.filebridge-trash" is in a trash; put it back first, or copy it`],
    [{ name: 'other' }, 'name', 'a move to another connection cannot give a new name; move it first, and then rename it'],
    [{ on_conflict: 'fail' }, 'on_conflict', 'on_conflict must be one of keep_both, skip'],
    [{ on_conflict: 'replace' }, 'on_conflict', 'on_conflict must be one of keep_both, skip'],
    [{ sources: [local('home')] }, 'sources', expect.stringContaining('home folder')],
  ]
  for (const [change, field, message] of cases) {
    await expect(move([`${documents}/Contracts`], change)).rejects.toMatchObject({ code: 'bad_request', message, details: { field } })
  }
})

test.each<[string, string, FakeNode, RegExp]>([
  ['a link', 'cannot_move', other('link'), /^"x" is a symbolic link, and only files and folders can go to another connection$/],
  ['a file without a time', 'cannot_move', file(3, null), /^the server does not say when "x" was changed, .*; copy "x", and then delete the original$/],
  ['a link in it', 'cannot_move', folder({ a: file(1), b: other('link') }), /^nothing of "x" was copied, because something in it cannot be: "x\/b" is a symbolic link\. Take it out of the folder, and try again\. If you copy the folder instead, that is left out, and only the original has it$/],
  ['a list that is not complete', 'cannot_move', folder({ deep: folder({ a: file(1) }, { warnings: ['1 entry is left out.'] }) }), /^nobody can be sure that all of "x" would be copied, so nothing of it was: the folder "x\/deep" could not be read completely: 1 entry is left out\. When that is solved, try again\. If you copy it instead, something can be missing there that only the original has$/],
  ['a folder that cannot be read', 'remote_denied', folder({ deep: folder({}, { fails: ['remote_denied', 'permission denied'] }) }), /^nobody can be sure that all of "x" would be copied, so nothing of it was: permission denied\. When that is solved, try again\./],
  ['a file without a time in it', 'cannot_move', folder({ 'a.txt': file(1, null) }), /^the server does not say when "x\/a\.txt" was changed, .*; copy "x", and/],
  ['a name like that of a trash', 'cannot_move', folder({ 'filebridge-trash-notes': folder({}) }), /"x\/filebridge-trash-notes" has a name that filebridge uses for its trash\. Give it another name, and try again\. If you copy/],
  ['a mounted disk', 'in_use', folder({ disk: folder({}, { stays: ['in_use', 'a disk is mounted at "disk"'] }) }), /^"x" cannot be taken away from there, so nothing of it was copied: a disk is mounted at "disk"$/],
])('nothing is copied of a thing that cannot go: %s', async (_, code, thing, message) => {
  put('srv/x', thing)
  put('srv/ok.txt', file(12))
  const transfer = await end(await move(['srv/x', 'srv/ok.txt']))
  expect(transfer).toMatchObject({ state: 'finished', files: { total: 2, done: 1, failed: 1 }, originals: { total: 2, done: 1, failed: 0 } })
  const items = await failed(transfer)
  expect(items).toHaveLength(1)
  expect(items[0]).toMatchObject({ source: local('srv/x'), error: { code } })
  expect(items[0]?.error?.message.replaceAll('srv/', '')).toMatch(message)
  expect(node(backup, 'x')).toBeNull()
  expect(node('local', 'srv/x')).toBe(thing)
})

test('an object store and a folder of an FTP server keep what they have, and a single file of FTP goes', async () => {
  const fromStore = await end(await client.createTransfer({ operation: 'move', sources: [{ connection: media, path: 'catalogue.sqlite' }], target: there('') }))
  expect(await reason(fromStore)).toMatchObject({ code: 'cannot_move', message: expect.stringMatching(/^this connection cannot have a trash/) })
  put('orders', folder({ 'a.pdf': file(1) }), printShop)
  const fromFtp = await end(
    await client.createTransfer({ operation: 'move', sources: ['orders', 'cards.pdf'].map((path) => ({ connection: printShop, path })), target: there('') }),
  )
  expect(fromFtp.originals).toMatchObject({ total: 2, done: 1 })
  expect((await reason(fromFtp))?.message).toMatch(/^nobody can be sure that all of "orders" would be copied/)
  expect(node(printShop, 'cards.pdf')).toBeNull()
})

test('after the link is gone, another try takes the folder from the beginning', async () => {
  put('srv/x', folder({ a: file(1), b: other('link') }))
  const refused = await end(await move(['srv/x']))
  expect(refused).toMatchObject({ files: { total: 1, failed: 1 }, bytes: { total: 0 }, originals: { done: 0, failed: 0 } })
  // It is free for a copy, also while the rest of the transfer works.
  dir('local', 'srv/x').children.delete('b')
  const again = await client.controlTransfer(refused.id, 'retry')
  expect(again).toMatchObject({ state: 'active', scanned: false, files: { total: 0 } })
  expect(await end(again)).toMatchObject({ files: { total: 1, done: 1, failed: 0 }, originals: { done: 1 } })
})

test('a name that is taken gives a chosen thing another one, or leaves it out with "skip"', async () => {
  put('Contracts', folder({}), backup)
  put('photos.zip', file(1), backup)
  put('srv/photos.zip', file(2))
  const both = await end(await move([`${documents}/Contracts`]))
  expect(both.warnings).toEqual([])
  expect(both.notes).toEqual(['"Contracts" exists already at the target, so the copy is called "Contracts (2)".'])
  expect((await entries(both.id))[0]?.moved_to).toEqual(there('Contracts (2)'))
  put(`${documents}/Contracts`, folder({ 'a.txt': file(1) }))
  const skipped = await end(await move([`${documents}/Contracts`, 'srv/photos.zip', `${documents}/empty.txt`], { on_conflict: 'skip' }))
  expect(skipped).toMatchObject({ files: { total: 3, done: 1, skipped: 2 }, originals: { total: 3, done: 1, failed: 0 } })
  expect(node('local', `${documents}/Contracts`)).not.toBeNull()
  expect(dir(backup, 'Contracts').children.size).toBe(0)
})

test('inside of a folder "skip" means nothing, and two things with one name are not joined', async () => {
  put('srv/x', folder({ a: file(1) }))
  put('srv/deep', folder({ x: folder({ b: file(2) }) }))
  const begun = await move(['srv/x', 'srv/deep/x'], { on_conflict: 'skip' })
  steps(1)
  put('x/a', file(9), backup)
  expect(await end(begun)).toMatchObject({ files: { done: 2, skipped: 0 }, originals: { done: 2 } })
  expect([...dir(backup, 'x').children.keys()]).toEqual(['a', 'a (2)'])
  expect([...dir(backup, 'x (2)').children.keys()]).toEqual(['b'])
})

test('what cannot go leaves no warning about the name of its copy', async () => {
  put('srv/x', folder({ deep: folder({ b: other('link') }) }))
  put('x', folder({}), backup)
  expect(await end(await move(['srv/x']))).toMatchObject({ warnings: [], files: { failed: 1 }, originals: { done: 0 } })
})

test('a large original is compared only before its first part goes', async () => {
  put('srv/x', folder(files(2_500, (n) => `${n}.txt`, 10)))
  const { id } = await move(['srv/x'])
  steps(60)
  const erased = await end(await client.eraseTrash({ ids: (await entries(id)).map((entry) => entry.id) }))
  expect(erased).toMatchObject({ state: 'finished', files: { done: 1, failed: 0 } })
})

test('an original stays if a part of it was not copied, and goes after another try', async () => {
  put('srv/x', folder({ a: file(1), b: file(2) }))
  const begun = await move(['srv/x', `${documents}/empty.txt`])
  steps(1)
  fake.transfers.edit(begun.id, ({ source }) => (source.path === 'srv/x/b' ? { state: 'failed', error: payload('remote_denied', 'the disk is full') } : null))
  const transfer = await end(begun)
  expect(transfer).toMatchObject({ files: { done: 2, failed: 1 }, originals: { total: 2, done: 1, failed: 1 }, in_trash: 1 })
  const [original, copy] = await failed(transfer)
  expect(original).toMatchObject({
    source: local('srv/x'),
    target: null,
    trashed: null,
    error: { code: 'not_copied', message: '1 of the 2 files in "srv/x" was not copied, "srv/x/b", so all of "srv/x" stays where it is' },
  })
  expect(copy).toMatchObject({ source: local('srv/x/b'), target: there('x/b') })
  expect(await client.clearTransfers()).toEqual({ removed: 0 })
  expect(await end(await client.controlTransfer(transfer.id, 'retry'))).toMatchObject({ files: { done: 3, failed: 0 }, originals: { done: 2, failed: 0 } })
})

/** Moves two files, of which the server damages one copy after it has got its name. */
async function moveWithDamage(rule: 'skip' | 'keep_both'): Promise<Transfer> {
  put('srv/x', folder({ a: file(1), b: file(2) }))
  const begun = await move(['srv/x'], { on_conflict: rule })
  steps(1)
  fake.transfers.edit(begun.id, ({ source }) => (source.path === 'srv/x/b' ? { state: 'failed', error: payload('changed', 'it is not the copy that was verified') } : null))
  const transfer = await end(begun)
  expect(transfer).toMatchObject({ files: { done: 1, failed: 1 }, originals: { total: 1, failed: 1 }, in_trash: 0 })
  return transfer
}

test('an original of a damaged copy stays, and goes if another try makes a second copy', async () => {
  const { id } = await moveWithDamage('keep_both')
  expect(await end(await client.controlTransfer(id, 'retry'))).toMatchObject({ files: { failed: 0 }, originals: { done: 1 } })
})

test('another try would take a damaged copy for a file that exists already, so it does nothing', async () => {
  const transfer = await moveWithDamage('skip')
  const refusal = { code: 'changed', message: 'look at the file at the target, and delete it if it is no good' }
  await expect(client.controlTransfer(transfer.id, 'retry')).rejects.toMatchObject(refusal)
  expect(await client.transfer(transfer.id)).toEqual(transfer)
})

test('an original stays if its copy has gone, and another try copies exactly that', async () => {
  put('srv/x', folder({ a: file(1), b: file(2), deep: folder({}) }))
  const begun = await move(['srv/x'])
  await untilCopied(begun)
  dir(backup, 'x').children.delete('b')
  const transfer = await end(begun)
  expect(transfer).toMatchObject({ files: { total: 2, done: 1, failed: 1 }, originals: { failed: 1, done: 0 } })
  expect(await reason(transfer)).toMatchObject({
    code: 'not_copied',
    message: '1 file of "srv/x" is not at the target any more, or has another size there, "srv/x/b", so "srv/x" stays where it is. To copy it once more, try again',
  })
  expect(await end(await client.controlTransfer(transfer.id, 'retry'))).toMatchObject({ files: { done: 2 }, originals: { done: 1 } })
  expect([...dir(backup, 'x').children.keys()].toSorted()).toEqual(['a', 'b', 'deep'])
})

test('the text about a missing copy fits what is missing', async () => {
  put('srv/x', folder({ a: file(1), b: file(2), deep: folder({}) }))
  put('srv/y', folder({ a: file(1), deep: folder({}) }))
  put('srv/z', file(1))
  const begun = await move(['srv/x', 'srv/y', 'srv/z'])
  await untilCopied(begun)
  dir(backup, 'x').children.clear()
  dir(backup, 'y').children.delete('deep')
  put('z', file(7), backup)
  const transfer = await end(begun)
  const messages = (await failed(transfer)).filter(({ target }) => target === null).map(({ error }) => error?.message)
  expect(messages).toEqual([
    '2 files of "srv/x" are not at the target any more, or have another size there, such as "srv/x/a", so "srv/x" stays where it is. To copy them once more, try again',
    'the copy of the folder "y/deep" is not at the target any more, so "srv/y" stays where it is. To copy it once more, try again',
    'the copy of "srv/z" is not at the target any more, or has another size there, so "srv/z" stays where it is. To copy it once more, try again',
  ])
  expect(await end(await client.controlTransfer(transfer.id, 'retry'))).toMatchObject({ originals: { done: 3, failed: 0 } })
})

test('a single file that was changed stays, and one that was written late is named once', async () => {
  put('srv/a.txt', file(1))
  put('srv/b.txt', file(1))
  const begun = await move(['srv/a.txt', 'srv/b.txt'])
  await untilCopied(begun)
  put('srv/a.txt', file(2))
  steps(1)
  put(placeOf(begun), file(3))
  const messages = (await failed(await end(begun))).map(({ error }) => error?.message)
  expect(messages[0]).toMatch(/^"srv\/a\.txt" was changed since it was copied, so it stays where it is\. Copy it again/)
  expect(messages[1]).toMatch(/^"srv\/b\.txt" went to the trash, but "srv\/b\.txt" was written at the last moment/)
})

test('a try to delete an original for good that was given up does not make it proven', async () => {
  put('srv/x', folder({ a: file(1) }))
  const begun = await move(['srv/x'])
  await untilCopied(begun)
  steps(1)
  put(`${placeOf(begun)}/late`, file(9))
  await end(begun)
  const ids = (await entries()).map(({ id }) => id)
  await end(await client.eraseTrash({ ids })) // it has the seal of now
  const { id } = await client.eraseTrash({ ids })
  await client.controlTransfer(id, 'cancel')
  expect((await client.trash()).totals).toMatchObject({ things: 0, left: 1 })
})

test('an original stays if something in it is new, was changed or is gone, and a retry does not help', async () => {
  put('srv/x', folder({ a: file(1) }))
  put('srv/y', folder({ a: file(1) }))
  put('srv/z', file(1))
  put('srv/w', folder({ a: file(1), b: file(1) }))
  put('y', folder({}), backup)
  const begun = await move(['srv/x', 'srv/y', 'srv/z', 'srv/w'])
  await untilCopied(begun)
  put('srv/x/new', file(3))
  put('srv/y/a', file(2))
  dir('local', 'srv').children.delete('z')
  dir('local', 'srv/w').children.delete('b')
  const transfer = await end(begun)
  expect(transfer).toMatchObject({ files: { failed: 0 }, originals: { total: 4, done: 0, failed: 4 }, in_trash: 0 })
  const errors = (await failed(transfer)).map(({ error }) => [error?.code, error?.message])
  expect(errors).toEqual([
    ['changed', expect.stringMatching(/^"srv\/x\/new" is new, or was changed, since "srv\/x" was copied, so "srv\/x" stays where it is\. Copy it again with the rule that replaces older files/)],
    ['changed', expect.stringMatching(/^"srv\/y\/a" is new, or was changed, .* Copy it once more, look at the new copy/)],
    ['path_not_found', '"srv/z" is not at its place any more, so nothing was taken away. Its copy is at "z"'],
    ['changed', expect.stringMatching(/^"srv\/w\/b" is not there any more since "srv\/w" was copied/)],
  ])
  const again = await end(await client.controlTransfer(transfer.id, 'retry'))
  expect(again.originals).toMatchObject({ done: 0, failed: 4 })
})

test('what was written at the last moment is found in the trash, and nothing deletes it by accident', async () => {
  put('srv/x', folder({ a: file(1) }))
  const begun = await move(['srv/x'])
  await untilCopied(begun)
  steps(1)
  const place = placeOf(begun)
  put(`${place}/late`, file(9))
  const transfer = await end(begun)
  expect(transfer).toMatchObject({ originals: { done: 0, failed: 1 }, in_trash: 1 })
  const [item] = await failed(transfer)
  const text = `"srv/x" went to the trash, but "srv/x/late" was written at the last moment, and the target does not have that. Put "srv/x" back, and copy it again with the rule that replaces older files (--update)`
  expect(item).toMatchObject({ target: null, trashed: local(place), error: { code: 'changed', message: text } })
  const { entries: found, totals } = await client.trash({ transfer: transfer.id })
  expect(found[0]?.problem).toMatchObject({ code: 'changed', message: text })
  expect(totals).toMatchObject({ things: 0, left: 1 })
  // Another try can do nothing with what is in the trash, and says so.
  await expect(client.controlTransfer(transfer.id, 'retry')).rejects.toMatchObject({ code: 'changed', message: `somebody has to look at what has failed first: ${text}` })
  expect(await client.transfer(transfer.id)).toMatchObject({ state: 'finished', originals: { failed: 1 } })

  const erase = async () => end(await client.eraseTrash({ ids: [found[0]?.id ?? ''] }))
  expect(await reason(await erase())).toMatchObject({ code: 'changed', message: expect.stringMatching(/^something in "srv\/x" may have been written after it was copied, so nothing was deleted/) })
  // Whoever has seen that can choose it again. An erase of everything still leaves it out.
  expect((await client.trash()).totals).toMatchObject({ things: 0, left: 1 })
  expect(await erase()).toMatchObject({ files: { done: 1 } })
  expect(await entries()).toEqual([])
})

test('what was written into an original later keeps it from an erase of everything, once and again', async () => {
  put('srv/x', folder({ a: file(1) }))
  put('srv/y', file(5))
  const { id } = await end(await move(['srv/x', 'srv/y']))
  const { entries: found, totals } = await client.trash({ transfer: id })
  expect(totals).toMatchObject({ things: 2, bytes: 6, unsized: 0, left: 0 })
  put(`${found.find(({ kind }) => kind === 'folder')?.place}/late`, file(9))
  const erased = await end(await client.eraseTrash({ all: { transfer: id, seen: totals?.seen ?? '' } }))
  expect(erased.files).toMatchObject({ done: 1, failed: 1 })
  const after = await client.trash({ transfer: id })
  expect(after.totals).toMatchObject({ things: 0, left: 1 })
  expect(after.entries[0]?.problem?.code).toBe('changed')
  await expect(client.eraseTrash({ all: { transfer: id, seen: after.totals?.seen ?? '' } })).rejects.toMatchObject({ code: 'in_use' })
})

test('the filter by a transfer has only its things, also when that is off the list', async () => {
  await end(await client.createTransfer({ operation: 'delete', sources: [local(`${documents}/empty.txt`)] }))
  const moved = await end(await move([`${documents}/Contracts`]))
  await client.clearTransfers()
  expect((await entries(moved.id)).map(({ path }) => path)).toEqual([`${documents}/Contracts`])
  await expect(client.trash({ transfer: '' })).rejects.toMatchObject({ code: 'bad_request', details: { field: 'transfer' } })
  await expect(client.eraseTrash({ all: { transfer: '', seen: '1-1' } })).rejects.toMatchObject({ code: 'bad_request' })
})

/** Moves a thing to the backup server, and returns its entry in the trash. */
async function takeAway(source: { connection: string; path: string }) {
  const { id } = await end(await client.createTransfer({ operation: 'move', sources: [source], target: there('') }))
  const [entry] = await entries(id)
  if (!entry) throw new Error('it is not in the trash')
  return { id, entry, erase: async () => reason(await end(await client.eraseTrash({ ids: [entry.id] }))) }
}

test('an original into which a program writes all the time goes with the third choice', async () => {
  put('srv/x', folder({ a: file(1) }))
  const { entry, erase } = await takeAway(local('srv/x'))
  const write = (size: number) => put(`${entry.place}/log`, file(size))
  write(1)
  expect((await erase())?.message).toMatch(/^something in "srv\/x" may have been written after it was copied, so nothing was deleted; look at it, and choose it again/)
  write(2)
  expect(await erase()).toMatchObject({
    code: 'changed',
    message: 'something writes into "srv/x" again and again, so nothing was deleted. End that program, or choose "srv/x" once more: then it goes with whatever is in it by then',
  })
  expect((await client.trash()).totals).toMatchObject({ things: 0, left: 1 })
  write(3)
  expect(await erase()).toBeUndefined()
  expect(await entries()).toEqual([])
})

test.each([
  ['a file', 'Minutes/Week 01.md', (place: string) => put(place, file(9), team)],
  ['a folder', 'Notes', (place: string) => put(`${place}/late`, file(9), team)],
])('where filebridge cannot delete, it still says first that something was written into %s', async (_, path, write) => {
  put('Notes', folder({ a: file(1) }), team)
  dir(team, '').trouble = {}
  const server = fake.connections.find(({ id }) => id === team)
  if (server) server.type = 'drive'
  const { entry, erase } = await takeAway({ connection: team, path })
  write(entry.place)
  expect(await erase()).toMatchObject({ code: 'changed', message: expect.stringContaining('may have been written after it was copied') })
  expect((await entries())[0]).toMatchObject({ unproven: true, problem: { code: 'changed' } })
  expect(await erase()).toMatchObject({ code: 'cannot_erase' })
  expect((await entries())[0]).toMatchObject({ unproven: false, problem: { code: 'cannot_erase' } })
  expect(node(team, entry.place)).not.toBeNull()
})

test('as soon as a part of an original is gone, it is like every other thing of which a part is gone', async () => {
  put('srv/x', folder({ a: file(1), stuck: folder({}, {}) }))
  const { id, entry, erase } = await takeAway(local('srv/x'))
  put(`${entry.place}/late`, file(9))
  dir('local', `${entry.place}/stuck`).trouble = { fails: ['remote_denied', 'permission denied'] }
  await erase()
  expect((await entries())[0]).toMatchObject({ unproven: true, incomplete: false, size: 10 })
  const begun = await end(await client.eraseTrash({ ids: [entry.id] }))
  expect((await entries())[0]).toMatchObject({ unproven: false, incomplete: true, size: null, problem: { code: 'remote_denied' } })
  // Another try takes the rest, and so does an erase of everything.
  expect((await client.trash({ transfer: id })).totals).toMatchObject({ things: 1, left: 0 })
  dir('local', `${entry.place}/stuck`).trouble = {}
  await end(await client.controlTransfer(begun.id, 'retry'))
  expect(await entries()).toEqual([])
})

test('a server that refuses only the rename leaves the original where it is, with everything copied', async () => {
  put('srv/ro', folder({ a: file(1) }, { refuses: 'permission denied' }))
  const transfer = await end(await move(['srv/ro']))
  expect(transfer).toMatchObject({ files: { done: 1, failed: 0 }, originals: { done: 0, failed: 1 }, in_trash: 0 })
  expect(await reason(transfer)).toMatchObject({
    code: 'remote_denied',
    message: 'everything of "srv/ro" was copied, but it cannot be taken away from there, so it stays where it is: permission denied. Change its rights, and try again',
  })
  dir('local', 'srv/ro').trouble = {}
  expect(await end(await client.controlTransfer(transfer.id, 'retry'))).toMatchObject({ originals: { done: 1, failed: 0 } })
})

test('another try can help if something in the folder is in the way, and not if the server can never do it', async () => {
  put('srv/x', folder({ b: other('link') }))
  expect(await reason(await end(await move(['srv/x'])))).toMatchObject({ code: 'cannot_move', retryable: true })
  const fromStore = await client.createTransfer({ operation: 'move', sources: [{ connection: media, path: 'catalogue.sqlite' }], target: there('') })
  expect(await reason(await end(fromStore))).toMatchObject({ code: 'cannot_move', retryable: false })
})

test('the reason of an original that has left the trash says so', async () => {
  put('srv/x', folder({ a: file(1) }))
  const begun = await move(['srv/x'])
  await untilCopied(begun)
  steps(1)
  put(`${placeOf(begun)}/late`, file(9))
  await end(begun)
  const before = await reason(begun)
  await end(await client.restoreTransfer(begun.id))
  expect(await reason(begun)).toMatchObject({ code: 'changed', message: `${before?.message} (it is not in the trash any more)` })
  expect((await failed(begun))[0]?.trashed).toBeNull()
})

test('an original of which nobody knows where it is counts in the trash, but has no size there', async () => {
  put('srv/x', folder({ a: file(5) }))
  put('srv/y', file(3))
  const { id } = await end(await move(['srv/x', 'srv/y']))
  fake.trash.edit(({ path }) => ({ unclear: path === 'srv/x' }))
  expect(await client.transfer(id)).toMatchObject({ in_trash: 2, originals: { unclear: 1, bytes: 3 } })
})

test('a move that waits for its target says where to look for an original that is on its way', async () => {
  put('there', folder({}), backup)
  const begun = await move([`${documents}/Contracts`], { target: there('there') })
  await untilCopied(begun)
  steps(1)
  const { children } = dir(backup, '')
  const target = children.get('there') ?? folder()
  children.delete('there')
  steps(1)
  expect(await client.transfer(begun.id)).toMatchObject({
    state: 'waiting',
    in_trash: 0,
    warnings: [expect.stringMatching(/^It is not known yet whether ".*\/Contracts" got to the trash as it was copied\./)],
  })
  children.set('there', target)
  expect(await end(begun)).toMatchObject({ state: 'finished', originals: { done: 1 }, warnings: [] })
})

test('a restore puts the originals back and leaves the copies', async () => {
  const moved = await end(await move([`${documents}/Contracts`]))
  await end(await client.restoreTransfer(moved.id))
  expect(node('local', `${documents}/Contracts`)).not.toBeNull()
  expect(node(backup, 'Contracts')).not.toBeNull()
  expect(await client.transfer(moved.id)).toMatchObject({ in_trash: 0, originals: { done: 1, bytes: 0 } })
})

test('until the last file is copied, a cancelled move is a cancelled copy', async () => {
  const { id } = await move([`${documents}/Contracts`])
  steps(2)
  expect(await client.controlTransfer(id, 'cancel')).toMatchObject({ state: 'cancelled', originals: { done: 0, failed: 0 } })
  steps(5)
  expect(node('local', `${documents}/Contracts`)).not.toBeNull()
  expect(await entries()).toEqual([])
})

test('a rename that has begun comes to its end after a cancellation, and so does the last look', async () => {
  const begun = await move([`${documents}/Contracts`])
  await untilCopied(begun)
  steps(1)
  const { warnings } = await client.controlTransfer(begun.id, 'cancel')
  expect(warnings).toEqual([expect.stringMatching(/^It is not known yet whether ".*\/Contracts" got to the trash as it was copied\..* look for it at its old place and at ".*\/Contracts"\.$/)])
  steps(1)
  expect(await client.transfer(begun.id)).toMatchObject({ state: 'cancelled', in_trash: 1, originals: { done: 1 }, warnings: [] })
})

test('a paused move says of which original nobody knows where it is, until somebody has looked', async () => {
  const begun = await move([`${documents}/Contracts`])
  await untilCopied(begun)
  steps(1)
  const { warnings, in_trash: inTrash } = await client.controlTransfer(begun.id, 'pause')
  expect(inTrash).toBe(0)
  expect(warnings).toEqual([expect.stringMatching(/^It is not known yet whether ".*\/Contracts" got to the trash as it was copied\./)])
  steps(1)
  expect(await client.transfer(begun.id)).toMatchObject({ state: 'paused', in_trash: 1, warnings: [] })
})

test('what has something new in it, and is gone then, can be taken off the list, but stays unproven', async () => {
  put('srv/x', folder({ a: file(1) }))
  const begun = await end(await move(['srv/x']))
  put(`${placeOf(begun)}/late`, file(9))
  const [entry] = await entries()
  const operation = placeOf(begun).split('/').slice(0, -1)
  const trash = dir('local', operation.slice(0, -1).join('/'))
  const name = operation.at(-1) ?? ''
  const away = dir('local', operation.join('/'))
  const erase = async () => end(await client.eraseTrash({ ids: [entry?.id ?? ''] }))
  expect(await reason(await erase())).toMatchObject({ code: 'changed' })
  trash.children.delete(name)
  expect(await reason(await erase())).toMatchObject({ code: 'path_not_found' })
  expect((await entries())[0]?.problem?.code).toBe('path_not_found')
  // Its disk is there again, and nobody has looked at the thing since.
  trash.children.set(name, away)
  expect((await client.trash()).totals).toMatchObject({ things: 0, left: 1 })
  trash.children.delete(name)
  expect(await client.forgetTrash({ missing: true })).toMatchObject({ removed: 1 })
  expect(await entries()).toEqual([])
})

test('a copy that has gone with its original stops the original in the trash', async () => {
  const begun = await move([`${documents}/Contracts`])
  await untilCopied(begun)
  steps(1)
  dir(backup, '').children.delete('Contracts')
  const transfer = await end(begun)
  expect(transfer).toMatchObject({ originals: { done: 0, failed: 1 }, in_trash: 1 })
  expect((await reason(transfer))?.message).toMatch(/^".*Contracts" went to the trash, and its copy cannot be seen any more/)
})

test('an empty folder goes too, also to an object store that cannot show it', async () => {
  put('srv/x', folder({ deep: folder({}) }))
  put('srv/y', folder({ deep: folder({}) }))
  expect(await end(await move(['srv/x']))).toMatchObject({ state: 'finished', files: { total: 0 }, originals: { done: 1 } })
  expect([...dir(backup, 'x').children.keys()]).toEqual(['deep'])
  expect(await end(await move(['srv/y'], { target: { connection: media, path: '' } }))).toMatchObject({
    files: { total: 0 },
    originals: { done: 1, failed: 0 },
    warnings: ['The target has no real folders, so empty folders do not appear there.'],
  })
  expect(node(media, 'y')).toBeNull()
})

test('if nobody could look at it in the trash, another try does only that', async () => {
  const begun = await move([`${documents}/Contracts`])
  await untilCopied(begun)
  steps(1)
  await client.controlTransfer(begun.id, 'pause')
  const server = fake.connections.find(({ id }) => id === backup)
  if (server) server.fails = ['remote_denied', 'permission denied']
  steps(1)
  expect(await reason(begun)).toMatchObject({ code: 'remote_denied', message: expect.stringMatching(/went to the trash, but nobody could look at it there, or at its copy: permission denied\. Look at both/) })
  delete server?.fails
  await client.controlTransfer(begun.id, 'resume')
  await client.controlTransfer(begun.id, 'retry')
  expect(await end(begun)).toMatchObject({ state: 'finished', originals: { done: 1, failed: 0 } })
})

test('a trash in a chosen folder goes along and is named, and a name like one is skipped by a copy', async () => {
  await end(await client.createTransfer({ operation: 'delete', sources: [local(`${documents}/Contracts/Contract 2020-001.pdf`)] }))
  const moved = await end(await move([`${documents}/Contracts`]))
  expect(moved.warnings).toEqual([`"/${documents}/Contracts" went to the trash with 1 thing in it that was there already. It was not copied.`])
  expect(moved).toMatchObject({ files: { total: 37 }, originals: { done: 1 } })
  expect(node(backup, 'Contracts/.filebridge-trash')).toBeNull()
  expect((await entries()).map(({ holds }) => holds)).toEqual([1, 0])

  // No list knows this one.
  put('srv/old', folder({ deep: folder({ '.filebridge-trash': folder({ '2026-01-01_000000_abcdefghijkl': folder({ thesis: file(9) }) }) }) }))
  put('srv/none', folder({ '.filebridge-trash': folder({}) }))
  expect((await end(await move(['srv/old', 'srv/none']))).warnings).toEqual([
    '"/srv/old" went to the trash with a trash in it that was there already. What is in that was not copied.',
  ])

  put('srv/x', folder({ 'filebridge-trash-notes': folder({ a: file(1) }), a: file(1) }))
  const copied = await end(await client.createTransfer({ sources: [local('srv/x')], target: there('') }))
  expect(copied.files).toMatchObject({ total: 2, done: 1, skipped: 1 })
  expect((await itemsOf(copied)).map(({ error }) => error?.message).filter(Boolean)).toEqual([
    '"filebridge-trash-notes" has a name that filebridge uses for its trash, so it was not copied; give it another name',
  ])
})

test('it takes its sources away from the beginning, but not what was refused', async () => {
  put('srv/x', folder({ b: other('link') }))
  const { id } = await move([`${documents}/Contracts`, 'srv/x'])
  const copy = (path: string) => client.createTransfer({ sources: [local(path)], target: { connection: media, path: '' } })
  const inUse = { code: 'in_use', details: { transfer: id } }
  await expect(copy(`${documents}/Contracts`)).rejects.toMatchObject(inUse)
  await expect(copy('srv/x')).rejects.toMatchObject(inUse)
  await expect(client.createTransfer({ operation: 'delete', sources: [local(`${documents}/Contracts`)] })).rejects.toMatchObject(inUse)
  steps(1)
  await copy('srv/x')
  await expect(copy(`${documents}/Contracts`)).rejects.toMatchObject(inUse)
  await untilCopied({ id } as Transfer)
  steps(1)
  await client.controlTransfer(id, 'pause')
  steps(1)
  await expect(client.restoreTransfer(id)).rejects.toMatchObject({ code: 'in_use' })
  await expect(client.restoreTrash({ ids: [(await entries())[0]?.id ?? ''] })).rejects.toMatchObject({ code: 'in_use' })
})

test('another try is refused while somebody else works with an original that has stayed', async () => {
  put('srv/x', folder({ a: file(1) }))
  const begun = await move(['srv/x'])
  await untilCopied(begun)
  put('srv/x/new', file(3))
  const transfer = await end(begun)
  const second = await move(['srv/x'])
  await expect(client.controlTransfer(transfer.id, 'retry')).rejects.toMatchObject({ code: 'in_use', details: { transfer: second.id } })
})

test('without what was seen at the target it waits, and a pause is no yes', async () => {
  put('photos.zip', file(1), backup)
  const { id } = await move([`${documents}/empty.txt`], { target_has: 'photos.zip' })
  dir(backup, '').children.delete('photos.zip')
  steps(1)
  const message = '"photos.zip" is not in the target folder any more, so another disk or none may be mounted; if the folder is the right one, cancel the move and ask for it again'
  expect(await client.transfer(id)).toMatchObject({ state: 'waiting', reason: { code: 'path_not_found', message } })
  await client.controlTransfer(id, 'pause')
  await client.controlTransfer(id, 'resume')
  steps(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'waiting' })
  put('photos.zip', file(1), backup)
  expect(await end({ id } as Transfer)).toMatchObject({ originals: { done: 1 } })
})

test('a file without a size cannot go', async () => {
  const transfer = await end(await client.createTransfer({ operation: 'move', sources: [{ connection: team, path: 'Shared' }], target: there('') }))
  expect((await reason(transfer))?.message).toMatch(/^the server does not say how large "Shared\/Plan\.gdoc" is/)
})
