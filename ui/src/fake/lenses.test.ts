import { afterEach, beforeEach, expect, test } from 'vitest'
import type { EngineClient } from '../engine/client'
import { newPassword } from '../engine/passphrase'
import type { EngineStore } from '../engine/store'
import type { Entry, NewConnection, NewTransfer } from '../engine/types'
import { signedIn } from '../test/engine'
import type { FakeEngine } from './engine'
import { lookAt, type Secret, sealed, sealedSize, unsealed, written } from './sealed'
import { type FakeFolder, file, find, folder } from './tree'

const backup = 'c_k3v7m2q9ab4x'
const gate = 'c_j5v8w2n4t6yk'
const media = 'c_w5t2hn6p3rzd'

let fake: FakeEngine
let store: EngineStore
let client: EngineClient

beforeEach(async () => {
  ;({ fake, store } = await signedIn())
  client = store.client
})
afterEach(() => store.stop())

const secret = (options: Record<string, string> = {}, password = 'a long password'): Secret => ({ password, password2: '', options })
const some = () => folder({ 'letter.txt': file(100, 1), 'çay şiiri.md': file(70_000, 2), photos: folder({ 'a.jpg': file(0, 3) }) })
/** The folder of a connection as it is at the server. */
const at = (connection: string, path: string): FakeFolder => {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  const found = tree && find(tree, path)
  if (found?.kind !== 'folder') throw new Error(`no folder ${path}`)
  return found
}
/** Puts a folder there that rclone has encrypted. */
const put = (name: string, with_: Secret, inside = some()) => at(backup, '').children.set(name, sealed(inside, with_))
const vault = (path: string, more: Partial<NewConnection> = {}): NewConnection => ({
  label: 'Vault', type: 'crypt', root: '', options: {}, builds_on: [{ connection: backup, path }], ...more,
})
const namesIn = async (id: string, path = '') => (await client.files(id, path, null)).entries.map(({ name, kind }) => `${kind} ${name}`)
const finish = () => {
  for (let n = 0; n < 50; n++) fake.transfers.step(10)
}

test('names, sizes and folders are hidden, and only the right password and settings show them', () => {
  const settings: Record<string, string>[] = [{}, { directory_name_encryption: 'false' }, { filename_encryption: 'off' }, { filename_encryption: 'off', suffix: '.jpg' }, { filename_encryption: 'off', suffix: 'none' }]
  for (const options of settings) {
    const server = sealed(some(), secret(options)) as FakeFolder
    const shown = unsealed(server, secret(options))
    expect([...shown.children.keys()].toSorted()).toEqual(['letter.txt', 'photos', 'çay şiiri.md'].toSorted())
    expect(find(shown, 'çay şiiri.md')).toMatchObject({ kind: 'file', size: 70_000 })
    expect(find(shown, 'photos/a.jpg')).toMatchObject({ size: 0 })
    expect([...server.children.values()].map((each) => each.kind === 'file' && each.size)).toContain(sealedSize(70_000))
  }
  expect([sealedSize(0), sealedSize(1), sealedSize(65_536), sealedSize(65_537)]).toEqual([32, 49, 65_584, 65_601])
  const names = [...(sealed(some(), secret()) as FakeFolder).children.keys()]
  expect(names.every((name) => /^[0-9a-v]+$/.test(name))).toBe(true)
  expect(written('letter.txt', 'file', secret({}, 'another password'))).not.toBe(written('letter.txt', 'file', secret()))
})

test('what others have put there is foreign, and has no path of its own', () => {
  const below = sealed(some(), secret()) as FakeFolder
  below.children.set('.DS_Store', file(6_148, 1))
  below.children.set('letter.txt', file(5, 1))
  const shown = unsealed(below, secret())
  expect([...shown.children].map(([name, { kind }]) => `${kind} ${name}`)).toEqual(['file letter.txt', 'file çay şiiri.md', 'folder photos', 'foreign .DS_Store', 'foreign letter.txt'])
  expect(shown.children.get('letter.txt')).toMatchObject({ size: 100 })
  expect(shown.children.has('.DS_Store')).toBe(false)
  shown.children.set('letter.txt', file(7, 0))
  shown.children.delete('.DS_Store')
  expect([below.children.get('letter.txt'), below.children.has('.DS_Store')]).toMatchObject([{ size: 5 }, true])
})

test('a look says what is there, and which settings nobody can tell', () => {
  const look = (inside: FakeFolder | undefined, password?: string, options?: Record<string, string>) => lookAt(inside, password === undefined ? undefined : { password, password2: '' }, options)
  const own = (options: Record<string, string>, inside = some()) => sealed(inside, secret(options)) as FakeFolder
  expect(look(undefined).state).toBe('missing')
  expect(look(folder({ docs: folder({}) })).state).toBe('empty')
  expect(look(some())).toMatchObject({ state: 'plain', entries: 3 })
  expect(look(own({})).state).toBe('encrypted')
  expect(look(own({}), 'no').state).toBe('wrong_password')
  expect(look(own({}), 'a long password')).toMatchObject({ state: 'fits', options: {}, unsure: [], foreign: 0, names: [{ shown: 'letter.txt' }, {}, {}] })
  expect(look(own({ directory_name_encryption: 'false' }), 'a long password')).toMatchObject({ state: 'fits', options: { directory_name_encryption: 'false' } })
  expect(look(own({}, folder({ 'a.txt': file(1) })), 'a long password').unsure).toEqual(['directory_name_encryption'])
  const onNas = own({}, folder({ 'a.txt': file(1) }))
  onNas.children.set('@eaDir', folder({})).set('#recycle', own({}, folder({ 'old.txt': file(1) })))
  expect(look(onNas, 'a long password')).toMatchObject({ options: {}, unsure: ['directory_name_encryption'] })
  expect(look(own({ filename_encryption: 'off' }), 'a long password')).toMatchObject({ options: { filename_encryption: 'off' }, unsure: [] })
  const jpg = own({ filename_encryption: 'off', suffix: '.jpg' }, folder({ a: file(1), b: file(1) }))
  expect(look(jpg, 'a long password')).toMatchObject({ options: { filename_encryption: 'off', suffix: '.jpg' }, unsure: ['suffix'], names: [{ written: 'a.jpg', shown: 'a' }, {}] })
  expect(look(own({}), 'a long password', { filename_encryption: 'off' }).state).toBe('other_settings')
  const trash = folder({ '.filebridge-trash': folder({ '2026': folder({ 'a.txt': file(1) }) }) })
  expect(look(trash)).toMatchObject({ state: 'empty', ours: true })
})

test('a new encrypted folder has a password that nobody else gets, and the list never has it', async () => {
  await client.createFolder(backup, { path: 'vault' })
  const { recovery, ...made } = await client.createConnection(vault('vault', { make_password: true }))
  expect(recovery?.password).toMatch(/^([2-9A-Z]{5}-){4}[2-9A-Z]{5}$/)
  expect(recovery?.sheet).toContain(recovery?.password)
  expect(made).toMatchObject({ builds_on: [{ connection: backup, path: 'vault' }], servers: [backup], options: { password: { set: true } }, can: [] })
  expect(JSON.stringify(await client.connections())).not.toContain(recovery?.password)
  expect((await client.connection(backup)).used_by).toEqual([made.id])
  expect((await client.check(made.id)).encryption).toBe('empty')
  await expect(client.createConnection(vault('vault', { make_password: true }))).rejects.toMatchObject({ code: 'exists', details: { connection: made.id } })
  expect(newPassword()).not.toBe(newPassword())

  // What goes in through it is noise at the server, and stays readable through it.
  await client.createTransfer({ operation: 'copy', sources: [{ connection: 'local', path: 'home/user/Documents/Budget 2026.xlsx' }], target: { connection: made.id, path: '' } })
  finish()
  expect(await namesIn(made.id)).toEqual(['file Budget 2026.xlsx'])
  expect((await namesIn(backup, 'vault'))[0]).toMatch(/^file [0-9a-v]+$/)
  expect((await client.check(made.id)).encryption).toBe('fits')
})

test('a folder with files is refused as a new one, and a wrong password too', async () => {
  put('sealed', secret())
  at(backup, '').children.set('plain', some())
  const refused = (body: NewConnection) => client.createConnection(body).catch((err: unknown) => err)
  expect(await refused(vault('plain', { make_password: true }))).toMatchObject({ code: 'exists', message: expect.stringContaining('none is encrypted') })
  expect(await refused(vault('sealed', { make_password: true }))).toMatchObject({ code: 'exists', message: expect.stringContaining('Open it with their password') })
  expect(await refused(vault('gone', { make_password: true }))).toMatchObject({ code: 'path_not_found' })
  expect(await refused(vault('sealed', { options: { password: 'wrong' } }))).toMatchObject({ code: 'wrong_password' })
  await client.createFolder(backup, { path: 'new' })
  expect(await refused(vault('new', { options: { password: 'short' } }))).toMatchObject({ code: 'option_invalid', details: { field: 'password' } })
  expect(await refused({ ...vault(''), builds_on: [{ connection: gate, path: '' }], make_password: true })).toMatchObject({ code: 'option_invalid', details: { field: 'builds_on' } })
  expect(await refused({ ...vault('new'), type: 'union' })).toMatchObject({ code: 'option_invalid', message: expect.stringContaining('2 folders or more') })
  expect(await refused({ ...vault('new'), type: 'union', builds_on: [{ connection: backup, path: 'new' }, { connection: backup, path: 'plain' }] })).toMatchObject({ code: 'not_supported' })
  expect(await client.createDraft({ type: 'crypt', label: 'Vault', options: {} }).catch((err: unknown) => err)).toMatchObject({ code: 'bad_request' })
  expect(await client.connections()).toHaveLength(17)
  const { recovery: _, ...made } = await client.createConnection(vault('sealed', { options: { password: 'a long password' } }))
  expect(await namesIn(made.id)).toEqual(['file letter.txt', 'file çay şiiri.md', 'folder photos'])
})

test('nothing goes past the encryption unless somebody says so', async () => {
  await client.createFolder(backup, { path: 'vault' })
  const { id } = await client.createConnection(vault('vault', { make_password: true }))
  const copy = (change: Partial<NewTransfer> = {}): NewTransfer => ({
    operation: 'copy', sources: [{ connection: 'local', path: 'home/user/Documents/empty.txt' }], target: { connection: backup, path: 'vault' }, ...change,
  })
  const past = { code: 'bad_request', details: { connection: id } }
  await expect(client.createTransfer(copy())).rejects.toMatchObject(past)
  await expect(client.createFolder(backup, { path: 'vault/new' })).rejects.toMatchObject(past)
  await expect(client.createFile(backup, { path: 'vault/new.txt' })).rejects.toMatchObject(past)
  await client.createFolder(backup, { path: 'other' })
  await client.createTransfer(copy({ unencrypted: true }))
  finish()
  const shown = (await client.files(id, '', null)).entries
  expect(shown).toMatchObject([{ kind: 'foreign', name: 'empty.txt', size: 0 }] satisfies Partial<Entry>[])
  // A copy of everything leaves it out and says why.
  const { id: whole } = await client.createTransfer({ operation: 'copy', sources: [{ connection: id, path: '' }], target: { connection: backup, path: 'other' } })
  finish()
  expect((await client.transferItems(whole)).items).toMatchObject([{ kind: 'foreign', state: 'skipped', error: { message: expect.stringContaining('not encrypted with the password') } }])
})

test('a file that was not sent is in the way under every name of its place', async () => {
  put('sealed', secret())
  const { id } = await client.createConnection(vault('sealed', { options: { password: 'a long password' } }))
  const { id: inside } = await client.createConnection({ label: 'Letters', type: 'alias', root: '', options: {}, builds_on: [{ connection: id, path: 'photos' }] })
  const change = fake.changes.add(inside, 'new.jpg', { state: 'queued' })
  const inTheWay = { code: 'in_use', details: { changes: [change.id] } }
  for (const source of [{ connection: inside, path: 'new.jpg' }, { connection: id, path: 'photos/new.jpg' }, { connection: id, path: 'photos' }, { connection: backup, path: 'sealed' }]) {
    await expect(client.createTransfer({ operation: 'delete', sources: [source] })).rejects.toMatchObject(inTheWay)
  }
  await expect(client.createFile(id, { path: 'photos/new.jpg' })).rejects.toMatchObject(inTheWay)
  expect(await client.createFile(id, { path: 'photos/another.jpg' })).toMatchObject({ kind: 'file' })
  expect(await client.createTransfer({ operation: 'delete', sources: [{ connection: id, path: 'letter.txt' }] })).toMatchObject({ operation: 'delete' })
})

test('a wrong password shows nothing, names its folder, and can be corrected', async () => {
  put('sealed', secret())
  const { id } = await client.createConnection(vault('sealed', { options: { password: 'a long password' } }))
  const { id: inside } = await client.createConnection({ label: 'Letters', type: 'alias', root: '', options: {}, builds_on: [{ connection: id, path: 'photos' }] })
  const connection = fake.connections.find((each) => each.id === id)
  Object.assign(connection?.secret ?? {}, { password: 'typed wrong', isSettled: false })
  await expect(client.files(id, '', null)).rejects.toMatchObject({ code: 'wrong_password', details: undefined })
  await expect(client.files(inside, '', null)).rejects.toMatchObject({ code: 'wrong_password', details: { connection: id } })
  const { where } = await client.connection(id)
  await expect(client.changeConnection(id, { options: { password: 'wrong too' }, where })).rejects.toMatchObject({ code: 'wrong_password' })
  await client.changeConnection(id, { options: { password: 'a long password' }, where })
  expect(await namesIn(inside)).toEqual(['file a.jpg'])
  // From now on it stays.
  await expect(client.changeConnection(id, { options: { password: 'another one' }, where })).rejects.toMatchObject({ code: 'option_denied' })
})

test('folders side by side need no server for their list, and one that is away is named', async () => {
  const parts = [{ connection: backup, path: 'photos', name: 'home' }, { connection: 'c_z3m5x7c2h6fq', path: '', name: 'office' }]
  const { id, servers } = await client.createConnection({ label: 'All', type: 'combine', root: '', options: {}, builds_on: parts })
  expect(servers).toEqual(parts.map(({ connection }) => connection))
  expect(await namesIn(id)).toEqual(['folder home', 'folder office'])
  expect(await namesIn(id, 'home')).toEqual(['folder 2023 Garden'])
  await expect(client.files(id, 'office', null)).rejects.toMatchObject({ code: 'remote_unreachable', details: { connection: 'c_z3m5x7c2h6fq' } })
  const target = { connection: id, path: '' }
  await expect(client.createTransfer({ operation: 'copy', sources: [{ connection: 'local', path: 'home' }], target })).rejects.toMatchObject({ code: 'bad_request', details: { field: 'target' } })
  // Whether something can cost money goes by the servers.
  const other = await client.createConnection({ label: 'Reels', type: 'alias', root: '', options: {}, builds_on: [{ connection: media, path: 'masters' }] })
  expect([other.counts, (await client.connection(id)).counts]).toEqual([true, false])
})

test('a connection on which something is built stays', async () => {
  const { id } = await client.createConnection({ label: 'Garden', type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'photos' }] })
  await expect(client.deleteConnection(backup, true)).rejects.toMatchObject({ code: 'in_use', message: 'other connections need this one: “Garden”; delete them first', details: { connections: [id] } })
  await client.deleteConnection(id)
  expect((await client.connection(backup)).used_by).toEqual([])
})
