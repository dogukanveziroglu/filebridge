import { expect, test } from 'vitest'
import type { ImportEntry, ImportNote } from '../../engine/types'
import { fileName, foldersOf, hintOf, notesOf, noteText, plain, sameText, someOf } from './importWords'

const entry: ImportEntry = {
  key: 'nas',
  label: 'nas',
  type: 'sftp',
  root: '',
  options: {},
  note: '',
  groups: [],
  start: '',
  download_to: '',
  state: 'ready',
  suggested: true,
  needs: [],
  same_as: '',
  leads_to: [],
  way: '',
  builds_on: [],
  server_key: null,
  notes: [],
}
const note = (code: string, field = '', message = 'the engine says so'): ImportNote => ({ code, field, message })

test('a code that is unknown here has the words of the engine', () => {
  expect(noteText(note('added_next_year'))).toBe('The engine says so.')
  expect(noteText(note('jump', 'ProxyJump', 'ssh reaches it through another computer'))).toBe('SSH reaches it through another computer.')
  expect(noteText(note('one_key', 'key_file', 'ssh would also try /k/b'))).toBe('SSH would also try /k/b.')
  // A file can have characters that turn the text around.
  expect(noteText(note('left_out', 'x', 'left out: \u202egpj'))).toBe('Left out: \\u202egpj.')
})

test('what stays behind has a reason that people understand', () => {
  expect(noteText(note('left_out', 'no_check_certificate'))).toMatch(/^Left out: no_check_certificate\. filebridge always checks certificates\./)
  expect(noteText(note('not_encrypted', 'endpoint'))).toContain('others could read your password')
  expect(noteText(note('left_out', 'server_command', 'it would run "x" on the server'))).toBe('It would run "x" on the server.')
})

test('an entry that cannot come always says why', () => {
  expect(notesOf({ ...entry, state: 'blocked' }).notes).toEqual(['filebridge cannot import this entry.'])
  // Nothing of it comes, so it does not matter what would have been left out.
  const both = [note('left_out', 'x', 'x is left out'), note('runs_program', 'ssh', 'it can start a program')]
  expect(notesOf({ ...entry, state: 'blocked', notes: both })).toEqual({ addresses: [], notes: ['It can start a program.'], more: [] })
})

test('a note about something that is missing stands at its field', () => {
  const lacking = { ...entry, needs: ['pass'], notes: [note('password_as_text', 'pass'), note('x'), note('x')] }
  expect(notesOf(lacking).notes).toEqual(['The engine says so.'])
  expect(hintOf(lacking, 'pass')).toContain('Enter it here.')
  expect(hintOf(lacking, 'user')).toBeUndefined()
})

test('many settings that are left out do not push the rest away', () => {
  const some = (count: number) => Array.from({ length: count }, (_, n) => note('left_out', `x${n}`, `x${n} is left out`))
  expect(notesOf({ ...entry, notes: some(4) })).toMatchObject({ notes: { length: 4 }, more: [] })
  const { notes, more } = notesOf({ ...entry, notes: [...some(9), note('agent', '', 'the key is in the agent')] })
  expect(notes).toEqual(['The key is in the agent.', 'x0 is left out.', 'x1 is left out.', 'x2 is left out.'])
  expect(more).toHaveLength(6)
})

test('what a row says already is no note', () => {
  expect(notesOf({ ...entry, notes: [note('reads_file', 'key_file'), note('other_secret'), note('other_sign_in')] }).notes).toEqual([])
})

test('addresses that get something too stand out, whatever else is said', () => {
  const some = Array.from({ length: 9 }, (_, n) => note('left_out', `x${n}`, `x${n} is left out`))
  const notes = [...some, note('looks_like'), note('other_address', 'auth_url', 'the sign-in goes to a'), note('other_address', 'hostname', 'it leads to b too')]
  expect(notesOf({ ...entry, notes })).toMatchObject({ addresses: ['The sign-in goes to a.', 'It leads to b too.'], notes: { 0: 'The engine says so.' } })
  // It does not come, so nothing goes there.
  expect(notesOf({ ...entry, state: 'blocked', notes })).toEqual({ addresses: [], notes: ['The engine says so.'], more: [] })
})

test('a connection that is there already has its name, and another password is said', () => {
  const other = { ...entry, notes: [note('other_secret', '', '“NAS” leads to the same place')] }
  expect(sameText(entry, 'NAS')).toBe('Already there as “NAS”.')
  expect(sameText(other, 'NAS')).toBe(
    'Like “NAS”, but with another password or key, or none. If that has changed, give “NAS” the new one in the list of connections, with “Change the sign-in” or “Sign in again”.',
  )
  expect(sameText(other, undefined)).toMatch(/^“NAS” leads to the same place\. If that has changed, give that connection the new one in the list/)
  expect(sameText(entry, undefined)).toBe('It is there already.')
  // Nobody has to do anything about that.
  const renewed = { ...entry, notes: [note('other_sign_in', '', '“NAS” has another sign-in, because the service has renewed it')] }
  for (const label of ['NAS', undefined]) expect(sameText(renewed, label)).toBe('“NAS” has another sign-in, because the service has renewed it.')
})

test('who has the same connection with other settings learns that this would be a second one', () => {
  const other = { ...entry, notes: [note('other_settings', '', '“NAS” leads to the same place; only idle_timeout differs')] }
  expect(notesOf(other).notes).toEqual(['“NAS” leads to the same place; only idle_timeout differs. Choose it only if you want a second connection.'])
})

test('nobody has to sign in after an import that brings nothing', () => {
  const known: ImportEntry = { ...entry, state: 'known', notes: [note('sign_in_later', 'token', 'sign in after the import')] }
  expect(notesOf(known, false).notes).toEqual([])
  // It comes a second time.
  expect(notesOf(known, true).notes).toEqual(['Sign in after the import.'])
  expect(notesOf({ ...known, state: 'ready' }, false).notes).toEqual(['Sign in after the import.'])
})

test('the names of programs keep their first letter', () => {
  expect(plain('rclone uses it')).toBe('rclone uses it.')
  expect(plain('filebridge does not')).toBe('filebridge does not.')
  expect(plain('the file')).toBe('The file.')
  expect(noteText(note('left_out', 'known_hosts_file', 'known_hosts_file is left out'))).toBe('known_hosts_file is left out.')
})

test('long lists are cut', () => {
  expect(someOf([])).toBe('')
  expect(someOf(['a'])).toBe('a')
  expect(someOf(['a', 'b', 'c', 'd'])).toBe('a, b, c and d')
  expect(someOf(['a', 'b', 'c', 'd', 'e'])).toBe('a, b, c and 2 more')
})

test('the name of a file is the end of its path', () => {
  expect(fileName('/home/me/.ssh/id_ed25519')).toBe('id_ed25519')
  expect(fileName('C:\\Users\\me\\.ssh\\id_rsa')).toBe('id_rsa')
  expect(fileName('')).toBe('')
})

test('a folder of this computer is written as people do it, also on Windows', () => {
  const on = (path: string) => foldersOf({ ...entry, type: 'crypt', builds_on: [{ entry: '', path, name: '' }] })
  expect(on('srv/vault')).toBe('in /srv/vault on this computer')
  expect(on('C:/Users/me/vault')).toBe('in C:/Users/me/vault on this computer')
})
