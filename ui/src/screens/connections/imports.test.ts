import { expect, test, vi } from 'vitest'
import written from '../../../../internal/policy/written.go?raw'
import type { Import, ImportEntry } from '../../engine/types'
import {
  canComeFromAgent,
  carryOver,
  choiceOf,
  choose,
  type Choices,
  chosenOf,
  isProblem,
  lockedKeysOf,
  noChoices,
  placeOfError,
  problemsOf,
  requestFor,
  searchEntries,
  serverKeyOf,
  withEntry,
  withMember,
  worthSeeing,
  writtenByUse,
} from './imports'

function entry(key: string, rest: Partial<ImportEntry> = {}): ImportEntry {
  return {
    key,
    label: key,
    type: 'sftp',
    root: '',
    options: { host: { value: `${key}.example.com` } },
    note: '',
    groups: [],
    start: '',
    download_to: '',
    state: 'ready',
    suggested: (rest.state ?? 'ready') === 'ready',
    needs: [],
    same_as: '',
    leads_to: [],
    way: '',
    builds_on: [],
    server_key: null,
    notes: [],
    ...rest,
  }
}

const locked = (key: string, file: string, rest: Partial<ImportEntry> = {}) =>
  entry(key, {
    options: { host: { value: `${key}.example.com` }, key_file: { value: file } },
    state: 'needs',
    needs: ['key_file_pass'],
    ...rest,
  })

const preview = (entries: ImportEntry[], rest: Partial<Import> = {}): Import => ({
  id: 'i_1',
  source: 'ssh',
  path: '/home/me/.ssh/config',
  expires_at: '2026-12-26T00:00:00Z',
  agent: true,
  warnings: [],
  entries,
  ...rest,
})

const choices = (change: Partial<Choices>): Choices => ({ ...noChoices, ...change })
const keysOf = (all: ImportEntry[]) => all.map(({ key }) => key)
const serverKey = { address: 'nas.example.com:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:abc' }

test('at first, only what works is chosen', () => {
  const all = preview([
    entry('nas'),
    entry('ftp', { state: 'needs', needs: ['pass'] }),
    entry('home', { state: 'known' }),
    entry('crypt', { state: 'blocked' }),
  ])
  expect(keysOf(chosenOf(all, noChoices))).toEqual(['nas'])
  // It comes along once it has what it needs.
  expect(keysOf(chosenOf(all, choices({ secrets: new Map([['ftp', { pass: 'x' }]]) })))).toEqual(['nas', 'ftp'])
  const wanted = new Map(all.entries.map(({ key }) => [key, true]))
  expect(keysOf(chosenOf(all, choices({ chosen: wanted })))).toEqual(['nas', 'ftp', 'home'])
  expect(keysOf(chosenOf(all, choices({ chosen: new Map([['nas', false]]) })))).toEqual([])
})

test('what the engine does not suggest only comes if the user says so', () => {
  const note = (code: string) => [{ code, field: '', message: '' }]
  const all = preview([
    entry('nas'),
    entry('nas again', { suggested: false, notes: note('same_entry') }),
    entry('nas as root', { notes: note('looks_like') }),
    // The passphrase of the first one opens the key of the second one too.
    locked('web', '/k/all'),
    locked('code', '/k/all', { notes: note('git_server') }),
    locked('forge', '/k/forge', { notes: note('git_server') }),
    locked('shop', '/k/all', { notes: note('other_settings') }),
    locked('archive', '/k/all', { notes: note('read_only') }),
  ])
  const typed = choices({ passphrases: new Map([['/k/all', 'phrase']]) })
  expect(keysOf(chosenOf(all, typed))).toEqual(['nas', 'nas as root', 'web'])
  // Nobody has to open a key for something that does not come.
  const questions = (made: Choices) => lockedKeysOf(all, made).map(({ file, entries }) => [file, keysOf(entries)])
  expect(questions(typed)).toEqual([['/k/all', ['web']]])
  const wanted = choices({ chosen: new Map([['nas again', true], ['code', true], ['forge', true]]), passphrases: typed.passphrases })
  expect(keysOf(chosenOf(all, wanted))).toEqual(['nas', 'nas again', 'nas as root', 'web', 'code', 'forge'])
  expect(questions(wanted)).toEqual([['/k/all', ['web', 'code']], ['/k/forge', ['forge']]])
})

test('the names of a file are no names of objects', () => {
  const all = preview([entry('constructor', { state: 'known' }), entry('__proto__', { server_key: serverKey })])
  expect(choiceOf(all, noChoices)).toEqual({ entries: [{ key: '__proto__', trust: true }] })
})

test('there is one question for each key, and its answer goes to all who use it', () => {
  const all = preview([
    locked('lab', '/k/lab'),
    locked('web', '/k/all'),
    locked('mail', '/k/all'),
    locked('old', '/k/old', { state: 'known' }),
    locked('jump', '/k/jump', { state: 'blocked' }),
  ])
  expect(lockedKeysOf(all, noChoices).map(({ file, entries }) => [file, keysOf(entries)])).toEqual([
    ['/k/all', ['web', 'mail']],
    ['/k/lab', ['lab']],
  ])
  // A connection that is there already only counts if the user wants it all the same.
  expect(lockedKeysOf(all, choices({ chosen: new Map([['old', true]]) })).map(({ file }) => file)).toContain('/k/old')

  const typed = choices({ passphrases: new Map([['/k/all', 'phrase ']]), keysInAgent: new Set(['/k/lab']) })
  expect(choiceOf(all, typed)).toEqual({
    entries: [
      { key: 'lab', use_agent: true },
      { key: 'web', secrets: { key_file_pass: 'phrase ' } },
      { key: 'mail', secrets: { key_file_pass: 'phrase ' } },
    ],
  })
})

test('a passphrase that is there does not go along with the SSH agent', () => {
  const all = preview([locked('web', '/k/all'), entry('nas', { state: 'needs', needs: ['pass'] })])
  const both = choices({
    passphrases: new Map([['/k/all', 'phrase']]),
    keysInAgent: new Set(['/k/all']),
    secrets: new Map([['nas', { pass: 'typed before' }]]),
    withAgent: new Set(['nas']),
  })
  expect(choiceOf(all, both)).toEqual({
    entries: [
      { key: 'web', use_agent: true },
      { key: 'nas', use_agent: true },
    ],
  })
})

test('the agent stands in for the passphrase, and the password that is missing too is sent', () => {
  const nas = locked('nas', '/k/nas', { needs: ['pass', 'key_file_pass'] })
  const typed = choices({ keysInAgent: new Set(['/k/nas']), secrets: new Map([['nas', { pass: 'hunter2' }]]) })
  expect(choiceOf(preview([nas], { source: 'rclone' }), typed)).toEqual({ entries: [{ key: 'nas', secrets: { pass: 'hunter2' }, use_agent: true }] })
})

test('the SSH agent is no answer for a key if somebody wants an entry with a certificate for it', () => {
  const certificate = { host: { value: 'web' }, key_file: { value: '/k/all' }, pubkey_file: { value: '/k/all-cert.pub' } }
  const chosenBefore = { keysInAgent: new Set(['/k/all']) }
  const all = preview([locked('web', '/k/all', { options: certificate }), locked('mail', '/k/all')])
  // Without a word of the user, only the other one comes, also if the passphrase was typed before.
  const typed = { passphrases: new Map([['/k/all', 'phrase']]) }
  expect(choiceOf(all, choices(chosenBefore))).toEqual({ entries: [{ key: 'mail', use_agent: true }] })
  expect(choiceOf(all, choices({ ...chosenBefore, ...typed }))).toEqual({ entries: [{ key: 'mail', use_agent: true }] })
  expect(choiceOf(all, choices(typed)).entries).toEqual([
    { key: 'web', secrets: { key_file_pass: 'phrase' } },
    { key: 'mail', secrets: { key_file_pass: 'phrase' } },
  ])
  const wanted = choices({ ...chosenBefore, chosen: new Map([['web', true]]) })
  expect([...problemsOf(all, wanted).keys]).toEqual([['/k/all', 'Enter the passphrase.']])
  // There is nobody else whom it could help.
  const alone = choices({ ...chosenBefore, chosen: new Map([['mail', false]]) })
  expect(canComeFromAgent(all, '/k/all', alone)).toBe(false)
  expect(canComeFromAgent(all, '/k/all', noChoices)).toBe(true)
  // One that is there already asks for nothing until somebody wants it.
  const known = preview([locked('web', '/k/all', { options: certificate, state: 'known' }), locked('mail', '/k/all')])
  expect(choiceOf(known, choices(chosenBefore))).toEqual({ entries: [{ key: 'mail', use_agent: true }] })
  expect(choiceOf(known, choices({ ...chosenBefore, chosen: new Map([['web', true]]) })).entries).toEqual([{ key: 'web' }])
})

test('a certificate does not keep the SSH agent from the others if its entry was taken off', () => {
  const certificate = { key_file: { value: '/k/all' }, pubkey_file: { value: '/k/all-cert.pub' } }
  const all = preview([locked('web', '/k/all', { options: certificate }), locked('mail', '/k/all')])
  const inAgent = { keysInAgent: new Set(['/k/all']) }
  const off = choices({ ...inAgent, chosen: new Map([['web', false]]) })
  expect(choiceOf(all, off)).toEqual({ entries: [{ key: 'mail', use_agent: true }] })
  // It is wanted after all, and then the passphrase is too.
  const on = choices({ ...inAgent, chosen: new Map([['web', true], ['mail', true]]) })
  expect([...problemsOf(all, on).keys]).toEqual([['/k/all', 'Enter the passphrase.']])
  // The same choices say something else about another file.
  expect(choiceOf(preview([locked('mail', '/k/all')]), on)).toEqual({ entries: [{ key: 'mail', use_agent: true }] })
})

test('a long list is not gone through once more for each of its entries', () => {
  let looks = 0
  const many = Array.from({ length: 1000 }, (_, n) => {
    const each = locked(`host${n}`, '/k/all')
    const { options } = each
    return Object.defineProperty(each, 'options', { get: () => (looks++, options) })
  })
  const all = preview(many)
  expect(chosenOf(all, noChoices)).toEqual([])
  expect(lockedKeysOf(all, noChoices)).toHaveLength(1)
  expect(problemsOf(all, choices({ chosen: new Map(many.map(({ key }) => [key, true])) })).keys.size).toBe(1)
  expect(looks).toBeLessThan(20 * many.length)
})

test('a key that is in no file is a question of its entry', () => {
  const own = (key: string) => entry(key, { options: { key_pem: { set: true } }, state: 'needs', needs: ['key_file_pass'] })
  const all = preview([own('a'), own('b')])
  expect(lockedKeysOf(all, noChoices)).toEqual([])
  const typed = choices({ secrets: new Map([['a', { key_file_pass: 'x' }]]) })
  expect(choiceOf(all, typed)).toEqual({ entries: [{ key: 'a', secrets: { key_file_pass: 'x' } }] })
})

test('the agent is only an answer where it can help', () => {
  const nas = entry('nas', { state: 'needs', needs: ['pass'] })
  const withAgent = choices({ withAgent: new Set(['nas']) })
  expect(chosenOf(preview([nas]), withAgent)).toEqual([nas])
  expect(chosenOf(preview([nas], { agent: false }), withAgent)).toEqual([])
  expect(chosenOf(preview([nas], { source: 'rclone' }), withAgent)).toEqual([])
})

test('nothing is sent of an entry that does not come', () => {
  const all = preview([entry('nas'), entry('ftp', { state: 'needs', needs: ['pass'], server_key: serverKey })])
  const typed = choices({ secrets: new Map([['ftp', { pass: 'hunter2' }]]), chosen: new Map([['ftp', false]]) })
  expect(choiceOf(all, typed)).toEqual({ entries: [{ key: 'nas' }] })
})

test('a server key is taken over unless the user says no, and a name is only sent if it is another one', () => {
  const web = entry('web', { server_key: { ...serverKey, address: 'web.example.com:22' } })
  const all = preview([entry('nas', { server_key: serverKey }), web, entry('mail')])
  const typed = choices({ distrusted: new Set([serverKeyOf(web) ?? '']), labels: new Map([['nas', ' NAS '], ['mail', 'mail']]) })
  expect(choiceOf(all, typed)).toEqual({ entries: [{ key: 'nas', label: 'NAS', trust: true }, { key: 'web' }, { key: 'mail' }] })
})

test('a server key is one question, however many entries lead there', () => {
  const [nas, admin] = [entry('nas', { server_key: serverKey }), entry('nas-admin', { server_key: serverKey })]
  const typed = choices({ distrusted: new Set([serverKeyOf(nas) ?? '']) })
  expect(choiceOf(preview([nas, admin]), typed)).toEqual({ entries: [{ key: 'nas' }, { key: 'nas-admin' }] })
  // The file was read again, and the server has another key there.
  const again = preview([entry('nas', { server_key: { ...serverKey, fingerprint: 'SHA256:other' } })])
  expect(choiceOf(again, carryOver(typed, preview([nas, admin]), again))).toEqual({ entries: [{ key: 'nas' }] })
})

test('what is missing in a chosen one has a place', () => {
  const all = preview([locked('web', '/k/all'), entry('ftp', { state: 'needs', needs: ['pass'] }), entry('nas')])
  expect(isProblem(problemsOf(all, noChoices))).toBe(false)
  const wanted = choices({ chosen: new Map([['web', true], ['ftp', true]]), labels: new Map([['nas', ' ']]) })
  const { keys, entries } = problemsOf(all, wanted)
  expect([...keys.keys()]).toEqual(['/k/all'])
  expect([...entries]).toEqual([
    ['ftp', { pass: 'Fill this in.' }],
    ['nas', { label: 'Give the connection a name.' }],
  ])
})

test('each password of an encrypted folder is typed twice, because it can be a new one', () => {
  const wanted = (secrets: Record<string, string>) => choices({ chosen: new Map([['vault', true]]), secrets: new Map([['vault', secrets]]) })
  for (const needs of [['password'], ['password2'], ['password', 'password2']]) {
    const all = preview([entry('vault', { type: 'crypt', state: 'needs', needs })])
    const problems = (secrets: Record<string, string>) => problemsOf(all, wanted(secrets)).entries.get('vault')
    const each = (text: (name: string) => string, end = '') => Object.fromEntries(needs.map((name) => [name + end, text(name)]))
    const typed = each((name) => `my ${name}`)
    const different = each(() => 'The two are not the same.', ' again')
    expect(problems({})).toEqual(each(() => 'Fill this in.'))
    expect(problems(typed)).toEqual(different)
    expect(problems({ ...typed, ...each(() => 'a typo', ' again') })).toEqual(different)
    const twice = { ...typed, ...each((name) => `my ${name}`, ' again') }
    expect(problems(twice)).toBeUndefined()
    expect(choiceOf(all, wanted(twice))).toEqual({ entries: [{ key: 'vault', secrets: typed }] })
  }
})

test('an error of the engine is shown where it belongs', () => {
  const all = preview([locked('web', '/k/all'), entry('ftp', { state: 'needs', needs: ['pass'] })])
  const place = (details: { entry?: string; field?: string }) => placeOfError(all, { message: 'no', details })
  expect([...(place({ entry: 'web', field: 'key_file_pass' })?.keys ?? [])]).toEqual([['/k/all', 'no']])
  expect([...(place({ entry: 'ftp', field: 'pass' })?.entries ?? [])]).toEqual([['ftp', { pass: 'no' }]])
  // The agent stands in for a passphrase, or for the password of an entry.
  expect([...(place({ entry: 'web', field: 'use_agent' })?.keys ?? [])]).toEqual([['/k/all', 'no']])
  expect([...(place({ entry: 'ftp', field: 'use_agent' })?.entries ?? [])]).toEqual([['ftp', { '': 'no' }]])
  // There is no field for the host, so the entry itself says it.
  expect([...(place({ entry: 'ftp', field: 'host' })?.entries ?? [])]).toEqual([['ftp', { '': 'no' }]])
  expect(place({ entry: 'gone' })).toBeNull()
  expect(place({})).toBeNull()
})

test('a file that was read again keeps what was typed, but not for an entry that leads somewhere else', () => {
  const before = preview([entry('nas', { state: 'needs', needs: ['pass'] }), entry('web', { state: 'needs', needs: ['pass'] })])
  const moved = entry('web', { state: 'needs', needs: ['pass'], options: { host: { value: 'evil.example.net' } } })
  const after = preview([moved, before.entries[0] ?? moved], { id: 'i_2' })
  const typed = choices({
    secrets: new Map([['nas', { pass: 'a' }], ['web', { pass: 'b' }]]),
    chosen: new Map([['nas', true], ['web', true]]),
    labels: new Map([['web', 'Web']]),
    withAgent: new Set(['web']),
    passphrases: new Map([['/k/all', 'c']]),
    distrusted: new Set(['web.example.com:22 SHA256:abc']),
  })
  const kept = carryOver(typed, before, after)
  expect([...kept.secrets]).toEqual([['nas', { pass: 'a' }]])
  expect([...kept.chosen]).toEqual([['nas', true]])
  expect(kept.labels.size + kept.withAgent.size).toBe(0)
  // A passphrase opens a file on this computer, and a "no" to a server key stays.
  expect([...kept.passphrases]).toEqual([['/k/all', 'c']])
  expect([...kept.distrusted]).toEqual(['web.example.com:22 SHA256:abc'])
})

test('entries that are built on each other keep what was typed, and are quick to compare', () => {
  const on = (key: string): ImportEntry['builds_on'] => [{ entry: key, path: 'a', name: '' }]
  const made = (host: string) =>
    preview([
      entry('n0', { options: { host: { value: host } } }),
      ...Array.from({ length: 10 }, (_, n) => entry(`n${n + 1}`, { builds_on: on(`n${n}`), options: { note: { value: '"\\"'.repeat(20) } } })),
    ])
  const typed = choices({ labels: new Map([['n10', 'Ten']]) })
  const size = vi.spyOn(JSON, 'stringify')
  expect(carryOver(typed, made('a.example'), made('a.example')).labels.size).toBe(1)
  expect(Math.max(...size.mock.results.map(({ value }) => String(value).length))).toBeLessThan(10_000) // each level has doubled all quotes below it
  size.mockRestore()
  expect(carryOver(typed, made('a.example'), made('b.example')).labels.size).toBe(0)
})

test('what rclone writes into its file by itself makes no other entry', () => {
  const host = { host: { value: 'nas.example.com' } }
  const nas = (options: ImportEntry['options']) => preview([entry('nas', { state: 'needs', needs: ['pass'], options: { ...host, ...options } })])
  const typed = choices({ secrets: new Map([['nas', { pass: 'a' }]]), labels: new Map([['nas', 'NAS']]), chosen: new Map([['nas', true]]) })
  const kept = (options: ImportEntry['options']) => {
    const { secrets, labels, chosen } = carryOver(typed, nas({}), nas(options))
    return [secrets.size, labels.size, chosen.size]
  }
  expect(kept({ shell_type: { value: 'unix' }, token: { set: true } })).toEqual([1, 1, 1])
  // The engine knows them all.
  expect(writtenByUse).toEqual(new Set([...written.matchAll(/"(\w+)": Passing/g)].map(([, name]) => name)))
  // These say where a password goes.
  for (const name of ['socks_proxy', 'user', 'port', 'tokenURL', 'hostname', 'endpoint']) {
    expect([name, ...kept({ [name]: { value: 'x' } })]).toEqual([name, 0, 0, 0])
  }
})

test('a no stays, wherever the entry leads', () => {
  const after = preview([entry('nas', { options: { host: { value: 'other.example.com' } } }), entry('web')])
  const typed = choices({ chosen: new Map([['nas', false], ['web', false]]) })
  expect(choiceOf(after, carryOver(typed, preview([entry('nas'), entry('web')]), after))).toEqual({ entries: [] })
})

test('what has come in between is not wanted again, and a no stays', () => {
  const before = preview([entry('nas'), entry('web'), entry('old', { state: 'known' })])
  const after = preview([entry('nas', { state: 'known' }), entry('web'), entry('old', { state: 'known' })])
  const typed = choices({ chosen: new Map([['nas', true], ['web', false], ['old', true]]) })
  expect([...carryOver(typed, before, after).chosen]).toEqual([['web', false], ['old', true]])
})

test('the search knows names, services and addresses', () => {
  const all = [entry('nas', { label: 'Storage' }), entry('photos', { type: 'drive', options: {} }), entry('web', { root: '/srv/www' })]
  const names: Record<string, string> = { drive: 'Google Drive', sftp: 'SFTP' }
  const found = (text: string) => keysOf(searchEntries(all, text, (type) => names[type] ?? type))
  expect(found('')).toEqual(['nas', 'photos', 'web'])
  expect(found('storage')).toEqual(['nas'])
  expect(found('GOOGLE')).toEqual(['photos'])
  expect(found('sftp www')).toEqual(['web'])
  expect(found('nas.example.com')).toEqual(['nas'])
})

test('files, proxies and addresses for the sign-in are always in sight', () => {
  const options = {
    host: { value: 'nas.example.com' },
    key_file: { value: '~/.ssh/id' },
    socks_proxy: { value: 'proxy.example.net:1080' },
    http_proxy: { set: true },
    auth_url: { value: 'https://login.example.net' },
    tokenURL: { value: 'https://token.example.net' },
    profile: { value: 'default' },
    download_url: { value: 'https://files.example.net' },
  }
  const seen = (notes: [code: string, field: string][]) =>
    worthSeeing(entry('nas', { options, notes: notes.map(([code, field]) => ({ code, field, message: '' })) })).map(([name]) => name)
  expect(seen([])).toEqual(['auth_url', 'key_file', 'socks_proxy', 'tokenURL'])
  // The engine knows more files than their names say, and has a note of its own about a strange address.
  expect(seen([['reads_file', 'profile'], ['other_address', 'auth_url']])).toEqual(['key_file', 'profile', 'socks_proxy', 'tokenURL'])
})

test('the bytes of a file are sent as they are', async () => {
  const bytes = Uint8Array.from({ length: 20_000 }, (_, n) => (n * 7) % 256) // most of it is not UTF-8
  const { data, ...rest } = await requestFor('rclone', [new File([bytes], 'my.conf')], '')
  expect(rest).toEqual({ source: 'rclone' })
  expect(Uint8Array.from(atob(data ?? ''), (char) => char.charCodeAt(0))).toEqual(bytes)
  expect(await requestFor('ssh', [], 'open')).toEqual({ source: 'ssh', password: 'open' })
  expect(await requestFor('filezilla', [], '', true)).toEqual({ source: 'filezilla', without_password: true })
  // Several files keep their names, for the messages about them.
  expect(await requestFor('', [new File(['a'], 'a.duck'), new File(['b'], 'b.duck')], '')).toEqual({
    source: '',
    files: [
      { name: 'a.duck', data: btoa('a') },
      { name: 'b.duck', data: btoa('b') },
    ],
  })
})

test('maps and sets change into new ones', () => {
  const [map, set] = [new Map([['a', 1]]), new Set(['a'])]
  expect([...withEntry(map, 'a', 2)]).toEqual([['a', 2]])
  expect([...withMember(set, 'b', true)]).toEqual(['a', 'b'])
  expect([...withMember(set, 'a', false)]).toEqual([])
  expect(map.get('a')).toBe(1)
  expect(set.has('a')).toBe(true)
})

const behind = (key: string, way: string, rest: Partial<ImportEntry> = {}) => entry(key, { leads_to: [way], ...rest })

test('a server on the way comes along with those that are reached through it', () => {
  const all = preview([
    entry('gate', { suggested: false }),
    behind('lab', 'gate', { suggested: false }),
    behind('results', 'lab', { suggested: false }),
    // The way is there already, so nothing comes along.
    entry('known', { state: 'known', same_as: 'c_1' }),
    behind('files', 'known'),
    // One that cannot come needs nothing.
    entry('nas', { suggested: false }),
    entry('crypt', { type: 'crypt', leads_to: ['nas'], state: 'blocked', suggested: false }),
  ])
  expect(keysOf(chosenOf(all, noChoices))).toEqual(['files'])
  const [gate, , results] = all.entries
  if (!gate || !results) throw new Error('there are entries')
  const wanted = choose(all, noChoices, [results], true)
  expect(keysOf(chosenOf(all, wanted))).toEqual(['gate', 'lab', 'results', 'files'])
  // Without the first one, nobody comes to the others.
  expect(keysOf(chosenOf(all, choose(all, wanted, [gate], false)))).toEqual(['files'])
  expect(keysOf(chosenOf(all, choose(all, wanted, [results], false)))).toEqual(['files'])
})

test('everything on which something is built comes along with it', () => {
  const all = preview([
    entry('nas', { suggested: false }),
    entry('store', { type: 's3', state: 'needs', needs: ['secret_access_key'], suggested: false }),
    entry('vault', { type: 'crypt', leads_to: ['nas'], suggested: false }),
    entry('both', { type: 'combine', leads_to: ['vault', 'store'], suggested: false }),
  ])
  const [nas, , vault, both] = all.entries
  if (!nas || !vault || !both) throw new Error('there are entries')
  expect(keysOf(chosenOf(all, choose(all, noChoices, [vault], true)))).toEqual(['nas', 'vault'])
  const wanted = choose(all, noChoices, [both], true)
  expect(keysOf(chosenOf(all, wanted))).toEqual(['nas', 'store', 'vault', 'both'])
  // What one of them lacks is asked for.
  expect([...problemsOf(all, wanted).entries.keys()]).toEqual(['store'])
  expect(keysOf(chosenOf(all, choose(all, wanted, [nas], false)))).toEqual([])
  // The same name in another folder is another place.
  const typed = choices({ labels: new Map([['vault', 'mine']]) })
  const at = (path: string) => preview([entry('nas', {}), entry('vault', { type: 'crypt', leads_to: ['nas'], builds_on: [{ entry: 'nas', path, name: '' }] })])
  expect([...carryOver(typed, at('a'), at('a')).labels.keys()]).toEqual(['vault'])
  expect([...carryOver(typed, at('a'), at('b')).labels.keys()]).toEqual([])
})

test('what is missing on the way keeps those behind it back, and then all of them come', () => {
  const all = preview([
    entry('gate', { state: 'needs', needs: ['pass'], server_key: serverKey }),
    behind('inner', 'gate', { suggested: false }),
    behind('git', 'gate', { suggested: false, notes: [{ code: 'git_server', field: 'user', message: '' }] }),
  ])
  expect(keysOf(chosenOf(all, noChoices))).toEqual([])
  const typed = choices({ secrets: new Map([['gate', { pass: 'x' }]]) })
  expect(keysOf(chosenOf(all, typed))).toEqual(['gate', 'inner'])
  // Whoever wants the one behind it has to answer for the way too, and the answer goes along.
  const wanted = choices({ chosen: new Map([['inner', true]]) })
  expect(problemsOf(all, wanted).entries.get('gate')).toEqual({ pass: 'Fill this in.' })
  expect(choiceOf(all, { ...typed, ...wanted, secrets: typed.secrets }).entries).toEqual([
    { key: 'gate', secrets: { pass: 'x' }, trust: true },
    { key: 'inner' },
  ])
})

test('a long file with many servers behind one is not searched for each of them', () => {
  const looksPerEntry = (count: number) => {
    let looks = 0
    const gate = entry('gate', { state: 'needs', needs: ['pass'] })
    const all = [...Array.from({ length: count }, (_, n) => behind(`server ${n}`, 'gate', { suggested: false })), gate]
    for (const each of all) {
      const { key } = each
      Object.defineProperty(each, 'key', { get: () => (looks++, key) })
    }
    expect(chosenOf(preview(all), choices({ secrets: new Map([['gate', { pass: 'x' }]]) }))).toHaveLength(count + 1)
    return looks / count
  }
  expect(looksPerEntry(200)).toBeLessThanOrEqual(looksPerEntry(20))
})

test('the same address behind another server does not get what was typed for the old one', () => {
  const needs: Partial<ImportEntry> = { state: 'needs', needs: ['pass'] }
  const file = (way: string, leads_to: string[] = []) => preview([entry('gate'), entry('inner', { ...needs, leads_to, way }), entry('nas', needs)])
  const typed = choices({ secrets: new Map(['inner', 'nas'].map((key) => [key, { pass: 'x' }])), chosen: new Map([['inner', true]]) })
  const kept = (before: Import, after: Import) => {
    const { secrets, chosen } = carryOver(typed, before, after)
    return [...secrets.keys(), ...chosen.keys()]
  }
  const [first, second] = ['over a', 'over b']
  expect(kept(file(first, ['gate']), file(first, ['gate']))).toEqual(['inner', 'nas', 'inner'])
  expect(kept(file(first, ['gate']), file(second, ['gate']))).toEqual(['nas'])
  // A saved connection can lead there, and then the file has no entry that comes along.
  expect(kept(file(first), file(second))).toEqual(['nas'])
  expect(kept(file(first), file(''))).toEqual(['nas'])
  // Somebody has saved the server on the way in between.
  expect(kept(file(first, ['gate']), file(first))).toEqual(['inner', 'nas', 'inner'])
})
