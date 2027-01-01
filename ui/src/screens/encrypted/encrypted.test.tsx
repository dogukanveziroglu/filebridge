import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import type { Connection, NewConnection, NewTransfer } from '../../engine/types'
import { FakeEngine } from '../../fake/engine'
import { sealed } from '../../fake/sealed'
import { type FakeFolder, file, find, folder } from '../../fake/tree'
import { memorySession } from '../../test/engine'
import { hasMoved } from '../files/moved'
import { sheetName } from './KeepPassword'

// Encrypted folders and other connections that are built on folders, from the menu of a folder to the list of connections.

const backup = 'c_k3v7m2q9ab4x'
const known = 'correct horse battery'

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
let sent: { route: string; body: unknown }[]

const requests = <T,>(route: string) => sent.filter((each) => each.route === route).map((each) => each.body as T)

beforeEach(async () => {
  fake = new FakeEngine()
  sent = []
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => {
      const body: unknown = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
      sent.push({ route: `${init.method} ${url}`, body })
      return fake.fetch(url, init)
    },
    retryFirst: 5,
    retryMost: 20,
  })
  await store.signIn(fake.ticket())
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

async function show(left = 'local:srv', right = `${backup}:`) {
  act(() => navigate('files', { left, right }, { replace: true }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await screen.findByRole('region', { name: 'Right pane' })
}
/** The folder of a connection as it is at the server. */
const at = (connection: string, path = ''): FakeFolder => {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  const found = tree && find(tree, path)
  if (found?.kind !== 'folder') throw new Error(`no folder ${path}`)
  return found
}
const some = () => folder({ 'letter.txt': file(100, 1), 'photo.jpg': file(70_000, 2), more: folder({ 'a.txt': file(5, 3) }) })
/** A folder on the server that somebody has encrypted with rclone, with a file beside it that is not encrypted. */
function put(name: string, options: Record<string, string> = {}, inside = some()) {
  const made = sealed(inside, { password: known, password2: '', options })
  if (made.kind === 'folder') made.children.set('.DS_Store', file(6_148, 1))
  at(backup).children.set(name, made)
}
/** Adds an encrypted folder without the screens. */
async function add(name: string, label = 'Vault', settings: Record<string, string> = {}) {
  const { recovery: _, ...made } = await store.createConnection({ label, type: 'crypt', root: '', options: { ...settings, password: known }, builds_on: [{ connection: backup, path: name }] })
  return made
}

const pane = (side: 'Left' | 'Right') => within(screen.getByRole('region', { name: `${side} pane` }))
const row = (side: 'Left' | 'Right', name: string) => pane(side).findByRole('row', { name: new RegExp(`^${name}`) })
const button = (name: string | RegExp, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })
const dialog = (name: string | RegExp) => screen.findByRole('dialog', { name })
const menu = async (target: HTMLElement, item?: string | RegExp) => {
  await user.pointer({ keys: '[MouseRight]', target })
  if (item !== undefined) await user.click(await screen.findByRole('menuitem', { name: item }))
}
const items = () => screen.getAllByRole('menuitem').map((each) => each.textContent)
const place = (side: 'left' | 'right') => new URLSearchParams(window.location.search).get(side)
/** Holds the next answer about a new connection back, although the engine has made it, until the test lets it through. */
const holdNext = () => {
  let release = () => {}
  const held = new Promise<void>((resolve) => (release = resolve))
  const create = store.client.createConnection.bind(store.client)
  const asked = vi.spyOn(store.client, 'createConnection').mockImplementationOnce(async (body) => {
    const made = await create(body)
    await held
    return made
  })
  const answer = () =>
    act(async () => {
      release()
      await new Promise((resolve) => setTimeout(resolve, 20))
    })
  return { asked, answer }
}
/** Whether a page that somebody closes or loads again goes without a question. */
const leaves = () => {
  const leave = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(leave)
  return !leave.defaultPrevented
}
const finish = async () => {
  await act(async () => {
    for (let n = 0; n < 40; n++) fake.transfers.step(10)
  })
}
/** Everything in which a browser or this page could keep something. */
const kinds = () => [
  ...[localStorage, sessionStorage].flatMap((storage) => Array.from({ length: storage.length }, (_, n) => storage.getItem(storage.key(n) ?? '') ?? '')),
  JSON.stringify(window.history.state),
  window.location.href,
  document.cookie,
  JSON.stringify(store.getState()),
]
const connectionRow = (name: string) => screen.findByRole('listitem', { name })

test('a new Cryptomator vault needs a matching passphrase and offers only the key files', async () => {
  await show()
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  const form = await dialog('New encrypted folder')
  await user.type(within(form).getByLabelText(/^Name \(/), 'Letters')
  await user.click(within(form).getByRole('radio', { name: /Cryptomator/ }))
  const first = within(form).getByLabelText('Passphrase')
  const again = within(form).getByLabelText('Repeat the passphrase')
  await user.type(first, 'too short')
  await user.type(again, 'wrong')
  await user.click(button('Create', form))
  within(form).getByText('It needs at least 12 characters.')
  within(form).getByText('The two are not the same.')
  expect(at(backup, 'photos').children.has('Letters')).toBe(false)
  await user.clear(first)
  await user.clear(again)
  await user.type(first, known)
  await user.type(again, known)
  await user.click(within(form).getByRole('checkbox', { name: 'Remember the passphrase' }))
  await user.click(button('Create', form))
  const kept = await dialog('Back up the vault keys')
  expect(requests('POST /v1/connections')).toEqual([{
    label: 'Letters', type: 'cryptomator', root: '', options: { password: known }, builds_on: [{ connection: backup, path: 'photos/Letters' }],
    remember: false, new_vault: true,
  }])
  expect(kept.textContent).not.toContain(known)
  expect(within(kept).queryByRole('button', { name: 'Save the recovery sheet' })).toBeNull()
  const save = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const made = vi.spyOn(URL, 'createObjectURL')
  const revoked = vi.spyOn(URL, 'revokeObjectURL')
  await user.click(button('Download key backup', kept))
  expect(save.mock.contexts[0]).toMatchObject({ download: 'Vault keys of Letters.zip' })
  const [zip] = made.mock.calls[0] ?? []
  expect(zip).toMatchObject({ type: 'application/zip' })
  expect(zip instanceof Blob && (await zip.text())).toMatch(/^PK/)
  await user.click(button('Done', kept))
  await pane('Right').findByText('This folder is empty')
  expect(revoked).toHaveBeenCalledWith(made.mock.results[0]?.value)
  expect(leaves()).toBe(true)
  expect(sent.some(({ route }) => route.endsWith('/recovery'))).toBe(false)
  for (const each of kinds()) {
    expect(each).not.toContain(known)
    expect(each).not.toContain('vault_backup')
  }
})

test('a new passphrase stays in the browser until the user confirms saving exactly this one', async () => {
  await show()
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  const form = await dialog('New encrypted folder')
  const name = within(form).getByLabelText(/^Name \(/)
  await user.type(name, 'Diary')
  await user.click(within(form).getByRole('radio', { name: 'Keep the names readable' }))
  await user.click(within(form).getByRole('radio', { name: /Cryptomator/ }))
  const generate = within(form).getByRole('checkbox', { name: 'Generate a passphrase' })
  const shown = () => within(form).getByRole('group', { name: 'Passphrase' }).textContent
  const confirm = () => within(form).getByRole('checkbox', { name: 'I have saved the passphrase' })
  await user.click(generate)
  const first = shown()
  await user.click(confirm())
  await user.click(generate)
  expect(within(form).getByLabelText('Passphrase')).toHaveProperty('value', '')
  await user.click(generate)
  const next = shown()
  expect(next).toMatch(/^([2-9A-Z]{5}-){4}[2-9A-Z]{5}$/)
  expect(next).not.toEqual(first)
  await user.click(button('Copy', form))
  expect(await navigator.clipboard.readText()).toBe(next)
  expect(confirm()).toHaveProperty('checked', false)
  expect(button('Create', form).disabled).toBe(true)
  await user.type(name, '{Enter}')
  expect(requests('POST /v1/connections')).toEqual([])
  expect(at(backup, 'photos').children.has('Diary')).toBe(false)
  const states: string[] = []
  const stop = store.subscribe(() => void states.push(JSON.stringify(store.getState())))
  await user.click(confirm())
  await user.click(button('Create', form))
  const kept = await dialog('Back up the vault keys')
  expect(requests('POST /v1/connections')).toEqual([{
    label: 'Diary', type: 'cryptomator', root: '', options: { password: next }, builds_on: [{ connection: backup, path: 'photos/Diary' }],
    remember: true, new_vault: true,
  }])
  await user.click(button('Done', kept))
  await pane('Right').findByText('This folder is empty')
  stop()
  expect(states.length).toBeGreaterThan(0)
  for (const each of [...kinds(), ...states, document.body.textContent]) {
    expect(each).not.toContain(next)
    expect(each).not.toContain('vault_backup')
  }
})

test.each([undefined, btoa('plain text')])('an unusable key backup (%s) never downloads or asks the web engine for another one', async (backupFile) => {
  const create = store.client.createConnection.bind(store.client)
  vi.spyOn(store.client, 'createConnection').mockImplementationOnce(async (body) => {
    const { recovery: _, ...made } = await create(body)
    return { ...made, ...(backupFile && { recovery: { vault_backup: backupFile, password: known, sheet: known } }) }
  })
  await show()
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  const form = await dialog('New encrypted folder')
  await user.type(within(form).getByLabelText(/^Name \(/), 'Papers')
  await user.click(within(form).getByRole('radio', { name: /Cryptomator/ }))
  await user.type(within(form).getByLabelText('Passphrase'), known)
  await user.type(within(form).getByLabelText('Repeat the passphrase'), known)
  await user.click(button('Create', form))
  const kept = await dialog('Back up the vault keys')
  const createURL = vi.spyOn(URL, 'createObjectURL')
  if (backupFile) await user.click(button('Download key backup', kept))
  expect(within(kept).getByRole('alert').textContent).toContain('unavailable')
  expect(createURL).not.toHaveBeenCalled()
  expect(kept.textContent).not.toContain(known)
  expect(kept.textContent).toContain('--backup keys.zip')
  await user.click(button('Done', kept))
  expect(sent.some(({ route }) => route.endsWith('/recovery'))).toBe(false)
})

test('a new encrypted folder: the password is shown once, must be kept, and is in no storage of the browser', async () => {
  await show()
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  const form = await dialog('New encrypted folder')
  expect(form.textContent).toContain('Where: Backup server › photos')
  expect(form.textContent).toContain('The server still sees how many files there are, how large they are, and when they change.')
  await user.click(button('Create', form))
  expect(within(form).getByText('Type a name.')).toBeTruthy()
  // The next answer about the connections would hide it if the store had kept the password for a moment.
  const states: string[] = []
  const stop = store.subscribe(() => void states.push(JSON.stringify(store.getState())))
  await user.type(within(form).getByLabelText(/^Name \(/), 'Vault{Enter}')

  const kept = await dialog('This is the only key to this folder')
  const password = within(kept).getByRole('group', { name: 'Password' })
  expect(document.activeElement).toBe(password)
  const secret = password.textContent
  expect(secret).toMatch(/^([2-9A-Z]{5}-){4}[2-9A-Z]{5}$/)
  expect(requests<NewConnection>('POST /v1/connections').at(-1)).toEqual({
    label: 'Vault', type: 'crypt', root: '', options: {}, builds_on: [{ connection: backup, path: 'photos/Vault' }], make_password: true,
  })
  // Nobody can close it by accident, and a page that is loaded again asks first.
  expect(button('Done', kept).disabled).toBe(true)
  await user.click(button('Close', kept))
  within(kept).getByText(/^Save the password first/)
  expect(leaves()).toBe(false)

  await user.click(button('Copy', kept))
  await within(kept).findByText(/^The password was copied\./)
  expect(await navigator.clipboard.readText()).toBe(secret)
  const save = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const made = vi.spyOn(URL, 'createObjectURL')
  await user.click(button('Save the recovery sheet', kept))
  expect(save.mock.contexts[0]).toMatchObject({ download: 'Recovery sheet of Vault.txt' })
  const [sheet] = made.mock.calls[0] ?? []
  expect(sheet instanceof Blob && (await sheet.text())).toContain(`Password: ${secret}`)

  for (const each of kinds()) expect(each).not.toContain(secret)
  stop()
  expect(states.some((each) => each.includes('"label":"Vault"'))).toBe(true)
  expect(states.filter((each) => each.includes(secret))).toEqual([])

  await user.click(within(kept).getByRole('checkbox', { name: 'I have saved it in a safe place' }))
  await user.click(button('Done', kept))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  // It opens, and nothing of the password is left on the page.
  const id = store.getState().connections.data?.find(({ label }) => label === 'Vault')?.id
  expect(place('right')).toBe(`${id}:`)
  await pane('Right').findByText('This folder is empty')
  expect(document.body.textContent).not.toContain(secret)
  expect(leaves()).toBe(true)
})

test('a page that waits for the only password asks before it goes, also while another screen hides it, and not after an error', async () => {
  await show()
  expect(leaves()).toBe(true)
  const { asked, answer } = holdNext()
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  await user.type(within(await dialog('New encrypted folder')).getByLabelText(/^Name \(/), 'Vault{Enter}')
  await waitFor(() => expect(asked).toHaveBeenCalledOnce())
  expect(leaves()).toBe(false)
  act(() => navigate('connections', {}))
  expect(leaves()).toBe(false)
  await answer()
  expect(leaves()).toBe(false)
  act(() => navigate('files', undefined))
  const kept = await dialog('This is the only key to this folder')
  await user.click(within(kept).getByRole('checkbox', { name: 'I have saved it in a safe place' }))
  await user.click(button('Done', kept))
  expect(leaves()).toBe(true)

  act(() => navigate('files', { left: 'local:srv', right: `${backup}:` }))
  asked.mockRejectedValueOnce(new EngineError({ code: 'exists', message: 'something is there', retryable: false }))
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  await user.type(within(await dialog('New encrypted folder')).getByLabelText(/^Name \(/), 'Other{Enter}')
  await screen.findByText('Something is there.')
  expect(leaves()).toBe(true)
})

test('a password that nobody has saved is asked for, also after the back button, and at the end of a session the page says how to see it', async () => {
  await show()
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  await user.type(within(await dialog('New encrypted folder')).getByLabelText(/^Name \(/), 'Vault{Enter}')
  const secret = within(await dialog('This is the only key to this folder')).getByRole('group', { name: 'Password' }).textContent
  act(() => navigate('connections', {})) // as the button does: another screen hides this one
  await connectionRow('Vault')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(leaves()).toBe(false)
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:` }))
  await dialog('This is the only key to this folder')

  act(() => fake.endSessions())
  const ended = (await screen.findByText('Your session has ended')).parentElement
  expect(ended?.textContent).toContain('filebridge connections recovery')
  // The page has it no more, and says itself that one can close it.
  expect(leaves()).toBe(true)
  expect(document.body.textContent).not.toContain(secret)
})

test('long names are only for servers that count characters, and an object store counts bytes', async () => {
  const bucket = fake.connections.find(({ type }) => type === 's3')?.id ?? ''
  await show()
  for (const [server, has] of [[backup, true], [bucket, false]] as const) {
    act(() => navigate('files', { left: 'local:srv', right: `${server}:` }))
    const [name = ''] = [...at(server).children].filter(([, { kind }]) => kind === 'folder').map(([each]) => each)
    await menu(await row('Right', name), 'New encrypted folder…')
    const form = await dialog('New encrypted folder')
    expect([server, within(form).queryByRole('checkbox', { name: 'Long names' }) !== null]).toEqual([server, has])
    expect(within(form).queryByRole('radio', { name: /Cryptomator/ }) !== null).toBe(has)
    await user.click(button('Cancel', form))
  }
})

test('an answer to a dialog that was given up takes no other one away, and does not move the pane', async () => {
  put('old')
  await show()
  const { asked, answer } = holdNext()
  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const open = await dialog('Open “old” as an encrypted folder')
  await user.type(await within(open).findByLabelText('Password'), `${known}{Enter}`)
  await within(open).findByText(/^It fits\./)
  await user.click(button('Open', open))
  await waitFor(() => expect(asked).toHaveBeenCalledOnce())
  await user.click(button('Cancel', open))
  // The user goes on in both panes.
  act(() => navigate('files', { left: 'local:srv/backup', right: `${backup}:` }))
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  await user.type(within(await dialog('New encrypted folder')).getByLabelText(/^Name \(/), 'Vault{Enter}')
  await dialog('This is the only key to this folder')
  await answer()
  const kept = await dialog('This is the only key to this folder')
  expect(place('right')).toBe(`${backup}:`)
  await user.click(within(kept).getByRole('checkbox', { name: 'I have saved it in a safe place' }))
  await user.click(button('Done', kept))
  // The connection is there all the same.
  await screen.findByText('“old” is in your connections now.')
  await user.click(button('Open it'))
  await row('Right', 'letter.txt')
  expect(place('left')).toBe('local:srv/backup')
})

test('if the only answer with the password is lost, the page says where it can still be shown', async () => {
  await show()
  const create = store.client.createConnection.bind(store.client)
  vi.spyOn(store.client, 'createConnection').mockImplementationOnce(async (body) => {
    const { recovery: _, ...made } = await create(body)
    return made
  })
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  const form = await dialog('New encrypted folder')
  await user.type(within(form).getByLabelText(/^Name \(/), 'Vault{Enter}')
  expect((await within(form).findByText(/^The encrypted folder may be there all the same/)).textContent).toContain('filebridge connections recovery ID')
  expect(screen.queryByRole('dialog', { name: 'This is the only key to this folder' })).toBeNull()
})

test('a look that another screen has ended can be asked for again', async () => {
  put('old')
  await show()
  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const open = await dialog('Open “old” as an encrypted folder')
  await user.type(await within(open).findByLabelText('Password'), known)
  fake.delay = 200
  await user.click(button('Look', open))
  act(() => navigate('trash', {}))
  act(() => navigate('files', undefined))
  fake.delay = 0
  await waitFor(() => expect(button('Look', open).getAttribute('aria-busy')).toBeNull())
  await user.click(button('Look', open))
  await within(open).findByText(/^It fits\./)
})

test('a password of one’s own is long enough and typed twice, and names can stay readable', async () => {
  await show()
  await row('Right', 'daily')
  await menu(pane('Right').getByRole('grid'), 'New encrypted folder…')
  const form = await dialog('New encrypted folder')
  await user.type(within(form).getByLabelText(/^Name \(/), 'private') // there is one already, and it cannot be read
  await user.click(within(form).getByRole('radio', { name: 'Keep the names readable' }))
  await user.click(within(form).getByRole('checkbox', { name: 'I choose the password myself' }))
  expect(within(form).queryByRole('checkbox', { name: 'Long names' })).toBeNull()
  await user.type(within(form).getByLabelText('Password'), 'too short')
  await user.type(within(form).getByLabelText('The same password again'), 'too shirt')
  await user.click(button('Create', form))
  // It is folded here, and nobody would see why nothing happens.
  expect(within(form).getByLabelText('Password').closest('details')?.open).toBe(true)
  within(form).getByText('It needs at least 12 characters.')
  within(form).getByText('The two are not the same.')
  expect(document.activeElement).toBe(within(form).getByLabelText('Password'))
  expect(requests('POST /v1/connections')).toHaveLength(0)
  await user.type(within(form).getByLabelText('Password'), ' no more')
  await user.clear(within(form).getByLabelText('The same password again'))
  await user.type(within(form).getByLabelText('The same password again'), 'too short no more')
  await user.click(button('Create', form))
  // What stands in the way is said, and everything that was typed is still there.
  await within(form).findByRole('alert')
  const name = within(form).getByLabelText(/^Name \(/)
  await user.clear(name)
  await user.type(name, 'new{Enter}')
  const kept = await dialog('This is the only key to this folder')
  expect(within(kept).getByRole('group', { name: 'Password' }).textContent).toBe('too short no more')
  expect(requests<NewConnection>('POST /v1/connections').at(-1)?.options).toEqual({ filename_encryption: 'off', password: 'too short no more' })
})

test('a folder of rclone is opened with its password, after its names were seen, and a wrong one changes nothing', async () => {
  put('old')
  await show()
  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const open = await dialog('Open “old” as an encrypted folder')
  await user.type(await within(open).findByLabelText('Password'), 'wrong{Enter}')
  await within(open).findByText('This is not its password, or a second password is missing. Nothing was changed.')
  await user.clear(within(open).getByLabelText('Password'))
  await user.type(within(open).getByLabelText('Password'), `${known}{Enter}`)
  await within(open).findByText(/^It fits\./)
  expect(within(open).getAllByRole('definition').map((each) => each.textContent)).toEqual(['letter.txt', 'photo.jpg', 'more'])
  within(open).getByText('1 entry here is not encrypted with this password, “.DS_Store”. It stays as it is and is shown in grey.')
  expect(requests('POST /v1/connections')).toHaveLength(0)
  // Another password has to be looked at first.
  await user.type(within(open).getByLabelText('Password'), 'x')
  expect(button('Look', open)).toBeTruthy()
  await user.type(within(open).getByLabelText('Password'), '{Backspace}{Enter}')
  await within(open).findByText(/^It fits\./)
  await user.click(button('Open', open))

  await row('Right', 'letter.txt')
  expect(requests<NewConnection>('POST /v1/connections')).toEqual([{ label: 'old', type: 'crypt', root: '', options: { password: known }, builds_on: [{ connection: backup, path: 'old' }] }])
  for (const each of kinds()) expect(each).not.toContain(known)
})

test('what a folder does not tell is asked, and nothing is added before that', async () => {
  put('old', { filename_encryption: 'off', suffix: '.jpg' }, folder({ a: file(1), b: file(2) }))
  await show()
  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const open = await dialog('Open “old” as an encrypted folder')
  await user.type(await within(open).findByLabelText('Password'), `${known}{Enter}`)
  await within(open).findByRole('heading', { name: 'Do these names end with “.jpg”?' })
  expect(button('Open', open).disabled).toBe(true)
  await user.click(within(open).getByRole('radio', { name: 'No, the encryption has added “.jpg”' }))
  await user.click(button('Open', open))
  await row('Right', 'a')
  expect(requests<NewConnection>('POST /v1/connections').at(-1)?.options).toEqual({ filename_encryption: 'off', suffix: '.jpg', password: known })
})

test('if only an unfinished copy has told that the password is right, both settings are asked, and one can answer both', async () => {
  put('old')
  await show()
  const found = { state: 'fits' as const, options: {}, names: [], entries: 1, foreign: 0, first: '', unsure: ['filename_encryption', 'directory_name_encryption', 'moon_phase'], ours: true }
  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const open = await dialog('Open “old” as an encrypted folder')
  await within(open).findByLabelText('Password')
  vi.spyOn(store.client, 'look').mockResolvedValue(found)
  await user.type(within(open).getByLabelText('Password'), `${known}{Enter}`)
  await within(open).findByRole('heading', { name: 'Are the names of folders encrypted too?' })
  await user.click(within(open).getByRole('radio', { name: 'No, everybody can read them there' }))
  expect(within(open).queryByRole('heading', { name: 'Are the names of folders encrypted too?' })).toBeNull()
  // One that this page does not know has a field.
  expect(button('Open', open).disabled).toBe(true)
  await user.type(within(open).getByLabelText('Moon phase'), 'full')
  const create = vi.spyOn(store.client, 'createConnection').mockRejectedValue(new EngineError({ code: 'option_invalid', message: 'there is no such option', retryable: false }))
  await user.click(button('Open', open))
  await within(open).findByText('There is no such option.')
  expect(create.mock.calls[0]?.[0].options).toEqual({ filename_encryption: 'off', moon_phase: 'full', password: known })
})

test('passwords that nothing could prove are typed twice, and the page says what a folder with plain files needs', async () => {
  at(backup).children.set('albums', folder({ 'album 1': some() }))
  // The fake engine reads everything. The real one gives up after some time.
  const nothing = { options: {}, names: [], entries: 30, foreign: 30, first: 'album 1', unsure: [], ours: false }
  const look = vi.spyOn(store.client, 'look').mockResolvedValue({ ...nothing, state: 'unknown' })
  const made = vi.spyOn(store, 'createConnection').mockRejectedValue(new EngineError({ code: 'exists', message: 'enough for this test', retryable: false }))
  await show()
  await menu(await row('Right', 'albums'), 'Open as encrypted folder…')
  const open = await dialog(/as an encrypted folder$/)
  await user.type(await within(open).findByLabelText(/^Password/), 'secrit')
  await user.click(button('Look', open))
  await within(open).findByText(/^Nothing that filebridge could read there shows whether this password is right\. .* make a new encrypted folder, and move them there\./)
  const again = within(open).getByLabelText(/^The same password again/)
  await user.type(again, 'secret')
  expect(button('Open', open).disabled).toBe(true)
  await user.type(again, '{Enter}')
  expect(made).not.toHaveBeenCalled()
  await user.clear(again)
  await user.type(again, 'secrit')
  await user.type(within(open).getByLabelText(/^Second password/), 'one more')
  await user.click(button('Look', open))
  const second = await within(open).findByLabelText(/^The same second password again/)
  await user.type(second, 'one mor')
  expect(button('Open', open).disabled).toBe(true)
  await user.type(second, 'e')
  await user.click(button('Open', open))
  expect(made).toHaveBeenCalledOnce()

  // Somebody has chosen the folder above the encrypted one.
  look.mockResolvedValue({ ...nothing, state: 'fits', inside: 'album 1/Vault' })
  await user.type(within(open).getByLabelText(/^Password/), '!')
  await user.click(button('Look', open))
  await within(open).findByText(/The encrypted folder is “album 1\/Vault”\. Open that one\./)
  expect(within(open).queryByRole('button', { name: 'Open' })).toBeNull()
})

test('a folder that is empty or not encrypted leads to a new one', async () => {
  at(backup).children.set('empty', folder({}))
  await show()
  await menu(await row('Right', 'photos'), 'Open as encrypted folder…')
  const plain = await dialog('Open “photos” as an encrypted folder')
  await within(plain).findByText(/nothing there is encrypted\. A new encrypted folder has to be empty\. Make one beside it/)
  expect(within(plain).queryByLabelText('Password')).toBeNull()
  await user.click(button('New encrypted folder beside it…', plain))
  const beside = await dialog('New encrypted folder')
  expect(beside.textContent).toContain('Where: Backup server')
  await user.click(button('Cancel', beside))

  await menu(await row('Right', 'empty'), 'Open as encrypted folder…')
  await user.click(await within(await dialog('Open “empty” as an encrypted folder')).findByRole('button', { name: 'Encrypt this folder…' }))
  const itself = await dialog('New encrypted folder')
  expect(itself.textContent).toContain('Where: Backup server › empty, which is empty')
  await user.click(button('Create', itself))
  await dialog('This is the only key to this folder')
  expect(requests(`POST /v1/connections/${backup}/folders`)).toHaveLength(0)
  expect(requests<NewConnection>('POST /v1/connections').at(-1)).toMatchObject({ label: 'empty', builds_on: [{ connection: backup, path: 'empty' }] })
})

test('if the folder looks encrypted, opening it comes first, but never below a pointer that is there already', async () => {
  put('old')
  await show()
  const last = () => items().slice(-3)
  await menu(await row('Right', 'photos'))
  await waitFor(() => expect(requests('POST /v1/encryption/look')).toEqual([{ connection: backup, path: 'photos' }]))
  expect(last()).toEqual(['New encrypted folder…', 'Open as encrypted folder…', 'Add as a connection…'])
  await user.keyboard('{Escape}')
  await menu(await row('Right', 'old'))
  await waitFor(() => expect(last()).toEqual(['Open as encrypted folder…', 'New encrypted folder…', 'Add as a connection…']))
  await user.keyboard('{Escape}')

  let answer = () => {}
  const found = await store.client.look({ connection: backup, path: 'old' })
  const look = vi.spyOn(store.client, 'look').mockImplementation(async () => {
    await new Promise<void>((resolve) => (answer = resolve))
    return found
  })
  await menu(await row('Right', 'old'))
  act(() => screen.getByRole('menuitem', { name: 'New encrypted folder…' }).focus())
  await act(async () => {
    answer()
    await new Promise((resolve) => setTimeout(resolve, 20))
  })
  expect(last()).toEqual(['New encrypted folder…', 'Open as encrypted folder…', 'Add as a connection…'])
  // A hand that is on its way to one of them has seen where it is.
  for (const sign of ['pointermove', 'pointerdown', 'keydown']) {
    await user.keyboard('{Escape}')
    await menu(await row('Right', 'old'))
    fireEvent(screen.getByRole('menu'), new Event(sign, { bubbles: true }))
    await act(async () => {
      answer()
      await new Promise((resolve) => setTimeout(resolve, 20))
    })
    expect([sign, ...last()]).toEqual([sign, 'New encrypted folder…', 'Open as encrypted folder…', 'Add as a connection…'])
  }
  await user.keyboard('{Escape}')
  // It would read many folders of a bucket, only for the order.
  look.mockClear()
  act(() => navigate('files', { left: 'local:srv', right: 'c_w5t2hn6p3rzd:' }))
  await menu(await row('Right', 'masters'))
  expect(last()).toEqual(['New encrypted folder…', 'Open as encrypted folder…', 'Add as a connection…'])
  expect(look).not.toHaveBeenCalled()
  // A file has none of these.
  await user.keyboard('{Escape}')
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:links` }))
  await menu(await row('Right', 'dataset-12'))
  expect(items()).not.toContain('Add as a connection…')
})

test('grey entries cannot be chosen, dragged or opened, and never prove that the disk is there', async () => {
  at(backup).children.set('old', folder({}))
  const { id } = await add('old')
  at(backup, 'old').children.set('notes.txt', file(6, 1))
  at(backup, 'old').children.set('zebra', folder({}))
  await show('local:home/user/Documents', `${id}:`)
  const grey = await row('Right', 'notes.txt')
  expect(grey.textContent).toContain('notes.txt, not encrypted with the password of this folder')
  expect([grey.getAttribute('aria-disabled'), grey.getAttribute('draggable')]).toEqual(['true', 'false'])
  expect(grey.textContent).toContain('6 B')
  await user.click(grey)
  expect(grey.getAttribute('aria-selected')).toBe('false')
  await user.keyboard('{Control>}a{/Control}')
  expect(grey.getAttribute('aria-selected')).toBe('false')
  expect(pane('Right').getByRole('button', { name: 'Delete' })).toHaveProperty('disabled', true)
  await menu(grey)
  expect(screen.getByRole('menuitem', { name: /^Delete/ }).getAttribute('aria-disabled')).toBe('true')
  expect(items()).not.toContain('Open')
  await user.keyboard('{Escape}')
  fireEvent.doubleClick(await row('Right', 'zebra'))
  expect(place('right')).toBe(`${id}:`)

  // A move says what it has seen in the target. A name that the engine does not find would let it wait for ever.
  await user.click(await row('Left', 'empty.txt'))
  await user.click(pane('Left').getByRole('button', { name: /^Move to/ }))
  await waitFor(() => expect(requests<NewTransfer>('POST /v1/transfers')).toHaveLength(1))
  expect(requests<NewTransfer>('POST /v1/transfers')[0]).not.toHaveProperty('target_has')
  // Something new can have the same name, because it gets another one at the server.
  act(() => pane('Right').getByRole('grid').focus())
  await user.keyboard('{Shift>}{F7}{/Shift}')
  await user.type(within(await dialog(/^New file in/)).getByLabelText('Name'), 'notes.txt{Enter}')
  await waitFor(() => expect(pane('Right').getAllByRole('row', { name: /^notes\.txt/ })).toHaveLength(2))
})

test('nothing that is uploaded takes the place of a grey entry, so nobody is asked about it', async () => {
  put('old')
  at(backup, 'old').children.set('salaries.txt', file(100, 1))
  const { id } = await add('old')
  await show('local:srv', `${id}:`)
  await row('Right', 'salaries.txt')
  await menu(pane('Right').getByRole('grid'), 'Upload files…')
  const chooser = screen.getByRole('region', { name: 'Right pane' }).querySelector('input[type=file]') ?? document.body
  const before = at(backup, 'old').children.size
  fireEvent.change(chooser, { target: { files: [new File(['new'], 'salaries.txt', { lastModified: Date.UTC(2024, 4, 1) })] } })
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  expect(screen.queryByRole('dialog')).toBeNull()
  await finish()
  expect(at(backup, 'old').children.size).toBe(before + 1)
  expect(at(backup, 'old').children.get('salaries.txt')).toMatchObject({ size: 100 })
})

test('a folder whose name stays readable is not uploaded if a grey file has that name', async () => {
  put('old', { filename_encryption: 'off' })
  at(backup, 'old').children.set('report', file(100, 1))
  const { id } = await add('old', 'Vault', { filename_encryption: 'off' })
  await show('local:srv', `${id}:`)
  await row('Right', 'report')
  const upload = async (path: string) => {
    await menu(pane('Right').getByRole('grid'), 'Upload a folder…')
    const chooser = screen.getByRole('region', { name: 'Right pane' }).querySelector('input[type=file]') ?? document.body
    const inside = Object.defineProperty(new File(['new'], 'a.txt'), 'webkitRelativePath', { value: path })
    fireEvent.change(chooser, { target: { files: [inside] } })
  }
  await upload('report/a.txt')
  await screen.findByText(/^Nothing was copied\. “report” is a file there that is not encrypted/)
  expect(store.getState().transfers.data).toHaveLength(0)
  await upload('Reports/a.txt')
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
})

test('something of the same name can stand beside a grey entry, and only that one can be used', async () => {
  put('old')
  at(backup, 'old').children.set('letter.txt', file(9, 1))
  const { id } = await add('old')
  await show('local:srv', `${id}:`)
  await row('Right', 'photo.jpg')
  const both = pane('Right').getAllByRole('row', { name: /^letter\.txt/ })
  expect(both).toHaveLength(2)
  await user.click(both.find((each) => each.getAttribute('aria-disabled') === null) ?? document.body)
  await user.click(pane('Right').getByRole('button', { name: /^Copy to/ }))
  await finish()
  expect(find(at('local', 'srv'), 'letter.txt')).toMatchObject({ size: 100 })
})

test('a lock marks the folder at its server, and its menu and a line above the noise lead to it', async () => {
  put('old')
  const { id } = await add('old')
  await show()
  const locked = await row('Right', 'old')
  expect(locked.textContent).toContain('old, folder, encrypted, see “Vault”')
  await menu(locked)
  expect(items()[0]).toBe('Open “Vault”')
  expect(items().slice(-2)).toEqual(['Open as encrypted folder…', 'Add as a connection…'])
  await user.click(screen.getByRole('menuitem', { name: 'Open “Vault”' }))
  await row('Right', 'letter.txt')
  expect(place('right')).toBe(`${id}:`)

  act(() => navigate('files', { left: 'local:srv', right: `${backup}:old` }))
  const note = await pane('Right').findByText('This folder is encrypted. “Vault” shows what is in it, and encrypts what you copy there.')
  await user.click(button('Open “Vault”', note.parentElement ?? undefined))
  await row('Right', 'letter.txt')
})

test('a copy past the encryption asks first', async () => {
  put('old')
  const { id } = await add('old')
  await show('local:home/user/Documents', `${backup}:old`)
  await user.click(await row('Left', 'empty.txt'))
  const copy = () => user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  await copy()
  await user.click(button('Cancel', await dialog('This folder is encrypted')))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(store.getState().transfers.data).toHaveLength(0)
  expect(screen.queryByText(/Nothing was copied/)).toBeNull()

  await copy()
  await user.click(button('Copy without encryption', await dialog('This folder is encrypted')))
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  expect(requests<NewTransfer>('POST /v1/transfers').map(({ unencrypted }) => unencrypted)).toEqual([undefined, undefined, true])
  await finish()
  expect(at(backup, 'old').children.has('empty.txt')).toBe(true)

  await user.click(await row('Left', 'empty.txt'))
  await copy()
  await user.click(button('Open “Vault”', await dialog('This folder is encrypted')))
  await row('Right', 'letter.txt')
  expect(place('right')).toBe(`${id}:`)
  expect(store.getState().transfers.data).toHaveLength(1)
})

test('what is dropped on the row of an encrypted folder asks too, and the pane with that row opens it', async () => {
  put('old')
  const { id } = await add('old')
  await show('local:home/user/Documents', `${backup}:`)
  const held = new Map<string, string>()
  const carried = {
    setData: (type: string, text: string) => void held.set(type, text),
    setDragImage: () => {},
    get types() {
      return [...held.keys()]
    },
    effectAllowed: '',
    dropEffect: '',
  }
  const from = await row('Left', 'empty.txt')
  const to = await row('Right', 'old')
  fireEvent.dragStart(from, { dataTransfer: carried })
  fireEvent.dragOver(to, { dataTransfer: carried })
  fireEvent.drop(to, { dataTransfer: carried })
  await user.click(button('Open “Vault”', await dialog('This folder is encrypted')))
  await row('Right', 'letter.txt')
  expect([place('left'), place('right')]).toEqual(['local:home/user/Documents', `${id}:`])
  expect(store.getState().transfers.data).toHaveLength(0)
})

test('after a move into an encrypted folder, somebody has to know that the originals can still be read', async () => {
  put('old')
  const { id } = await add('old')
  at(backup, 'photos').children.set('note.txt', file(10, 1))
  await show(`${backup}:photos`, `${id}:`)
  await user.click(await row('Left', 'note.txt'))
  const move = pane('Left').getByRole('button', { name: /^Move to/ })
  // Both are on one server, but a new name encrypts nothing.
  expect(move.getAttribute('aria-description')).toBe('The originals go to the trash of "Backup server". They take up space there until you delete them for good.')
  await user.click(move)
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  await finish()
  await screen.findByText(/^The originals are in the trash and can still be read there\./)
  // Nobody says that of one that is perhaps at its old place.
  fake.trash.edit(() => ({ unclear: true }))
  act(() => store.refresh())
  await waitFor(() => expect(screen.queryByText(/can still be read there\./)).toBeNull())
  // The list of the server is new too, although nobody has written there through it.
  await row('Right', 'note.txt')
})

test('a wrong password leads to the place for another one, and what is typed there is tried first', async () => {
  put('old')
  const { id } = await add('old')
  Object.assign(fake.connections.find((each) => each.id === id)?.secret ?? {}, { password: 'typed wrong', isSettled: false })
  await show('local:srv', `${id}:`)
  await pane('Right').findByRole('heading', { name: 'The encrypted folder cannot be used with this password' })
  await user.click(pane('Right').getByRole('button', { name: 'Enter another password for “Vault”' }))
  const change = await dialog('Another password for “Vault”')
  await user.type(within(change).getByLabelText('Password'), 'wrong too{Enter}')
  await within(change).findByRole('heading', { name: 'The encrypted folder cannot be used with this password' })
  await user.clear(within(change).getByLabelText('Password'))
  await user.type(within(change).getByLabelText('Password'), `${known}{Enter}`)
  await within(await connectionRow('Vault')).findByText('Works')
  expect(requests<{ options: object }>(`PATCH /v1/connections/${id}`).at(-1)?.options).toEqual({ password: known })

  // One with which something was read stays, and the engine says why.
  await user.click(button('More for Vault'))
  await user.click(screen.getByRole('menuitem', { name: 'Enter another password…' }))
  const again = await dialog('Another password for “Vault”')
  await user.type(within(again).getByLabelText('Password'), 'one more{Enter}')
  await within(again).findByText(/^The password of “Vault” stays/)
})

test('a password is not tried at another place than the one that somebody has seen, but once more after the next click', async () => {
  put('old')
  const { id } = await add('old')
  Object.assign(fake.connections.find((each) => each.id === id)?.secret ?? {}, { password: 'typed wrong', isSettled: false })
  await show('local:srv', `${id}:`)
  await user.click(await pane('Right').findByRole('button', { name: 'Enter another password for “Vault”' }))
  const change = await dialog('Another password for “Vault”')
  // Another program leads the server below somewhere else. This page knows that by then, or it does not.
  await act(() => store.client.changeConnection(backup, { options: { user: 'anna' }, same_files: true }))
  const tried = () => requests<{ where: string }>(`PATCH /v1/connections/${id}`).map(({ where }) => where)
  await user.type(within(change).getByLabelText('Password'), `${known}{Enter}`)
  await within(change).findByText(/leads to another server or user now/i)
  expect(tried()).toHaveLength(1)
  await user.click(button('Try and save', change))
  await within(await connectionRow('Vault')).findByText('Works')
  expect(new Set(tried()).size).toBe(2)
})

test('a transfer that waits for a password leads to the folder that needs it', async () => {
  put('old')
  const { id } = await add('old')
  await store.startTransfer({ operation: 'copy', sources: [{ connection: 'local', path: 'home/user/Documents/empty.txt' }], target: { connection: id, path: '' } })
  Object.assign(fake.connections.find((each) => each.id === id)?.secret ?? {}, { password: 'typed wrong', isSettled: false })
  await finish()
  const transfer = store.getState().transfers.data?.[0]
  expect(transfer).toMatchObject({ state: 'waiting', reason: { code: 'wrong_password' } })
  await show()
  act(() => navigate('transfers', { id: transfer?.id }))
  const link = await screen.findByRole('link', { name: 'Enter another password for “Vault”' })
  expect(link.getAttribute('href')).toBe(`/connections?password=${id}`)
  expect(screen.getByText(/^The reason says what to do\./)).toBeTruthy()
})

test('only the answer says whether a move between two connections copies, and what Ctrl+Z can do', async () => {
  const { id } = await store.createConnection({ label: 'Photos', type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'photos' }] })
  at(backup).children.set('note.txt', file(10, 1))
  await show(`${backup}:`, `${id}:`)
  const create = store.client.createTransfer.bind(store.client)
  // Both lead to one server, and that gives it another name.
  vi.spyOn(store.client, 'createTransfer').mockImplementationOnce(async (request) => ({ ...(await create(request)), originals: null }))
  await user.click(await row('Left', 'note.txt'))
  await user.click(pane('Left').getByRole('button', { name: /^Move to/ }))
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  await user.keyboard('{Control>}z{/Control}')
  await screen.findByText('This key does not take back a move on one server. Move it back yourself.')
})

test('a move within one object store is counted first, also through another connection to it', async () => {
  const website = 'c_h8d3k6v9n2qs'
  const { id } = await store.createConnection({ label: 'Assets', type: 'alias', root: '', options: {}, builds_on: [{ connection: website, path: 'assets' }] })
  await show(`${website}:`, `${id}:`)
  const size = vi.spyOn(store.client, 'size')
  await user.click(await row('Left', 'press kit.zip'))
  await user.click(pane('Left').getByRole('button', { name: /^Move to/ }))
  await waitFor(() => expect(size).toHaveBeenCalled())
  // To a server of its own, nothing has to be counted.
  size.mockClear()
  act(() => navigate('files', { left: `${website}:`, right: `${backup}:` }))
  await user.click(await row('Left', 'index.html'))
  await user.click(pane('Left').getByRole('button', { name: /^Move to/ }))
  await waitFor(() => expect(requests<NewTransfer>('POST /v1/transfers').some(({ target }) => target?.connection === backup)).toBe(true))
  expect(size).not.toHaveBeenCalled()
})

test('a folder is read again after a transfer through another connection that shows it, also if only the engine knows the names', async () => {
  const { id: photos } = await store.createConnection({ label: 'Photos', type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'photos' }] })
  at(backup).children.set('old', folder({}))
  const { id: vault } = await add('old')
  await show(`${backup}:photos`, `${backup}:old`)
  await row('Left', '2023 Garden')
  await pane('Right').findByText('This folder is empty')
  const source = { connection: 'local', path: 'home/user/Documents/empty.txt' }
  await act(async () => {
    for (const connection of [photos, vault]) await store.startTransfer({ operation: 'copy', sources: [source], target: { connection, path: '' } })
  })
  await finish()
  await row('Left', 'empty.txt')
  // It is an empty file with its head.
  expect((await row('Right', '[0-9a-v]{10}')).textContent).toContain('32 B')
})

test('what goes away through another connection to the same folder proves nothing for a copy, and its row says so', async () => {
  const { id: desk } = await store.createConnection({ label: 'Desk', type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'desk' }] })
  at(backup).children.set('desk', folder({ 'old.txt': file(5_000_000, 1) }))
  const begin = vi.spyOn(store.client, 'createTransfer')
  const copy = async (to: string) => {
    act(() => navigate('files', { left: 'local:home/user/Documents', right: to }))
    await waitFor(async () => expect((await row('Right', 'old.txt')).textContent).toContain('being moved'))
    const count = begin.mock.calls.length
    await user.click(await row('Left', 'empty.txt'))
    await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
    await waitFor(() => expect(begin.mock.calls.length).toBeGreaterThan(count))
    return begin.mock.lastCall?.[0]
  }
  await show('local:home/user/Documents', `${backup}:desk`)
  for (const [from, to] of [[`${desk}:`, `${backup}:desk`], [`${backup}:desk`, `${desk}:`]] as const) {
    const [connection = '', folderPath = ''] = from.split(':')
    const { id } = await act(() => store.startTransfer({ operation: 'move', sources: [{ connection, path: [folderPath, 'old.txt'].filter(Boolean).join('/') }], target: { connection: 'local', path: 'srv' } }))
    expect(await copy(to)).not.toHaveProperty('target_has')
    await act(() => store.cancelTransfer(id))
  }
})

test('if the connection below leads somewhere else, nothing that was selected through this one stays selected', async () => {
  const { id } = await store.createConnection({ label: 'Photos', type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'photos' }] })
  await show('local:srv', `${id}:`)
  const garden = await row('Right', '2023 Garden')
  await user.click(garden)
  expect(garden.getAttribute('aria-selected')).toBe('true')
  const read = vi.spyOn(store.client, 'files')
  await act(() => store.changeConnection(backup, { options: { user: 'anna' }, same_files: true }))
  await waitFor(() => expect(read).toHaveBeenCalledWith(id, '', null, expect.anything()))
  expect((await row('Right', '2023 Garden')).getAttribute('aria-selected')).toBe('false')

  // The mark of this one comes only when the whole list is read again, and is no news then.
  await user.click(await row('Right', '2023 Garden'))
  const { data: before } = store.getState().connections
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().connections.data).not.toBe(before))
  expect((await row('Right', '2023 Garden')).getAttribute('aria-selected')).toBe('true')
})

/** Another window leads a connection to another server. */
const lead = (name = 'anna') => act(() => store.changeConnection(backup, { options: { user: name }, same_files: true }))
const stays = 'this connection leads somewhere else since you have begun. Look at the folder again'
/** The next connection is refused, and the answer comes when the test lets it through. */
const refuseNext = (details: object = {}) => {
  let refuse = () => {}
  vi.spyOn(store.client, 'createConnection').mockImplementationOnce(
    () => new Promise((_, reject) => (refuse = () => reject(new EngineError({ code: 'option_invalid', message: 'the name is too long', retryable: false, details })))),
  )
  return () => act(async () => refuse())
}

test('nothing is made or opened at another server than the one that the user has seen', async () => {
  put('old')
  await show()
  const made = () => requests('POST /v1/connections')
  const folders = requests(`POST /v1/connections/${backup}/folders`).length
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  const form = await dialog('New encrypted folder')
  await user.type(within(form).getByLabelText(/^Name \(/), 'Vault')
  await lead()
  await user.click(button('Create', form))
  await within(form).findByText(new RegExp(stays, 'i'))
  expect(leaves()).toBe(true)
  await user.click(button('Cancel', form))

  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const open = await dialog('Open “old” as an encrypted folder')
  await user.type(await within(open).findByLabelText('Password'), `${known}{Enter}`)
  await within(open).findByText(/^It fits\./)
  await lead('berta')
  await user.click(button('Open', open))
  await within(open).findByText(new RegExp(stays, 'i'))
  await user.click(button('Cancel', open))

  await menu(await row('Right', 'photos'), 'Add as a connection…')
  const adding = await dialog('Add a folder as a connection')
  await lead()
  await user.click(button('Add', adding))
  await within(adding).findByText(new RegExp(stays, 'i'))
  expect(made()).toHaveLength(0)
  expect(requests(`POST /v1/connections/${backup}/folders`)).toHaveLength(folders)
})

test('a yes to a copy without encryption does not hold at another server', async () => {
  put('old')
  await add('old')
  await show('local:home/user/Documents', `${backup}:old`)
  await user.click(await row('Left', 'empty.txt'))
  await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  const question = await dialog('This folder is encrypted')
  await lead()
  await user.click(button('Copy without encryption', question))
  await screen.findByText(new RegExp(stays, 'i'))
  expect(requests<NewTransfer>('POST /v1/transfers').map(({ unencrypted }) => unencrypted)).toEqual([undefined])
})

test('an encrypted folder that is open at last does not bring anybody back from another screen', async () => {
  put('old')
  await show()
  const { asked, answer } = holdNext()
  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const open = await dialog('Open “old” as an encrypted folder')
  await user.type(await within(open).findByLabelText('Password'), `${known}{Enter}`)
  await within(open).findByText(/^It fits\./)
  await user.click(button('Open', open))
  await waitFor(() => expect(asked).toHaveBeenCalledOnce())
  act(() => navigate('trash', {}))
  await answer()
  await screen.findByText('“old” is in your connections now.')
  expect(window.location.pathname).toBe('/trash')
})

test('whoever has given up a dialog hears that the connection was not saved', async () => {
  put('old')
  await show()
  const refuseAdded = refuseNext({ field: 'label' })
  await menu(await row('Right', 'photos'), 'Add as a connection…')
  await user.click(button('Add', await dialog('Add a folder as a connection')))
  await user.click(button('Do not wait'))
  await refuseAdded()
  await screen.findByText(/^“photos” was not saved: A setting is not valid\. The name is too long\.$/)

  const refuseOpened = refuseNext()
  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const open = await dialog('Open “old” as an encrypted folder')
  await user.type(await within(open).findByLabelText('Password'), `${known}{Enter}`)
  await within(open).findByText(/^It fits\./)
  await user.click(button('Open', open))
  await user.click(button('Cancel', open))
  await refuseOpened()
  expect(await screen.findByText(/^“old” was not saved: /)).toBeTruthy()
})

test('a late refusal takes the focus from no other field, and whoever has left the page of a password hears of it', async () => {
  put('old')
  const { id } = await add('old')
  await show()
  const refuseAdded = refuseNext({ field: 'label' })
  await menu(await row('Right', 'photos'), 'Add as a connection…')
  const adding = await dialog('Add a folder as a connection')
  await user.click(button('Add', adding))
  button('Do not wait', adding).focus()
  await refuseAdded()
  await within(adding).findByText('The name is too long.')
  expect(document.activeElement).toBe(button('Cancel', adding))
  await user.click(button('Cancel', adding))

  act(() => navigate('connections', { password: id }))
  let refuse = () => {}
  vi.spyOn(store.client, 'changeConnection').mockImplementationOnce(
    () => new Promise((_, reject) => (refuse = () => reject(new EngineError({ code: 'wrong_password', message: 'it opens nothing', retryable: false })))),
  )
  await user.type(within(await dialog('Another password for “Vault”')).getByLabelText('Password'), 'wrong too{Enter}')
  act(() => navigate('connections', { add: '' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await act(async () => refuse())
  await screen.findByText(/^Not everything that is new for “Vault” was saved: /)
})

test('if a server on the way to the connection below is another one, the folder is another one too', () => {
  const [gate, server, vault] = [
    { id: 'gate', options: { host: { value: 'a' } }, builds_on: [], where: 'w_1' },
    { id: 'server', options: { jump: { value: 'gate' } }, builds_on: [], where: 'w_1' },
    { id: 'vault', options: {}, builds_on: [{ connection: 'server', path: 'v' }], where: 'w_1' },
  ] as unknown as [Connection, Connection, Connection]
  const before = [gate, server, vault]
  expect(hasMoved('vault', before, before)).toBe(false)
  expect(hasMoved('vault', before, [{ ...gate, options: { host: { value: 'b' } }, where: 'w_2' }, server, vault])).toBe(true)
  expect(hasMoved('gate', before, [gate, server, { ...vault, root: 'x' }])).toBe(false)
})

test('the list has them below their server, says what they are, and asks before the only key goes', async () => {
  put('old')
  await add('old')
  await store.createConnection({ label: 'A garden', type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'photos/2023 Garden' }] })
  act(() => navigate('connections', {}))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const vault = await connectionRow('Vault')
  const names = screen.getAllByRole('listitem').filter((each) => each.matches('li[tabindex]')).map((each) => each.getAttribute('aria-label'))
  const first = names.indexOf('Backup server')
  expect(names.slice(first, first + 3)).toEqual(['Backup server', 'A garden', 'Vault'])
  expect(vault.dataset['below']).toBe('true')
  expect(vault.textContent).toContain('encryptedold')
  expect(within(vault).queryByRole('button', { name: /sign-in/ })).toBeNull()
  within(await connectionRow('Backup server')).getByText('“Vault” and “A garden” need it.')
  await user.click(button('Check Vault'))
  await within(vault).findByText('Works')

  await user.click(button('More for Backup server'))
  await user.click(screen.getByRole('menuitem', { name: 'Delete…' }))
  const needed = await dialog('“Backup server” is still needed')
  expect(needed.textContent).toContain('“Vault” and “A garden” need it to find the files. Remove them first.')
  await user.click(within(needed).getAllByRole('button', { name: 'Close' })[0] ?? document.body)

  await user.click(button('More for Vault'))
  await user.click(screen.getByRole('menuitem', { name: 'Remove…' }))
  const question = await dialog('Remove “Vault”?')
  expect(question.textContent).toContain('The files stay on the server. Without the password nobody can read them. Do you have it?')
  expect(question.textContent).toContain(`the command line on this computer shows it: filebridge connections recovery ${vault.dataset['id'] ?? 'c_'}`)
  await user.click(button('Yes, remove it', question))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Vault' })).toBeNull())
  within(await connectionRow('Backup server')).getByText('“A garden” needs it.')
  expect(at(backup, 'old').children.size).toBeGreaterThan(0)
})

test('a check shows what a look has found', async () => {
  put('old')
  const { id } = await add('old')
  act(() => navigate('connections', {}))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const vault = await connectionRow('Vault')
  const found = { complete: true, warnings: [], trash: 'folder' as const, days: null, conditions: null }
  const check = vi.spyOn(store.client, 'check')
  check.mockResolvedValueOnce({ ...found, encryption: 'wrong_password' })
  await user.click(button('Check Vault'))
  await within(vault).findByText('Wrong password')
  button('Enter another password', vault)
  check.mockResolvedValueOnce({ ...found, encryption: 'unknown' })
  await user.click(button('Check Vault'))
  await within(vault).findByText('Password not tried yet')
  expect(within(vault).queryByRole('button', { name: 'Enter another password' })).toBeNull()
  check.mockResolvedValueOnce({ ...found, encryption: 'plain' })
  await user.click(button('Check Vault'))
  await within(vault).findByText('No encrypted files')
  within(vault).getByRole('heading', { name: 'There are files in its folder, but none is encrypted' })
  // A folder that is out of reach is named by the connection that has it.
  Object.assign(fake.connections.find((each) => each.id === backup) ?? {}, { fails: ['remote_auth_failed', 'the password is wrong'] })
  await user.click(button('Check Vault'))
  await within(vault).findByRole('heading', { name: '“Backup server” refused the sign-in' })
  button('Enter the password of “Backup server”', vault)
  expect(id).toBeTruthy()
})

test('one that somebody has set up in rclone to encrypt nothing says so, and has no lock', async () => {
  put('old')
  const { id } = await add('old')
  Object.assign(fake.connections.find((each) => each.id === id)?.options ?? {}, { no_data_encryption: { value: 'true' }, filename_encryption: { value: 'off' } })
  await store.changeConnection(id, { note: 'read again' })
  await show('local:srv', `${backup}:`)
  expect((await row('Right', 'old')).textContent).not.toContain('encrypted')
  // The engine refuses all the same what goes past it, because the connection perhaps cannot open that.
  vi.spyOn(store.client, 'createTransfer').mockRejectedValueOnce(new EngineError({ code: 'bad_request', message: 'past it', retryable: false, details: { connection: id } }))
  await user.click(await row('Left', 'backup'))
  await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  const past = await dialog('This folder belongs to “Vault”')
  expect(past.textContent).toContain('“Vault” encrypts nothing either')
  await user.click(button('Cancel', past))
  act(() => navigate('connections', {}))
  const vault = await connectionRow('Vault')
  expect(vault.textContent).toContain('not encryptedold')
  vi.spyOn(store.client, 'check').mockResolvedValueOnce({ complete: true, warnings: [], trash: 'folder', days: null, conditions: null, encryption: 'plain' })
  await user.click(button('Check Vault'))
  await within(vault).findByText('Not encrypted')
  within(vault).getByRole('heading', { name: 'Nothing is encrypted there' })
})

test('one that somebody has set up in rclone to encrypt only the names never says that it encrypts files', async () => {
  put('old')
  const { id } = await add('old')
  Object.assign(fake.connections.find((each) => each.id === id)?.options ?? {}, { no_data_encryption: { value: 'true' } })
  await store.changeConnection(id, { note: 'read again' })
  await show('local:srv', `${backup}:old`)
  const note = await pane('Right').findByRole('note')
  expect(note.textContent).toContain('Only the names in this folder are encrypted. “Vault” shows what is in it, and encrypts only the names of what you copy there.')
  vi.spyOn(store.client, 'createTransfer').mockRejectedValueOnce(new EngineError({ code: 'bad_request', message: 'past it', retryable: false, details: { connection: id } }))
  await user.click(await row('Left', 'backup'))
  await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  const past = await dialog('Only the names in this folder are encrypted')
  expect(past.textContent).toContain('“Vault” encrypts only the names, so everybody can read the files there too')
  await user.click(button('Cancel', past))
  act(() => navigate('connections', {}))
  expect((await connectionRow('Vault')).textContent).toContain('only the names are encryptedold')
  await user.click(button('More for Vault'))
  await user.click(screen.getByRole('menuitem', { name: 'Remove…' }))
  expect((await dialog('Remove “Vault”?')).textContent).toContain('What is in them is not encrypted')
})

test('with the keys alone, the first Enter opens a typed folder, and the second one takes it and adds nothing', async () => {
  act(() => navigate('connections', { add: 'alias' }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await user.type(await screen.findByLabelText(/^Name \(/), 'Photos of the server')
  await user.selectOptions(screen.getByLabelText(/^Connection/), 'Backup server')
  await user.click(button('Choose the folder…'))
  const choose = await dialog('A folder in “Backup server”')
  await user.type(within(choose).getByLabelText('Folder'), 'photos{Enter}')
  await within(choose).findByRole('button', { name: 'Take photos' })
  await user.type(within(choose).getByLabelText('Folder'), '{Enter}')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  screen.getByText('Folder: photos')
  expect(requests('POST /v1/connections')).toHaveLength(0)
  await user.click(button('Add connection'))
  await connectionRow('Photos of the server')
  expect(requests<NewConnection>('POST /v1/connections').at(-1)?.builds_on).toEqual([{ connection: backup, path: 'photos' }])
})

test('a folder that was chosen at another server is chosen again, and a late answer brings nobody back to the list', async () => {
  act(() => navigate('connections', { add: 'alias' }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await user.type(await screen.findByLabelText(/^Name \(/), 'Photos')
  await user.selectOptions(screen.getByLabelText(/^Connection/), 'Backup server')
  const choose = async () => {
    await user.click(button('Choose the folder…'))
    const box = await dialog('A folder in “Backup server”')
    await user.click(await within(box).findByRole('button', { name: 'photos' }))
    return box
  }
  await choose()
  await lead()
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await user.click(await within(await choose()).findByRole('button', { name: 'Take photos' }))
  await lead('berta')
  await user.click(button('Add connection'))
  await screen.findByText(/^This connection leads somewhere else since you have chosen it/)
  await user.click(button('Add connection'))
  screen.getByText('Choose a connection.')
  expect(requests('POST /v1/connections')).toHaveLength(0)

  await user.selectOptions(screen.getByLabelText(/^Connection/), 'Backup server')
  await user.click(await within(await choose()).findByRole('button', { name: 'Take photos' }))
  const { asked, answer } = holdNext()
  await user.click(button('Add connection'))
  await waitFor(() => expect(asked).toHaveBeenCalledOnce())
  act(() => navigate('connections', { add: '' }))
  await answer()
  expect(window.location.search).toBe('?add=')

  act(() => navigate('connections', { add: 'alias' }))
  await user.type(await screen.findByLabelText(/^Name \(/), 'Once more')
  await user.selectOptions(screen.getByLabelText(/^Connection/), 'Backup server')
  const refuse = refuseNext({ field: 'label' })
  await user.click(button('Add connection'))
  act(() => navigate('connections', { add: '' }))
  await refuse()
  await screen.findByText(/^“Once more” was not saved: /)
})

test('as long as the connections are not known, the form for a folder of one does not look as if there were none', async () => {
  await show()
  const before = store.getState()
  let state: typeof before = { ...before, connections: { data: null, error: null } }
  vi.spyOn(store, 'getState').mockImplementation(() => state)
  const refresh = vi.spyOn(store, 'refresh')
  const open = () => {
    cleanup()
    render(
      <EngineProvider store={store}>
        <App />
      </EngineProvider>,
    )
    return screen.findByLabelText(/^Name \(/)
  }
  act(() => navigate('connections', { add: 'alias' }))
  await open()
  screen.getByText('Reading the connections…')
  expect([screen.queryByLabelText(/^Connection/), button('Add connection').disabled]).toEqual([null, true])
  state = { ...before, connections: { data: null, error: new EngineError({ code: 'internal', message: 'no answer', retryable: true }) } }
  await open()
  screen.getByRole('heading', { name: 'The connections could not be read' })
  await user.click(button('Try again'))
  expect(refresh).toHaveBeenCalled()
  state = before
  await open()
  screen.getByRole('option', { name: 'Backup server' })
  expect(button('Add connection').disabled).toBe(false)
})

test('several folders side by side, each with a name, and a folder that is added from its menu', async () => {
  act(() => navigate('connections', { add: '' }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await user.click(await screen.findByRole('button', { name: /^Several folders side by side/ }))
  await user.type(await screen.findByLabelText(/^Name \(/), 'Everything')
  const part = (n: number) => within(screen.getByRole('group', { name: `Folder ${n}` }))
  await user.click(button('Add connection'))
  part(1).getByText('Choose a connection.')
  await user.selectOptions(part(1).getByLabelText(/^Connection/), 'Backup server')
  await user.click(part(1).getByRole('button', { name: 'Choose the folder…' }))
  const choose = await dialog('A folder in “Backup server”')
  await user.click(await within(choose).findByRole('button', { name: 'photos' }))
  await user.click(await within(choose).findByRole('button', { name: 'Take photos' }))
  expect(part(1).getByLabelText(/^Name of the folder/)).toHaveProperty('value', 'photos')
  await user.click(button('Add a folder'))
  await user.type(part(2).getByLabelText(/^Name of the folder/), 'Photos')
  await user.selectOptions(part(2).getByLabelText(/^Connection/), 'Team documents')
  await user.click(button('Add connection'))
  part(2).getByText('Another folder has this name already.')
  await user.type(part(2).getByLabelText(/^Name of the folder/), ' of the team')
  await user.click(button('Add connection'))
  const made = await connectionRow('Everything')
  expect(requests<NewConnection>('POST /v1/connections').at(-1)?.builds_on).toEqual([
    { connection: backup, path: 'photos', name: 'photos' },
    { connection: 'c_7yq4d2xj5mce', path: '', name: 'Photos of the team' },
  ])
  expect(made.textContent).toContain('Several folders side by sidephotos, Photos of the team')
  await user.click(button('Open Everything in Files'))
  await row('Right', 'Photos of the team')

  await menu(await row('Right', 'photos'), 'Add as a connection…')
  const adding = await dialog('Add a folder as a connection')
  expect(within(adding).getByLabelText(/^Name \(/)).toHaveProperty('value', 'photos')
  await user.click(button('Add', adding))
  await screen.findByText('“photos” is in your connections now.')
  await user.click(button('Open it'))
  await row('Right', '2023 Garden')
})

test('an encrypted folder and what filebridge only reads are not made in the list of connections', async () => {
  act(() => navigate('connections', { add: 'crypt' }))
  const { unmount } = render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await screen.findByText(/^An encrypted folder begins where it shall be/)
  await user.click(button('Go to Files'))
  await waitFor(() => expect(window.location.pathname).toBe('/files'))
  await user.click(screen.getByRole('link', { name: 'Connections' }))
  await screen.findByRole('button', { name: 'Add connection' }) // and not the same page once more
  unmount()
  act(() => navigate('connections', { add: 'union' }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await screen.findByText(/^filebridge can only read through such a connection/)
})

test('a page about such a connection offers nothing that cannot change', async () => {
  put('old')
  const { id } = await add('old')
  act(() => navigate('connections', { change: id }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await screen.findByText(/^It is built on Backup server › old, and that stays so\./)
  expect(screen.queryByRole('heading', { name: 'Server' })).toBeNull()
  expect(screen.queryByRole('textbox', { name: 'Folder' })).toBeNull()
  await user.type(screen.getByLabelText('Note'), 'Letters')
  await user.click(button('Save'))
  await within(await connectionRow('Vault')).findByText('Letters')
  await user.click(button('More for Vault'))
  await user.click(screen.getByRole('menuitem', { name: 'Duplicate…' }))
  const copy = await dialog('Duplicate “Vault”')
  expect(copy.textContent).toContain('The second connection shows the same folder, with the same password.')
  expect(within(copy).queryByRole('textbox', { name: 'Folder' })).toBeNull()
})

const work = 'c_d4s8n2k6v9xr' // a service whose sign-in has ended
const photos = 'c_g7h2p5w9q3xk' // a service that takes the client id of the connection no more
const website = 'c_h8d3k6v9n2qs' // an object store
const alias = (label: string, connection: string, path: string) =>
  store.createConnection({ label, type: 'alias', root: '', options: {}, builds_on: [{ connection, path }] })
const openList = () => {
  act(() => navigate('connections', {}))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
}

test('if a service below has ended the sign-in, the way to repair it is the page of that service', async () => {
  const offers = await alias('Offers', work, 'Offers')
  const oldies = await alias('Oldies', photos, '2019')
  await show(`${oldies.id}:`, `${offers.id}:`)
  await user.click(await pane('Right').findByRole('button', { name: 'Sign in again to “Work files”' }))
  expect(window.location.search).toBe(`?sign_in=${work}&from=files`)
  act(() => navigate('files', { left: `${oldies.id}:`, right: `${offers.id}:` }))
  await user.click(await pane('Left').findByRole('button', { name: 'Sign in again to “Old photos”' }))
  expect(window.location.search).toBe(`?sign_in=${photos}&client=new&from=files`)

  act(() => navigate('connections', {}))
  for (const [label, server, query] of [['Offers', 'Work files', `?sign_in=${work}`], ['Oldies', 'Old photos', `?sign_in=${photos}&client=new`]] as const) {
    await user.click(button(`Check ${label}`, await connectionRow(label)))
    await user.click(await within(await connectionRow(label)).findByRole('button', { name: `Sign in again to “${server}”` }))
    expect(window.location.search).toBe(query)
    act(() => navigate('connections', {}))
  }

  const { id } = await store.startTransfer({ operation: 'copy', sources: [{ connection: 'local', path: 'home/user/Documents/empty.txt' }], target: { connection: oldies.id, path: '' } })
  await finish()
  expect(store.getState().transfers.data?.[0]?.reason).toMatchObject({ code: 'remote_auth_failed', details: { connection: photos } })
  act(() => navigate('transfers', { id }))
  const link = await screen.findByRole('link', { name: 'Sign in again to “Old photos”' })
  expect(link.getAttribute('href')).toBe(`/connections?sign_in=${photos}&client=new`)

  const other = await store.startTransfer({ operation: 'copy', sources: [{ connection: 'local', path: 'home/user/Documents/empty.txt' }], target: { connection: offers.id, path: '' } })
  await finish()
  act(() => navigate('transfers', { id: other.id }))
  await screen.findByRole('link', { name: 'Sign in again to “Work files”' })
  await screen.findByText(/^Sign in again there\. Then the transfer goes on by itself/)
  expect(document.body.textContent).not.toContain('its password was changed')
})

test('after a new sign-in at a service, what has failed only because of it is checked again too', async () => {
  await alias('Offers', work, 'Offers')
  openList()
  await user.click(button('Check Offers', await connectionRow('Offers')))
  await user.click(await within(await connectionRow('Offers')).findByRole('button', { name: 'Sign in again to “Work files”' }))
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  act(() => fake.drafts.browser(true))
  await within(await connectionRow('Work files')).findByText('Works', {}, { timeout: 5_000 })
  await within(await connectionRow('Offers')).findByText('Works', {}, { timeout: 5_000 })
  expect((await connectionRow('Offers')).textContent).not.toContain('refused the sign-in')
})

test('a second connection to the same encrypted folder shows and encrypts it as well as the first one', async () => {
  put('old')
  const vault = await add('old')
  const { connection: second } = await store.copyConnection(vault.id, { label: 'Second' })
  await show('local:home/user/Documents', `${second.id}:`)
  await row('Right', 'letter.txt')
  expect(pane('Right').queryByRole('note')).toBeNull()
  await user.click(await row('Left', 'empty.txt'))
  await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  expect(screen.queryByRole('dialog')).toBeNull()
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:old` }))
  await pane('Right').findByRole('note')
})

test('a late question about an encrypted folder takes no pane back to where it was', async () => {
  put('old')
  const { id } = await add('old')
  const copy = async () => {
    let send = () => {}
    const create = store.client.createTransfer.bind(store.client)
    const asked = vi.spyOn(store.client, 'createTransfer').mockImplementationOnce(async (request) => {
      await new Promise<void>((resolve) => (send = resolve))
      return create(request)
    })
    await user.click(await row('Left', 'empty.txt'))
    await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
    await waitFor(() => expect(asked).toHaveBeenCalledOnce())
    return () => {
      asked.mockRestore()
      send()
    }
  }
  await show('local:home/user/Documents', `${backup}:old`)
  const first = await copy()
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:old` }))
  first()
  await user.click(button('Open “Vault”', await dialog('This folder is encrypted')))
  expect([place('left'), place('right')]).toEqual(['local:srv', `${id}:`])

  // If no pane shows the target any more, the one with the keys opens it.
  act(() => navigate('files', { left: 'local:home/user/Documents', right: `${backup}:old` }))
  const second = await copy()
  act(() => navigate('files', { left: 'local:home/user/Documents', right: `${backup}:photos` }))
  second()
  await user.click(button('Open “Vault”', await dialog('This folder is encrypted')))
  expect([place('left'), place('right')]).toEqual([`${id}:`, `${backup}:photos`])
})

test('the field for the password has the focus as soon as the look has ended', async () => {
  put('old')
  await show()
  await menu(await row('Right', 'old'), 'Open as encrypted folder…')
  const field = await within(await dialog('Open “old” as an encrypted folder')).findByLabelText('Password')
  expect(document.activeElement).toBe(field)
  act(() => navigate('transfers', {}))
  act(() => navigate('files'))
  expect(document.activeElement).toBe(field)
})

test('a move into an encrypted folder on the same object store copies through this computer, so no requests are counted', async () => {
  at(website).children.set('sealed', folder({}))
  at(website).children.set('many', folder(Object.fromEntries(Array.from({ length: 1_500 }, (_, n) => [`${n}.txt`, file(10, 1)]))))
  const vault = await store.createConnection({ label: 'Vault', type: 'crypt', root: '', options: { password: known }, builds_on: [{ connection: website, path: 'sealed' }] })
  await show(`${website}:`, `${vault.id}:`)
  const size = vi.spyOn(store.client, 'size')
  await user.click(await row('Left', 'many'))
  const move = pane('Left').getByRole('button', { name: /^Move to/ })
  expect(move.getAttribute('aria-description')).toMatch(/^The originals go to the trash of /)
  await user.click(move)
  await waitFor(() => expect(requests('POST /v1/transfers')).toHaveLength(1))
  expect(size).not.toHaveBeenCalled()
})

test('between two servers that stand side by side in one connection, a move says that the originals go to the trash', async () => {
  const { id } = await store.createConnection({
    label: 'Both',
    type: 'combine',
    root: '',
    options: {},
    builds_on: [{ connection: website, path: 'assets', name: 'web' }, { connection: backup, path: 'photos', name: 'photos' }],
  })
  at(website, 'assets').children.set('more', folder({}))
  await show(`${id}:web`, `${id}:photos`)
  const size = vi.spyOn(store.client, 'size')
  await user.click(await row('Left', 'more'))
  const move = () => pane('Left').getByRole('button', { name: /^Move to/ })
  expect(move().getAttribute('aria-description')).toMatch(/^The originals go to the trash of /)
  await user.click(move())
  await waitFor(() => expect(requests('POST /v1/transfers')).toHaveLength(1))
  expect(size).not.toHaveBeenCalled()
  act(() => navigate('files', { left: `${id}:web`, right: `${id}:web/more` }))
  await waitFor(() => expect(move().getAttribute('aria-description')).toBeNull())
})

test('a name that the connection cannot have makes no folder at the server', async () => {
  await show()
  await menu(await row('Right', 'photos'), 'New encrypted folder…')
  const form = await dialog('New encrypted folder')
  const before = [...at(backup, 'photos').children.keys()]
  const name = within(form).getByLabelText(/^Name \(/)
  for (const [text, why] of [['x'.repeat(101), /^It can have 100 characters/], ['a\tb', /^There is a character in it that nobody can see/], ['a\uFFFDb', /^There is a character in it that is damaged/], ['a\uD83Cb', /^There is a character in it that is damaged/]] as const) {
    fireEvent.change(name, { target: { value: text } })
    await user.click(button('Create', form))
    await within(form).findByText(why)
  }
  expect([...at(backup, 'photos').children.keys()]).toEqual(before)
  // The engine has the same rules.
  for (const label of ['x'.repeat(101), 'a\tb', 'a\uFFFDb']) {
    await expect(store.createConnection({ label, type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'photos' }] })).rejects.toMatchObject({ code: 'bad_request', details: { field: 'label' } })
  }
  // An emoji is one character, as for the engine.
  fireEvent.change(name, { target: { value: '🌱'.repeat(100) } })
  await user.click(button('Create', form))
  await dialog('This is the only key to this folder')
})

test('the name of the sheet is one that every system takes', () => {
  expect([sheetName('Vault'), sheetName('a/b: "c"?'), sheetName(' ..'), sheetName('')]).toEqual([
    'Recovery sheet of Vault.txt', 'Recovery sheet of a-b- -c--.txt', 'Recovery sheet of ...txt', 'Recovery sheet.txt',
  ])
})
