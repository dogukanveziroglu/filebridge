import { expect, test } from 'vitest'
import { EngineError } from '../../engine/errors'
import type { Connection, ErrorPayload } from '../../engine/types'
import { noDetails } from '../../fake/world'
import type { Checked } from './checks'
import { lastUseOf, stillTrue } from './lastUse'

const at = (minute: number) => `2026-12-31T18:0${minute}:00Z`
const away: ErrorPayload = { code: 'remote_unreachable', message: '192.0.2.7 does not answer at port 22', retryable: true }
const refused: ErrorPayload = { code: 'remote_auth_failed', message: 'the server refused the sign-in', retryable: false }

function made(id: string, more: Partial<Connection> = {}, contact: Partial<Connection['contact']> = {}): Connection {
  const none = { connection: id, answered_at: null, failed_at: null, failure: null }
  return { ...noDetails, id, label: id, type: 'sftp', root: '', options: {}, built_in: false, counts: false, can: [], created_at: at(0), servers: [id], ...more, contact: { ...none, ...contact } }
}

test('the last use says how a connection is, and a failure ends with the next answer', () => {
  const of = (connection: Connection) => lastUseOf(connection, [connection])
  expect(of(made('a'))).toEqual({ state: 'never' })
  expect(of(made('a', { used_at: at(1) }))).toEqual({ state: 'used', at: at(1) }) // before the engine has started
  expect(of(made('a', { used_at: at(1) }, { answered_at: at(2) }))).toEqual({ state: 'answered', at: at(2) })
  expect(of(made('a', {}, { answered_at: at(2), failed_at: at(3), failure: away }))).toEqual({ state: 'silent', at: at(3), failure: away })
  expect(of(made('a', {}, { failed_at: at(3), failure: refused }))).toEqual({ state: 'refused', at: at(3), failure: refused })
  // The server on the way has failed, and this one was not asked.
  const behind = { ...away, details: { connection: 'gate' } }
  expect(of(made('a', {}, { failed_at: at(3), failure: behind })).state).toBe('refused')
})

test('what is reached through a server says how that one is', () => {
  const inner = (contact: Partial<Connection['contact']>) => made('inner', {}, contact)
  const gate = (contact: Partial<Connection['contact']>, ...behind: Connection[]) => lastUseOf(made('gate', {}, contact), [], behind)
  expect(gate({}, inner({ answered_at: at(2) }))).toEqual({ state: 'answered', at: at(2) })
  expect(gate({ answered_at: at(3) }, inner({ answered_at: at(2) }))).toEqual({ state: 'answered', at: at(3) })
  expect(gate({ failed_at: at(1), failure: away }, inner({ answered_at: at(2) }))).toEqual({ state: 'answered', at: at(2) })
  // Only the failure that is about the gate, and not that of the server behind it.
  expect(gate({}, inner({ failed_at: at(2), failure: away }))).toEqual({ state: 'never' })
  const failure = { ...refused, details: { connection: 'gate' } }
  expect(gate({ answered_at: at(1) }, inner({ failed_at: at(2), failure }))).toEqual({ state: 'refused', at: at(2), failure })
})

test('a connection that is built on others goes by their servers, as soon as somebody has used it', () => {
  const bases = [made('a', {}, { answered_at: at(3) }), made('b', {}, { answered_at: at(2) }), made('c', {}, { answered_at: at(4), failed_at: at(5), failure: away })]
  const on = (servers: string[], usedAt: string | null) => {
    const built = made('x', { type: 'combine', builds_on: servers.map((connection) => ({ connection, path: '' })), servers, used_at: usedAt })
    return lastUseOf(built, [...bases, built])
  }
  expect(on(['a', 'b'], null)).toEqual({ state: 'never' })
  expect(on(['a', 'b'], at(1))).toEqual({ state: 'answered', at: at(2) })
  expect(on(['a', 'c'], at(1))).toMatchObject({ state: 'silent', at: at(5) })
})

test('a check that has failed is over when the server has answered since', () => {
  const failed = (payload: ErrorPayload): Checked => ({ state: 'failed', at: at(3), error: new EngineError(payload) })
  expect(stillTrue(failed(away), { state: 'answered', at: at(4) })).toBeUndefined()
  expect(stillTrue(failed(away), { state: 'answered', at: at(2) })).toMatchObject({ state: 'failed' })
  expect(stillTrue(failed({ ...away, code: 'remote_denied' }), { state: 'answered', at: at(4) })).toMatchObject({ state: 'failed' }) // which is an answer
})

test('a check that has worked is over when the server has refused the sign-in since', () => {
  const works: Checked = { state: 'works', at: at(3), complete: true, warnings: [], trash: '', days: null, conditions: null, encryption: '' }
  expect(stillTrue(works, { state: 'refused', at: at(4), failure: refused })).toBeUndefined()
  expect(stillTrue(works, { state: 'refused', at: at(2), failure: refused })).toBe(works)
  expect(stillTrue(works, { state: 'silent', at: at(4), failure: away })).toBe(works) // the row says that beside it
  expect(stillTrue(works, { state: 'answered', at: at(4) })).toBe(works)
})
