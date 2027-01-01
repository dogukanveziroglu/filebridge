import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { daysAgo } from '../../fake/tree'
import { hold, signedIn } from '../../test/engine'
import { ConnectionsScreen } from '.'
import { changesOf } from './DetailsPage'

// Names, notes, groups, folders and duplicates of saved connections, and the list with its search and its orders.

const server = 'c_k3v7m2q9ab4x'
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

function show() {
  return render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
      <Toasts />
    </EngineProvider>,
  )
}

const named = (label: string) => {
  const found = fake.connections.find((each) => each.label === label)
  if (!found) throw new Error(`there is no ${label}`)
  return found
}
const row = (name: string) => screen.findByRole('listitem', { name })
/** The user is at this row, with the focus too. */
const atRow = async (name: string) => {
  const found = await row(name)
  await waitFor(() => expect(document.activeElement).toBe(found))
}
const rows = () => screen.queryAllByRole('listitem').filter((each) => each.tabIndex === -1).map((each) => each.getAttribute('aria-label'))
const button = (name: string | RegExp, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })
const field = (name: string) => screen.getByRole<HTMLInputElement>('textbox', { name })
const box = (name: string) => screen.getByRole<HTMLInputElement>('checkbox', { name })
const searchField = () => screen.getByRole<HTMLInputElement>('searchbox', { name: 'Search, or enter an address' })
const chooser = (name: string) => screen.getByRole<HTMLSelectElement>('combobox', { name })

async function choose(item: string, name: string) {
  await user.click(button(`More for ${name}`))
  await user.click(screen.getByRole('menuitem', { name: item }))
}
async function openPage(name = 'Backup server') {
  await row(name)
  await choose('Change…', name)
  return screen.findByRole('heading', { name: `Change: ${name}` })
}
/** Another window or another program has changed something. */
async function readAgain() {
  act(() => store.refresh())
  await act(async () => {
    await vi.waitFor(() => expect(store.getState().connections.data?.map(({ label }) => label)).toEqual(fake.connections.map(({ label }) => label)))
  })
}
const lost = () => new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })

test('only what the user has changed is sent, all at once, and the list shows it', async () => {
  show()
  const change = vi.spyOn(store.client, 'changeConnection')
  await openPage()
  expect(document.activeElement).toBe(field('Name (required)'))
  await user.clear(field('Name (required)'))
  await user.type(field('Name (required)'), 'NAS')
  await user.clear(field('Note'))
  await user.type(field('Note'), 'Behind the door{Enter}Second line')
  await user.click(box('Work'))
  await user.type(field('Folder that is shown first'), '/srv/backup/photos/')
  await user.type(field('Folder for downloads'), '~/Downloads')
  await user.click(button('Save'))
  await atRow('NAS')
  const nas = await row('NAS')
  expect(change.mock.calls).toEqual([
    [server, { label: 'NAS', note: 'Behind the door\nSecond line', groups: ['Home', 'Work'], start: 'photos', download_to: '/home/user/Downloads' }],
  ])
  expect(within(nas).getByText('Behind the door')).toBeTruthy()
  expect(nas.textContent).not.toContain('Second line')
  expect(nas.textContent).toContain('HomeWork')
  expect(window.location.search).toBe('')

  // What another window has changed meanwhile stays.
  await openPage('NAS')
  const { note, groups } = named('NAS')
  Object.assign(named('NAS'), { groups: ['Elsewhere'] })
  await user.type(field('Note'), '!')
  await user.click(button('Save'))
  await row('NAS')
  expect(change.mock.lastCall).toEqual([server, { note: `${note}!` }])
  expect(named('NAS').groups).toEqual(['Elsewhere'])
  expect(groups).toEqual(['Home', 'Work'])
})

test('the page has the note of this moment, and not that of the list', async () => {
  show()
  await row('Backup server')
  named('Backup server').note = 'From another window'
  await openPage()
  await waitFor(() => expect(field('Note').value).toBe('From another window'))
  await user.type(field('Note'), ', and from here')
  await user.click(button('Save'))
  await atRow('Backup server')
  expect(named('Backup server').note).toBe('From another window, and from here')
})

test('what somebody has typed and taken back is no change, so the text of another window stays', async () => {
  show()
  const change = vi.spyOn(store.client, 'changeConnection')
  await openPage()
  await user.type(field('Note'), 'x{Backspace}')
  await user.click(box('Home'))
  await user.click(box('Home'))
  Object.assign(named('Backup server'), { note: 'From another window', groups: ['Elsewhere'] })
  act(() => store.refresh())
  await waitFor(() => expect(field('Note').value).toBe('From another window'))
  expect(box('Elsewhere').checked).toBe(true)
  await user.click(button('Save'))
  await atRow('Backup server')
  expect(change).not.toHaveBeenCalled()
  expect(named('Backup server')).toMatchObject({ note: 'From another window', groups: ['Elsewhere'] })
})

test('without a change nothing is sent, and Cancel changes nothing', async () => {
  show()
  const change = vi.spyOn(store.client, 'changeConnection')
  await openPage()
  await user.type(field('Note'), 'x{Backspace}')
  await user.click(box('Home'))
  await user.click(box('Home'))
  await user.click(button('Save'))
  await atRow('Backup server')
  await openPage()
  await user.type(field('Note'), 'x')
  await user.click(button('Cancel'))
  await atRow('Backup server')
  expect(change).not.toHaveBeenCalled()
})

test('what the engine refuses is said at the field, and everything typed stays', async () => {
  show()
  const change = vi.spyOn(store.client, 'changeConnection')
  await openPage()
  await user.clear(field('Name (required)'))
  await user.type(field('Folder for downloads'), 'Downloads')
  await user.click(button('Save'))
  expect(await screen.findByText('The download folder must be a whole path on this computer, which begins with /.')).toBeTruthy()
  expect(document.activeElement).toBe(field('Folder for downloads'))
  await user.clear(field('Folder for downloads'))
  await user.click(button('Save'))
  expect(await screen.findByText('A connection needs a label.')).toBeTruthy()
  expect(document.activeElement).toBe(field('Name (required)'))
  await user.type(field('Name (required)'), 'NAS')

  // A folder outside of the connection is not even asked for.
  const before = change.mock.calls.length
  await user.type(field('Folder that is shown first'), '/etc')
  await user.click(button('Save'))
  expect(await screen.findByText('This connection only reaches what is in /srv/backup.')).toBeTruthy()
  expect(document.activeElement).toBe(field('Folder that is shown first'))
  expect(change.mock.calls).toHaveLength(before)
  await user.clear(field('Folder that is shown first'))

  const many = Array.from({ length: 11 }, (_, n) => `Group ${n}`)
  for (const name of many) await user.type(field('New group'), `${name}{Enter}`)
  await user.click(button('Save'))
  expect(await screen.findByText('A connection can be in 10 groups, and these are 12.')).toBeTruthy()
  expect(document.activeElement).toBe(field('New group'))
  expect(named('Backup server').groups).toEqual(['Home'])
})

test('a new group is taken without its button, in the way in which others write it', async () => {
  show()
  await openPage()
  await user.type(field('New group'), ' WORK ')
  await user.click(button('Save'))
  await row('Backup server')
  expect(named('Backup server').groups).toEqual(['Home', 'Work'])

  // Enter makes it, and does not end the form. Whoever is alone in a group can write it in another way.
  await openPage()
  await user.type(field('New group'), 'HOME{Enter}')
  expect(box('HOME').checked).toBe(true)
  expect(screen.queryByRole('checkbox', { name: 'Home' })).toBeNull()
  // After the button, the keys are where the next name goes.
  await user.type(field('New group'), 'Attic')
  await user.click(button('Add group'))
  expect(document.activeElement).toBe(field('New group'))
  await user.click(box('Attic'))
  // It stays in sight when nobody chooses it any more.
  await user.click(box('HOME'))
  expect(box('HOME').checked).toBe(false)
  await user.click(box('HOME'))
  await user.click(button('Save'))
  await row('Backup server')
  expect(named('Backup server').groups).toEqual(['Work', 'HOME'])
})

test('after a lost answer, it can be saved once more', async () => {
  show()
  await openPage()
  const changeConnection = store.client.changeConnection.bind(store.client)
  const change = vi.spyOn(store.client, 'changeConnection').mockImplementationOnce(async (...what) => {
    await changeConnection(...what)
    throw lost()
  })
  await user.type(field('Note'), '!')
  await user.click(button('Save'))
  await screen.findByText('It is not certain whether this was saved. You can save it once more.')
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === server)?.note).toMatch(/!$/))
  await user.click(button('Save'))
  await row('Backup server')
  // The list has said that it is there already.
  expect(change).toHaveBeenCalledTimes(1)
})

test('a connection that another program deletes meanwhile, or this computer, has no such page', async () => {
  show()
  await openPage()
  fake.connections.splice(fake.connections.indexOf(named('Backup server')), 1)
  await user.type(field('Note'), '!')
  await user.click(button('Save'))
  await screen.findByRole('heading', { name: 'This connection does not exist any more' })
  act(() => navigate('connections', { change: 'local' }))
  await screen.findByRole('heading', { name: 'This connection does not exist any more' })
  await user.click(button('All connections'))
  expect(await row('This computer')).toBeTruthy()
})

test('a server that only leads to others has a name, notes and groups, and no folders', async () => {
  show()
  await openPage('Office gateway')
  expect(field('Note')).toBeTruthy()
  expect(screen.queryByRole('textbox', { name: /^Folder/ })).toBeNull()
  await user.click(button('Cancel'))
  await choose('Duplicate…', 'Office gateway')
  expect(within(screen.getByRole('dialog')).getAllByRole('textbox')).toHaveLength(1)
})

test('a duplicate works at once, and the user is taken to it', async () => {
  show()
  const copy = vi.spyOn(store.client, 'copyConnection')
  await row('Backup server')
  // A list that would hide the new one.
  await user.type(searchField(), 'cellar')
  await choose('Duplicate…', 'Backup server')
  const dialog = await screen.findByRole('dialog', { name: 'Duplicate “Backup server”' })
  expect(field('Name (required)').value).toBe('Backup server 2')
  expect(document.activeElement).toBe(field('Name (required)'))
  expect(field('Name (required)').selectionEnd).toBe('Backup server 2'.length)
  await user.click(button('Duplicate', dialog))
  const made = await row('Backup server 2')
  expect(copy.mock.calls).toEqual([[server, { label: 'Backup server 2', root: '/srv/backup' }]])
  await atRow('Backup server 2')
  await within(made).findByText('Works')
  // It has the note too, so the search still finds it.
  expect(rows()).toEqual(['Backup server', 'Backup server 2'])

  named('Backup server').start = 'photos'
  await readAgain()
  await choose('Duplicate…', 'Backup server')
  await user.clear(field('Name (required)'))
  await user.type(field('Name (required)'), 'Everything')
  await user.clear(field('Folder'))
  await user.type(field('Folder'), '/')
  expect(screen.getByText(/does not have the folder that is shown first, “photos”/)).toBeTruthy()
  await user.click(button('Duplicate', screen.getByRole('dialog')))
  await row('Everything')
  expect(copy.mock.lastCall).toEqual([server, { label: 'Everything', root: '/' }])
  expect(named('Everything')).toMatchObject({ root: '/', start: '', options: named('Backup server').options })
})

test('at a service with one place for the sign-in, the duplicate says that it needs its own', async () => {
  Object.assign(named('Work files'), { type: 'box' })
  delete named('Work files').fails
  await readAgain()
  store.stop()
  await store.signIn(fake.ticket())
  show()
  const check = vi.spyOn(store.client, 'check')
  await row('Work files')
  await choose('Duplicate…', 'Work files')
  expect(screen.getByRole('dialog').textContent).toContain('the same settings, but not the sign-in, because only one can use it')
  await user.click(button('Duplicate', screen.getByRole('dialog')))
  const made = await row('Work files 2')
  expect(await screen.findByText(/The sign-in stays with the first connection, because only one can use it\. Sign in to the new one\./)).toBeTruthy()
  expect(within(made).getByRole('button', { name: 'Sign in' })).toBeTruthy()
  // Without a sign-in, the service would only refuse it.
  expect(check).not.toHaveBeenCalled()
})

test('a duplicate that is refused, or whose answer is lost', async () => {
  show()
  await row('Backup server')
  await choose('Duplicate…', 'Backup server')
  await user.clear(field('Name (required)'))
  await user.click(button('Duplicate', screen.getByRole('dialog')))
  await screen.findByText('A connection needs a label.')
  expect(document.activeElement).toBe(field('Name (required)'))
  const before = fake.connections.length
  const copyConnection = store.client.copyConnection.bind(store.client)
  vi.spyOn(store.client, 'copyConnection').mockImplementationOnce(async (...what) => {
    await copyConnection(...what)
    throw lost()
  })
  await user.type(field('Name (required)'), 'Twice')
  await user.click(button('Duplicate', screen.getByRole('dialog')))
  await screen.findByText('The second connection may be there all the same, so look at the list before you try again.')
  expect(fake.connections).toHaveLength(before + 1)
  await user.click(button('Cancel'))
  await row('Twice')
})

test('a duplicate begins where its dialog says, and a late refusal takes the focus from no other field', async () => {
  show()
  await row('Backup server')
  named('Backup server').root = '/volume1' // no event says that
  await choose('Duplicate…', 'Backup server')
  const dialog = screen.getByRole('dialog')
  await user.clear(field('Name (required)'))
  const go = hold(store.client, 'copyConnection')
  await user.click(button('Duplicate', dialog))
  await user.click(field('Folder'))
  await go()
  await screen.findByText('A connection needs a label.')
  expect(document.activeElement).toBe(field('Folder'))
  expect(field('Folder').value).toBe('/srv/backup')
  await user.type(field('Name (required)'), 'Second')
  await user.click(button('Duplicate', dialog))
  await row('Second')
  expect(named('Second').root).toBe('/srv/backup')
})

test('the search, a group and the orders', async () => {
  const { unmount } = show()
  await row('Backup server')
  expect(rows().slice(0, 3)).toEqual(['This computer', 'Backup server', 'Customer files'])
  await user.type(searchField(), 'cellar')
  await waitFor(() => expect(rows()).toEqual(['Backup server']))
  expect(screen.getByText('1 of 17 connections')).toBeTruthy()
  await user.keyboard(' nowhere')
  await screen.findByRole('heading', { name: 'No connection fits' })
  expect(screen.queryByText('No servers yet')).toBeNull()
  await user.click(button('Show all connections'))
  await waitFor(() => expect(rows()).toHaveLength(17))
  expect(searchField().value).toBe('')

  await user.selectOptions(chooser('Group'), 'Work')
  expect(rows()).toEqual(['Team documents', 'Website bucket'])
  await user.selectOptions(chooser('Sort by'), 'Server')
  expect(rows()).toEqual(['Team documents', 'Website bucket'])
  await user.selectOptions(chooser('Group'), 'All')
  // By the server and not by the user in front of it. Those that have none are the last ones.
  expect(rows().slice(0, 4)).toEqual(['This computer', 'Backup server', 'Old build server', 'Office NAS'])
  expect(rows().at(-1)).toBe('Work files')
  await user.click(screen.getByRole('switch', { name: 'Short rows' }))
  const short = await row('Backup server')
  expect(short.textContent).not.toContain('In the cellar')
  expect(within(short).queryByText('Settings')).toBeNull()
  unmount()

  // The browser keeps how the list looks, and nothing that was typed.
  show()
  await row('Backup server')
  expect(chooser('Sort by').value).toBe('server')
  expect(screen.getByRole<HTMLInputElement>('switch', { name: 'Short rows' }).checked).toBe(true)
  expect(rows()).toHaveLength(17)
  // Short rows still say what needs the user.
  await user.click(button('Check Office NAS'))
  await within(await row('Office NAS')).findByText('Does not work')
  expect(within(await row('Office NAS')).getByRole('alert').textContent).toContain('no route to host')
})

test('a group that the last connection has left hides nothing', async () => {
  show()
  await row('Backup server')
  await user.selectOptions(chooser('Group'), 'Home')
  expect(rows()).toEqual(['Backup server'])
  // Another way to write it is the same group.
  named('Backup server').groups = ['HOME']
  await readAgain()
  await waitFor(() => expect(chooser('Group').value).toBe('HOME'))
  expect(rows()).toEqual(['Backup server'])
  named('Backup server').groups = []
  await readAgain()
  await waitFor(() => expect(rows()).toHaveLength(17))
  expect(chooser('Group').value).toBe('')
})

test('a row that is changed or new is shown, whatever the list leaves out', async () => {
  show()
  await row('Backup server')
  await user.selectOptions(chooser('Group'), 'Home')
  await openPage()
  await user.click(box('Home'))
  await user.click(button('Save'))
  await atRow('Backup server')
  expect(rows()).toHaveLength(17)

  await user.type(searchField(), 'cellar')
  await waitFor(() => expect(rows()).toHaveLength(1))
  await openPage()
  await user.clear(field('Note'))
  await user.click(button('Save'))
  await atRow('Backup server')
  expect(searchField().value).toBe('')
})

test('the last used ones come first, also after the user has just used one', async () => {
  const { unmount } = show()
  await row('Backup server')
  await user.selectOptions(chooser('Sort by'), 'Last used')
  expect(rows().slice(0, 5)).toEqual(['This computer', 'Backup server', 'Team documents', 'Website bucket', 'Customer files'])
  unmount()
  await store.client.files('c_p2f6s3u7k4vb', '', null)
  // No event says that, and the list asks for it when the user comes back.
  show()
  await waitFor(() => expect(rows().slice(0, 3)).toEqual(['This computer', 'Print shop', 'Backup server']))
})

test('of very many, only the first ones are drawn, and the one that the user comes from', async () => {
  const from = named('Print shop')
  for (let n = 0; n < 500; n++) fake.connections.push({ ...from, id: `c_${n}`, label: `Server ${n}`, note: '', groups: [], used_at: daysAgo(n) })
  await readAgain()
  show()
  await row('Backup server')
  expect(rows()).toHaveLength(200)
  expect(screen.getByText('These are the first 200 of 517.')).toBeTruthy()
  await user.click(button('Show more'))
  expect(rows()).toHaveLength(400)
  // The keys go on there, and not at the top of the page.
  expect(document.activeElement?.getAttribute('aria-label')).toBe(rows()[200])
  await user.click(button('Show more'))
  expect(screen.queryByRole('button', { name: 'Show more' })).toBeNull()
  expect(document.activeElement?.getAttribute('aria-label')).toBe(rows()[400])
  await user.type(searchField(), 'server 499')
  await waitFor(() => expect(rows()).toEqual(['Server 499']))
  await openPage('Server 499')
  await user.clear(field('Name (required)'))
  await user.type(field('Name (required)'), 'Zebra')
  await user.click(button('Save'))
  await atRow('Zebra')
  expect(rows().at(-1)).toBe('Zebra')
}, 60_000)

test('a connection opens at its first folder, with its folder for downloads on the other side', async () => {
  Object.assign(named('Backup server'), { start: 'photos', download_to: '/home/user/Downloads' })
  named('Print shop').start = 'orders'
  await readAgain()
  show()
  const address = () => Object.fromEntries(new URLSearchParams(window.location.search))
  await user.click(await screen.findByRole('button', { name: 'Open Backup server in Files' }))
  expect(window.location.pathname).toBe('/files')
  expect(address()).toEqual({ left: 'local:home/user/Downloads', right: `${server}:photos`, side: 'right' })
  // Without such a folder, the other side stays where it was.
  await user.click(button('Open Print shop in Files'))
  expect(address()).toEqual({ right: 'c_p2f6s3u7k4vb:orders' })
})

test('a folder on a drive that was typed and taken back is no change either, so that of another window stays', async () => {
  show()
  const change = vi.spyOn(store.client, 'changeConnection')
  named('Backup server').download_to = '/C:/one'
  await openPage()
  const folder = () => field('Folder for downloads').value
  await waitFor(() => expect(folder()).toBe('C:/one'))
  await user.type(field('Folder for downloads'), '2{Backspace}')
  named('Backup server').download_to = '/C:/new'
  await readAgain()
  await waitFor(() => expect(folder()).toBe('C:/new'))
  await user.type(field('Name (required)'), '2')
  await user.click(button('Save'))
  await row('Backup server2')
  expect(change.mock.calls).toEqual([[server, { label: 'Backup server2' }]])
  // What somebody types stays as it is, and is not written anew in the middle of a word.
  await openPage('Backup server2')
  await user.clear(field('Folder for downloads'))
  await user.type(field('Folder for downloads'), '/D:')
  expect(folder()).toBe('/D:')
})

test('on Windows, the folder for downloads begins with a drive, as everywhere else there', () => {
  const nas = { ...named('Backup server'), download_to: '/C:/Users/me/Downloads' }
  const home = 'C:/Users/me'
  expect(changesOf(nas, { download_to: 'C:/Users/me/Downloads' }, home)).toEqual({}) // as the form shows it
  expect(changesOf(nas, { download_to: '~/In' }, home)).toEqual({ download_to: 'C:/Users/me/In' })
  expect(changesOf(nas, { download_to: 'D:\\In' }, home)).toEqual({ download_to: 'D:\\In' }) // the engine writes it in its way
})
