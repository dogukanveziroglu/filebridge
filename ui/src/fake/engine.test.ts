import { afterEach, expect, test } from 'vitest'
import { signedIn } from '../test/engine'
import type { EngineStore } from '../engine/store'
import { addTransfers } from './scenario'

let store: EngineStore
afterEach(() => store.stop())

async function start() {
  const opened = await signedIn()
  store = opened.store
  return { ...opened, client: store.client }
}

const server = 'c_a6n3g5z2wq7t'
const changed = 'c_r4j7b2e5yd6m'

test('there is a transfer in every state', async () => {
  const { fake, client } = await start()
  addTransfers(fake)
  const transfers = await client.transfers()
  expect(transfers.map((t) => [t.state, t.scanned, t.reason?.code ?? null, t.files.failed])).toEqual([
    ['active', true, null, 0], // a new name in an object store
    ['active', true, null, 0], // an erase
    ['active', false, null, 0],
    ['active', true, null, 0],
    ['waiting', false, 'remote_auth_failed', 0], // at a server on the way
    ['waiting', false, 'remote_auth_failed', 0],
    ['waiting', false, 'remote_unreachable', 0],
    ['waiting', false, 'trust_required', 0],
    ['paused', true, null, 0],
    ['cancelled', true, null, 0],
    ['finished', true, null, 5],
    ['finished', true, null, 0],
    ['finished', true, null, 2], // an erase
    ['finished', true, null, 0], // an update
    ['finished', true, null, 0], // three deletes
    ['finished', true, null, 0],
    ['finished', true, null, 0],
    ['finished', true, null, 0], // a move to another connection
    ['finished', true, null, 0], // a move
  ])
  expect(transfers[17]).toMatchObject({ files: { done: 92 }, originals: { total: 2, done: 1, failed: 1 }, in_trash: 1 })
  expect(transfers[13]?.files).toEqual({ total: 12, done: 12, skipped: 0, failed: 0, replaced: 9, unchanged: 9_988 })
  const partly = transfers[10]?.id ?? ''
  const failed = await client.transferItems(partly, { state: 'failed' })
  expect(failed.items).toHaveLength(5)
  expect(failed.items.every((item) => item.error && item.verified === '')).toBe(true)
  const first = await client.transferItems(partly)
  const second = await client.transferItems(partly, { cursor: first.next })
  expect(first.items).toHaveLength(200)
  expect(second.items[0]?.id).toBe('i_201')
})

test('a copy arrives, and a second one gets another name', async () => {
  const { fake, client } = await start()
  const request = {
    sources: [{ connection: 'local', path: 'home/user/Documents/Çalışma notları' }],
    target: { connection: 'local', path: 'media/usb' },
  }
  for (let round = 0; round < 2; round++) {
    const { id } = await client.createTransfer(request)
    for (let n = 0; n < 8; n++) fake.transfers.step(1)
    const { files, warnings } = await client.transfer(id)
    expect(files).toEqual({ total: 2, done: 2, skipped: 0, failed: 0, replaced: 0, unchanged: 0 })
    expect(warnings).toHaveLength(round)
  }
  const { entries } = await client.files('local', 'media/usb', null)
  expect(entries.map((entry) => entry.name)).toEqual(['Çalışma notları', 'Çalışma notları (2)'])
  const { id } = await client.createTransfer({ ...request, on_conflict: 'skip' })
  for (let n = 0; n < 8; n++) fake.transfers.step(1)
  expect((await client.transfer(id)).files).toMatchObject({ total: 2, done: 0, skipped: 2, failed: 0 })
})

test('links are skipped, and a transfer keeps its connections', async () => {
  const { fake, client } = await start()
  const { id } = await client.createTransfer({
    sources: [{ connection: 'local', path: 'home/user/Downloads/latest.iso' }],
    target: { connection: 'c_k3v7m2q9ab4x', path: '' },
  })
  await expect(client.deleteConnection('c_k3v7m2q9ab4x')).rejects.toMatchObject({ code: 'in_use' })
  await expect(client.deleteTransfer(id)).rejects.toMatchObject({ code: 'in_use' })
  fake.transfers.step(1)
  expect(await client.transfer(id)).toMatchObject({ state: 'finished', files: { total: 1, skipped: 1 } })
  expect((await client.transferItems(id)).items[0]?.error?.message).toContain('is a symbolic link')
  await client.deleteTransfer(id)
  await client.deleteConnection('c_k3v7m2q9ab4x')
})

test('failed files can be tried again', async () => {
  const { fake, client } = await start()
  addTransfers(fake)
  const partly = (await client.transfers()).find((t) => t.files.failed > 0)?.id ?? ''
  expect((await client.controlTransfer(partly, 'retry')).state).toBe('active')
  for (let n = 0; n < 8; n++) fake.transfers.step(1)
  expect(await client.transfer(partly)).toMatchObject({ state: 'finished', files: { failed: 0 } })
})

test('a new server key has to be approved, a changed one replaced', async () => {
  const { client } = await start()
  const asked = await client.check(server).catch((err: unknown) => err)
  expect(asked).toMatchObject({ code: 'trust_required', details: { challenge: { address: 'web.example.com:22' } } })
  const again = await client.files(server, '', null).catch((err: unknown) => err)
  expect(again).toMatchObject({ details: (asked as { details: object }).details })
  const id = (asked as { details: { challenge: { id: string } } }).details.challenge.id
  await client.trust(id, { decision: 'accept' })
  expect(await client.check(server)).toEqual({ complete: true, warnings: [], trash: 'folder', days: null, conditions: null, encryption: '' })
  await expect(client.trust(id, { decision: 'accept' })).rejects.toMatchObject({ code: 'not_found' })

  const other = await client.check(changed).catch((err: unknown) => err)
  const { challenge } = (other as { details: { challenge: { id: string; old_fingerprint: string } } }).details
  expect(challenge.old_fingerprint).toMatch(/^SHA256:/)
  await expect(client.trust(challenge.id, { decision: 'accept' })).rejects.toMatchObject({ code: 'trust_required' })
  await client.trust(challenge.id, { decision: 'replace' })
  expect((await client.check(changed)).complete).toBe(true)
})

test('mistakes of a screen are refused as by the real engine', async () => {
  const { client } = await start()
  await expect(client.files('local', '/home', null)).rejects.toMatchObject({ code: 'bad_request' })
  await expect(client.files('local', 'home/../root', null)).rejects.toMatchObject({ code: 'bad_request' })
  await expect(client.files('c_nothing', '', null)).rejects.toMatchObject({ code: 'not_found' })
  await expect(client.files('local', 'home/user/Documents/empty.txt', null)).rejects.toMatchObject({ code: 'not_a_folder' })
  await expect(client.provider('nothing')).rejects.toMatchObject({ code: 'not_found' })
  const connection = { label: 'A', type: 'sftp', root: '', options: {} }
  await expect(client.createConnection(connection)).rejects.toMatchObject({ code: 'option_invalid', details: { field: 'host' } })
  const ssh = { ...connection, options: { host: 'example.com', ssh: 'ssh x' } }
  await expect(client.createConnection(ssh)).rejects.toMatchObject({ code: 'option_denied' })
})

test('when the engine starts again, it forgets what was on its way', async () => {
  const { fake } = await start()
  const { id } = fake.imports.create({ source: 'ssh' })
  const draft = fake.drafts.create({ label: 'A', type: 'dropbox', root: '', options: {} })
  fake.endSessions()
  expect(() => fake.imports.get(id)).toThrow(/./)
  expect(() => fake.drafts.get(draft.id)).toThrow(/over/)
})

test('a server behind others: one question after the other, and each error names its server', async () => {
  const { client } = await start()
  const options = { host: 'mail.internal.example' }
  const make = (type: string, more: object) => client.createConnection({ label: 'A', type, root: '', options: { ...options, ...more } })
  for (const more of [{ jump: 'c_nothing' }, { jump: 'c_z3m5x7c2h6fq' }, { jump: 'c_j5v8w2n4t6yk', socks_proxy: 'proxy.example.com:1080' }]) {
    await expect(make('sftp', more)).rejects.toMatchObject({ code: 'option_invalid', details: { field: 'jump' } })
  }
  const gate = await make('ssh', { jump: 'c_j5v8w2n4t6yk' })
  const behind = await make('sftp', { jump: gate.id })
  const via = [{ connection: 'c_j5v8w2n4t6yk', label: 'Office gateway', address: 'gate.example.com:22' }]
  const ways = [via, [...via, { connection: gate.id, label: 'A', address: 'mail.internal.example:22' }]]
  for (const way of ways) {
    const asked = await client.check(behind.id).catch((err: unknown) => err)
    expect(asked).toMatchObject({ code: 'trust_required', details: { challenge: { via: way } } })
    await client.trust((asked as { details: { challenge: { id: string } } }).details.challenge.id, { decision: 'accept' })
  }
  expect((await client.check(behind.id)).complete).toBe(true)
  expect((await client.check(gate.id)).complete).toBe(true)
  await expect(client.files(gate.id, '', null)).rejects.toMatchObject({ code: 'bad_request' })
  await expect(client.changeConnection(behind.id, { options: { jump: 'c_j5v8w2n4t6yk' } })).rejects.toMatchObject({ code: 'option_denied' })
  await expect(client.deleteConnection(gate.id, true)).rejects.toMatchObject({ code: 'in_use', details: { connections: [behind.id] } })

  const old = { code: 'remote_auth_failed', details: { connection: 'c_n4d7r9m2x5cv' } }
  await expect(client.check('c_f3s6w8b5h2kp')).rejects.toMatchObject(old)
  const own = await client.check('c_n4d7r9m2x5cv').catch((err: unknown) => err)
  expect(own).toMatchObject({ code: 'remote_auth_failed', details: undefined })
})
