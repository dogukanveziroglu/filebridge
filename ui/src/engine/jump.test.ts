import { expect, test } from 'vitest'
import { noDetails } from '../fake/world'
import { errorTitle } from './errors'
import { askedServer, asksTheSame, dependentsOf, wayTo } from './jump'
import type { Challenge, Connection } from './types'

const made = (id: string, jump?: string): Connection => ({
  id,
  label: `the ${id}`,
  type: 'sftp',
  root: '',
  options: jump === undefined ? {} : { jump: { value: jump } },
  ...noDetails,
  built_in: false,
  counts: false,
  can: [],
  created_at: null,
})
const ids = (connections: readonly Connection[]) => connections.map(({ id }) => id)

test('a way begins outside, and ends where the list does not go on', () => {
  const [gate, lab, inner] = [made('gate'), made('lab', 'gate'), made('inner', 'lab')]
  const all = [inner, gate, lab, made('other')]
  expect(ids(wayTo(inner, all))).toEqual(['gate', 'lab'])
  expect(ids(wayTo(gate, all))).toEqual([])
  expect(ids(wayTo(inner, [inner, lab]))).toEqual(['lab'])
  expect(ids(dependentsOf('gate', all))).toEqual(['inner', 'lab'])
  expect(ids(dependentsOf('inner', all))).toEqual([])
})

test('a circle ends', () => {
  const all = [made('a', 'b'), made('b', 'a'), made('c', 'c')]
  expect(ids(wayTo(made('x', 'a'), all))).toEqual(['b', 'a'])
  expect(ids(dependentsOf('c', all))).toEqual([])
  expect(ids(dependentsOf('a', all))).toEqual(['b'])
})

test('the same address behind another server is another server', () => {
  const asked = (address: string, ...via: string[]): Challenge => ({
    id: 'h_1',
    address,
    key_type: 'ssh-ed25519',
    fingerprint: 'SHA256:x',
    expires_at: '',
    ...(via.length > 0 && { via: via.map((each) => ({ connection: 'c_1', label: each, address: each })) }),
  })
  expect(asksTheSame(asked('localhost:22', 'a:22'), asked('localhost:22', 'a:22'))).toBe(true)
  expect(asksTheSame(asked('localhost:22', 'a:22'), asked('localhost:22', 'b:22'))).toBe(false)
  expect(asksTheSame(asked('localhost:22', 'a:22'), asked('localhost:22'))).toBe(false)
  expect(askedServer(asked('localhost:22 via b:22 via a:22', 'a:22', 'b:22'))).toBe('localhost:22')
  // Behind a proxy, only the address says it.
  expect(askedServer(asked('localhost:22 via proxy:1080'))).toBe('localhost:22 via proxy:1080')
})

test('an error about a server on the way names it, if its name is known', () => {
  const details = { connection: 'gate' }
  const all = [made('gate')]
  expect(errorTitle({ code: 'remote_auth_failed', details }, all)).toBe('The jump server “the gate” refused the sign-in')
  expect(errorTitle({ code: 'remote_auth_failed', details })).toBe('The server on the way refused the sign-in')
  // The message says whether it is away, forbids it, or does not reach the next one.
  for (const code of ['remote_unreachable', 'remote_denied', 'remote_timeout']) {
    expect(errorTitle({ code, details }, all)).toBe('The way through the jump server “the gate” does not work')
  }
  expect(errorTitle({ code: 'trust_required', details }, all)).toBe('The key of the jump server “the gate” needs your approval')
  const challenge = { id: '', address: '', key_type: '', fingerprint: 'SHA256:new', old_fingerprint: 'SHA256:old', expires_at: '' }
  expect(errorTitle({ code: 'trust_required', details: { ...details, challenge } }, all)).toBe('The key of the jump server “the gate” has changed')
  expect(errorTitle({ code: 'trust_required', details: { challenge } }, all)).toBe('The key of this server has changed')
  // What is about a setting has the name in its message.
  expect(errorTitle({ code: 'option_invalid', details }, all)).toBe('A setting is not valid')
  expect(errorTitle({ code: 'remote_auth_failed' }, all)).toBe('The server refused the sign-in')
})
