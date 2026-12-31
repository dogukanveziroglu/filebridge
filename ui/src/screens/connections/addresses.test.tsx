import { act, createEvent, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Address } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { forms } from '../../fake/providers'
import { hold, signedIn } from '../../test/engine'
import { isAddress } from './address'
import { draftFrom, optionsOf } from './form'
import { ConnectionsScreen } from '.'

// An address that somebody types, pastes or drops: the place that opens, the form for a new connection, and the questions between.

const server = 'c_k3v7m2q9ab4x' // sftp://backup@192.0.2.10/srv/backup
let fake: FakeEngine
let store: EngineStore
let user: UserEvent

beforeEach(async () => {
  act(() => navigate('connections', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(async () => {
  for (const each of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(each)
  store.stop()
})

async function show() {
  render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
      <Toasts />
    </EngineProvider>,
  )
  await screen.findByRole('listitem', { name: 'This computer' })
  return vi.spyOn(store.client, 'address')
}

const button = (name: string, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })
const search = () => screen.getByRole<HTMLInputElement>('searchbox', { name: 'Search, or enter an address' })
const field = (name: string) => screen.getByRole<HTMLInputElement>('textbox', { name })
const place = () => window.location.pathname + decodeURIComponent(window.location.search)
/** Types an address as it is: user-event has a meaning of its own for brackets. */
const enter = async (address: string) => {
  await user.clear(search())
  await user.click(search())
  await user.paste(address)
  await user.keyboard('{Enter}')
}

test('what can be an address, and what is only a search', () => {
  const addresses = ['sftp://nas', 'nas.example', 'nas.example:2222', 'anna@nas', 'NAS:photos', '\\\\nas\\share', 's3:/x', '/srv', '~', '~/x', ' 192.0.2.10 ', 'cloud.example/dav', 'nas.example/', '192.0.2.10/srv/x']
  expect(addresses.filter((text) => !isAddress(text))).toEqual([])
  expect(['', ' ', 'nas', 'new york', 'old one, new one.', 'a/b', '@home', ':x', 'nas.', '~x', 'mr. smith'].filter(isAddress)).toEqual([])
})

test('the address of a saved connection opens the place, and nothing of it stays', async () => {
  const address = await show()
  await user.type(search(), 'cellar{Enter}')
  expect(screen.queryByRole('button', { name: 'Connect' })).toBeNull()
  await user.clear(search())
  await user.type(search(), 'sftp://backup:pw@192.0.2.10/srv/backup/photos')
  // The engine gets the address once, and not each letter of the password.
  expect(address).not.toHaveBeenCalled()
  await user.click(button('Connect'))
  await waitFor(() => expect(place()).toBe(`/files?right=${server}:photos`))
  expect(address.mock.calls.map(([body]) => body)).toEqual([{ address: 'sftp://backup:pw@192.0.2.10/srv/backup/photos' }])
  expect(search().value).toBe('')
  act(() => navigate('connections', {}))
  await enter('/home/user/Pictures')
  await waitFor(() => expect(place()).toBe('/files?left=local:home/user/Pictures'))
})

test('an unknown server fills in the form, without the password, and keeps the folder', async () => {
  const address = await show()
  await enter('sftp://anna:hunter2@nas.example:2222/srv/photos')
  await waitFor(() => expect(field('Name (required)').value).toBe('nas.example'))
  expect(place()).toBe('/connections?add=sftp')
  expect([field('Server (required)').value, field('User name').value, field('Port').value, field('Folder').value]).toEqual(['nas.example', 'anna', '2222', '/'])
  expect(screen.getByLabelText<HTMLInputElement>('Password').value).toBe('')
  expect(screen.getByText(/The password in the address was not taken over\. Enter it below\.$/)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain('hunter2')
  expect(fake.connections).toHaveLength(17)

  await user.type(screen.getByLabelText('Password'), 'pw')
  await user.type(field('Folder that is shown first'), '/../x')
  await user.click(button('Save and check'))
  await waitFor(() => expect(document.activeElement).toBe(field('Folder that is shown first')))
  await user.clear(field('Folder that is shown first'))
  await user.type(field('Folder that is shown first'), 'srv/photos')
  await user.click(button('Save and check'))
  await screen.findByRole('dialog') // about the key of the server
  expect(fake.connections.at(-1)).toMatchObject({ label: 'nas.example', root: '/', start: 'srv/photos', options: { port: { value: '2222' }, pass: { set: true } } })
  expect(address).toHaveBeenCalledTimes(1)

  // The next form is empty again.
  await user.click(button('Do not connect', screen.getByRole('dialog')))
  await user.click(button('Add connection'))
  await user.click(await screen.findByRole('button', { name: /^SFTP/ }))
  await waitFor(() => expect(field('Name (required)').value).toBe(''))
  expect(field('Server (required)').value).toBe('')
})

test('a form that somebody begins later has nothing of an address that was given up', async () => {
  await show()
  await enter('sftp://anna@old.example:2222/srv/photos')
  await waitFor(() => expect(field('Server (required)').value).toBe('old.example'))
  await user.click(button('Cancel'))
  act(() => navigate('files', {}))
  act(() => navigate('connections', { add: '' })) // as the menu of a pane does
  await user.click(await screen.findByRole('button', { name: /^SFTP/ }))
  await waitFor(() => expect(field('Server (required)').value).toBe(''))
  expect([field('Name (required)').value, field('User name').value, field('Port').value]).toEqual(['', '', ''])
  expect(screen.queryByText('Filled in from the address')).toBeNull()
})

test('a server with a port leads back to the connection that has its name', async () => {
  await show()
  await enter('nas.example:2222')
  await waitFor(() => expect(field('Name (required)').value).toBe('nas.example'))
  await user.type(screen.getByLabelText('Password'), 'pw')
  await user.type(field('User name'), 'anna')
  await user.click(button('Save and check'))
  await user.click(button('Do not connect', await screen.findByRole('dialog')))
  await enter('nas.example:2222')
  await waitFor(() => expect(place()).toBe(`/files?right=${fake.connections.at(-1)?.id}:`))
})

test('the form speaks of a secret as its own field does', async () => {
  const address = await show()
  const found: Address = { matches: [], other_root: [], types: ['s3'], label: 'x', root: '', start: '', options: { provider: 'Other' }, left_out: ['access_key_id', 'password'], notes: [] }
  address.mockResolvedValueOnce(found)
  await enter('s3://KEY:hunter2@nas.example:9000/bucket')
  expect(await screen.findByText(/The key id in the address was not taken over\. Enter it below\. The secret access key in the address was not taken over\. Enter it below\.$/)).toBeTruthy()
  expect(screen.getByLabelText('Secret access key')).toBeTruthy()
})

test('the form sends what the address says, and no other way to encrypt', () => {
  const said: [string, Record<string, string>][] = [
    ['sftp', { host: 'nas.example', port: '2222', user: 'anna' }],
    ['ftp', { host: 'nas.example', port: '990', tls: 'true' }],
    ['ftp', { host: 'nas.example', explicit_tls: 'true' }],
    ['webdav', { url: 'https://nas.example/dav', user: 'anna' }],
    ['smb', { host: 'nas.example', user: 'anna', domain: 'CORP' }],
    ['s3', { provider: 'AWS' }],
    ['s3', { provider: 'Other', endpoint: 'https://nas.example:9000' }],
  ]
  for (const [type, options] of said) {
    const form = forms.find((each) => each.type === type)
    if (!form) throw new Error(`there is no form for ${type}`)
    const { draft } = draftFrom(form, { matches: [], other_root: [], types: [type], label: 'x', root: 'a', start: '', options, left_out: [], notes: [] })
    expect({ root: draft.root, options: optionsOf(form, draft.values) }).toEqual({ root: 'a', options })
  }
})

test('an https:// address can be WebDAV or a web page, and both forms have it', async () => {
  const address = await show()
  await enter('https://files.example.com/pub')
  await screen.findByRole('heading', { name: 'New connection: WebDAV' })
  await user.click(await screen.findByRole('button', { name: /^Use HTTP/ }))
  await waitFor(() => expect(place()).toBe('/connections?add=http'))
  await waitFor(() => expect(field('Name (required)').value).toBe('files.example.com'))
  expect(button('Use WebDAV')).toBeTruthy()

  // The notes of the engine, which can have a name from a stranger in them.
  act(() => navigate('connections', {}))
  expect(search().value).toBe('') // a password can be in it
  const note = { code: 'other_letters', field: 'host', message: 'the name “nаs\u202e” is xn--ns-6kc' }
  address.mockResolvedValueOnce({ matches: [], other_root: [], types: ['sftp'], label: 'x', root: '', start: '', options: {}, left_out: [], notes: [note] } satisfies Address)
  await enter('nаs.example')
  expect(await screen.findByText(/The name “nаs\\u202e” is xn--ns-6kc\.$/)).toBeTruthy()
})

test('if several connections have the place, the user chooses', async () => {
  const like = fake.connections.find(({ id }) => id === server)
  await show()
  // Another window adds it, and nobody has told this one.
  if (like) fake.connections.push({ ...like, id: 'c_second', label: 'Second', options: { ...like.options, jump: { value: 'c_j5v8w2n4t6yk' } } })
  await enter('192.0.2.10:22')
  // Both begin at a folder, and nobody knows whether that is the home folder.
  const none = await screen.findByRole('dialog', { name: 'No connection shows this folder yet' })
  await user.click(button('Open Backup server', none))
  expect(place()).toBe(`/files?right=${server}:`)
  act(() => navigate('connections', {}))
  await enter('sftp://192.0.2.10/srv/backup/daily')
  const dialog = await screen.findByRole('dialog', { name: 'Which connection is meant?' })
  // The same name can be another server from there.
  expect(await within(dialog).findByText(/\/srv\/backup\/daily · through Office gateway$/)).toBeTruthy()
  expect(within(dialog).queryByRole('button', { name: /^Add another/ })).toBeNull()
  await user.click(button('Cancel', dialog))
  expect(search().value).toBe('sftp://192.0.2.10/srv/backup/daily')
  await user.click(button('Connect'))
  await user.click(button('New connection…', await screen.findByRole('dialog')))
  await waitFor(() => expect(field('Folder that is shown first').value).toBe('srv/backup/daily'))
  act(() => navigate('connections', {}))
  await enter('sftp://192.0.2.10/srv/backup/daily')
  await user.click(button('Open Second', await screen.findByRole('dialog')))
  expect(place()).toBe('/files?right=c_second:daily')
})

test('the question shows in what the connections differ', async () => {
  const like = fake.connections.find(({ id }) => id === server)
  if (!like) throw new Error('the server is not there')
  const add = (id: string, type: string, root: string, options: Record<string, string>) =>
    fake.connections.push({ ...like, id, type, label: id, root, start: '', options: Object.fromEntries(Object.entries(options).map(([name, value]) => [name, { value }])) })
  add('c_photos', 'smb', 'photos', { host: 'nas.example', user: 'anna' })
  add('c_music', 'smb', 'music', { host: 'nas.example', user: 'anna' })
  add('c_anna', 'webdav', '', { url: 'https://cloud.example/dav', user: 'anna' })
  add('c_ben', 'webdav', '', { url: 'https://cloud.example/dav', user: 'ben' })
  act(() => store.refresh())
  const address = await show()
  await screen.findByRole('listitem', { name: 'c_ben' })
  const none: Address = { matches: [], other_root: [], types: [], label: '', root: '', start: '', options: {}, left_out: [], notes: [] }
  address.mockResolvedValueOnce({ ...none, other_root: ['c_photos', 'c_music'] })
  await enter('smb://nas.example/films')
  let dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByText('anna@nas.example · photos')).toBeTruthy()
  expect(within(dialog).getByText('anna@nas.example · music')).toBeTruthy()
  expect(within(dialog).getByText(/or add a second one that starts at the top: it has/)).toBeTruthy()
  await user.click(button('Cancel', dialog))
  address.mockResolvedValueOnce({ ...none, other_root: ['c_photos'], types: ['s3'], root: 'films' })
  await enter('s3://films')
  dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByText(/or add a second one for this bucket: it has/)).toBeTruthy()
  await user.click(button('Cancel', dialog))
  address.mockResolvedValueOnce({ ...none, matches: [{ connection: 'c_anna', path: 'x' }, { connection: 'c_ben', path: 'x' }, { connection: 'c_photos', path: '2026' }] })
  await enter('https://cloud.example/dav/x')
  dialog = await screen.findByRole('dialog')
  for (const text of ['https://cloud.example/dav · anna · x', 'https://cloud.example/dav · ben · x', 'anna@nas.example · photos/2026']) {
    expect(within(dialog).getByText(text)).toBeTruthy()
  }
})

test('after a second connection was made, nobody can type before its place is known', async () => {
  const address = await show()
  await enter('sftp://192.0.2.10/etc/ssh')
  await user.click(button('Add another one like Backup server', await screen.findByRole('dialog')))
  let answer: (found: Address) => void = () => {}
  address.mockImplementationOnce(() => new Promise((resolve) => (answer = resolve)))
  await user.click(button('Duplicate', await screen.findByRole('dialog', { name: 'Duplicate “Backup server”' })))
  await waitFor(() => expect(address).toHaveBeenCalledTimes(2))
  expect(address.mock.lastCall?.[1]).toBeInstanceOf(AbortSignal) // so that the dialog closes also without an answer
  expect(screen.getByRole('dialog', { name: 'Duplicate “Backup server”' })).toBeTruthy()
  const made = fake.connections.at(-1)?.id ?? ''
  await act(async () => answer({ matches: [{ connection: made, path: 'etc/ssh' }], other_root: [], types: [], label: '', root: '', start: '', options: {}, left_out: [], notes: [] }))
  expect(place()).toContain(`right=${made}:etc/ssh`)
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('for another folder of a known server, a second connection has the same sign-in and opens there', async () => {
  for (const each of fake.connections) if (each.id === server) each.download_to = '/home/user/Downloads'
  act(() => store.refresh())
  await show()
  const copy = vi.spyOn(store.client, 'copyConnection')
  await enter('sftp://192.0.2.10/etc/ssh')
  await user.click(button('Add another one like Backup server', await screen.findByRole('dialog')))
  const dialog = await screen.findByRole('dialog', { name: 'Duplicate “Backup server”' })
  expect(within(dialog).getByRole<HTMLInputElement>('textbox', { name: 'Folder' }).value).toBe('/')
  await user.click(button('Duplicate', dialog))
  await waitFor(() => expect(copy.mock.calls).toEqual([[server, { label: 'Backup server 2', root: '/' }]]))
  const made = fake.connections.at(-1)
  await waitFor(() => expect(place()).toBe(`/files?left=local:home/user/Downloads&side=right&right=${made?.id}:etc/ssh`))
  expect(made?.options['pass']).toEqual({ set: true })

  // Without an answer, the new one is still in the list.
  act(() => navigate('connections', {}))
  const address = vi.spyOn(store.client, 'address')
  await enter('sftp://backup@192.0.2.10')
  await user.click(button('Add another one like Backup server', await screen.findByRole('dialog')))
  address.mockRejectedValueOnce(new Error('lost'))
  await user.click(button('Duplicate', await screen.findByRole('dialog', { name: 'Duplicate “Backup server”' })))
  const third = await screen.findByRole('listitem', { name: 'Backup server 3' })
  await waitFor(() => expect(document.activeElement).toBe(third))
  expect(fake.connections.at(-1)?.root).toBe('')
})

test('the second connection has the folder of its dialog, also if another program has changed the first one', async () => {
  const saved = fake.connections.find(({ id }) => id === server)
  if (!saved) throw new Error('there is no server')
  saved.root = '/'
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === server)?.root).toBe('/'))
  await show()
  // No event says that, so the list still has the old one.
  saved.root = '/srv/backup'
  await enter('sftp://192.0.2.10/etc/ssh')
  await user.click(button('Add another one like Backup server', await screen.findByRole('dialog')))
  const dialog = await screen.findByRole('dialog', { name: 'Duplicate “Backup server”' })
  expect(within(dialog).getByRole<HTMLInputElement>('textbox', { name: 'Folder' }).value).toBe('/')
  await user.click(button('Duplicate', dialog))
  await waitFor(() => expect(place()).toBe(`/files?right=${fake.connections.at(-1)?.id}:etc/ssh`))
  expect(fake.connections.at(-1)?.root).toBe('/')
})

test('a second connection that is made late takes nobody away', async () => {
  const address = await show()
  await enter('sftp://192.0.2.10/etc/ssh')
  await user.click(button('Add another one like Backup server', await screen.findByRole('dialog')))
  const go = hold(store.client, 'copyConnection')
  await user.click(button('Duplicate', await screen.findByRole('dialog', { name: 'Duplicate “Backup server”' })))
  act(() => navigate('transfers', {}))
  await go()
  await waitFor(() => expect(address).toHaveBeenCalledTimes(2))
  // The dialog ends when all is done.
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(place()).toBe('/transfers')
  await screen.findByRole('listitem', { name: 'Backup server 2' })
})

test('a group that somebody chooses while an address is read stays', async () => {
  await show()
  const go = hold(store.client, 'address')
  await enter('sftp://backup@192.0.2.10/srv/backup/photos')
  const group = screen.getByRole<HTMLSelectElement>('combobox', { name: 'Group' })
  await user.selectOptions(group, 'Home')
  await go()
  await waitFor(() => expect(place()).toBe(`/files?right=${server}:photos`))
  expect([group.value, search().value]).toEqual(['Home', ''])
})

test('an address that cannot be read stays, and another letter takes the error away', async () => {
  await show()
  await enter('gopher://nas.example')
  const error = await screen.findByRole('alert')
  expect(error.textContent).toContain('filebridge cannot use this address')
  expect(search().getAttribute('aria-invalid')).toBe('true')
  expect(search().value).toBe('gopher://nas.example')
  await user.type(search(), 'x')
  expect(screen.queryByRole('alert')).toBeNull()
  await user.keyboard('{Enter}')
  await screen.findByRole('alert')
  await user.click(button('Show all connections'))
  expect(screen.queryByRole('alert')).toBeNull()
})

test('an answer that comes too late takes nobody away', async () => {
  const address = await show()
  const answers: ((found: Address) => void)[] = []
  address.mockImplementation(() => new Promise((resolve) => answers.push(resolve)))
  const found: Address = { matches: [{ connection: server, path: 'photos' }], other_root: [], types: [], label: '', root: '', start: '', options: {}, left_out: [], notes: [] }
  const answer = (n: number) => act(async () => answers[n]?.(found))
  await enter('sftp://192.0.2.10/srv')
  await user.keyboard('{Enter}') // once more does nothing
  expect(answers).toHaveLength(1)
  await user.type(search(), '/other')
  await answer(0)
  expect(place()).toBe('/connections')
  expect(search().value).toBe('sftp://192.0.2.10/srv/other')
  await user.keyboard('{Enter}')
  act(() => navigate('transfers', {}))
  await answer(1)
  expect(place()).toBe('/transfers')
  act(() => navigate('connections', {}))
  expect(button('Connect').getAttribute('aria-busy')).toBeNull()
})

test('a link that is dropped opens at once, and files and links of the page itself do nothing', async () => {
  const address = await show()
  /** Drags something above the page and drops it there. True if the page has kept the browser from following it. */
  const drop = (types: string[], link: string) => {
    const dataTransfer = { types, dropEffect: 'copy', getData: (type: string) => (type === 'text/uri-list' ? link : '') }
    const events = (['dragOver', 'drop'] as const).map((name) => {
      const event = createEvent[name](document.body)
      Object.defineProperty(event, 'dataTransfer', { value: dataTransfer })
      fireEvent(document.body, event)
      return event.defaultPrevented
    })
    return { taken: events.every(Boolean), effect: dataTransfer.dropEffect }
  }
  expect(drop(['text/uri-list'], `${window.location.origin}/transfers`)).toEqual({ taken: true, effect: 'copy' })
  expect(drop(['Files'], '').effect).toBe('none')
  await user.click(button('More for Backup server'))
  await user.click(screen.getByRole('menuitem', { name: 'Duplicate…' }))
  expect(drop(['text/uri-list'], 'sftp://192.0.2.10/srv/backup').effect).toBe('none')
  expect(address).not.toHaveBeenCalled()
  await user.click(button('Cancel'))
  expect(drop(['text/uri-list', 'text/plain'], '# from a mail\r\nsftp://192.0.2.10/srv/backup/photos\r\n').taken).toBe(true)
  await waitFor(() => expect(place()).toBe(`/files?right=${server}:photos`))
  expect(address).toHaveBeenCalledTimes(1)
})

test('without a server, the field is there for the first address', async () => {
  fake.connections.splice(1)
  act(() => store.refresh())
  await show()
  await screen.findByRole('heading', { name: 'No servers yet' })
  expect(screen.queryByRole('combobox', { name: 'Sort by' })).toBeNull()
  await enter('anna@nas.example:photos')
  await waitFor(() => expect(field('Server (required)').value).toBe('nas.example'))
})

test('the address of a connection can be copied, and one that has none does not offer it', async () => {
  await show()
  await user.click(button('More for Backup server'))
  await user.click(screen.getByRole('menuitem', { name: 'Copy address' }))
  await screen.findByText('The address was copied. It has no password in it.')
  expect(await navigator.clipboard.readText()).toBe('sftp://backup@192.0.2.10/srv/backup')
  vi.spyOn(navigator.clipboard, 'writeText').mockRejectedValue(new Error('not allowed'))
  await user.click(button('More for Backup server'))
  await user.click(screen.getByRole('menuitem', { name: 'Copy address' }))
  await screen.findByText(/The address is sftp:\/\/backup@192\.0\.2\.10\/srv\/backup$/)
  // Over another server, the same name can be another one.
  await user.click(button('More for Database server'))
  expect(screen.queryByRole('menuitem', { name: 'Copy address' })).toBeNull()
})
