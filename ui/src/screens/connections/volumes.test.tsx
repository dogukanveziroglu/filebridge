import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { Activity } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import type { NewVolume, Volume } from '../../engine/types'
import { FakeEngine } from '../../fake/engine'
import { Failure, payload } from '../../fake/fail'
import { addVault } from '../../fake/scenario'
import { type FakeFolder, file, find, folder } from '../../fake/tree'
import { memorySession } from '../../test/engine'
import { ConnectionsScreen } from '.'

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
let sent: { route: string; body: unknown }[]
/** What happens to an answer on its way to the page. */
let onAnswer: (route: string, answer: Response) => Response

const requests = (route: string) => sent.filter((each) => each.route.startsWith(route)).map((each) => each.body)

beforeEach(async () => {
  fake = new FakeEngine()
  sent = []
  onAnswer = (_, answer) => answer
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const body: unknown = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
      sent.push({ route: `${init.method} ${url}`, body })
      return onAnswer(`${init.method} ${url}`, await fake.fetch(url, init))
    },
    retryFirst: 5,
    retryMost: 20,
  })
  act(() => navigate('connections', {}))
  await store.signIn(fake.ticket())
})
afterEach(() => store.stop())

/** The result shows the page or hides it, as the app does with a page that the user leaves. */
async function show() {
  const page = (mode: 'visible' | 'hidden') => (
    <EngineProvider store={store}>
      <Activity mode={mode}>
        <ConnectionsScreen />
      </Activity>
      <Toasts />
    </EngineProvider>
  )
  const { rerender } = render(page('visible'))
  await row('This computer')
  return (mode: 'visible' | 'hidden') => rerender(page(mode))
}

const row = (name: string) => screen.findByRole('listitem', { name })
const button = (name: string | RegExp, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })
/** Opens the question before a connection goes, from the menu of its row. */
const askToDelete = async (name: string) => {
  await user.click(button(`More for ${name}`))
  await user.click(screen.getByRole('menuitem', { name: 'Delete…' }))
}
const dialog = () => screen.findByRole('dialog')
const field = (name: string) => screen.getByRole<HTMLInputElement>('textbox', { name })
const connection = (label: string) => {
  const found = fake.connections.find((each) => each.label === label)
  if (!found) throw new Error(label)
  return found
}

/** A folder that is there when the page opens. */
async function mounted(label: string, more: Partial<NewVolume> = {}): Promise<Volume> {
  const { id } = fake.volumes.create({ connection: connection(label).id, read_only: true, ...more })
  return fake.volumes.mount(id)
}

/** Opens the dialog for a connection. */
async function use(label: string) {
  await user.click(button(`Use as a folder: ${label}`, await row(label)))
  return dialog()
}
const saves = 'Programs can save, rename and delete there'
const finish = async () => user.click(button('Use as a folder', await dialog()))
const line = (place: string) => screen.findByRole('listitem', { name: place })
const said = (text: string | RegExp) => screen.findByText(text)

async function fillIn(name: string, text: string) {
  await user.clear(field(name))
  await user.type(field(name), text)
}

test('a connection becomes a folder with one click more, and its row says where', async () => {
  await show()
  const box = await use('Backup server')
  expect(within(box).getByRole('heading', { name: 'Use “Backup server” as a folder' })).toBeDefined()
  expect(within(box).getByRole('heading', { name: 'Which part?' })).toBeDefined()
  expect(within(box).getByRole<HTMLInputElement>('radio', { name: 'Everything' }).checked).toBe(true)
  expect(field('Name').value).toBe('Backup server')
  expect(field('Place').value).toBe('/home/user/filebridge/Backup server')
  expect(screen.getByRole<HTMLInputElement>('checkbox', { name: 'Mount it whenever filebridge starts' }).checked).toBe(false)
  expect(box.textContent).toContain(
    'Programs can open these files as if they were on this computer, and only read them. Nothing of them stays on this computer.',
  )
  // Otherwise the next backup would fetch the whole server.
  expect(box.textContent).toContain('A backup or a search that goes through this folder downloads everything in it.')
  await finish()

  const there = await line('/home/user/filebridge/Backup server')
  await within(there).findByText('On')
  expect((await row('Backup server')).contains(there)).toBe(true)
  expect(screen.queryByRole('dialog')).toBeNull()
  await said('“Backup server” is in /home/user/filebridge/Backup server. Programs can only read there.')
  // The engine makes the folder above only for a place that it has chosen itself.
  expect(requests('POST /v1/volumes')[0]).toEqual({
    connection: connection('Backup server').id,
    path: '',
    name: 'Backup server',
    place: '',
    read_only: true,
    at_start: false,
  })
  // A server that has a question says so at once, and not to the first program that looks into the folder.
  await within(await row('Backup server')).findByText('Works')
})

test('programs can save in a folder if the user wants that, and it can be changed while the folder is not mounted', async () => {
  await show()
  const box = await use('Backup server')
  await user.click(screen.getByRole('checkbox', { name: saves }))
  expect(box.textContent).toContain('What they save is sent a moment after they have closed the file.')
  expect(box.textContent).not.toContain('without encryption')
  await finish()
  await said('“Backup server” is in /home/user/filebridge/Backup server. Programs can read and save there.')
  expect(requests('POST /v1/volumes')[0]).toMatchObject({ read_only: false })

  const there = await line('/home/user/filebridge/Backup server')
  const change = within(there).getByRole<HTMLInputElement>('switch', { name: saves })
  expect(change.checked).toBe(true)
  expect(change.disabled).toBe(true)
  within(there).getByText('Unmount it to change this.')
  await user.click(button('Unmount', there))
  await within(there).findByText('Off')
  await user.click(change)
  await waitFor(() => expect(change.checked).toBe(false))
  expect(requests('PATCH /v1/volumes')).toEqual([{ name: null, place: null, read_only: true, at_start: null }])
})

test('a vault can be mounted for writing only while the engine offers that', async () => {
  addVault(fake)
  const base = { connection: connection('Team documents').id, path: 'Private vault' }
  const vault = await store.createConnection({ label: 'Papers', type: 'cryptomator', root: '', options: { password: 'open sesame' }, builds_on: [base] })
  expect(vault.can).toContain('vault_write')
  const at = { connection: vault.id, path: '' }
  const volume = fake.volumes.create({ ...at, read_only: true })
  await store.lock(vault.id)
  await show()
  const existing = await line(volume.place)
  expect(within(existing).getByRole('switch', { name: saves })).toHaveProperty('disabled', true)
  expect(() => fake.volumes.change(volume.id, { read_only: false })).toThrow(/locked/)
  await act(() => store.unlock(vault.id, { password: 'open sesame', remember: true }))
  await waitFor(() => expect(within(existing).getByRole('switch', { name: saves })).toHaveProperty('disabled', false))
  expect(() => fake.volumes.create({ ...base, read_only: false })).toThrow(/past the vault/)
  await use('Papers')
  const choice = screen.getByRole('checkbox', { name: saves })
  expect(choice).toHaveProperty('disabled', false)
  await user.click(choice)
  expect((await dialog()).textContent).toContain('without encryption')
})

test('where filebridge cannot keep the old version of a file, programs can only read, and the dialog says why', async () => {
  await show()
  await use('Website bucket')
  await user.click(screen.getByRole('checkbox', { name: saves }))
  await finish()
  await said('Nothing can be written there')
  await said(/cannot put the old version into the trash/)
  expect(fake.volumes.list()).toEqual([])
  await user.click(screen.getByRole('checkbox', { name: saves }))
  expect(screen.queryByText('Nothing can be written there')).toBeNull()
  await finish()
  await line('/home/user/filebridge/Website bucket')
})

/** What the engine says of every encrypted folder. */
const sealed = { type: 'crypt', builds_on: [{ connection: 'c_x', path: 'vault' }] }

test('the dialog says that files of an encrypted folder wait here without encryption', async () => {
  Object.assign(connection('Backup server'), sealed)
  await show()
  const box = await use('Backup server')
  await user.click(screen.getByRole('checkbox', { name: saves }))
  expect(box.textContent).toContain('it waits on this computer, without encryption.')
})

test('it says so too for a folder that leads into an encrypted one', async () => {
  Object.assign(connection('Backup server'), sealed)
  Object.assign(connection('Team documents'), { type: 'alias', builds_on: [{ connection: connection('Backup server').id, path: '' }] })
  await show()
  const box = await use('Team documents')
  await user.click(screen.getByRole('checkbox', { name: saves }))
  expect(box.textContent).toContain('it waits on this computer, without encryption.')
})

test('it says so too for several folders side by side of which one is encrypted, and so does the switch', async () => {
  Object.assign(connection('Backup server'), sealed)
  const parts = [{ name: 'photos', connection: connection('This computer').id, path: '' }, { name: 'secret', connection: connection('Backup server').id, path: '' }]
  Object.assign(connection('Team documents'), { type: 'combine', builds_on: parts })
  const { place } = fake.volumes.create({ connection: connection('Team documents').id, read_only: true })
  await show()
  within(await line(place)).getByText('What they save waits on this computer without encryption until it is sent.')
  const box = await use('Team documents')
  await user.click(screen.getByRole('checkbox', { name: saves }))
  expect(box.textContent).toContain('it waits on this computer, without encryption.')
})

test('the switch of a folder says it too, before and after somebody uses it', async () => {
  Object.assign(connection('Backup server'), sealed)
  const { id, place } = fake.volumes.create({ connection: connection('Backup server').id, read_only: true })
  await mounted('Team documents')
  await show()
  const there = await line(place)
  const text = 'What they save waits on this computer without encryption until it is sent.'
  within(there).getByText(text)
  await user.click(within(there).getByRole('switch', { name: saves }))
  await waitFor(() => expect(fake.volumes.list().find((each) => each.id === id)?.read_only).toBe(false))
  await act(() => fake.volumes.mount(id))
  await within(there).findByText(`${text} Unmount it to change this.`)
  expect(screen.getAllByText(/without encryption/)).toHaveLength(1)
})

test('this computer and a server that only leads to others cannot become a folder', async () => {
  await show()
  expect(within(await row('This computer')).queryByRole('button', { name: /as a folder/ })).toBeNull()
  expect(within(await row('Office gateway')).queryByRole('button', { name: /as a folder/ })).toBeNull()
})

test('one folder is chosen step by step, and the name and the place follow it', async () => {
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await finish()
  expect(field('Folder').getAttribute('aria-invalid')).toBe('true')
  await said('Choose a folder, or “Everything”.')
  expect(document.activeElement).toBe(field('Folder'))

  const root = await screen.findByRole('group', { name: 'Folders in Backup server' })
  await user.click(await within(root).findByRole('button', { name: 'photos' }))
  const photos = await screen.findByRole('group', { name: 'Folders in photos' })
  expect(document.activeElement).toBe(photos) // the button that had the focus is gone
  expect(field('Folder').value).toBe('photos')
  expect(field('Folder').getAttribute('aria-invalid')).toBeNull()
  await user.click(await within(photos).findByRole('button', { name: '2023 Garden' }))
  expect(field('Name').value).toBe('2023 Garden')
  expect(field('Place').value).toBe('/home/user/filebridge/2023 Garden')
  await said('There are no folders in this one.')

  await user.click(button('Go to the folder above'))
  expect(field('Folder').value).toBe('photos')
  await fillIn('Name', 'Pictures')
  expect(field('Place').value).toBe('/home/user/filebridge/Pictures')
  await fillIn('Place', '/media/usb')
  await user.click(screen.getByRole('checkbox', { name: 'Mount it whenever filebridge starts' }))
  await finish()
  await line('/media/usb')
  expect(requests('POST /v1/volumes')[0]).toMatchObject({ path: 'photos', name: 'Pictures', place: '/media/usb', at_start: true })
})

test('the other choice brings back the names of the whole connection', async () => {
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await user.click(await screen.findByRole('button', { name: 'photos' }))
  expect(field('Name').value).toBe('photos')
  await user.click(screen.getByRole('radio', { name: 'Everything' }))
  expect(field('Name').value).toBe('Backup server')
  await finish()
  await line('/home/user/filebridge/Backup server')
  expect(requests('POST /v1/volumes')[0]).toMatchObject({ path: '' })
})

test('only the first click of a double click opens a folder', async () => {
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  const first = await screen.findByRole('button', { name: 'photos' })
  act(() => void first.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 2 })))
  expect(field('Folder').value).toBe('')
  act(() => void first.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 })))
  expect(field('Folder').value).toBe('photos')
})

test('the path of a folder can be typed, also of one in a folder that nobody may list', async () => {
  const { tree } = connection('Backup server')
  tree.children.set('home', folder({ ada: folder({ Documents: folder() }) }, { fails: ['remote_denied', 'the server refused access to the folder "home"'] }))
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await user.click(await screen.findByRole('button', { name: 'home' }))
  await said('Access was refused')
  // Enter opens what was typed, and does not send the form.
  await fillIn('Folder', 'home/ada{Enter}')
  await screen.findByRole('button', { name: 'Documents' })
  expect(requests('POST /v1/volumes')).toEqual([])
  expect(field('Name').value).toBe('ada')

  // With the whole path at the server too, as in the page Files.
  await fillIn('Folder', '/srv/backup/photos/')
  await user.tab()
  expect(field('Folder').value).toBe('photos')
  await fillIn('Folder', '/etc')
  await finish()
  await said('This connection only reaches what is in /srv/backup.')
  expect(requests('POST /v1/volumes')).toEqual([])
  await fillIn('Folder', 'home/ada')
  await finish()
  await line('/home/user/filebridge/ada')
  expect(requests('POST /v1/volumes')[0]).toMatchObject({ path: 'home/ada' })
})

test('a typed folder that is not there makes no folder here', async () => {
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await fillIn('Folder', 'fotos')
  await finish()
  await said('There is no such folder.')
  await fillIn('Folder', 'photos/2023 Garden/IMG_00001.jpg')
  await finish()
  await said('This is a file, not a folder.')
  expect(requests('POST /v1/volumes')).toEqual([])
})

test('a folder that has come meanwhile is taken at the next try, and one of a silent server at once', async () => {
  const { tree } = connection('Backup server')
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await fillIn('Folder', 'new')
  await finish()
  await said('There is no such folder.')
  tree.children.set('new', folder())
  await finish()
  await line('/home/user/filebridge/new')

  connection('Media archive').fails = ['remote_unreachable', 'no route to host']
  await use('Media archive')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await fillIn('Folder', 'masters')
  await finish()
  await within(await line('/home/user/filebridge/masters')).findByText('Waiting: the server does not answer')
  expect(requests('POST /v1/volumes').filter(Boolean)).toHaveLength(2)
})

test('a server that is silent for long does not hold up the folder', async () => {
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await fillIn('Folder', 'very slow')
  // Its answer would take half a minute.
  vi.spyOn(AbortSignal, 'timeout').mockReturnValue(AbortSignal.abort())
  await finish()
  expect(await line('/home/user/filebridge/very slow')).toBeDefined()
  vi.restoreAllMocks()
})

test('without a folder of its own, the engine has to be told the place', async () => {
  fake.info.volumes.folder = ''
  await show()
  await use('Backup server')
  expect(field('Place').value).toBe('')
  await fillIn('Place', '/media/usb')
  await finish()
  expect(await line('/media/usb')).toBeDefined()
})

test('a list with something missing says so, and a very long one can be typed', async () => {
  const { tree } = connection('Backup server')
  tree.trouble.warnings = ['3 entries are left out: they are links whose target cannot be opened, or special files.']
  tree.children.set('.filebridge-trash', folder())
  tree.children.set('many', folder(Object.fromEntries(Array.from({ length: 700 }, (_, n) => [`each ${n}`, folder()]))))
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await said(/^This list is not complete. 3 entries are left out/)
  expect(screen.queryByRole('button', { name: '.filebridge-trash' })).toBeNull()
  await user.click(button('many'))
  await said('These are the first 500 of 700 folders. Type the path of another one.')
})

test('a list that breaks off in the middle says why, and can be read once more', async () => {
  const { tree } = connection('Backup server')
  tree.children.set('many', folder(Object.fromEntries(Array.from({ length: 5100 }, (_, n) => [`each ${n}`, folder()]))))
  onAnswer = (route, answer) => (route.includes('cursor=') ? failed('remote_unreachable', 'the server is away') : answer)
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await user.click(await screen.findByRole('button', { name: 'many' }))
  await said('The server is away.')
  await screen.findByRole('heading', { name: 'This list is not complete' })
  onAnswer = (_, answer) => answer
  await user.click(button('Try again'))
  await said('These are the first 500 of 5,100 folders. Type the path of another one.')
  expect(screen.queryByRole('heading', { name: 'This list is not complete' })).toBeNull()
})

test('a click on a folder counts, whatever was typed before', async () => {
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await screen.findByRole('button', { name: 'photos' })
  for (const text of ['pho', '/etc']) {
    await fillIn('Folder', text)
    await user.click(button('photos'))
    expect(field('Folder').value).toBe('photos')
    expect(field('Folder').getAttribute('aria-invalid')).toBeNull()
    await user.click(button('Go to the folder above'))
    await screen.findByRole('button', { name: 'photos' })
  }
})

test('what the engine refuses is said at its field, and nothing stays of it', async () => {
  await mounted('Media archive', { name: 'Backup' })
  await show()
  await use('Backup server')
  await fillIn('Name', 'backup')
  await finish()
  await said('Another folder is called “backup” already.')
  expect(document.activeElement).toBe(field('Name'))
  await fillIn('Name', 'NAS')
  await fillIn('Place', '/home/user/Documents')
  await finish()
  await said('There are files in /home/user/Documents already, which are on this computer and not at the server. Choose an empty folder.')
  expect(field('Name').getAttribute('aria-invalid')).toBeNull()
  expect(document.activeElement).toBe(field('Place'))
  // An empty field stands for what the engine would choose.
  await user.clear(field('Place'))
  await finish()
  await line('/home/user/filebridge/NAS')
})

test('a refusal that comes late does not take the focus from where somebody types', async () => {
  await show()
  await use('Backup server')
  await fillIn('Place', '/home/user/Documents')
  const create = store.client.createVolume.bind(store.client)
  let go = () => {}
  vi.spyOn(store.client, 'createVolume').mockImplementationOnce((volume) => new Promise<void>((resolve) => (go = resolve)).then(() => create(volume)))
  await finish()
  await user.clear(field('Name'))
  await user.keyboard('A')
  act(() => go())
  await said(/^There are files in \/home\/user\/Documents already/)
  await user.keyboard('BC')
  expect([field('Name').value, field('Place').value]).toEqual(['ABC', '/home/user/Documents'])
})

test('if the folder cannot be mounted, the form stays as it was, and the next try begins from nothing', async () => {
  fake.volumes.refuses = payload('mount_unavailable', 'fusermount3: mount failed: Permission denied')
  await show()
  await use('Backup server')
  await fillIn('Name', 'NAS')
  await finish()
  await said('Fusermount3: mount failed: Permission denied.')
  expect(field('Name').value).toBe('NAS')
  expect(fake.volumes.list()).toEqual([])
  expect(screen.queryByText(/may be there all the same/)).toBeNull()
  fake.volumes.refuses = null
  await finish()
  await within(await line('/home/user/filebridge/NAS')).findByText('On')
})

/** Puts a file into a folder. */
function put(tree: FakeFolder, path: string, name: string) {
  const at = find(tree, path)
  if (at?.kind === 'folder') at.children.set(name, file(1))
}

function gate() {
  let open = () => {}
  const isOpen = new Promise<void>((resolve) => {
    open = resolve
  })
  return { open, isOpen }
}

/** Lets no mount begin before the result is called. */
function holdMounts() {
  const { open, isOpen } = gate()
  const now = fake.volumes.mount.bind(fake.volumes)
  fake.volumes.mount = (id) => isOpen.then(() => now(id))
  return open
}

/** The answer of the engine in case of an error. */
const failed = (...error: Parameters<typeof payload>) => new Response(JSON.stringify({ error: payload(...error) }), { status: 500 })

test('while the folder is made, the form keeps its name, and nobody can send it twice', async () => {
  const mount = holdMounts()
  await show()
  await use('Backup server')
  await finish()
  await waitFor(() => expect(fake.volumes.list()).toHaveLength(1))
  await line('/home/user/filebridge/Backup server')
  expect(field('Name').value).toBe('Backup server')
  await finish()
  await user.type(field('Name'), '{Enter}')
  expect(field('Place').value).toBe('/home/user/filebridge/Backup server')
  mount()
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(requests('POST /v1/volumes').filter(Boolean)).toHaveLength(1)
})

test('nobody has to wait for a mount, and whoever does not, hears of its end', async () => {
  const mount = holdMounts()
  await show()
  await use('New web server')
  await finish()
  await line('/home/user/filebridge/New web server')
  await user.click(button('Do not wait'))
  expect(screen.queryByRole('dialog')).toBeNull()
  // Another dialog by then stays open, and the question comes after it.
  await use('Backup server')
  mount()
  await said(/^“New web server” is in /)
  await user.click(button('Cancel', await screen.findByRole('dialog', { name: 'Use “Backup server” as a folder' })))
  await screen.findByRole('dialog', { name: 'Is this web.example.com:22?' })
})

test('the dialog is gone when the user comes back from another page after the mount', async () => {
  const mount = holdMounts()
  const turn = await show()
  await use('Backup server')
  await fillIn('Name', 'Left alone')
  await finish()
  await line('/home/user/filebridge/Left alone')
  turn('hidden')
  mount()
  await said(/^“Left alone” is in /)
  turn('visible')
  await within(await line('/home/user/filebridge/Left alone')).findByText('On')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

test('what was typed is still there when the user comes back after a mount that has failed', async () => {
  const mount = holdMounts()
  fake.volumes.refuses = payload('mount_unavailable', 'fusermount3: the table of mounts is full')
  const turn = await show()
  await use('Backup server')
  await fillIn('Name', 'NAS')
  await finish()
  await line('/home/user/filebridge/NAS')
  turn('hidden')
  mount()
  await said(/the table of mounts is full\.$/)
  turn('visible')
  expect(within(await dialog()).getByRole<HTMLInputElement>('textbox', { name: 'Name' }).value).toBe('NAS')
  expect(button('Use as a folder', await dialog()).getAttribute('aria-busy')).toBeNull()
})

test('a second dialog for the same connection is not closed by the end of the first one', async () => {
  const mount = holdMounts()
  await show()
  await use('Backup server')
  await fillIn('Name', 'The first')
  await finish()
  await line('/home/user/filebridge/The first')
  await user.click(button('Do not wait'))
  await use('Backup server')
  mount()
  await said(/^“The first” is in /)
  await within(await row('Backup server')).findByText('Works')
  expect(screen.queryByRole('dialog')).not.toBeNull()
})

test('whoever does not wait hears of a failure too', async () => {
  const mount = holdMounts()
  fake.volumes.refuses = payload('mount_unavailable', 'fusermount3: no space left for another mount')
  await show()
  await use('Backup server')
  await finish()
  await line('/home/user/filebridge/Backup server')
  await user.keyboard('{Escape}')
  await user.click(button('Close', await dialog()))
  mount()
  await said('This computer cannot show servers as folders. Fusermount3: no space left for another mount.')
  expect(fake.volumes.list()).toEqual([])

  // The same for something that would stand at a field.
  await use('Backup server')
  await fillIn('Place', '/home/user/Desktop')
  const again = holdMounts()
  await finish()
  await line('/home/user/Desktop')
  await user.click(button('Do not wait'))
  put(connection('This computer').tree, 'home/user/Desktop', 'note.txt')
  fake.volumes.refuses = null
  again()
  await said(/^Use “Backup server” as a folder: There are files in \/home\/user\/Desktop already/)
})

test('if the answer of a mount is lost, the folder stays, and its line says what has become of it', async () => {
  onAnswer = (route, answer) => (route.endsWith('/mount') ? new Response('', { status: 200 }) : answer)
  await show()
  await use('Backup server')
  await finish()
  await said(/^The answer could not be read/)
  expect(screen.queryByRole('dialog')).toBeNull()
  await within(await line('/home/user/filebridge/Backup server')).findByText('On')
})

test('if nobody knows whether the folder was made, the dialog says so', async () => {
  onAnswer = (route, answer) => (route === 'POST /v1/volumes' ? new Response('', { status: 201 }) : answer)
  await show()
  await use('Backup server')
  await finish()
  await said('The folder may be there all the same, so look at the list before you try again.')
  expect(await dialog()).toBeDefined()
})

test('if the mount is lost, but the folder is away again, nobody says that it may be there', async () => {
  const mount = vi.spyOn(store.client, 'mountVolume').mockRejectedValueOnce(new EngineError({ code: 'engine_unreachable', message: 'no connection', retryable: true }))
  await show()
  await use('Backup server')
  await finish()
  await said('The engine cannot be reached')
  expect(mount).toHaveBeenCalledOnce()
  expect(fake.volumes.list()).toEqual([])
  expect(screen.queryByText(/may be there all the same/)).toBeNull()
})

test('a typed folder of a server that refuses the sign-in is not looked for once more', async () => {
  connection('Backup server').fails = ['remote_auth_failed', 'the server refused the sign-in']
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await fillIn('Folder', 'photos{Enter}')
  await screen.findByRole('group', { name: 'Folders in photos' })
  await said('The server refused the sign-in')
  const looks = () => requests(`GET /v1/connections/${connection('Backup server').id}/files`).length
  const before = looks()
  await finish()
  await line('/home/user/filebridge/photos')
  expect(looks()).toBe(before)
})

test('after a refused sign-in, no other folder is looked for before the user tries again', async () => {
  const server = connection('Backup server')
  server.fails = ['remote_auth_failed', 'the server refused the sign-in']
  const looks = () =>
    sent
      .filter(({ route }) => route.startsWith(`GET /v1/connections/${server.id}/files`))
      .map(({ route }) => new URL(route.slice(4), 'http://localhost').searchParams.get('path') ?? '')
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await said('The server refused the sign-in')
  expect(looks()).toEqual([''])
  await fillIn('Folder', 'photos{Enter}')
  await fillIn('Folder', 'photos/2023 Garden')
  await user.click(screen.getByRole('radio', { name: 'Everything' }))
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await said('The server refused the sign-in')
  expect(looks()).toEqual([''])

  // Each try is one question, and it is about the folder that is chosen by then.
  await user.click(button('Try again', await dialog()))
  await waitFor(() => expect(looks()).toEqual(['', 'photos/2023 Garden']))
  await said('The server refused the sign-in')
  delete server.fails
  await user.click(button('Try again', await dialog()))
  await said('There are no folders in this one.')
  expect(looks()).toEqual(['', 'photos/2023 Garden', 'photos/2023 Garden'])
  await fillIn('Folder', 'photos{Enter}')
  await screen.findByRole('button', { name: '2023 Garden' })

  server.fails = ['remote_auth_failed', 'the server refused the sign-in']
  await user.click(screen.getByRole('button', { name: '2023 Garden' }))
  await said('The server refused the sign-in')
  const before = looks()
  await fillIn('Folder', 'documents')
  await finish()
  await line('/home/user/filebridge/documents')
  expect(looks()).toEqual(before)
})

test('after "Works", a mount whose sign-in is refused says that the connection does not work', async () => {
  await show()
  const server = await row('Backup server')
  await user.click(button('Check Backup server', server))
  await within(server).findByText('Works')
  connection('Backup server').fails = ['remote_auth_failed', 'the server refused the sign-in']
  await use('Backup server')
  await finish()
  await within(server).findByText('Does not work')
  expect(within(server).queryByText('Works')).toBeNull()
  await within(await line('/home/user/filebridge/Backup server')).findByText('Waiting: the server refused the sign-in')
  // One button, as with a check that has failed.
  expect(within(server).getAllByRole('button', { name: 'Enter a new password' })).toHaveLength(1)
})

test('the end of a check that has begun before a refused mount does not take its place', async () => {
  await show()
  const server = await row('Backup server')
  const found = await store.client.check(connection('Backup server').id)
  let end = () => {}
  vi.spyOn(store.client, 'check').mockReturnValueOnce(new Promise((resolve) => (end = () => resolve(found))))
  await user.click(button('Check Backup server', server))
  await within(server).findByText('Checking…')
  connection('Backup server').fails = ['remote_auth_failed', 'the server refused the sign-in']
  await use('Backup server')
  await finish()
  await within(server).findByText('Does not work')
  await act(async () => end())
  expect(within(server).queryByText('Works')).toBeNull()
})

test('without fuse3 the dialog says how to get it, and goes on when it is there', async () => {
  const text = 'This computer cannot show servers as folders yet. Install the package fuse3, for example with: sudo apt install fuse3'
  fake.info.volumes.problem = payload('mount_unavailable', text, { missing: ['fuse3'] })
  await show()
  const box = await use('Backup server')
  expect(within(box).getByText(text)).toBeDefined()
  expect(screen.queryByRole('textbox', { name: 'Name' })).toBeNull()
  await user.click(button('Try again', box))
  await said('It is still the same.')
  fake.info.volumes.problem = payload('mount_unavailable', 'This computer has no /dev/fuse. In a container, it has to be passed on.', { missing: ['/dev/fuse'] })
  await user.click(button('Try again'))
  await said('This computer has no /dev/fuse. In a container, it has to be passed on.')
  // The first problem is solved, so nothing is as it was.
  await waitFor(() => expect(button('Try again').getAttribute('aria-busy')).toBeNull())
  expect(screen.queryByText('It is still the same.')).toBeNull()
  await user.click(button('Try again'))
  await said('It is still the same.')
  // Without an answer, nobody knows.
  onAnswer = (route, answer) => (route === 'GET /v1/engine' ? new Response('', { status: 200 }) : answer)
  await user.click(button('Try again'))
  await said('The answer could not be read')
  expect(screen.queryByText('It is still the same.')).toBeNull()
  onAnswer = (_, answer) => answer
  fake.info.volumes.problem = null
  await user.click(button('Try again'))
  await screen.findByRole('textbox', { name: 'Name' })
})

test('where programs can only read, the screens say so before anybody tries it', async () => {
  const why = 'On this computer, programs can only read in such a folder, and not save there'
  Object.assign(fake.info.volumes, { only_read: why })
  await mounted('Backup server', { name: 'NAS' })
  await show()
  const there = await line('/home/user/filebridge/NAS')
  const change = within(there).getByRole<HTMLInputElement>('switch', { name: 'Programs can save, rename and delete there' })
  expect(change.disabled).toBe(true)
  expect(there.textContent).toContain(`${why}.`)

  const box = await use('Backup server')
  const save = within(box).getByRole<HTMLInputElement>('checkbox', { name: 'Programs can save, rename and delete there' })
  expect(save.disabled).toBe(true)
  expect(box.textContent).toContain(`${why}.`)
})

test('on a Mac, programs can save, an unmount ends what they have open, and filebridge makes the folder', async () => {
  Object.assign(fake.info.volumes, { closes_files: true, makes_folders: true })
  await mounted('Backup server', { name: 'NAS' })
  fake.volumes.users.set('NAS', [{ pid: 4711, name: 'LibreOffice' }])
  await show()
  const there = await line('/home/user/filebridge/NAS')
  await user.click(button('Unmount', there))
  const question = await dialog()
  await within(question).findByText('LibreOffice uses this folder. Close it and try again.')
  expect(question.textContent).toContain('that happens at once, and they get errors for the files that they have open.')
  await user.click(button('Cancel', question))

  const box = await use('Backup server')
  const save = within(box).getByRole<HTMLInputElement>('checkbox', { name: 'Programs can save, rename and delete there' })
  expect(save.disabled).toBe(false)
  await user.click(save)
  expect(box.textContent).toContain('What they save is sent a moment after they have closed the')
  expect(box.textContent).toContain('A folder that is not there yet. On a Mac, filebridge makes it itself, so that')
  expect(box.textContent).not.toContain('An empty folder')
})

/** A computer with Windows, where a volume is a drive. */
const onWindows = () => {
  Object.assign(fake.info.volumes, { folder: '', closes_files: true, drives: ['Z:', 'Y:', 'S:'] })
}

test('on Windows a connection becomes a drive with a letter', async () => {
  onWindows()
  await show()
  await user.click(button('Use as a drive: Backup server', await row('Backup server')))
  const box = await dialog()
  expect(within(box).getByRole('heading', { name: 'Use “Backup server” as a drive' })).toBeDefined()
  expect(within(box).queryByRole('textbox', { name: 'Place' })).toBeNull()
  const letter = within(box).getByRole<HTMLSelectElement>('combobox', { name: 'Letter' })
  expect([...letter.options].map(({ value }) => value)).toEqual(['Z:', 'Y:', 'S:'])
  expect(letter.value).toBe('Z:')
  const save = within(box).getByRole<HTMLInputElement>('checkbox', { name: saves })
  expect(save.disabled).toBe(false)
  await user.click(save)
  expect(box.textContent).toContain('What they save is sent a moment after they have closed the')
  await user.click(save)
  expect(box.textContent).toContain('A backup or a search that goes through all drives downloads everything on this one')
  expect(box.textContent).toContain('A program that was started as an administrator does not see the drive.')
  // Its licence asks for that.
  expect(box.textContent).toContain('WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos')
  expect(within(box).getByRole('link', { name: 'github.com/winfsp/winfsp' }).getAttribute('href')).toBe('https://github.com/winfsp/winfsp')
  expect(box.textContent).not.toContain('this folder')

  await user.selectOptions(letter, 'S:')
  await user.click(button('Use as a drive', box))
  const there = await line('S:')
  await said('“Backup server” is the drive S:. Programs can only read there.')
  expect(requests('POST /v1/volumes')[0]).toMatchObject({ name: 'Backup server', place: 'S:', read_only: true })
  expect(there.textContent).toContain('Also at \\\\filebridge\\Backup server, for programs that were started as an administrator')

  fake.volumes.users.set('Backup server', [{ pid: 4711, name: 'explorer.exe' }])
  await user.click(button('Unmount', there))
  const question = await dialog()
  await within(question).findByText('explorer.exe uses this drive. Close it and try again.')
  expect(question.textContent).toContain('A terminal counts too, as long as it is on this drive, and so does a window of the Explorer.')
  await user.click(button('Unmount all the same', question))
  await within(there).findByText('Off')
  expect(there.textContent).not.toContain('Also at')
  await user.click(button('Remove', there))
  expect(within(await dialog()).getByRole('heading', { name: 'Remove the drive “Backup server”?' })).toBeDefined()
})

test('a letter that somebody else has by now is said at its field, and the first one is chosen by the engine', async () => {
  onWindows()
  await mounted('Team documents', { name: 'docs', place: 'Z:' })
  fake.volumes.taken.set('S:', 'a disk of this computer')
  await show()
  await user.click(button('Use as a drive: Backup server', await row('Backup server')))
  const letter = screen.getByRole<HTMLSelectElement>('combobox', { name: 'Letter' })
  expect([...letter.options].map(({ value }) => value)).toEqual(['Y:', 'S:'])
  await user.selectOptions(letter, 'S:')
  await user.click(button('Use as a drive', await dialog()))
  await said('S: is a disk of this computer. Choose another letter.')
  expect(document.activeElement).toBe(letter)
  await user.selectOptions(letter, 'Y:')
  await user.click(button('Use as a drive', await dialog()))
  await line('Y:')
  expect(requests('POST /v1/volumes').filter(Boolean).at(-1)).toMatchObject({ place: '' })
})

test('without WinFsp the dialog says what it is and where it comes from', async () => {
  onWindows()
  const text = 'To show a server as a drive, Windows needs WinFsp. Get it from https://winfsp.dev, and let an administrator install it once.'
  fake.info.volumes.problem = payload('mount_unavailable', text, { missing: ['winfsp'] })
  await show()
  await user.click(button('Use as a drive: Backup server', await row('Backup server')))
  const box = await dialog()
  expect(within(box).getByText(text)).toBeDefined()
  expect(within(box).getByRole('link', { name: 'Open the page of WinFsp' }).getAttribute('href')).toBe('https://winfsp.dev')
  fake.info.volumes.problem = null
  await user.click(button('Try again', box))
  await screen.findByRole('combobox', { name: 'Letter' })
})

test('what goes missing while the form is open takes its place', async () => {
  await show()
  await use('Backup server')
  fake.info.volumes.problem = payload('mount_unavailable', 'This computer cannot show servers as folders yet.', { missing: ['fuse3'] })
  await finish()
  await said('This computer cannot show servers as folders yet.')
  expect(fake.volumes.list()).toEqual([])
})

test('a folder is unmounted, mounted, switched to come back by itself, and removed', async () => {
  const { place } = await mounted('Backup server', { path: 'photos', name: 'NAS' })
  await show()
  const there = await line(place)
  expect(there.textContent).toContain('/home/user/filebridge/NAS')
  expect(there.textContent).toContain('Shows photos')
  const remove = button('Remove', there)
  expect(remove.getAttribute('aria-disabled')).toBe('true')
  expect(remove.dataset['tip']).toBe('Unmount it first.')

  const change = button('Unmount', there)
  await user.click(change)
  await within(there).findByText('Off')
  expect(change.textContent).toBe('Mount')
  expect(document.activeElement).toBe(change)
  await user.click(change)
  await within(there).findByText('On')
  const start = within(there).getByRole<HTMLInputElement>('switch', { name: 'Mount it whenever filebridge starts' })
  await user.click(start)
  await waitFor(() => expect(start.checked).toBe(true))
  expect(requests('PATCH /v1/volumes')).toEqual([{ name: null, place: null, read_only: null, at_start: true }])

  await user.click(change)
  await within(there).findByText('Off')
  await user.click(remove)
  const question = await dialog()
  expect(question.textContent).toContain('The files on the server stay as they are')
  await user.click(button('Remove the folder', question))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: place })).toBeNull())
})

test('a double click mounts a folder and does not take it away again', async () => {
  const { id, place } = await mounted('Backup server')
  await fake.volumes.unmount(id, false)
  await show()
  const there = await line(place)
  const change = button('Mount', there)
  await user.click(change)
  await within(there).findByText('On')
  act(() => void change.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 2 })))
  expect(change.getAttribute('aria-busy')).toBeNull()
  act(() => void change.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 1 })))
  expect(change.getAttribute('aria-busy')).toBe('true')
  await within(there).findByText('Off')
})

test('the switch works while the folder is mounted', async () => {
  const { id, place } = await mounted('Backup server')
  await fake.volumes.unmount(id, false)
  const mount = holdMounts()
  await show()
  const there = await line(place)
  await user.click(button('Mount', there))
  const start = within(there).getByRole<HTMLInputElement>('switch', { name: 'Mount it whenever filebridge starts' })
  await user.click(start)
  await waitFor(() => expect(start.checked).toBe(true))
  // The end of one does not end the other.
  expect(button('Mount', there).getAttribute('aria-busy')).toBe('true')
  mount()
  await within(there).findByText('On')
})

test('the path of a folder can be copied', async () => {
  const { place } = await mounted('Backup server')
  await show()
  await user.click(button('Copy the path', await line(place)))
  await said('The path was copied.')
  expect(await navigator.clipboard.readText()).toBe(place)
  vi.spyOn(navigator.clipboard, 'writeText').mockRejectedValue(new Error('not allowed'))
  await user.click(button('Copy the path', await line(place)))
  await said('The browser does not let filebridge copy it. The path is selected now, so copy it yourself.')
  expect(getSelection()?.toString()).toBe(place)
})

test('a mount that fails says why at its line', async () => {
  const { id, place } = await mounted('Backup server')
  await fake.volumes.unmount(id, false)
  fake.volumes.refuses = payload('mount_unavailable', 'fusermount3: too many FUSE filesystems mounted')
  await show()
  const there = await line(place)
  await user.click(button('Mount', there))
  await said('This computer cannot show servers as folders. Fusermount3: too many FUSE filesystems mounted.')
  expect(there.textContent).toContain('Off: Fusermount3: too many FUSE filesystems mounted.')
})

test('a disk of this computer that does not answer is not taken for the server', async () => {
  const { id, place } = await mounted('Backup server')
  await fake.volumes.unmount(id, false)
  fake.volumes.refuses = payload('remote_timeout', 'The disk with /media/usb does not answer.', { field: 'place' })
  await show()
  await user.click(button('Mount', await line(place)))
  await said('There was no answer in time. The disk with /media/usb does not answer.')
  expect((await line(place)).textContent).toContain('Off: The disk with /media/usb does not answer.')
})

test('a command at the end of a reason can be copied up to the end of the line', async () => {
  const text = 'This computer cannot show servers as folders yet. Install the package fuse3, for example with: sudo apt install fuse3'
  const { id, place } = await mounted('Backup server')
  await fake.volumes.unmount(id, false)
  fake.volumes.refuses = payload('mount_unavailable', text)
  await show()
  await user.click(button('Mount', await line(place)))
  await said(`This computer cannot show servers as folders. ${text}`)
  expect((await line(place)).textContent).toContain(`Off: ${text}Shows everything`)
})

test('what another program has unmounted says so, without a new page', async () => {
  const { id, place } = await mounted('Backup server')
  await show()
  const there = await line(place)
  await within(there).findByText('On')
  act(() => fake.volumes.eject(id))
  await within(there).findByText('Off: Another program has unmounted this folder.')
  expect(button('Mount', there)).toBeDefined()
})

test('a folder in use names the program, and goes when that is closed or when the user insists', async () => {
  const { place } = await mounted('Backup server', { name: 'NAS' })
  fake.volumes.users.set('NAS', [{ pid: 4711, name: 'LibreOffice' }])
  await show()
  const there = await line(place)
  await user.click(button('Unmount', there))
  const box = await dialog()
  await within(box).findByText('LibreOffice uses this folder. Close it and try again.')
  // A folder that filebridge has made is closed then, and not empty.
  expect(box.textContent).toContain('If programs use it and you unmount it all the same, that happens at once, and they keep the files that they have open.')
  fake.volumes.users.set('NAS', [])
  await user.click(button('Try again', box))
  await within(box).findByText('Something uses this folder, and nobody can say what.')
  await within(box).findByText('It is still in use.')
  fake.volumes.users.delete('NAS')
  await user.click(button('Try again', box))
  await within(there).findByText('Off')
  expect(screen.queryByRole('dialog')).toBeNull()

  fake.volumes.users.set('NAS', [{ pid: 4711, name: 'LibreOffice' }])
  await user.click(button('Mount', there))
  await within(there).findByText('On')
  await user.click(button('Unmount', there))
  const insist = button('Unmount all the same', await dialog())
  // The second half of a double click on "Unmount" is no answer.
  act(() => void insist.dispatchEvent(new MouseEvent('click', { bubbles: true, detail: 2 })))
  expect(insist.getAttribute('aria-busy')).toBeNull()
  await user.click(insist)
  await within(there).findByText('Off')
  expect(requests(`POST /v1/volumes/`).filter(Boolean).at(-1)).toEqual({ force: true })
})

test.each(['in_use', 'remote_timeout'] as const)('after "Cancel", the answer %s to another try is said, and opens no question', async (code) => {
  const { place } = await mounted('Backup server', { name: 'NAS' })
  fake.volumes.users.set('NAS', [{ pid: 4711, name: 'LibreOffice' }])
  const turn = await show()
  await user.click(button('Unmount', await line(place)))
  const box = await dialog()
  const { open, isOpen } = gate()
  fake.volumes.unmount = async () => {
    await isOpen
    throw new Failure(code, 'the system has not taken the folder away yet')
  }
  await user.click(button('Try again', box))
  await user.click(button('Cancel', box))
  await use('Media archive')
  open()
  await said(/The system has not taken the folder away yet\.$/)
  expect(screen.getAllByRole('dialog')).toHaveLength(1)
  expect(screen.getByRole('dialog', { name: 'Use “Media archive” as a folder' })).toBeDefined()

  // Whoever is on another page has not closed it, and finds it as it was.
  await user.click(button('Cancel'))
  await user.click(button('Unmount', await line(place)))
  if (code !== 'in_use') return
  await user.click(button('Try again', await dialog()))
  turn('hidden')
  await waitFor(() => expect(requests('POST /v1/volumes/')).toHaveLength(4))
  turn('visible')
  await waitFor(() => expect(button('Try again', screen.getByRole('dialog')).getAttribute('aria-busy')).toBeNull())
})

test('the question about a folder in use goes with the folder, and does not come back with it', async () => {
  const { id, place } = await mounted('Backup server', { name: 'NAS' })
  fake.volumes.users.set('NAS', [])
  await show()
  const there = await line(place)
  await user.click(button('Unmount', there))
  await dialog()
  act(() => fake.volumes.eject(id))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await user.click(button('Mount', there))
  await within(there).findByText('On')
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a new folder of a server that nobody knows yet: the question about the key comes at once', async () => {
  await show()
  await use('New web server')
  await finish()
  const question = await screen.findByRole('dialog', { name: 'Is this web.example.com:22?' })
  const there = await line('/home/user/filebridge/New web server')
  await user.click(button('Trust this key', question))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await within(there).findByText('On')
})

test('a connection of which only one folder can be read works', async () => {
  const { tree } = connection('New web server')
  tree.children.set('ada', folder({ Documents: folder() }))
  tree.trouble.fails = ['remote_denied', 'the server refused access to the folder ""']
  await show()
  await use('New web server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await fillIn('Folder', 'ada')
  await finish()
  // The answer about the key is followed by another check.
  await user.click(button('Trust this key', await screen.findByRole('dialog', { name: 'Is this web.example.com:22?' })))
  const server = await row('New web server')
  await within(await line('/home/user/filebridge/ada')).findByText('On')
  await within(server).findByText('Works')
  expect(within(server).queryByRole('alert')).toBeNull()

  // Without that folder, nothing of it can be read.
  tree.children.delete('ada')
  await user.click(button('Check New web server', server))
  await within(server).findByText('Does not work')
  await within(server).findByText(/"ada"/)
})

test.each(['ada', 'zoe'])('a connection with two folders works without "%s", because the other one can be read', async (gone) => {
  const { tree } = connection('Backup server')
  tree.children.set('ada', folder())
  tree.children.set('zoe', folder())
  await mounted('Backup server', { path: 'ada' })
  await mounted('Backup server', { path: 'zoe' })
  tree.trouble.fails = ['remote_denied', 'the server refused access to the folder ""']
  tree.children.delete(gone)
  await show()
  const server = await row('Backup server')
  await user.click(button('Check Backup server', server))
  await within(server).findByText('Works')

  tree.children.set(gone, file(1))
  await user.click(button('Check Backup server', server))
  await within(server).findByText('Works')
  tree.children.delete('ada')
  tree.children.delete('zoe')
  await user.click(button('Check Backup server', server))
  expect(await within(server).findByText('Does not work')).toBeDefined()
})

test('a server that refuses the sign-in is asked only once in a check, also with a folder', async () => {
  await mounted('Backup server', { path: 'photos' })
  await show()
  connection('Backup server').fails = ['remote_auth_failed', 'the server refused the sign-in']
  const server = await row('Backup server')
  await user.click(button('Check Backup server', server))
  await within(server).findByText('Does not work')
  expect(requests(`GET /v1/connections/${connection('Backup server').id}/files`)).toEqual([])
})

test('after a mount, the server is asked although it has refused the sign-in some time ago', async () => {
  const { id } = connection('Backup server')
  const mount = fake.volumes.mount.bind(fake.volumes)
  fake.volumes.mount = async (volume) => ({ ...(await mount(volume)), state: 'waiting', reason: payload('remote_auth_failed', 'the server refused the sign-in') })
  await show()
  await use('Backup server')
  await finish()
  await within(await row('Backup server')).findByText('Works')
  expect(requests(`POST /v1/connections/${id}/check`)).toHaveLength(1)
})

test('a check that has worked is not the last word while a folder waits for the server', async () => {
  const { place } = await mounted('Backup server')
  await show()
  const server = await row('Backup server')
  await user.click(button('Check Backup server', server))
  await within(server).findByText('Works')
  const { id } = connection('Backup server')
  connection('Backup server').fails = ['remote_unreachable', '192.0.2.10 does not answer at port 22']
  // A program looks into the folder, and nobody clicks on anything here.
  await act(() => store.client.files(id, '', null).catch(() => fake.volumes.tell()))
  await within(await line(place)).findByText('Waiting: the server does not answer')
  await within(server).findByText('Does not answer now')
  expect(within(server).queryByText('Works')).toBeNull()
  delete connection('Backup server').fails
  await act(() => store.client.files(id, '', null).then(() => fake.volumes.tell()))
  await within(server).findByText('Works')
})

test('whoever wants a folder at each start hears that filebridge does not start with the computer', async () => {
  await show()
  const box = await use('Backup server')
  const note = /^filebridge does not start with your computer yet/
  expect(within(box).queryByText(note)).toBeNull()
  await user.click(screen.getByRole('checkbox', { name: 'Mount it whenever filebridge starts' }))
  await within(box).findByText(note)
})

test('a folder that waits for an answer about a key has the question in its row', async () => {
  const { place } = await mounted('New web server')
  await show()
  const there = await line(place)
  await within(there).findByText('Waiting: the server key needs your approval')
  const server = await row('New web server')
  await user.click(button('Review the key', server))
  await user.click(button('Trust this key', await screen.findByRole('dialog', { name: 'Is this web.example.com:22?' })))
  await within(there).findByText('On')
  await within(server).findByText('Works')
  expect(within(server).queryByRole('button', { name: 'Review the key' })).toBeNull()
})

test('a key that has changed is an alarm at the row, before anybody has checked the connection', async () => {
  const { place } = await mounted('Old build server')
  await show()
  await within(await line(place)).findByText('Waiting: the key of this server has changed')
  const server = await row('Old build server')
  expect(within(server).getAllByRole('alert')).toHaveLength(1)
  await user.click(button('Review the change', server))
  await screen.findByRole('dialog', { name: /192\.0\.2\.44/ })
  // The check has found the same, and nobody needs it twice.
  expect(within(server).getAllByRole('button', { name: 'Review the change' })).toHaveLength(1)
})

test('a folder that waits for a new password gets it from its row', async () => {
  connection('Backup server').fails = ['remote_auth_failed', 'the server refused the sign-in']
  const { place } = await mounted('Backup server')
  await mounted('Backup server', { path: 'photos' })
  await show()
  const there = await line(place)
  await within(there).findByText('Waiting: the server refused the sign-in')
  const server = await row('Backup server')
  // One button for both folders.
  await user.click(button('Enter a new password', server))
  await screen.findByRole('heading', { name: 'Change the sign-in of “Backup server”' })
  await user.type(await screen.findByLabelText('Password'), 'right')
  await user.click(button('Save and check'))
  await within(there).findByText('On')
  expect(within(server).queryByRole('button', { name: 'Enter a new password' })).toBeNull()
})

test('a folder behind a server that refuses the sign-in leads to that one', async () => {
  const { place } = await mounted('Customer files')
  await show()
  await within(await line(place)).findByText('Waiting: the jump server “Old gateway” refused the sign-in')
  expect(button('Enter the password of “Old gateway”', await row('Customer files'))).toBeDefined()
})

test('a sign-in that has ended leads to the page of the service', async () => {
  const { place } = await mounted('Work files')
  await show()
  await within(await line(place)).findByText('Waiting: the server refused the sign-in')
  await user.click(button('Sign in again', await row('Work files')))
  expect(await screen.findByRole('heading', { name: 'Sign in again: Work files' })).toBeDefined()
})

test('a folder whose server is away waits by itself, and nobody is asked for anything', async () => {
  const { place } = await mounted('Office NAS')
  await show()
  const there = await line(place)
  await within(there).findByText('Waiting: the server does not answer')
  expect(there.textContent).toContain('no route to host')
  expect(within(await row('Office NAS')).queryByRole('alert')).toBeNull()
  expect(within(await row('Office NAS')).queryByRole('button', { name: 'Try again' })).toBeNull()
  delete connection('Office NAS').fails
  act(() => fake.volumes.tell())
  await within(there).findByText('On')
})

test('a folder that waits for the store asks for it with another try', async () => {
  connection('Backup server').fails = ['store_locked', 'the store of the connections is locked']
  const { place } = await mounted('Backup server')
  await show()
  const there = await line(place)
  await within(there).findByText('Waiting: the connections are locked')
  await user.click(button('Try again', await row('Backup server')))
  await waitFor(() => expect(requests(`POST /v1/connections/${connection('Backup server').id}/check`)).toHaveLength(1))
})

test('a folder of a server that asks for a code leads to the sign-in', async () => {
  connection('Backup server').asks = { text: 'Code:', echo: false, takes: ['1'] }
  await mounted('Backup server')
  await show()
  const server = await row('Backup server')
  expect(within(server).queryByRole('button', { name: 'Enter a new password' })).toBeNull()
  await user.click(button('Sign in', server))
  await user.type(within(await dialog()).getByLabelText('Code:'), '1{Enter}')
  await within(server).findByText('Works')
  await waitFor(() => expect(within(server).queryByRole('button', { name: 'Sign in' })).toBeNull())
})

test('what programs have met in a folder is said below it', async () => {
  const { id, place } = await mounted('Backup server')
  fake.volumes.warn(id, 'the folder "a" could not be read completely', 'two')
  await show()
  const there = await line(place)
  await within(there).findByText('The folder "a" could not be read completely.')
  act(() => fake.volumes.warn(id, 'three', 'four'))
  expect(await within(there).findByText('4 warnings')).toBeDefined()
})

test('a connection that is a folder is not deleted, and one whose folder is off says that it goes too', async () => {
  const { id, place } = await mounted('Backup server')
  await show()
  await askToDelete('Backup server')
  const still = await screen.findByRole('dialog', { name: '“Backup server” is still needed' })
  expect(still.textContent).toContain(`${place} shows its files. Unmount this folder first.`)
  await user.keyboard('{Enter}')
  await waitFor(() => expect(still.isConnected).toBe(false))
  await act(() => fake.volumes.unmount(id, false))
  await within(await line(place)).findByText('Off')
  await askToDelete('Backup server')
  const box = await dialog()
  expect(box.textContent).toContain(`It also forgets the folder ${place} on this computer`)
  await user.click(button('Delete connection', box))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Backup server' })).toBeNull())
  expect(store.getState().volumes.data).toEqual([])
})

test('a connection is not deleted while one of its files is open in a program, and the way leads to that', async () => {
  await show()
  await screen.findByRole('listitem', { name: 'Backup server' })
  const edit = fake.edits.create({ connection: 'c_k3v7m2q9ab4x', path: 'links/dataset-1.csv' })
  await askToDelete('Backup server')
  const still = await screen.findByRole('dialog', { name: '“Backup server” is still needed' })
  expect(still.textContent).toContain('1 file of it is open in a program. Stop editing it first.')
  await user.click(within(still).getByRole('link', { name: 'Stop editing it' }))
  expect(window.location.pathname).toBe('/files')
  await expect(store.deleteConnection(edit.connection, true)).rejects.toMatchObject({ code: 'in_use', details: { edits: [edit.id] } })
})

test('a connection that was deleted without its folders goes off the list, and they stand above it', async () => {
  const { id, place } = await mounted('Backup server')
  await fake.volumes.unmount(id, false)
  onAnswer = (route, answer) => {
    if (!route.startsWith('DELETE /v1/connections/')) return answer
    fake.connections.splice(fake.connections.indexOf(connection('Backup server')), 1)
    return failed('internal', 'the connection is deleted, but its folders on this computer are still in the list')
  }
  // The folders stay, and the connection goes with the answer.
  fake.volumes.forget = () => {
    throw new Failure('internal', 'not now')
  }
  await show()
  await askToDelete('Backup server')
  await user.click(button('Delete connection', await dialog()))
  await said('The connection is deleted, but its folders on this computer are still in the list.')
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Backup server' })).toBeNull())
  expect((await line(place)).parentElement?.getAttribute('aria-label')).toBe('Folders of connections that are gone')
})

test('if the folders are not known, the question before a connection goes says so', async () => {
  const { id } = await mounted('Backup server')
  await fake.volumes.unmount(id, false)
  onAnswer = (route, answer) => (route === 'GET /v1/volumes' ? failed('internal', 'the database is broken') : answer)
  store.stop()
  await store.signIn(fake.ticket())
  await show()
  await screen.findByRole('heading', { name: 'The folders of this computer could not be read' })
  await askToDelete('Backup server')
  expect((await dialog()).textContent).toContain('It is not known at the moment whether folders of this computer show it.')
})

test('a folder that comes while the question is open stops the deletion, and no button insists', async () => {
  await show()
  await askToDelete('Backup server')
  await dialog()
  // The page has not heard of it yet.
  fake.volumes.using = () => ['v_1']
  await user.click(button('Delete connection'))
  await said('This connection is used as a folder; unmount that first.')
  expect(screen.queryByRole('button', { name: 'Delete anyway' })).toBeNull()
})

test('a folder whose connection is gone can still be removed', async () => {
  const { id, place } = await mounted('Backup server')
  await fake.volumes.unmount(id, false)
  fake.connections.splice(fake.connections.indexOf(connection('Backup server')), 1)
  store.refresh()
  await show()
  const there = await line(place)
  await said('The connection of this folder is gone, so nothing can be shown there. Remove it.')
  expect(there.parentElement?.getAttribute('aria-label')).toBe('Folders of connections that are gone')
  await user.click(button('Remove', there))
  expect((await dialog()).textContent).not.toContain('the connection')
  await user.click(button('Remove the folder', await dialog()))
  await waitFor(() => expect(screen.queryByText(/is gone, so nothing/)).toBeNull())
  expect(fake.volumes.list()).toEqual([])
})

test('a folder of a connection that another program has just made is not one of a connection that is gone', async () => {
  const added = connection('Backup server')
  const at = fake.connections.indexOf(added)
  fake.connections.splice(at, 1)
  store.refresh()
  await waitFor(() => expect(store.getState().connections.data?.some(({ id }) => id === added.id)).toBe(false))
  await show()
  expect(screen.queryByRole('listitem', { name: 'Backup server' })).toBeNull()
  fake.connections.splice(at, 0, added)
  await act(() => mounted('Backup server'))
  const there = await within(await row('Backup server')).findByRole('listitem', { name: '/home/user/filebridge/Backup server' })
  expect(there).toBeDefined()
  expect(screen.queryByText(/is gone, so nothing/)).toBeNull()
})

test('a new folder is not shown as one without a connection while the connections are read', async () => {
  const [added] = fake.connections.splice(fake.connections.indexOf(connection('Backup server')), 1)
  if (!added) throw new Error('Backup server')
  store.refresh()
  await waitFor(() => expect(store.getState().connections.data?.some(({ id }) => id === added.id)).toBe(false))
  await show()
  fake.connections.push(added)
  const { open, isOpen } = gate()
  const read = store.client.connections.bind(store.client)
  store.client.connections = (signal) => isOpen.then(() => read(signal))
  await act(() => mounted('Backup server'))
  await waitFor(() => expect(store.getState().volumes.data).toHaveLength(1))
  expect(screen.queryByText(/is gone, so nothing/)).toBeNull()
  // The same if a list has brought it, as in a tab without events.
  act(() => store.refresh())
  expect(screen.queryByText(/is gone, so nothing/)).toBeNull()
  open()
  await within(await row('Backup server')).findByRole('listitem', { name: '/home/user/filebridge/Backup server' })
})

test('a list of folders that cannot be read is not an empty one', async () => {
  onAnswer = (route, answer) =>
    route === 'GET /v1/volumes' ? new Response(JSON.stringify({ error: payload('internal', 'the database is broken') }), { status: 500 }) : answer
  store.stop()
  await store.signIn(fake.ticket())
  await show()
  await screen.findByRole('heading', { name: 'The folders of this computer could not be read' })
  onAnswer = (_, answer) => answer
  await user.click(button('Try again'))
  await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
})

test('settings that never worked are not entered again while a folder shows them', async () => {
  await show()
  await user.click(button('Add connection'))
  await screen.findByRole('heading', { name: 'Common' })
  await user.keyboard('ftp{Enter}')
  await user.type(await screen.findByLabelText('Name (required)'), 'Mail server')
  await user.type(screen.getByLabelText('Server (required)'), 'mail.example.com')
  vi.spyOn(store.client, 'check').mockRejectedValue(new Error('broken'))
  await user.click(button('Save and check'))
  const added = await row('Mail server')
  await within(added).findByRole('button', { name: 'Change the settings' })
  // Without the list of the folders, there can be one that would go with it.
  onAnswer = (route, answer) => (route === 'GET /v1/volumes' ? failed('internal', 'the database is broken') : answer)
  act(() => store.refresh())
  await waitFor(() => expect(within(added).queryByRole('button', { name: 'Change the settings' })).toBeNull())
  onAnswer = (_, answer) => answer
  act(() => store.refresh())
  await within(added).findByRole('button', { name: 'Change the settings' })
  fake.volumes.create({ connection: connection('Mail server').id, read_only: true })
  await waitFor(() => expect(within(added).queryByRole('button', { name: 'Change the settings' })).toBeNull())
})

test('a file in the tree of the fake disk is no place for a folder', async () => {
  connection('This computer').tree.children.set('note', file(1))
  await show()
  await use('Backup server')
  await fillIn('Place', '/note')
  await finish()
  expect(await said('/note is a file. Choose an empty folder.')).toBeDefined()
})

test('a folder that was chosen before the connection leads to another server is looked for there', async () => {
  await show()
  await use('Backup server')
  await user.click(screen.getByRole('radio', { name: 'One folder' }))
  await user.click(await screen.findByRole('button', { name: 'daily' }))
  await screen.findByRole('group', { name: 'Folders in daily' })
  await waitFor(() => expect(screen.queryByText(/Reading the folder/)).toBeNull())
  const server = connection('Backup server')
  server.tree = folder({ other: folder({}) })
  await act(() => store.changeConnection(server.id, { options: { user: 'anna' }, same_files: true }))
  await finish()
  await waitFor(() => expect(field('Folder').getAttribute('aria-invalid')).toBe('true'))
  expect(fake.volumes.list()).toEqual([])
  // A whole path is read from the folder in which the connection begins now.
  await act(() => store.changeConnection(server.id, { root: '/volume1', same_files: true }))
  await fillIn('Folder', '/volume1/other')
  await user.tab()
  await screen.findByRole('group', { name: 'Folders in other' })
  await finish()
  await line('/home/user/filebridge/other')
  expect(fake.volumes.list()).toMatchObject([{ path: 'other' }])
})

test.each(['Change the sign-in of Backup server', 'Use as a folder: Backup server'])('a late question about a server takes no keys from “%s”', async (name) => {
  const mount = holdMounts()
  await show()
  await use('New web server')
  await finish()
  await line('/home/user/filebridge/New web server')
  await user.click(button('Do not wait'))
  await user.click(button(name))
  const other = await dialog()
  mount()
  await said(/^“New web server” is in /)
  await within(await row('New web server')).findByRole('button', { name: /key/ })
  expect(screen.getAllByRole('dialog')).toEqual([other])
  await user.click(button('Cancel', other))
  expect(await screen.findByRole('dialog', { name: 'Is this web.example.com:22?' })).toBeDefined()
})
