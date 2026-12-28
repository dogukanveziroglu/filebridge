import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { TrashScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { daysAgo, file, files, find, folder } from '../../fake/tree'
import { formatTime } from '../../lib/format'
import { signedIn } from '../../test/engine'
import { aDelete, aReplacing, aTransfer, counts } from '../transfers/samples'
import { signsOf, type Tab } from './useTrash'

// The old versions of files that copies have replaced have a list of their own beside the one of what was
// deleted. What the user does in one of them never touches the other one.

const backup = 'c_k3v7m2q9ab4x'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('trash', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

function show() {
  render(
    <EngineProvider store={store}>
      <TrashScreen />
      <Toasts />
    </EngineProvider>,
  )
}

const work = (seconds = 6) =>
  act(async () => {
    for (let n = 0; n < seconds; n++) fake.transfers.step(1)
  })

const deleted = (path: string, connection = 'local') => fake.trash.put(connection, path, file(1000), daysAgo(3))
const replaced = (path: string, connection = 'local') => fake.trash.put(connection, path, file(10), daysAgo(2), true)
const inTrash = () => fake.trash.page({}, null).entries.map(({ path }) => path.split('/').at(-1))
const erases = () => fake.transfers.list().filter(({ operation }) => operation === 'erase')

const row = async (name: string) =>
  within(await screen.findByRole('grid', { name: 'Trash' })).findByRole('row', { name: new RegExp(`^${name}`) })
const rows = () => screen.getAllByRole('row').slice(1).map((each) => each.querySelector('bdi')?.textContent)
const button = (name: string) => screen.getByRole('button', { name })
const press = (name: string) => user.click(button(name))
const answer = (name: string) => user.click(within(screen.getByRole('dialog')).getByRole('button', { name }))
const tabs = () => screen.getAllByRole('tab').map((tab) => tab.textContent)
const open = (name: 'Deleted' | 'Replaced') => user.click(screen.getByRole('tab', { name: new RegExp(`^${name}`) }))

test('each list has its number and its rows, and the address says which one it is', async () => {
  deleted('srv/plan.txt')
  for (let n = 0; n < 250; n++) replaced(`srv/site/${n}.html`)
  replaced('photos/a.jpg', backup)
  show()
  await row('plan')
  expect(rows()).toEqual(['plan.txt'])
  // Three documents would stand behind hundreds of pages otherwise.
  await waitFor(() => expect(tabs()).toEqual(['Deleted1', 'Replaced251']))
  await open('Replaced')
  await row('a\\.jpg')
  expect(rows()).not.toContain('plan.txt')
  expect(window.location.search).toBe('?show=replaced')
  expect(screen.getByText(/^200 old versions\. 251 are in the trash, and more of them come/)).toBeTruthy()
  expect(screen.getByText(/a web server that shows the folder shows it too\.$/)).toBeTruthy()

  // The choice of the connection keeps the list, and the other way round.
  await press('All connections')
  await user.click(screen.getByRole('menuitemradio', { name: 'Backup server' }))
  await waitFor(() => expect(tabs()).toEqual(['Deleted0', 'Replaced1']))
  expect(window.location.search).toBe(`?connection=${backup}&show=replaced`)
  await open('Deleted')
  expect(window.location.search).toBe(`?connection=${backup}`)
  // It is not empty, only this list is.
  expect(await screen.findByText('Nothing that was deleted from "Backup server" is in the trash')).toBeTruthy()
  act(() => navigate('trash', { show: 'nonsense' }))
  await row('plan')
})

test('a selection ends with its list, so that the next key is not about something out of sight', async () => {
  deleted('srv/plan.txt')
  replaced('srv/index.html')
  show()
  await user.click(await row('plan'))
  await open('Replaced')
  await row('index')
  expect(button('Delete for good')).toHaveProperty('disabled', true)
  act(() => screen.getByRole('grid').focus())
  await user.keyboard('{Delete}')
  expect(screen.queryByRole('dialog')).toBeNull()
  await open('Deleted')
  await row('plan')
  expect(button('Put back')).toHaveProperty('disabled', true)
})

test('emptying the trash keeps the old versions, and says so', async () => {
  deleted('srv/plan.txt')
  replaced('srv/index.html')
  show()
  await row('plan')
  await waitFor(() => expect(tabs()).toEqual(['Deleted1', 'Replaced1']))
  await press('Empty the trash')
  const question = screen.getByRole('dialog', { name: 'Delete 1 thing for good?' })
  expect(question.textContent).toContain('This empties the trash of all connections. Old versions of files that were replaced stay there.')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work()
  expect(inTrash()).toEqual(['index.html'])
  await waitFor(() => expect(tabs()).toEqual(['Deleted0', 'Replaced1']))
  expect(button('Empty the trash').getAttribute('aria-description')).toBe('Nothing that was deleted is in the trash')
  expect(screen.getByText('Nothing that was deleted is in the trash')).toBeTruthy()
})

test.each([
  ['deleted', 'Empty the trash', 'Old versions of files that were replaced stay there.'],
  ['replaced', 'Delete all old versions', 'What was deleted stays in the trash.'],
])('the question about the list "%s" says what stays only if the other list has something', async (tab, name, stays) => {
  deleted('srv/plan.txt')
  replaced('srv/index.html')
  if (tab === 'deleted') deleted('daily/a.txt', backup)
  else replaced('daily/a.txt', backup)
  act(() => navigate('trash', { show: tab }))
  show()
  await waitFor(() => expect(tabs().join()).toMatch(/Deleted[12],Replaced[12]/))
  await press(name)
  expect(screen.getByRole('dialog').textContent).toContain(stays)
  await answer('Keep them')
  act(() => navigate('trash', { connection: backup, show: tab }))
  await waitFor(() => expect(tabs().join()).toMatch(/0/))
  await press(`${name} of "Backup server"`)
  expect(screen.getByRole('dialog').textContent).not.toContain(stays)
})

test('all old versions of one connection can go, and nothing else goes with them', async () => {
  deleted('daily/plan.txt', backup)
  for (let n = 0; n < 250; n++) replaced(`daily/${n}.html`, backup)
  replaced('srv/index.html')
  act(() => navigate('trash', { connection: backup, show: 'replaced' }))
  show()
  await waitFor(() => expect(tabs()).toEqual(['Deleted1', 'Replaced250']))
  await press('Delete all old versions of "Backup server"')
  const question = screen.getByRole('dialog', { name: 'Delete 250 old versions for good?' })
  expect(question.textContent).toContain('These are all old versions from "Backup server". What was deleted stays in the trash.')
  expect(question.textContent).toContain('Only old versions go, and nothing else.')
  expect(question.textContent).toContain('The files have 2.50 kB.')
  expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Keep them' }))
  // Whatever the page shows meanwhile, the answer is about the question.
  act(() => navigate('trash', { connection: backup }))
  await row('plan')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work()
  expect(inTrash()).toEqual(['index.html', 'plan.txt'])
})

test('if there are more old versions than the user has seen, there is a new question about these', async () => {
  const first = replaced('srv/a.html')
  replaced('media/b.html')
  deleted('home/plan.txt')
  const { id } = fake.transfers.restoreTrash([first])
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await waitFor(async () => expect((await row('a\\.html')).textContent).toContain('being put back'))
  await press('Delete all old versions')
  expect(screen.getByRole('dialog', { name: 'Delete 1 old version for good?' }).textContent).toContain('This does not touch 1 other thing')
  await act(async () => void fake.transfers.control(id, 'cancel'))
  await answer('Delete for good')
  const question = await screen.findByRole('dialog', { name: 'Delete 2 old versions for good?' })
  expect(question.textContent).toContain('The trash has changed meanwhile.')
  expect(erases()).toEqual([])
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work()
  expect(inTrash()).toEqual(['plan.txt'])
})

test('the question about one of many old versions of a file says which one it is, and claims nothing about the file', async () => {
  const [may, june] = ['2026-05-15T03:00:00Z', '2026-06-15T03:00:00Z']
  for (const [time, size] of [[may, 40_300], [june, 42_400]] as const) fake.trash.put('local', 'srv/Budget.xlsx', file(size), time, true)
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await user.click(await row(`Budget\\.xlsx.*${formatTime(may)}`))
  await user.keyboard('{Delete}')
  const question = screen.getByRole('dialog', { name: `Delete the old version of "Budget.xlsx" from ${formatTime(may)} for good?` })
  expect([...question.querySelectorAll('p')].map((text) => text.textContent)).toEqual([
    `It was in "This computer: srv" until ${formatTime(may)}.`,
    'It has 40.3 kB.',
    // There is no such file in the folder, so this is one of the last versions.
    'Only this old version goes, and nothing else. Nobody can bring it back.',
  ])
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work()
  expect(fake.trash.page({}, null).entries).toMatchObject([{ deleted_at: june }])
})

test('an entry with a problem is taken off the list only after a question that says which one it is', async () => {
  const id = fake.trash.put('local', 'srv/Budget.xlsx', file(1), '2026-05-15T03:00:00Z', true)
  fake.trash.setProblem(id, { code: 'path_not_found', message: 'it is not there', retryable: false })
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await user.pointer({ keys: '[MouseRight]', target: await row('Budget') })
  await user.click(screen.getByRole('menuitem', { name: 'Take off the list' }))
  const question = screen.getByRole('dialog', { name: 'Take "Budget.xlsx" off the list?' })
  expect(question.textContent).toContain(`It was in "This computer: srv" until ${formatTime('2026-05-15T03:00:00Z')}.`)
})

test('old versions inside of a deleted folder go with it, and the question names them', async () => {
  const srv = find(fake.connections[0]?.tree ?? folder(), 'srv')
  if (srv?.kind === 'folder') srv.children.set('site', folder({ 'index.html': file(1) }))
  for (const name of ['a', 'b']) replaced(`srv/site/${name}.html`)
  fake.transfers.create({ operation: 'delete', sources: [{ connection: 'local', path: 'srv/site' }] })
  await work()
  show()
  expect((await row('site')).textContent).toContain('2 other entries inside')
  const all = '2 more things of the trash, such as old versions of files, are inside of it and go too. Put them back first if you want to keep them.'
  await press('Empty the trash')
  const question = screen.getByRole('dialog', { name: 'Delete 1 thing for good?' })
  expect([...question.querySelectorAll('p')].map((text) => text.textContent)).toEqual([
    // Nobody may stop here and think that all of them stay.
    'This empties the trash of all connections. Old versions of files that were replaced stay there, except for those inside of a folder that goes.',
    'Nobody has counted how large it is.',
    all,
    'Nobody can bring it back.',
  ])
  await answer('Keep it')
  await user.click(await row('site'))
  await user.keyboard('{Delete}')
  expect(screen.getByRole('dialog', { name: 'Delete "site" for good?' }).textContent).toContain(all)
})

/** A server folder with files that a copy replaces. */
function replaceFiles(names: string[]) {
  const [srv, photos] = ['local', backup].map((id) => {
    const tree = fake.connections.find((each) => each.id === id)?.tree
    return tree && find(tree, id === 'local' ? 'srv' : 'photos')
  })
  if (srv?.kind !== 'folder' || photos?.kind !== 'folder') throw new Error('there are no folders')
  for (const name of names) {
    srv.children.set(name, file(200, 1))
    photos.children.set(name, file(100, 9))
  }
  return fake.transfers.create({
    sources: names.map((name) => ({ connection: 'local', path: `srv/${name}` })),
    target: { connection: backup, path: 'photos' },
    on_conflict: 'replace',
  })
}

test('an old version that is put back gets a name beside the new one, and the message says which', async () => {
  replaceFiles(['a.html', 'b.html', 'c.html'])
  await work()
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await user.dblClick(await row('a\\.html'))
  const dialog = screen.getByRole('dialog', { name: 'a.html' })
  expect(dialog.textContent).toContain('This is the old version of a file that a copy has replaced. If you put it back and its name is taken, it gets another one.')
  expect(dialog.textContent).toMatch(/Replaced\d{4}-/)
  expect(within(dialog).getByRole('link', { name: 'Show the copy that has replaced it' })).toBeTruthy()
  await answer('Put back')
  await screen.findByText('Putting back 1 entry')
  await work()
  expect(await screen.findByText('Put back as "a (2).html", because its old name is taken.')).toBeTruthy()
  const { entries } = await store.client.files(backup, 'photos', null)
  expect(entries.filter(({ name }) => name.startsWith('a')).map(({ name, size }) => [name, size])).toEqual([['a.html', 200], ['a (2).html', 100]])

  await waitFor(() => expect(rows()).toEqual(['c.html', 'b.html']))
  act(() => screen.getByRole('grid').focus())
  await user.keyboard('{Control>}a{Enter}{/Control}')
  await screen.findByText('Putting back 2 entries')
  await work()
  // New names are what everybody expects here, and no reason for a warning.
  expect(await screen.findByText('2 old versions are back. Where a name was taken, the old version has got another one.')).toBeTruthy()
})

test('an old version whose name is free comes back under it, and nobody says that there was another one', async () => {
  replaced('srv/index.html')
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await user.click(await row('index'))
  await press('Put back')
  await screen.findByText('Putting back 1 entry')
  await work()
  expect(await screen.findByText('No old versions are in the trash')).toBeTruthy()
  expect(screen.queryByText(/^Put back as/)).toBeNull()
})

test('another warning about old versions is not swallowed', async () => {
  replaceFiles(['a.html'])
  await work()
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await user.click(await row('a\\.html'))
  await press('Put back')
  await screen.findByText('Putting back 1 entry')
  act(() => fake.transfers.editTransfer(fake.transfers.list()[0]?.id ?? '', { warnings: ['the trash of "photos" could not be removed'] }))
  await work()
  // The other warning is about the new name, which everybody expects here.
  expect(await screen.findByText('The trash of "photos" could not be removed.')).toBeTruthy()
})

test('among very many old versions, a real warning is seen, although the engine sums up most of the others', async () => {
  const names = Array.from({ length: 20 }, (_, n) => `${n + 10}.html`)
  replaceFiles(names)
  await work(12)
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await row('29')
  const putBackAll = async () => {
    act(() => screen.getByRole('grid').focus())
    await user.keyboard('{Control>}a{Enter}{/Control}')
    await screen.findByText('Putting back 20 entries')
    return fake.transfers.list()[0]?.id ?? ''
  }
  const first = await putBackAll()
  await work(12)
  expect(fake.transfers.get(first).warnings).toHaveLength(11)
  expect(await screen.findByText('20 old versions are back. Where a name was taken, the old version has got another one.')).toBeTruthy()

  for (const close of screen.getAllByRole('button', { name: 'Close this message' })) await user.click(close)
  await screen.findByText('No old versions are in the trash')
  replaceFiles(names)
  await work(12)
  await row('29')
  const second = await putBackAll()
  // It names both files too, like the ones about new names.
  const unseen = '"photos/12.html" was moved to "photos/12 (3).html", but cannot be seen there.'
  act(() => fake.transfers.editTransfer(second, { warnings: [unseen] }))
  await work(12)
  // As many as without it.
  expect(fake.transfers.get(second).warnings).toHaveLength(11)
  expect(await screen.findByText(unseen)).toBeTruthy()
  expect(screen.queryByText(/old versions are back/)).toBeNull()
})

test('something that was deleted and comes back under another name is no old version', async () => {
  const photos = find(fake.connections.find(({ id }) => id === backup)?.tree ?? folder(), 'photos')
  if (photos?.kind !== 'folder') throw new Error('there is no folder')
  for (const name of ['a.html', 'b.html']) {
    deleted(`photos/${name}`, backup)
    photos.children.set(name, file(1))
  }
  show()
  await user.click(await row('a\\.html'))
  await press('Put back')
  await screen.findByText('Putting back 1 entry')
  await work()
  expect(await screen.findByText('"a.html" exists already there, so it is called "a (2).html" now.')).toBeTruthy()
  expect(screen.queryByText(/old version/)).toBeNull()
})

test('after an error, both lists are read again', async () => {
  replaced('srv/index.html')
  // Time stands still, so nothing is tried again by itself.
  vi.spyOn(Date, 'now').mockReturnValue(Date.now())
  const trash = store.client.trash.bind(store.client)
  store.client.trash = async () => {
    throw new EngineError({ code: 'internal', message: 'broken', retryable: false })
  }
  show()
  await screen.findByText('The trash could not be read')
  store.client.trash = trash
  await press('Try again')
  await waitFor(() => expect(tabs()).toEqual(['Deleted0', 'Replaced1']))
})

test('the list follows a copy that replaces files while it runs', async () => {
  show()
  expect(await screen.findByText('The trash is empty')).toBeTruthy()
  await waitFor(() => expect(tabs()).toEqual(['Deleted0', 'Replaced0']))
  const read = vi.spyOn(store.client, 'trash')
  act(() => void replaceFiles(['a.html', 'b.html']))
  await work()
  await waitFor(() => expect(tabs()).toEqual(['Deleted0', 'Replaced2']))
  await open('Replaced')
  await row('a\\.html')
  // Which one is open changes nothing about that.
  act(() => void replaceFiles(['c.html']))
  await work()
  await row('c\\.html')
  // Nothing was deleted, and a long trash takes the engine some time.
  expect(new Set(read.mock.calls.map(([query]) => query?.replaced))).toEqual(new Set([true]))
})

/** So many new old versions come, and the list has them. */
async function more(count: number) {
  const before = fake.trash.page({ replaced: true }, null).totals?.things ?? 0
  for (let n = 0; n < count; n++) replaced(`srv/new/${before + n}.html`)
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  await waitFor(() => expect(tabs()).toContain(`Replaced${before + count}`))
}

test('what is selected stays selected, however many new old versions come', async () => {
  for (let n = 0; n < 150; n++) replaced(`srv/${n}.html`)
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await row('149')
  act(() => screen.getByRole('grid').focus())
  await user.keyboard('{Control>}a{/Control}')
  await user.hover(button('Put back'))
  await more(120)
  expect(screen.getByText(/^150 of 270 /)).toBeTruthy()
  // The pointer is on a row far above them.
  await user.hover(await row('269'))
  await more(200)
  expect(screen.getByText(/^150 of 470 /)).toBeTruthy()
  await press('Put back')
  await waitFor(() => expect(fake.transfers.list()[0]?.operation).toBe('restore'))
  expect(fake.transfers.list()[0]?.sources).toHaveLength(150)
})

test('an entry whose details are open does not count as gone when many new ones come', async () => {
  replaced('srv/a.html')
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  await user.dblClick(await row('a\\.html'))
  const dialog = screen.getByRole('dialog', { name: 'a.html' })
  await user.hover(within(dialog).getByRole('button', { name: 'Put back' }))
  await more(250)
  expect(dialog.textContent).not.toContain('It is not in the trash any more.')
  await answer('Put back')
  await waitFor(() => expect(fake.transfers.list()[0]).toMatchObject({ operation: 'restore', sources: [{ path: 'srv/a.html' }] }))
})

test('only what can change the trash is a sign to read it again', () => {
  const running = { state: 'active' as const, finished_at: null }
  // Such a copy changes several times in a second, and the trash stays the same.
  const plain = (done: number) => signsOf([aTransfer({ ...running, files: counts(9, done) })], 'replaced')
  expect(plain(1)).toBe(plain(2))
  const copy = (done: number, old: number, tab: Tab) =>
    signsOf([aReplacing({ ...running, files: counts(9, done, 0, 0, { replaced: old }) })], tab)
  expect(copy(1, 1, 'replaced')).toBe(copy(2, 1, 'replaced'))
  expect(copy(2, 1, 'replaced')).not.toBe(copy(2, 2, 'replaced'))
  expect(copy(2, 1, 'deleted')).toBe(copy(2, 2, 'deleted'))
  for (const tab of ['deleted', 'replaced'] as const) {
    expect(signsOf([aDelete({ files: counts(3, 1) })], tab)).not.toBe(signsOf([aDelete({ files: counts(3, 2) })], tab))
  }
})

test('whoever comes back to a list finds as much of it as before, also when it is read again', async () => {
  for (const [name] of Object.entries(files(650, (n) => `${n}.html`, 10))) replaced(`srv/${name}`)
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  const grid = () => screen.findByRole('grid', { name: 'Trash' })
  for (const count of ['202', '402', '602', '651']) {
    await waitFor(async () => expect((await grid()).getAttribute('aria-rowcount')).toBe(count))
    act(() => screen.getByRole('grid').focus())
    if (count !== '651') await user.keyboard('{End}')
  }
  await open('Deleted')
  await screen.findByText('Nothing that was deleted is in the trash')
  await open('Replaced')
  const read = vi.spyOn(fake.trash, 'page')
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  // The list that is not shown has only one page.
  await waitFor(() => expect(read.mock.calls.filter(([filter]) => filter.replaced)).toHaveLength(4))
  expect((await grid()).getAttribute('aria-rowcount')).toBe('651')
})

test('the rows stay in the list while a copy puts very many new ones above them', async () => {
  for (const [name] of Object.entries(files(450, (n) => `${n}.html`, 10))) replaced(`srv/${name}`)
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  const target = () => row('440')
  const place = async () => Number.parseInt((await target()).style.top, 10) - screen.getByRole('grid').scrollTop
  const before = await place()
  fireEvent.pointerEnter(await target())
  for (const part of ['x', 'y']) {
    for (let n = 0; n < 150; n++) replaced(`srv/${part}${n}`)
    act(() => void document.dispatchEvent(new Event('visibilitychange')))
    await waitFor(() => expect(tabs()[1]).toBe(`Replaced${part === 'x' ? 600 : 750}`))
    expect(await place()).toBe(before)
  }
  // At the top, and with the pointer somewhere else, the new ones come into sight.
  fireEvent.pointerLeave(await target())
  await waitFor(() => expect(screen.getByRole('grid').scrollTop).toBe(0))
  expect(rows()[0]).toBe('y149')
})

test('the list that nobody looks at is not read to its end again and again', async () => {
  for (const [name] of Object.entries(files(450, (n) => `${n}.html`, 10))) replaced(`srv/${name}`)
  act(() => navigate('trash', { show: 'replaced' }))
  show()
  const grid = await screen.findByRole('grid', { name: 'Trash' })
  await waitFor(() => expect(grid.getAttribute('aria-rowcount')).toBe('202'))
  act(() => grid.focus())
  await user.keyboard('{End}')
  await waitFor(() => expect(grid.getAttribute('aria-rowcount')).toBe('402'))
  await open('Deleted')
  const asked: string[] = []
  const trash = store.client.trash.bind(store.client)
  store.client.trash = (query, signal) => {
    asked.push(`${query?.replaced} ${query?.cursor}`)
    return trash(query, signal)
  }
  act(() => void deleted('srv/plan.txt'))
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  await row('plan')
  await waitFor(() => expect(asked.toSorted()).toEqual(['false null', 'true null']))
})
