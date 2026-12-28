import { expect, test } from 'vitest'
import type { NewVolume } from '../engine/types'
import { signedIn } from '../test/engine'
import { payload } from './fail'

const backup = 'c_k3v7m2q9ab4x'
const webServer = 'c_a6n3g5z2wq7t'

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
  expect(await refusal({ read_only: false })).toMatchObject({ code: 'cannot_write' })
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

test('a connection keeps its volumes until they are off, and then takes them along', async () => {
  const { client } = await open()
  const { id } = await client.createVolume(wanted())
  await client.mountVolume(id)
  await expect(client.deleteConnection(backup, true)).rejects.toMatchObject({ code: 'in_use', details: { volumes: [id] } })
  await client.unmountVolume(id, false)
  await client.deleteConnection(backup)
  expect(await client.volumes()).toEqual([])
})
