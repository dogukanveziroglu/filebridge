import { expect, test } from 'vitest'
import type { NewVolume } from '../engine/types'
import { signedIn } from '../test/engine'
import { payload } from './fail'

const backup = 'c_k3v7m2q9ab4x'
const webServer = 'c_a6n3g5z2wq7t'
const bucket = 'c_h8d3k6v9n2qs'

const wanted = (more: Partial<NewVolume> = {}): NewVolume => ({
  connection: backup,
  path: '',
  name: '',
  place: '',
  read_only: true,
  at_start: false,
  ...more,
})

async function open() {
  const { fake, store } = await signedIn()
  store.stop()
  return { fake, client: store.client }
}

test('without a name and a place, the engine chooses both, and no name twice', async () => {
  const { client } = await open()
  expect(await client.createVolume(wanted())).toMatchObject({ name: 'Backup server', place: '/home/user/filebridge/Backup server', state: 'off' })
  expect(await client.createVolume(wanted())).toMatchObject({ name: 'Backup server 2', place: '/home/user/filebridge/Backup server 2' })
  expect(await client.createVolume(wanted({ path: 'photos/2023 Garden' }))).toMatchObject({ name: '2023 Garden' })
  expect((await client.volumes()).map(({ name }) => name)).toEqual(['2023 Garden', 'Backup server', 'Backup server 2'])
})

test('what the real engine refuses is refused here too, with the field that is wrong', async () => {
  const { client } = await open()
  const refusal = (more: Partial<NewVolume>) =>
    client.createVolume(wanted(more)).then(
      () => null,
      (err: unknown) => err,
    )
  await client.createVolume(wanted({ name: 'Photos', path: 'photos' }))
  expect(await refusal({ connection: 'c_unknown' })).toMatchObject({ code: 'not_found' })
  expect(await refusal({ connection: bucket, read_only: false })).toMatchObject({ code: 'cannot_write', details: { field: 'read_only' } })
  expect(await refusal({ connection: 'local' })).toMatchObject({ code: 'bad_request', message: 'These files are on this computer already.', details: { field: 'connection' } })
  expect(await refusal({ connection: 'c_j5v8w2n4t6yk' })).toMatchObject({ code: 'bad_request', details: { field: 'connection' } })
  expect(await refusal({ name: 'photos' })).toMatchObject({ code: 'exists', details: { field: 'name' } })
  for (const name of ['a/b', '.hidden', 'x'.repeat(101), 'line\nbreak']) expect(await refusal({ name })).toMatchObject({ code: 'bad_request', details: { field: 'name' } })
  expect(await refusal({ place: '/home/user/filebridge/Photos' })).toMatchObject({ code: 'exists', details: { field: 'place' } })
  for (const place of ['there', '/home/user/filebridge/Photos/in it', '/home/user/filebridge', '/no/such/folder', '/home/user/Documents']) {
    expect(await refusal({ place })).toMatchObject({ code: 'bad_request', details: { field: 'place' } })
  }
  expect(await refusal({ place: '/home/user/Documents' })).toMatchObject({ message: expect.stringContaining('There are files in /home/user/Documents already') as string })
  expect(await client.createVolume(wanted({ place: '/media/usb' }))).toMatchObject({ place: '/media/usb' })
})

test('a volume goes from off to on and back, and only one that is off can change its name or go', async () => {
  const { fake, client } = await open()
  const { id } = await client.createVolume(wanted())
  expect(await client.mountVolume(id)).toMatchObject({ state: 'on', reason: null })
  await expect(client.deleteVolume(id)).rejects.toMatchObject({ code: 'in_use' })
  await expect(client.changeVolume(id, { name: 'NAS', place: null, read_only: null, at_start: null })).rejects.toMatchObject({ code: 'in_use' })
  expect(await client.changeVolume(id, { name: null, place: null, read_only: null, at_start: true })).toMatchObject({ at_start: true, name: 'Backup server' })

  fake.volumes.users.set('Backup server', [{ pid: 4711, name: 'LibreOffice' }])
  await expect(client.unmountVolume(id, false)).rejects.toMatchObject({ code: 'in_use', details: { programs: [{ pid: 4711, name: 'LibreOffice' }] } })
  expect(await client.unmountVolume(id, true)).toMatchObject({ state: 'off', reason: null })
  await client.deleteVolume(id)
  await expect(client.mountVolume(id)).rejects.toMatchObject({ code: 'not_found' })
})

test('a mount that fails says why, also afterwards', async () => {
  const { fake, client } = await open()
  const { id } = await client.createVolume(wanted())
  fake.volumes.refuses = payload('mount_unavailable', 'fusermount3: mount failed: Permission denied')
  await expect(client.mountVolume(id)).rejects.toMatchObject({ code: 'mount_unavailable' })
  expect((await client.volumes())[0]).toMatchObject({ state: 'off', reason: { message: 'fusermount3: mount failed: Permission denied' } })
})

test('a volume waits for the question about a key, and works as soon as it is answered', async () => {
  const { client } = await open()
  const { id } = await client.createVolume(wanted({ connection: webServer }))
  // The engine asks the server before it answers.
  const waiting = await client.mountVolume(id)
  expect(waiting).toMatchObject({ state: 'waiting', reason: { code: 'trust_required' } })
  await client.trust(waiting.reason?.details?.challenge?.id ?? '', { decision: 'accept' })
  expect((await client.volumes())[0]).toMatchObject({ state: 'on', reason: null })
})

test('files that were not sent yet hold up a change of the place, also deleted ones, which people can put back', async () => {
  const { fake, client } = await open()
  const { root } = await client.connection(backup)
  fake.changes.add(backup, 'names.txt', { state: 'kept' })
  await client.changeConnection(backup, { root: '/elsewhere' })
  fake.changes.add(backup, 'draft.md', { state: 'deleted' })
  const details = { uses: { unsent: 1 }, same_files: true }
  await expect(client.changeConnection(backup, { root })).rejects.toMatchObject({ code: 'in_use', details })
  await client.changeConnection(backup, { root, same_files: true })
})

test('a connection keeps its volumes until they are off, and then takes them along', async () => {
  const { client } = await open()
  const { id } = await client.createVolume(wanted())
  await client.mountVolume(id)
  await expect(client.deleteConnection(backup, true)).rejects.toMatchObject({ code: 'in_use', details: { volumes: [id] } })
  await client.unmountVolume(id, false)
  await client.deleteConnection(backup)
  expect(await client.volumes()).toEqual([])
})

test('nothing else is done at the place of a file that was not sent, above it or below it', async () => {
  const { fake, client } = await open()
  const { id } = fake.changes.add(backup, 'photos/may/new.jpg', { state: 'failed', reason: payload('remote_denied', 'you may not write there') })
  const at = (path: string, connection = backup) => ({ connection, path })
  const inTheWay = { code: 'in_use', details: { changes: [id] } }
  await expect(client.createTransfer({ operation: 'delete', sources: [at('photos')] })).rejects.toMatchObject(inTheWay)
  await expect(client.createTransfer({ operation: 'copy', sources: [at('photos')], target: at('', bucket) })).rejects.toMatchObject(inTheWay)
  await expect(client.createTransfer({ operation: 'copy', sources: [at('home/user/Documents', 'local')], target: at(''), name: 'photos' })).rejects.toMatchObject(inTheWay)
  await expect(client.createFile(backup, { path: 'photos/may' })).rejects.toMatchObject(inTheWay)
  await expect(client.createFolder(backup, { path: 'photos/may/new.jpg' })).rejects.toMatchObject(inTheWay)
  // The folder of the file can be missing at the server, so everybody may make that.
  expect(await client.createFolder(backup, { path: 'photos/may' })).toMatchObject({ kind: 'folder' })
  expect(await client.createTransfer({ operation: 'delete', sources: [at('daily')] })).toMatchObject({ operation: 'delete' })
  fake.changes.edit(id, { state: 'deleted' })
  expect(await client.createTransfer({ operation: 'delete', sources: [at('photos')] })).toMatchObject({ operation: 'delete' })
})

test('a connection with a folder that is off leads elsewhere only if the same files are there', async () => {
  const { client } = await open()
  const { id } = await client.createVolume(wanted({ connection: webServer }))
  await expect(client.changeConnection(webServer, { root: '/srv' })).rejects.toMatchObject({ code: 'in_use', details: { same_files: true, volumes: [id] } })
  expect(await client.changeConnection(webServer, { root: '/srv', same_files: true })).toMatchObject({ root: '/srv' })
})
