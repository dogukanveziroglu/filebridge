import { expect, test } from 'vitest'
import tables from '../../../internal/policy/tables.go?raw'
import { noDetails } from '../fake/world'
import { errorTitle } from './errors'
import { dependentsOf, waysOf } from './jump'
import {
  baseText,
  canBeRenamed,
  canChange,
  canCreateVault,
  encryptedAround,
  encryptedIn,
  hasSealed,
  isInObjectStore,
  isSealed,
  pathsIn,
  serverTypes,
  shareAServer,
  showsFolderNames,
  stepsBelow,
  vaultBarrier,
  wrongPasswordOf,
} from './lens'
import type { Connection, Location, Reference } from './types'

const make = (id: string, type: string, bases: Reference[] = [], servers = [id], more: Partial<Connection> = {}): Connection => ({
  ...noDetails,
  id,
  label: id.toUpperCase(),
  type,
  root: '',
  options: {},
  built_in: false,
  counts: false,
  can: [],
  created_at: null,
  builds_on: bases,
  servers,
  ...more,
})
const on = (connection: string, path: string, name?: string): Reference => ({ connection, path, ...(name !== undefined && { name }) })
const at = (text: string): Location => ({ connection: text.slice(0, text.indexOf(':')), path: text.slice(text.indexOf(':') + 1) })

const all = [
  make('gate', 'ssh'),
  make('nas', 'sftp', [], ['nas'], { options: { jump: { value: 'gate' } } }),
  make('cloud', 'webdav'),
  make('photos', 'alias', [on('nas', 'media/photos')], ['nas']),
  make('vault', 'crypt', [on('nas', 'backup/vault')], ['nas']),
  make('inner', 'crypt', [on('vault', 'more/secret')], ['nas']),
  make('garden', 'crypt', [on('photos', 'garden')], ['nas']),
  make('both', 'combine', [on('nas', 'backup', 'home'), on('cloud', '', 'web')], ['nas', 'cloud']),
  make('union', 'union', [on('nas', ''), on('cloud', '')], ['union']),
]

test('a place is followed down to its server, and the names in an encrypted folder stay unknown', () => {
  const steps = (text: string) => stepsBelow(at(text), all).map(({ connection, path, isInside }) => `${connection}:${path}${isInside ? '/?' : ''}`)
  expect(steps('nas:a')).toEqual(['nas:a'])
  expect(steps('photos:2024/a.jpg')).toEqual(['photos:2024/a.jpg', 'nas:media/photos/2024/a.jpg'])
  expect(steps('vault:')).toEqual(['vault:', 'nas:backup/vault'])
  expect(steps('vault:letters')).toEqual(['vault:letters', 'nas:backup/vault/?'])
  expect(steps('inner:')).toEqual(['inner:', 'vault:more/secret', 'nas:backup/vault/?'])
  expect(steps('both:')).toEqual(['both:'])
  expect(steps('both:home/vault')).toEqual(['both:home/vault', 'nas:backup/vault'])
  expect(steps('both:elsewhere')).toEqual(['both:elsewhere'])
  // What is in several places at once is not followed.
  expect(steps('union:a')).toEqual(['union:a'])
  expect(steps('gone:a')).toEqual(['gone:a'])
})

test('writing needs an open vault with the right from the engine, including through another connection', () => {
  const open = { locked: false, remembered: false }
  const rights = { vault: open, can: ['vault_write'] }
  const papers = make('papers', 'cryptomator', [on('nas', 'private')], ['nas'], rights)
  const alias = make('alias', 'alias', [on('papers', 'folder')], ['nas'])
  const both = make('joined', 'combine', [on('nas', 'private', 'raw'), on('papers', 'folder', 'open')], ['nas'])
  const bucket = make('bucket', 's3')
  const nested = make('nested', 'cryptomator', [on('alias', 'more')], ['nas'], rights)
  const create = (place: string) => canCreateVault(at(place), [...all, papers, alias, both, bucket, nested])
  expect(['papers:', 'alias:', 'joined:open', 'joined:raw', 'nas:private/d', 'bucket:private', 'union:'].some(create)).toBe(false)
  expect(['nas:', 'photos:2024', 'both:web', 'both:home'].every(create)).toBe(true)
  const check = (place: string, more: Partial<Connection> = {}) =>
    vaultBarrier(at(place), [...all, { ...papers, ...more }, alias, both, bucket, nested])?.why
  for (const path of ['papers:', 'papers:folder/file', 'alias:', 'joined:open/file']) {
    expect(check(path)).toBeUndefined()
    expect(check(path, { can: [] })).toBe('read_only')
    expect(check(path, { vault: { ...open, locked: true } })).toBe('locked')
    expect(check(path, { builds_on: [on('bucket', 'private')] })).toBe('read_only')
  }
  expect(check('nested:')).toBe('read_only')
  for (const path of ['nas:private', 'nas:private/d', 'joined:raw/file', 'papers:folder/more/d']) expect(check(path)).toBe('past')
  expect(check('nas:private2')).toBeUndefined()
})

test('a list that looks like a circle is followed to an end', () => {
  const circle = [make('a', 'alias', [on('b', 'x')]), make('b', 'alias', [on('a', 'y')])]
  expect(stepsBelow(at('a:'), circle).length).toBeLessThan(20)
  expect(waysOf(circle).get('a')?.below.map(({ id }) => id)).toEqual(['b', 'a'])
})

test('a list knows the encrypted folders in it, also through other connections, but never those that it leads through', () => {
  const locks = (text: string) => [...encryptedIn(at(text), all)].map(([path, { id }]) => `${path} ${id}`)
  expect(locks('nas:backup')).toEqual(['backup/vault vault'])
  expect(locks('both:home')).toEqual(['home/vault vault'])
  expect(locks('photos:')).toEqual(['garden garden'])
  expect(locks('nas:media/photos')).toEqual(['media/photos/garden garden'])
  expect(locks('vault:more')).toEqual(['more/secret inner'])
  expect(locks('nas:')).toEqual([])
  // The folder of a part is one, or the part leads through the password already.
  const parts = make('parts', 'combine', [on('nas', 'backup/vault', 'raw'), on('vault', '', 'open'), on('nas', 'backup', 'above'), on('photos', 'garden', 'plants')], ['nas'])
  expect([...encryptedIn(at('parts:'), [...all, parts])].map(([path, { id }]) => `${path} ${id}`)).toEqual(['raw vault', 'plants garden'])
  expect([...encryptedIn(at('short:'), [...all, parts, make('short', 'alias', [on('parts', '')], ['nas'])])].map(([path]) => path)).toEqual(['raw', 'plants'])
  // An encrypted folder that is a whole connection has no name in any list.
  expect([...encryptedIn(at('cloud:'), [...all, make('whole', 'crypt', [on('cloud', '')], ['cloud'])])]).toEqual([])
})

test('settings that leave names and files as they are make no encrypted folder', () => {
  const isLocked = (keeps: string, names: string) => {
    const vault = make('vault', 'crypt', [on('nas', 'backup/vault')], ['nas'], { options: { no_data_encryption: { value: keeps }, filename_encryption: { value: names } } })
    const now = [...all.filter(({ id }) => id !== 'vault'), vault]
    return [encryptedIn(at('nas:backup'), now).size > 0, encryptedAround(at('nas:backup/vault'), now) !== undefined, isSealed(at('vault:a'), now)]
  }
  for (const [keeps, names] of [['true', 'off'], ['1', 'obfuscate']] as const) expect(isLocked(keeps, names)).toEqual([false, false, false])
  for (const [keeps, names] of [['false', 'off'], ['', 'off']] as const) expect(isLocked(keeps, names)).toEqual([true, true, true])
  // The names are noise then, and everybody can read the files.
  for (const [keeps, names] of [['true', ''], ['true', 'standard']] as const) expect(isLocked(keeps, names)).toEqual([true, true, false])
})

test('only settings with readable names of folders let a folder keep its name, also behind an alias, and the first one on the way decides', () => {
  const isShown = (options: Record<string, string>, place = 'vault:a') => {
    const settings = Object.fromEntries(Object.entries(options).map(([name, value]) => [name, { value }]))
    const vault = make('vault', 'crypt', [on('nas', 'backup/vault')], ['nas'], { options: settings })
    const more = [make('short', 'alias', [on('vault', 'a')], ['nas']), make('inner', 'crypt', [on('vault', 'b')], ['nas'])]
    return showsFolderNames(at(place), [...all.filter(({ id }) => id !== 'vault'), vault, ...more])
  }
  expect([isShown({ filename_encryption: 'off' }), isShown({ directory_name_encryption: 'false' })]).toEqual([true, true])
  expect([isShown({ directory_name_encryption: 'true' }), isShown({})]).toEqual([false, false])
  expect(['short:', 'inner:', 'nas:'].map((each) => isShown({ filename_encryption: 'off' }, each))).toEqual([true, false, false])
})

test('a place at the server itself can be in an encrypted folder', () => {
  const around = (text: string) => encryptedAround(at(text), all)?.id
  expect([around('nas:backup/vault'), around('nas:backup/vault/0a1b'), around('both:home/vault/0a1b')]).toEqual(['vault', 'vault', 'vault'])
  expect([around('nas:backup'), around('nas:backup/vault2'), around('vault:'), around('inner:'), around('cloud:')]).toEqual([undefined, undefined, undefined, undefined, undefined])
  // Through the outer one, the inner one is passed all the same.
  expect(around('vault:more/secret/x')).toBe('inner')
  expect([isSealed(at('vault:a'), all), isSealed(at('nas:backup/vault'), all), isSealed(at('photos:garden'), all)]).toEqual([true, false, false])
})

test('a second connection to the same encrypted folder is in it as well as the first one', () => {
  const more = [...all, make('second', 'crypt', [on('nas', 'backup/vault')], ['nas']), make('short', 'alias', [on('second', 'a')], ['nas'])]
  const around = (text: string) => encryptedAround(at(text), more)?.id
  expect(['second:', 'second:a', 'short:', 'vault:'].map(around)).toEqual([undefined, undefined, undefined, undefined])
  expect([around('nas:backup/vault'), around('vault:more/secret')]).toEqual(['vault', 'inner'])
})

test('an encrypted folder inside of another one, made with rclone, is still in that one, and the engine writes nothing there', () => {
  const more = [...all, make('nested', 'crypt', [on('nas', 'backup/vault/private')], ['nas']), make('short', 'alias', [on('nested', 'a')], ['nas'])]
  const around = (text: string) => encryptedAround(at(text), more)?.id
  expect(['nested:', 'nested:a/b', 'short:', 'nas:backup/vault/private'].map(around)).toEqual(['vault', 'vault', 'vault', 'vault'])
  // Whoever goes through both is past none of them.
  expect(['vault:', 'vault:a', 'inner:', 'inner:a'].map(around)).toEqual([undefined, undefined, undefined, undefined])
})

test('a new name is enough for a move only on one server, and with the same keys', () => {
  const more = [
    ...all,
    make('second', 'crypt', [on('nas', 'backup/vault')], ['nas']),
    make('short', 'alias', [on('vault', 'a')], ['nas']),
    make('halves', 'combine', [on('vault', 'a', 'a'), on('vault', 'b', 'b'), on('nas', 'x', 'plain')], ['nas']),
  ]
  const can = (from: string, to: string) => canBeRenamed(at(from), at(to), more)
  for (const [from, to] of [['nas:a', 'nas:b'], ['photos:a', 'nas:b'], ['nas:a', 'both:home'], ['vault:a', 'vault:b'], ['short:x', 'vault:b'], ['halves:a/x', 'halves:b'], ['halves:a/x', 'vault:b']] as const) {
    expect([from, to, can(from, to), can(to, from)]).toEqual([from, to, true, true])
  }
  for (const [from, to] of [['nas:a', 'cloud:b'], ['nas:a', 'vault:b'], ['vault:a', 'inner:'], ['vault:a', 'second:b'], ['both:home/a', 'both:web'], ['halves:a/x', 'halves:plain']] as const) {
    expect([from, to, can(from, to), can(to, from)]).toEqual([from, to, false, false])
  }
  // Without the list, the same connection is all that anybody knows.
  expect([canBeRenamed(at('nas:a'), at('nas:b'), []), canBeRenamed(at('nas:a'), at('vault:b'), [])]).toEqual([true, false])
})

test('a change is noticed through every connection that shows the same folder', () => {
  const changes = (changed: string, folder: string) => canChange(at(changed), at(folder), all)
  expect(changes('photos:2024', 'nas:media/photos/2024')).toBe(true)
  expect(changes('nas:media', 'photos:2024')).toBe(true)
  expect(changes('nas:media/photos/2024', 'photos:')).toBe(false)
  // Nobody here knows where in the encrypted folder it is.
  expect(changes('vault:a/b', 'nas:backup/vault/0a1b')).toBe(true)
  expect(changes('nas:backup/vault/0a1b', 'vault:a')).toBe(true)
  expect(changes('vault:a', 'nas:backup')).toBe(false)
  expect(changes('cloud:', 'nas:')).toBe(false)
})

test('a thing has its path in a folder through whichever connection somebody has named it', () => {
  const paths = (folder: string, thing: string) => pathsIn(at(folder), all)(at(thing))
  expect(paths('photos:', 'nas:media/photos/2024/a')).toEqual(['2024/a'])
  expect(paths('nas:media', 'photos:2024')).toEqual(['media/photos/2024'])
  // What is around the folder is something else, and can be back without it.
  expect(paths('photos:2024/may', 'nas:media/photos/2024')).toEqual(['2024'])
  expect(paths('nas:media/photos', 'nas:media')).toEqual(['media'])
  expect(paths('both:home/a/b', 'nas:backup/a')).toEqual(['home/a'])
  expect([paths('photos:2024', 'nas:media/photos'), paths('photos:2024', 'nas:media'), paths('both:', 'nas:')]).toEqual([[''], [''], ['home']])
  expect(paths('both:', 'nas:backup/a')).toEqual(['home/a'])
  expect(paths('both:', 'cloud:a')).toEqual(['web/a'])
  expect(paths('cloud:x', 'both:web/x/a')).toEqual(['x/a'])
  // In the connection itself it is always the same one.
  expect([paths('nas:media', 'nas:docs'), paths('nas:media', 'nas:media/a')]).toEqual([['docs'], ['media/a']])
  expect(['cloud:media/photos/a', 'nas:media/photos2/a', 'nas:media/a', 'gone:a'].flatMap((thing) => paths('photos:', thing))).toEqual([])
  // Below an encrypted folder it has another name, which nobody here knows.
  expect([paths('nas:backup/vault', 'vault:a'), paths('vault:', 'nas:backup/vault/0a1b')]).toEqual([[], []])
  expect(paths('vault:more', 'vault:more/a')).toEqual(['more/a'])
  const more = [...all, make('desk', 'alias', [on('vault', 'more')], ['nas'])]
  expect(pathsIn(at('desk:'), more)(at('vault:more/a'))).toEqual(['a'])
})

test('of several folders side by side, one that is encrypted is enough for a warning', () => {
  const sides = (...bases: Reference[]) => [...all, make('sides', 'combine', bases), make('deep', 'combine', [on('sides', '', 'in')]), make('around', 'alias', [on('sides', '')])]
  const has = (text: string, list: Connection[]) => hasSealed(at(text), list)
  const mixed = sides(on('nas', 'media', 'plain'), on('vault', 'a', 'secret'))
  expect(['sides:', 'sides:secret', 'deep:', 'deep:in', 'around:'].filter((each) => !has(each, mixed))).toEqual([])
  expect(['sides:plain', 'deep:in/plain', 'around:plain', 'nas:', 'both:'].filter((each) => has(each, mixed))).toEqual([])
  expect(has('sides:', sides(on('nas', 'media', 'plain'), on('cloud', '', 'b')))).toBe(false)
  // As a list can look that is read in the middle of a change.
  expect(has('sides:', sides(on('sides', '', 'a'), on('deep', '', 'b')))).toBe(false)
})

test('an object store is known by the server that has the place', () => {
  const [, types = ''] = /case (.+):\n\t\treturn "bucket"/.exec(tables) ?? []
  const stores = [...types.matchAll(/"([^"]+)"/g)].map(([, type = '']) => type)
  expect(stores.length).toBeGreaterThan(5)
  const more = [...all, ...stores.map((type) => make(type, type)), make('sides', 'combine', [on('s3', 'media', 'a'), on('nas', '', 'b')]), make('deep', 'crypt', [on('sides', 'a/x')])]
  expect(stores.filter((type) => !isInObjectStore(at(`${type}:a`), more))).toEqual([])
  expect(['deep:', 'sides:a', 'sides:b', 'nas:', 'cloud:a', 'gone:'].filter((text) => isInObjectStore(at(text), more))).toEqual(['deep:', 'sides:a'])
})

test('servers, names and dependents go through all that is in between', () => {
  expect([serverTypes('inner', all), serverTypes('both', all), serverTypes('union', all), serverTypes('gone', all)]).toEqual([['sftp'], ['sftp', 'webdav'], ['union'], []])
  expect([shareAServer('photos', 'inner', all), shareAServer('both', 'cloud', all), shareAServer('nas', 'cloud', all)]).toEqual([true, true, false])
  expect(dependentsOf('gate', all).map(({ id }) => id)).toEqual(['nas', 'photos', 'vault', 'inner', 'garden', 'both', 'union'])
  expect(dependentsOf('vault', all).map(({ id }) => id)).toEqual(['inner'])
  expect(waysOf(all).get('vault')).toMatchObject({ way: [], below: [{ id: 'nas' }, { id: 'gate' }] })
  expect([baseText(on('nas', 'backup/vault'), all), baseText(on('nas', ''), all), baseText(on('gone', 'a'), all)]).toEqual(['NAS › backup/vault', 'NAS', 'Unknown connection › a'])
})

test('an error names the connection that it is about, and calls only a server on the way a jump server', () => {
  const title = (code: string, connection: string) => errorTitle({ code, details: { connection } }, all)
  expect(title('wrong_password', 'vault')).toBe('“VAULT” cannot be used with its password')
  expect(title('remote_auth_failed', 'nas')).toBe('“NAS” refused the sign-in')
  expect(title('trust_required', 'nas')).toBe('The key of “NAS” needs your approval')
  expect(title('remote_unreachable', 'nas')).toBe('“NAS” cannot be reached')
  expect(title('remote_auth_failed', 'gate')).toBe('The jump server “GATE” refused the sign-in')
  const wrong = (details?: { connection: string }) => wrongPasswordOf({ code: 'wrong_password', ...(details && { details }) }, ['nas', 'inner'], all).map(({ id }) => id)
  expect([wrong(), wrong({ connection: 'vault' })]).toEqual([['inner'], ['vault']])
  expect(wrongPasswordOf({ code: 'remote_auth_failed' }, ['inner'], all)).toEqual([])
})
