import { expect, test } from 'vitest'
import { EngineError } from '../../engine/errors'
import type { Connection, Field, Provider } from '../../engine/types'
import { forms } from '../../fake/providers'
import { noDetails } from '../../fake/world'
import {
  changeableOf,
  changesOf,
  choicesOf,
  draftOf,
  emptyDraft,
  keyOf,
  lacksClientSecret,
  matches,
  needsConnection,
  newClientFields,
  newClientProblems,
  newOptions,
  optionsOf,
  ownClientFields,
  placeOf,
  problemsOf,
  searchFields,
  secretIsMissing,
  sectionsOf,
  signInFields,
  valuesOf,
  variantOf,
  willAsk,
  withValue,
} from './form'
import { helpOf } from './texts'

/** The form of a provider as the real engine describes it. */
function form(type: string): Provider {
  const found = forms.find((each) => each.type === type)
  if (!found) throw new Error(`no form of ${type}`)
  return found
}

function field(of: Provider, name: string, filter?: string): Field {
  const found = of.fields.find((each) => each.name === name && (filter === undefined || each.provider === filter))
  if (!found) throw new Error(`no field ${name}`)
  return found
}

function made(name: string, change: Partial<Field> = {}): Field {
  return {
    name,
    kind: 'text',
    help: '',
    default: '',
    required: false,
    advanced: false,
    class: 'plain',
    only_choices: false,
    ...change,
  }
}

const names = (fields: Field[]) => fields.map((each) => each.name)
const refused = (name: string) =>
  new EngineError({ code: 'option_invalid', message: 'no', retryable: false, details: { field: name } })

test('provider filters work like those of rclone', () => {
  const cases: [string | undefined, string, boolean][] = [
    [undefined, 'AWS', true],
    ['', 'AWS', true],
    ['AWS', '', true],
    ['!AWS', '', true],
    ['AWS,Minio', 'Minio', true],
    ['AWS,Minio', 'Mini', false],
    ['AWS,Minio', 'minio', false],
    ['!AWS,Minio', 'AWS', false],
    ['!AWS,Minio', 'Minio', false],
    ['!AWS,Minio', 'Ceph', true],
    ['!no_auth', 'env_auth', true],
  ]
  for (const [filter, variant, fits] of cases) expect([filter, variant, matches(filter, variant)]).toEqual([filter, variant, fits])
})

test('required fields come first, and nothing gets lost', () => {
  const sftp = form('sftp')
  const { main, advanced, refused: closed } = sectionsOf(sftp, {})
  // The way to a server stands next to its address, wherever the provider has put it.
  expect(names(main).slice(0, 5)).toEqual(['host', 'user', 'port', 'jump', 'pass'])
  expect(names(advanced.filter((each) => !each.advanced))).toEqual(['pubkey', 'pubkey_file', 'key_use_agent', 'disable_hashcheck'])
  expect([...main, ...advanced, ...closed].toSorted(byName)).toEqual(sftp.fields.toSorted(byName))

  const late = { type: 'x', title: 'X', fields: [made('a'), made('b', { required: true }), made('c', { required: true, advanced: true })] }
  expect(names(sectionsOf(late, {}).main)).toEqual(['b', 'c', 'a'])
  const without = { ...late, fields: [made('way', { class: 'through' }), ...late.fields] }
  expect(names(sectionsOf(without, {}).main)).toEqual(['b', 'c', 'a', 'way'])
})

test('what everybody fills in for a NAS comes without words that few people know', () => {
  expect(names(sectionsOf(form('smb'), {}).main)).toEqual(['host', 'user', 'port', 'pass'])
  for (const type of ['sftp', 'smb', 'ftp']) {
    for (const each of sectionsOf(form(type), {}).main.filter(({ name }) => !name.endsWith('tls'))) {
      expect(helpOf(each).short).not.toMatch(/PEM|SSH (host|username|port|password)|ssh-agent|SMB|FTP|NTLM|hostname/)
    }
  }
})

const byName = (a: Field, b: Field) => a.name.localeCompare(b.name)

test('settings that the engine refuses are named and never offered', () => {
  const { main, advanced, refused: closed } = sectionsOf(form('sftp'), {})
  for (const name of ['ssh', 'use_insecure_cipher', 'known_hosts_file', 'pin_host_key', 'host_key_algorithms']) {
    expect(names(closed)).toContain(name)
    expect(names([...main, ...advanced])).not.toContain(name)
  }
  // Even a value that has got there somehow is not sent.
  expect(optionsOf(form('sftp'), { host: 'example.com', ssh: 'ssh x' })).toEqual({ host: 'example.com' })
})

test('S3 asks for the service first, because all other fields depend on it', () => {
  const s3 = form('s3')
  expect(names(sectionsOf(s3, {}).main)).toEqual(['provider'])
  expect(sectionsOf(s3, {}).advanced).toEqual([])
  expect(problemsOf(s3, { label: 'A', root: '', values: {} })).toEqual({ provider: 'Choose one.' })
  expect(names(sectionsOf(s3, { provider: 'AWS' }).main)).toEqual(expect.arrayContaining(['access_key_id', 'secret_access_key', 'region']))
})

test('of fields with the same name, only the one of the variant is shown, checked and sent', () => {
  const koofr = form('koofr')
  const values = {
    provider: 'digistorage',
    user: 'me',
    [keyOf(field(koofr, 'password', 'koofr'))]: 'first',
    [keyOf(field(koofr, 'password', 'digistorage'))]: 'second',
  }
  expect(sectionsOf(koofr, values).main.filter((each) => each.name === 'password')).toEqual([field(koofr, 'password', 'digistorage')])
  expect(optionsOf(koofr, values)).toEqual({ provider: 'digistorage', user: 'me', password: 'second' })

  const other = { ...values, provider: 'other' }
  const key = keyOf(field(koofr, 'password', 'other'))
  expect(Object.keys(problemsOf(koofr, { label: 'A', root: '', values: other }))).toEqual(
    expect.arrayContaining([key, keyOf(field(koofr, 'endpoint'))]),
  )
  expect(placeOf(refused('password'), koofr, other)).toBe(key)
})

test('the default of the variant counts until another one is chosen', () => {
  const storj: Provider = {
    type: 'storj',
    title: 'Storj',
    fields: [
      made('provider', { default: 'existing', choices: [{ value: 'existing', help: '' }, { value: 'new', help: '' }] }),
      made('access_grant', { provider: 'existing', class: 'secret', kind: 'password' }),
      made('api_key', { provider: 'new', class: 'secret', kind: 'password' }),
    ],
  }
  expect(variantOf(storj, {})).toBe('existing')
  expect(names(sectionsOf(storj, {}).main)).toEqual(['provider', 'access_grant'])
  expect(problemsOf(storj, { label: 'A', root: '', values: {} })).toEqual({})
  expect(optionsOf(storj, { 'access_grant (existing)': 'g' })).toEqual({ access_grant: 'g' })
})

const object: Provider = {
  type: 's3',
  title: 'S3',
  fields: [
    made('provider', { choices: [{ value: 'AWS', help: '' }, { value: 'Wasabi', help: '' }] }),
    made('endpoint', {
      class: 'url',
      choices: [
        { value: 's3.wasabi.example.com', help: 'Europe', provider: 'Wasabi' },
        { value: 's3.wasabi.example.com', help: 'The same again', provider: 'Wasabi' },
        { value: 's3.aws.example.com', help: 'Ireland', provider: 'AWS' },
      ],
    }),
    made('key', { kind: 'password', class: 'secret' }),
    made('acl', { provider: 'AWS' }),
  ],
}

test('choices belong to the variant and appear once', () => {
  const endpoint = field(object, 'endpoint')
  expect(choicesOf(endpoint, 'Wasabi').map((choice) => choice.help)).toEqual(['Europe'])
  expect(choicesOf(endpoint, 'AWS')).toHaveLength(1)
})

test('the address of one service does not get the keys of the next one', () => {
  const start = { provider: 'Wasabi', endpoint: 's3.wasabi.example.com', key: 'k' }
  const next = withValue(object, start, field(object, 'provider'), 'AWS')
  expect(next).toEqual({ provider: 'AWS', key: 'k' })
  // What the user has written is not a choice of the old service, so it stays.
  const own = withValue(object, { ...start, endpoint: 's3.example.com' }, field(object, 'provider'), 'AWS')
  expect(own['endpoint']).toBe('s3.example.com')
})

test('only what differs from the default is sent', () => {
  const sftp = form('sftp')
  const values = {
    host: ' 192.0.2.10 ',
    port: '22',
    user: '',
    pass: ' with spaces ',
    key_file: '/home/user/my key ',
    disable_hashcheck: 'false',
    set_modtime: 'false',
  }
  expect(optionsOf(sftp, values)).toEqual({
    host: '192.0.2.10',
    // Spaces can belong to a password and to the name of a file.
    pass: ' with spaces ',
    key_file: '/home/user/my key ',
    // Here the default is "true".
    set_modtime: 'false',
  })
  expect(optionsOf(sftp, { host: 'a', port: '2222' })).toEqual({ host: 'a', port: '2222' })
})

test('FTP begins with TLS and takes one kind of it', () => {
  const ftp = form('ftp')
  const { values } = emptyDraft(ftp)
  expect(optionsOf(ftp, { ...values, host: 'ftp.example.com' })).toEqual({ host: 'ftp.example.com', explicit_tls: 'true' })
  const implicit = withValue(ftp, values, field(ftp, 'tls'), 'true')
  expect(optionsOf(ftp, implicit)).toEqual({ tls: 'true' })
  const back = withValue(ftp, implicit, field(ftp, 'explicit_tls'), 'true')
  expect(optionsOf(ftp, back)).toEqual({ explicit_tls: 'true' })
  expect(emptyDraft(form('sftp')).values).toEqual({})
})

test('missing fields are found, and a blank is not a value', () => {
  const sftp = form('sftp')
  expect(problemsOf(sftp, { label: ' ', root: '', values: { host: '  ' } })).toEqual({
    label: 'Give the connection a name.',
    host: 'Fill this in.',
  })
  expect(problemsOf(sftp, { label: 'A', root: '', values: { host: 'a' } })).toEqual({})
  const several = { type: 'x', title: 'X', fields: [made('modes', { kind: 'multi_choice', default: 'read' })] }
  expect(problemsOf(several, { label: 'A', root: '', values: {} })).toEqual({})
  // Sent as "none", it would become the default again.
  expect(problemsOf(several, { label: 'A', root: '', values: { modes: '' } })).toEqual({ modes: 'Choose at least one.' })
})

test('an error of the engine goes to its field if there is one to see', () => {
  const sftp = form('sftp')
  expect(placeOf(refused('chunk_size'), sftp, {})).toBe('chunk_size')
  expect(placeOf(refused('label'), sftp, {})).toBe('label')
  expect(placeOf(refused('root'), sftp, {})).toBe('root')
  expect(placeOf(refused('ssh'), sftp, {})).toBeNull()
  expect(placeOf(refused('nothing'), sftp, {})).toBeNull()
  expect(placeOf(new EngineError({ code: 'setup_required', message: 'no', retryable: false }), sftp, {})).toBeNull()
})

test('the filter looks at the name, the label and the help', () => {
  const { advanced } = sectionsOf(form('sftp'), {})
  expect(names(searchFields(advanced, 'chunk_size'))).toEqual(['chunk_size'])
  expect(names(searchFields(advanced, 'CHUNK size'))).toContain('chunk_size')
  expect(searchFields(advanced, ' ')).toEqual(advanced)
  expect(searchFields(advanced, 'nothing like this')).toEqual([])
})

test('it knows providers that cannot work yet', () => {
  expect(needsConnection(form('crypt'))).toBe(true)
  expect(needsConnection(form('sftp'))).toBe(false)
})

test('a connection that is entered again has everything but its secrets', () => {
  const koofr = form('koofr')
  const connection: Connection = {
    id: 'c_a',
    label: 'Cloud',
    type: 'koofr',
    root: 'docs',
    options: { provider: { value: 'digistorage' }, user: { value: 'me' }, password: { set: true } },
    ...noDetails,
    built_in: false,
    counts: false,
    can: [],
    created_at: null,
  }
  const { draft, secrets } = draftOf(koofr, connection)
  expect(draft).toEqual({ label: 'Cloud', root: 'docs', values: { provider: 'digistorage', user: 'me' } })
  expect(secrets).toEqual([field(koofr, 'password', 'digistorage')])

  const http: Provider = { type: 'http', title: 'HTTP', fields: [made('url', { class: 'url', required: true })] }
  const url = { value: 'https://me@example.com', set: true }
  const again = draftOf(http, { ...connection, type: 'http', options: { url } })
  expect(again.draft.values).toEqual({ url: 'https://me@example.com' })
  expect(names(again.secrets)).toEqual(['url'])
})

test('nobody is asked to type what the sign-in gives, or what it asks for again', () => {
  const secret = { kind: 'password', class: 'secret' } as const
  const fields = [made('client_secret', secret), made('token', secret), made('team_drive'), made('root_folder_id'), made('trashed_only', { kind: 'bool' }), made('size_only', { kind: 'tristate' })]
  const connection: Connection = {
    id: 'c_a',
    label: 'Files',
    type: 'drive',
    root: '',
    options: {
      client_secret: { set: true },
      token: { set: true },
      team_drive: { value: 'team2' },
      root_folder_id: { value: 'r1' },
      trashed_only: { value: 'True' },
      size_only: { value: 'F' },
    },
    ...noDetails,
    built_in: false,
    counts: false,
    can: [],
    created_at: null,
  }
  const { draft, secrets } = draftOf({ type: 'drive', title: 'Google Drive', fields }, connection)
  expect(names(secrets)).toEqual(['client_secret'])
  // With a shared drive there, rclone does not ask whether it is to be "My Drive". A box shows only "true" as on.
  expect(draft.values).toEqual({ root_folder_id: 'r1', trashed_only: 'true', size_only: 'false' })
  // The token of Linkbox comes from the user.
  expect(names(draftOf({ type: 'linkbox', title: '', fields }, { ...connection, type: 'linkbox' }).secrets)).toEqual(['client_secret', 'token'])
})

test('a new client id can come without a secret, and Google mostly wants one', () => {
  const fields = [made('client_id'), made('client_secret', { class: 'secret' }), made('token', { class: 'secret' })]
  const of = (type: string) => ({ type, title: type, fields })
  const connection = (options: Connection['options']) => ({ options }) as Connection
  const old = connection({ client_id: { value: 'old' }, client_secret: { set: true } })
  expect(names(newClientFields(of('drive')))).toEqual(['client_id', 'client_secret'])
  expect(newClientFields(of('sftp'))).toEqual([])
  expect(newClientProblems(of('dropbox'), old, { client_id: 'new' })).toEqual({})
  expect(newClientProblems(of('drive'), old, { client_id: 'new' })).toEqual({ client_secret: secretIsMissing })
  // The service refuses the old one, so it makes no sense to begin with that again.
  for (const same of ['', 'old', ' ']) expect(newClientProblems(of('dropbox'), old, { client_id: same }, true)).toHaveProperty('client_id')
  expect(newClientProblems(of('dropbox'), old, { client_secret: 'x' }, true)).toEqual({})
  expect(newClientProblems(of('dropbox'), old, { client_id: 'new', client_secret: 'x' })).toEqual({})
  expect(newClientProblems(of('dropbox'), old, { client_id: 'old', client_secret: '' })).toEqual({})
  expect(newClientProblems(of('dropbox'), old, { client_secret: 'x' })).toEqual({})
  expect(newClientProblems(of('dropbox'), connection({}), { client_id: 'new' })).toEqual({})
  expect(newClientProblems(of('dropbox'), connection({}), { client_secret: 'x' })).toHaveProperty('client_id')
  expect(newClientProblems(of('drive'), connection({}), { client_id: 'new' })).toEqual({ client_secret: secretIsMissing })
  expect(lacksClientSecret(of('drive'), {})).toBe(false)
  expect(lacksClientSecret(of('dropbox'), { client_id: 'a' })).toBe(false)
})

test('what a sign-in has given is not offered as a field', () => {
  const pikpak = {
    type: 'pikpak',
    title: 'PikPak',
    fields: [made('user'), made('pass', { class: 'secret' }), made('token', { class: 'secret' }), made('client_secret', { class: 'secret' })],
  }
  const set = { set: true }
  expect(names(signInFields(pikpak, { options: { pass: set, token: set, client_secret: set } }))).toEqual(['user', 'pass'])
  // The token of Linkbox comes from the user.
  expect(names(signInFields({ ...pikpak, type: 'linkbox' }, { options: { token: set } }))).toEqual(['user', 'pass', 'token'])
})

test('only Google asks for a client id in the main part, and says when it is missing', () => {
  const fields = [made('client_id'), made('client_secret', { class: 'secret' }), made('auth_url', { advanced: true })]
  const dropbox = { type: 'dropbox', title: 'Dropbox', fields }
  expect(names(sectionsOf(dropbox, {}).main)).toEqual([])
  expect(names(sectionsOf(dropbox, {}).advanced)).toEqual(['client_id', 'client_secret', 'auth_url'])
  // Another program can have a client id that is something else.
  expect(names(sectionsOf({ ...dropbox, type: 'sftp' }, {}).main)).toEqual(['client_id', 'client_secret'])

  const drive = { type: 'drive', title: 'Google Drive', fields }
  expect(names(ownClientFields(drive))).toEqual(['client_id', 'client_secret'])
  expect(names(sectionsOf(drive, {}).advanced)).toEqual(['auth_url'])
  expect(optionsOf(drive, { client_id: ' a ', client_secret: 'b' })).toEqual({ client_id: 'a', client_secret: 'b' })
  const missing = (values: Record<string, string>, shared = false) => problemsOf(drive, { label: 'A', root: '', values }, shared)['client_id']
  expect(missing({})).toMatch(/^Enter a client id/)
  expect(missing({}, true)).toBeUndefined()
  expect(missing({ service_account_file: '/a.json' })).toBeUndefined()
  expect(placeOf(refused('client_id'), drive, {})).toBe('client_id')
})

test('it knows whether questions follow, as far as the form says it', () => {
  const of = (type: string) => ({ type, title: type, fields: [] })
  expect(willAsk(of('onedrive'), {})).toBe(true)
  expect(willAsk(of('google cloud storage'), { service_account_credentials: '{}' })).toBe(false)
  expect(willAsk(of('seafile'), {})).toBe(false)
  expect(willAsk(of('seafile'), { '2fa': 'true' })).toBe(true)
  expect(willAsk(of('sftp'), {})).toBe(false)
  expect(willAsk(of('pikpak'), {})).toBe(false)
})

test.each(['ssh', 'sftp'])('the passphrase of a key file can be entered afterwards (%s)', (type) => {
  const key = { key_file: { value: '/home/me/.ssh/id_ed25519' } }
  const set = { set: true }
  for (const options of [key, { ...key, key_file_pass: set }, { ...key, pass: set }]) {
    // It comes first: whoever types it at once must not send it to the server as a password.
    expect(names(signInFields(form(type), { options }))).toEqual(['user', 'key_file_pass', 'pass'])
  }
})

test('only who signs in and the secrets of a saved connection can be entered again', () => {
  const nas: Connection = {
    id: 'c_a',
    label: 'NAS',
    type: 'sftp',
    root: '',
    options: { host: { value: 'nas.example.com' }, user: { value: 'me' }, key_pem: { set: true } },
    ...noDetails,
    built_in: false,
    counts: false,
    can: [],
    created_at: null,
  }
  const sftp = form('sftp')
  // The password and the passphrase too, although this connection has none yet.
  expect(names(signInFields(sftp, nas)).toSorted()).toEqual(['key_file_pass', 'key_pem', 'pass', 'user'])
  const typed = { user: ' me ', pass: ' secret ', key_pem: '', host: 'evil.example' }
  expect(changesOf(signInFields(sftp, nas), nas, typed)).toEqual({ pass: ' secret ' })
  expect(changesOf(signInFields(sftp, nas), nas, { user: 'you' })).toEqual({ user: 'you' })

  // Without a key, there is nothing that a passphrase could open.
  expect(names(signInFields(sftp, { options: { user: { value: 'me' }, pass: { set: true } } }))).toEqual(['user', 'pass'])

  // The account of B2 is the id of its key. For Azure, the server is named after it.
  const fields = [made('account'), made('key', { class: 'secret' })]
  const options = { account: { value: '1' }, key: { set: true } }
  expect(names(signInFields({ type: 'b2', title: '', fields }, { options }))).toEqual(['account', 'key'])
  expect(names(signInFields({ type: 'azureblob', title: '', fields }, { options }))).toEqual(['key'])
  // The password belongs to the Apple ID.
  const iCloud = { type: 'iclouddrive', title: '', fields: [made('apple_id'), made('password', { class: 'secret' }), made('trust_token', { class: 'secret' })] }
  const saved = { apple_id: { value: 'me@example.com' }, password: { set: true }, trust_token: { set: true } }
  expect(names(signInFields(iCloud, { options: saved }))).toEqual(['apple_id', 'password'])
})

test('of a saved connection, only what is new is sent, and what the new service does not have goes', () => {
  const s3 = form('s3')
  // A program that wrote the options before can have a default among them, and "True".
  const saved = { options: { provider: { value: 'AWS' }, region: { value: 'eu-central-1' }, env_auth: { value: 'False' }, secret_access_key: { set: true } } }
  const before = valuesOf(s3, saved)
  expect(newOptions(s3, before, before)).toEqual({})
  const minio = withValue(s3, before, field(s3, 'provider'), 'Minio')
  const endpoint = s3.fields.find((each) => each.name === 'endpoint' && matches(each.provider, 'Minio'))
  if (!endpoint) throw new Error('Minio has no address')
  expect(newOptions(s3, before, { ...minio, [keyOf(endpoint)]: 'https://s3.example.com', secret_access_key: 'typed' })).toEqual({
    provider: 'Minio',
    region: '',
    endpoint: 'https://s3.example.com',
    secret_access_key: 'typed',
  })
  // Neither a secret that was typed and taken back, nor a value that is there already.
  expect(newOptions(s3, before, { ...before, secret_access_key: '' })).toEqual({})

  const fields = [made('client_id'), made('token', { class: 'secret' }), made('jump', { class: 'through' }), made('description', { advanced: true })]
  const { main, advanced } = changeableOf({ type: 'drive', title: 'Google Drive', fields }, {})
  expect(names([...main, ...advanced])).toEqual(['client_id'])
})
