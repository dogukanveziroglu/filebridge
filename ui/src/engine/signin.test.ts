import { expect, test } from 'vitest'
import imports from '../../../internal/policy/imports.go?raw'
import policy from '../../../internal/policy/signin.go?raw'
import { askingTypes, canSignInAgain, hasOneHolder, hasPassword, isGiven, needsOtherClient, repairAt, repairOf, usesBrowser } from './signin'
import type { Connection } from './types'

const set = { set: true }

test('a connection can sign in again, unless something else takes the place of that', () => {
  expect(canSignInAgain({ type: 'onedrive', options: { token: set } })).toBe(true)
  // As the import leaves it, because two programs cannot share the token.
  expect(canSignInAgain({ type: 'box', options: {} })).toBe(true)
  expect(canSignInAgain({ type: 'seafile', options: { '2fa': { value: 'true' }, auth_token: set } })).toBe(true)
  expect(canSignInAgain({ type: 'drive', options: { service_account_file: { value: '/key.json' }, token: set } })).toBe(false)
  expect(canSignInAgain({ type: 'google cloud storage', options: { service_account_credentials: set } })).toBe(false)
  expect(canSignInAgain({ type: 'onedrive', options: { client_credentials: { value: 'true' } } })).toBe(false)
  expect(canSignInAgain({ type: 'google cloud storage', options: { env_auth: { value: 'false' } } })).toBe(true)
  expect(canSignInAgain({ type: 'seafile', options: { pass: set } })).toBe(false)
  // Words from the file of rclone, which takes them too.
  expect(canSignInAgain({ type: 'seafile', options: { '2fa': { value: 'True' } } })).toBe(true)
  expect(canSignInAgain({ type: 'google cloud storage', options: { env_auth: { value: '1' } } })).toBe(false)
  // The token of Linkbox is typed by the user.
  expect(canSignInAgain({ type: 'linkbox', options: { token: set } })).toBe(false)
  expect(canSignInAgain({ type: 'sftp', options: { pass: set } })).toBe(false)
})

test('the engine has the same rules', () => {
  const [, map = ''] = /var signIns = map\[string\]SignIn\{([\s\S]*?)\n\}/.exec(policy) ?? []
  const all = [...map.matchAll(/^\t"([^"]+)": +(?:(onItsPage)|\{Option: "(\w+)"\})/gm)]
  expect(all.map(([, type = '']) => type).toSorted()).toEqual([...askingTypes].toSorted())
  for (const [, type = '', page, option = 'token'] of all) {
    expect([type, usesBrowser(type), isGiven(type, option)]).toEqual([type, page !== undefined, true])
  }
  const [, others = ''] = /func SignsInOtherwise([\s\S]*?)\n\}/.exec(policy) ?? []
  const names = [...others.matchAll(/"(\w+)"/g)].map(([, name = '']) => name)
  expect(names.length).toBeGreaterThan(5)
  for (const name of names) expect([name, canSignInAgain({ type: 'box', options: { [name]: { value: 'true' } } })]).toEqual([name, false])
  const [, holders = ''] = /func OneHolder.*\{(.*)\}/.exec(imports) ?? []
  const alone = [...holders.matchAll(/"(\w+)"/g)].map(([, type = '']) => type)
  expect(alone).toHaveLength(2)
  expect(askingTypes.filter((type) => hasOneHolder({ type, options: { token: set } })).toSorted()).toEqual(alone.toSorted())
  // Whoever has the key of an application gives it to the second one too.
  expect(hasOneHolder({ type: 'box', options: { box_config_file: { value: '/key.json' } } })).toBe(false)
})

test('another client id only helps where somebody can sign in with it', () => {
  const refused = { code: 'remote_auth_failed', details: { field: 'client_id' } }
  expect(needsOtherClient(refused, { type: 'drive', options: { token: set } })).toBe(true)
  expect(needsOtherClient({ code: 'remote_auth_failed' }, { type: 'drive', options: { token: set } })).toBe(false)
  expect(needsOtherClient({ ...refused, code: 'option_invalid' }, { type: 'drive', options: { token: set } })).toBe(false)
  expect(needsOtherClient(refused, { type: 'onedrive', options: { client_credentials: { value: 'true' } } })).toBe(false)
  expect(needsOtherClient(refused, { type: 'internxt', options: { token: set } })).toBe(false)
  // The next sign-in brings its own.
  expect(needsOtherClient(refused, { type: 'jottacloud', options: { token: set } })).toBe(false)
})

test('only some of them do it in the browser, and some have a password too', () => {
  expect(usesBrowser('dropbox')).toBe(true)
  expect(usesBrowser('iclouddrive')).toBe(false)
  expect(usesBrowser('sftp')).toBe(false)
  expect(hasPassword({ options: { token: set, pass: set } })).toBe(true)
  expect(hasPassword({ options: { token: set } })).toBe(false)
})

test('only what signs in with a password alone asks for a password', () => {
  const [pass, file] = [{ pass: { set: true } }, { key_file: { value: '/id' } }]
  expect(repairOf({ label: 'A', options: pass })).toBe('Enter the password of “A”')
  for (const options of [file, { ...pass, ...file }, { ...pass, key_pem: { set: true } }, {}]) {
    expect(repairOf({ label: 'A', options })).toBe('Change the sign-in of “A”')
  }
})

test('a service that has ended the sign-in is repaired on its page, and everything with a password in a dialog', () => {
  const [token, password] = [{ token: { set: true } }, { password: { set: true } }]
  const error = { code: 'remote_auth_failed' }
  const refused = { ...error, details: { field: 'client_id' } }
  const at = (type: string, options: Connection['options'], why = error) => repairAt({ id: 'c_1', type, options }, why)
  expect([at('drive', token), at('drive', token, refused), at('drive', {})]).toEqual([{ sign_in: 'c_1' }, { sign_in: 'c_1', client: 'new' }, { sign_in: 'c_1' }])
  expect(repairOf({ label: 'A', type: 'drive', options: token })).toBe('Sign in again to “A”')
  // A new password begins the questions of the service again. A service account has no sign-in.
  for (const [type, options] of [['sftp', password], ['iclouddrive', password], ['drive', { service_account_file: { value: '/key' } }]] as const) {
    expect([type, at(type, options)]).toEqual([type, { password: 'c_1' }])
    expect(repairOf({ label: 'A', type, options })).not.toContain('again')
  }
})
