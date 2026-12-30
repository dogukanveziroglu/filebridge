import { expect, test } from 'vitest'
import type { Connection } from '../../engine/types'
import { connections } from '../../fake/world'
import { hasMoved, movedError, mustBeSame } from './moved'

const [first] = connections()
if (!first) throw new Error('the world has no connection')
const gate: Connection = { ...first, id: 'c_gate', type: 'ssh', where: 'gate', options: { host: { value: 'gate' } } }
const store: Connection = { ...first, id: 'c_store', type: 'azureblob', where: 'one', options: { sas_url: { set: true } } }
const nas: Connection = { ...first, id: 'c_nas', type: 'sftp', where: 'nas', options: { host: { value: 'nas' }, jump: { value: 'c_gate' } } }
const all = [gate, store, nas]
const now = (id: string, change: Partial<Connection>) => all.map((each) => (each.id === id ? { ...each, ...change } : each))

test('a connection leads somewhere else also if the address is in a secret, which looks the same', () => {
  expect(hasMoved('c_store', all, now('c_store', { where: 'two' }))).toBe(true)
  expect(hasMoved('c_store', all, now('c_store', { root: 'photos' }))).toBe(true)
  expect(hasMoved('c_store', all, now('c_store', { options: { ...store.options, encoding: { value: 'Slash' } } }))).toBe(true)
  // Behind another jump server, the same address can be another one.
  expect(hasMoved('c_nas', all, now('c_gate', { where: 'another gate' }))).toBe(true)

  expect(hasMoved('c_store', all, now('c_store', { label: 'Photos', note: 'new' }))).toBe(false)
  expect(hasMoved('c_store', all, now('c_nas', { where: 'elsewhere' }))).toBe(false)
  expect(hasMoved('c_store', null, all)).toBe(false)
  expect(() => mustBeSame('c_store', all, now('c_store', { where: 'two' }))).toThrow(movedError)
})
