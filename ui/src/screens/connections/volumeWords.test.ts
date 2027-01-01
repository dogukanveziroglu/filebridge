import { expect, test } from 'vitest'
import type { Change, Connection, ErrorPayload, Program, Volume } from '../../engine/types'
import { payload } from '../../fake/fail'
import { connections } from '../../fake/world'
import { blockedOf, canBeFolder, inUseText, keptIn, newName, stateText, volumesOf } from './volumeWords'

const all: readonly Connection[] = connections()

const volume = (more: Partial<Volume> = {}): Volume => ({
  id: 'v_1',
  connection: 'c_k3v7m2q9ab4x',
  path: '',
  name: 'NAS',
  place: '/home/ada/filebridge/NAS',
  read_only: true,
  at_start: false,
  state: 'on',
  reason: null,
  warnings: [],
  space: null,
  created_at: '2026-12-27T10:00:00Z',
  ...more,
})
const waiting = (reason: ErrorPayload) => stateText(volume({ state: 'waiting', reason }), all)

test('each state has words, and a reason where there is one', () => {
  expect(stateText(volume(), all)).toBe('On')
  expect(stateText(volume({ state: 'starting' }), all)).toBe('Starting…')
  expect(stateText(volume({ state: 'stopping' }), all)).toBe('Stopping…')
  expect(stateText(volume({ state: 'off' }), all)).toBe('Off')
  // Right after a mount, the server has said nothing yet.
  expect(stateText(volume({ state: 'waiting' }), all)).toBe('Waiting')
  expect(blockedOf([volume({ state: 'waiting' })])).toBeNull()
  const reason = payload('changed', 'Another program has unmounted this folder.')
  expect(stateText(volume({ state: 'off', reason }), all)).toBe('Off: Another program has unmounted this folder.')
})

test('what a volume waits for is said in short', () => {
  expect(waiting(payload('remote_unreachable', 'no route to host'))).toBe('Waiting: the server does not answer')
  expect(waiting(payload('remote_timeout', 'no answer'))).toBe('Waiting: the server does not answer')
  expect(waiting(payload('remote_auth_failed', 'wrong password'))).toBe('Waiting: the server refused the sign-in')
  expect(waiting(payload('trust_required', 'new key'))).toBe('Waiting: the server key needs your approval')
  expect(waiting(payload('store_locked', 'locked'))).toBe('Waiting: the connections are locked')
  expect(waiting(payload('mount_unavailable', 'It may still be mounted.'))).toBe('Waiting: this computer has not mounted it as it should')
  // It is another server that is silent, and nobody can see that at this row.
  expect(waiting(payload('remote_unreachable', 'gone', { connection: 'c_n4d7r9m2x5cv' }))).toBe('Waiting: the way through the jump server “Old gateway” does not work')
})

test('only what the user can solve needs the user', () => {
  const silent = volume({ state: 'waiting', reason: payload('remote_timeout', 'no answer') })
  const locked = volume({ state: 'waiting', reason: payload('store_locked', 'locked') })
  const ended = volume({ state: 'off', reason: payload('mount_unavailable', 'refused') })
  expect(blockedOf([volume(), silent, ended])).toBeNull()
  expect(blockedOf([silent, locked])?.code).toBe('store_locked')
})

test('the programs that use a folder are named, each once', () => {
  const text = (programs?: Program[]) => inUseText(payload('in_use', 'something uses this folder, and nobody can say what', programs && { programs }))
  expect(text([{ pid: 4711, name: 'LibreOffice' }])).toBe('LibreOffice uses this folder. Close it and try again.')
  const two = [{ pid: 1, name: 'vim' }, { pid: 2, name: 'LibreOffice' }, { pid: 3, name: 'vim' }]
  expect(text(two)).toBe('vim and LibreOffice use this folder. Close them and try again.')
  expect(text()).toBe('Something uses this folder, and nobody can say what.')
  // Any program can call itself what it wants.
  expect(text([{ pid: 4, name: 'a\u202eb' }])).toContain('a\\u202eb')
})

test('a new volume gets the name of its folder or its connection, with nothing that a name cannot have', () => {
  expect(newName('', 'Office NAS', [])).toBe('Office NAS')
  expect(newName('photos/2023 Garden', 'Office NAS', [])).toBe('2023 Garden')
  expect(newName('', 'a/b\nc', [])).toBe('a-b-c')
  expect(newName('home/.config', 'NAS', [])).toBe('-config')
  expect(newName('', 'nas', [volume()])).toBe('nas 2')
  expect(newName('', 'nas', [volume(), volume({ name: 'NAS 2' })])).toBe('nas 3')
  expect(newName('', ' .. ', [])).toBe('-.')
  // The same letters can be written in two ways.
  expect(newName('', 'C\u0327al\u0131s\u0327ma', [volume({ name: '\u00c7al\u0131\u015fma' })])).toMatch(/ 2$/)
  // A folder has a limit too, and that is for bytes.
  expect(newName('', 'x'.repeat(120), [])).toBe('x'.repeat(100))
  expect(newName('', '😀'.repeat(120), [])).toBe('😀'.repeat(63))
  expect(newName('', 'x'.repeat(120), [volume({ name: 'X'.repeat(100) })])).toBe(`${'x'.repeat(98)} 2`)
})

test('only connections with files somewhere else can be folders here', () => {
  const able = all.filter(canBeFolder).map(({ label }) => label)
  expect(able).toEqual(expect.arrayContaining(['Backup server', 'Media archive', 'Lab gateway']))
  for (const label of ['This computer', 'Office gateway']) expect(able).not.toContain(label)
  expect(canBeFolder({ type: 'local', built_in: false })).toBe(false)
  const mine = [volume({ id: 'v_2', name: 'b' }), volume({ id: 'v_3', name: 'a' }), volume({ connection: 'c_other' })]
  expect(volumesOf('c_k3v7m2q9ab4x', mine).map(({ name }) => name)).toEqual(['a', 'b'])
  expect(volumesOf('c_k3v7m2q9ab4x', null)).toEqual([])
})

test('what only this computer has goes with the last folder that shows it', () => {
  const kept = (connection: string, path: string, more: Partial<Change> = {}) => ({ connection, path, state: 'kept', size: 80, ...more }) as Change
  const here = 'c_k3v7m2q9ab4x'
  const [whole, docs] = [volume(), volume({ id: 'v_2', path: 'docs' })]
  const files = [
    kept(here, '.~lock.a#'),
    kept(here, '.~lock.empty#', { size: 0 }),
    kept(here, 'docs/.~lock.b#'),
    kept('c_other', '.~lock.c#'),
    kept(here, 'report.odt', { state: 'queued' }),
    kept(here, '.~lock.d#', { is_written: true }),
  ]
  const names = (volumes: Volume[], of: Volume) => keptIn(of, volumes, files).map(({ path }) => path)
  expect(names([whole, docs], whole)).toEqual(['.~lock.a#'])
  expect(names([whole, docs], docs)).toEqual([])
  expect(names([docs], docs)).toEqual(['docs/.~lock.b#'])
})
