import { act, createEvent, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Activity } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, file, find, folder } from '../../fake/tree'
import { memorySession, signedIn } from '../../test/engine'

const backup = 'c_k3v7m2q9ab4x'
const media = 'c_w5t2hn6p3rzd'
const website = 'c_h8d3k6v9n2qs'
const printShop = 'c_p2f6s3u7k4vb'
const nas = 'c_z3m5x7c2h6fq'
const documents = 'local:home/user/Documents'
const webServer = 'c_a6n3g5z2wq7t'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

function Page({ isHidden = false }: { isHidden?: boolean }) {
  return (
    <EngineProvider store={store}>
      <Activity mode={isHidden ? 'hidden' : 'visible'}>
        <FilesScreen />
      </Activity>
      <Toasts />
    </EngineProvider>
  )
}
const go = (left: string, right = 'local:srv') => act(() => navigate('files', { left, right }, { replace: true }))
function show(left: string, right?: string) {
  go(left, right)
  return render(<Page />)
}

type SideName = 'Left' | 'Right'
const pane = (side: SideName) => within(screen.getByRole('region', { name: `${side} pane` }))
const row = (side: SideName, name: string) => pane(side).findByRole('row', { name: new RegExp(`^${name}(?! \\(\\d)`) })
const button = (side: SideName, name: RegExp | string) => pane(side).getByRole('button', { name })
const names = (side: SideName) =>
  pane(side)
    .queryAllByRole('row')
    .slice(1)
    .map((each) => each.querySelector('bdi')?.textContent)
const field = (side: SideName = 'Left') => pane(side).getByRole('searchbox')
/** What stands above the hits, and below them. */
const bar = (side: SideName = 'Left') => pane(side).getByRole('region', { name: 'Search' })
const notes = (side: SideName = 'Left') => pane(side).getByRole('region', { name: 'Notes' })
const says = (text: string | RegExp) =>
  waitFor(() => expect(`${bar().textContent} ${pane('Left').queryByRole('region', { name: 'Notes' })?.textContent}`).toMatch(text))
const hasEnded = (side: SideName = 'Left') => waitFor(() => button(side, 'Search again'))
const address = () => Object.fromEntries(new URLSearchParams(window.location.search))
const list = () => fake.transfers.list()
const line = (name: string) => screen.findByRole('group', { name })
async function choose(side: SideName, name: string, item: RegExp | string) {
  await user.pointer({ keys: '[MouseRight]', target: await row(side, name) })
  await user.click(screen.getByRole('menuitem', { name: item }))
}
/** Lets the transfers work, and the page hear of it. */
async function work(seconds: number) {
  await act(async () => {
    for (let n = 0; n < seconds; n++) fake.transfers.step(1)
  })
}

function node(connection: string, path: string): FakeFolder {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  const found = tree && find(tree, path)
  if (found?.kind !== 'folder') throw new Error(`no folder ${path}`)
  return found
}
/** Some folders with files of the same names. */
function reports() {
  const put = (name: string, child: ReturnType<typeof folder>) => node('local', 'srv').children.set(name, child)
  put('2024', folder({ 'report.pdf': file(1_000), old: folder({ 'report.pdf': file(300), '.report.swp': file(10) }) }))
  put('2025', folder({ 'report.pdf': file(2_000), 'reports.txt': file(7) }))
  put('reports', folder({ 'Report 1.pdf': file(50) }))
}

/** Types a text and searches for it with the keys. */
async function search(text: string, side: SideName = 'Left') {
  await waitFor(() => expect(names(side)).not.toEqual([]))
  await user.clear(field(side))
  await user.type(field(side), `${text.replaceAll(/[{[]/g, '$&$&')}{Shift>}{Enter}{/Shift}`)
}

test('the filter can also search all folders below, and shows where each hit is', async () => {
  reports()
  show('local:srv', `${backup}:`)
  await row('Left', '2024')
  expect(pane('Left').queryByRole('button', { name: 'Search all folders below' })).toBeNull()
  await user.type(field(), 'report')
  await waitFor(() => expect(names('Left')).toEqual(['reports']))
  await user.click(button('Left', 'Search all folders below'))
  await says('“report” in srv: 6 found, 5 folders read')
  // Folders first, then by name, and those with the same name one below the other.
  const cells = pane('Left').getAllByRole('row').slice(1).map((each) => within(each).getAllByRole('gridcell').slice(0, 3).map((cell) => cell.textContent))
  expect(cells).toEqual([
    ['reports, folder', '(this folder)', ''],
    ['Report 1.pdf', 'reports', '50 B'],
    ['report.pdf', '2024/old', '300 B'],
    ['report.pdf', '2024', '1.00 kB'],
    ['report.pdf', '2025', '2.00 kB'],
    ['reports.txt', '2025', '7 B'],
  ])
  // The keys work in the hits at once.
  expect(document.activeElement).toBe(pane('Left').getByRole('grid'))
  expect(within(bar()).getByRole('status').textContent).toBe('The search has ended. 6 found, 5 folders read.')
  expect(pane('Left').getByText('6 entries · without hidden ones')).toBeTruthy()

  await user.click(pane('Left').getByRole('button', { name: 'Folder' }))
  await user.click(pane('Left').getByRole('button', { name: 'Folder' }))
  expect(pane('Left').getAllByRole('row').slice(2).map((each) => within(each).getAllByRole('gridcell')[1]?.textContent)).toEqual(['reports', '2025', '2025', '2024/old', '2024'])

  // The folder is whole again, and its list has the usual order.
  await user.click(button('Left', 'Back to the folder'))
  await waitFor(() => expect(names('Left')).toEqual(['2024', '2025', 'backup', 'reports']))
  expect(field()).toHaveProperty('value', '')
  expect(document.activeElement).toBe(pane('Left').getByRole('grid'))
})

test('the same text means the same to the filter and to the search', async () => {
  show('local:home/user')
  await user.click(await row('Left', 'Documents'))
  for (const [text, found] of [['calisma', 'Çalışma notları'], ['*.PDF', 'Contract 2020-001.pdf'], ['*.pdf', 'Contract 2020-001.pdf'], ['İğdir', 'ığdır gezisi.txt']] as const) {
    await search(text)
    expect(await row('Left', found)).toBeTruthy()
    await hasEnded()
  }
})

test('the field can hold the next search, and Escape gives the text of this one back', async () => {
  reports()
  show('local:srv')
  await search('report')
  await hasEnded()
  await user.type(field(), 's.txt')
  // The hits stay what they are, and it is offered to look for the new text.
  expect(names('Left')).toHaveLength(6)
  button('Left', 'Search all folders below')
  await user.keyboard('{Escape}')
  expect(field()).toHaveProperty('value', 'report')
  expect(pane('Left').queryByRole('button', { name: 'Search all folders below' })).toBeNull()
  await user.type(field(), 's.txt{Enter}')
  await waitFor(() => expect(names('Left')).toEqual(['reports.txt']))
  // The key for the folder above leads out of the hits first.
  await user.keyboard('{Backspace}')
  await row('Left', 'backup')
  expect(address()['left']).toBe('local:srv')
  await user.keyboard('{Backspace}')
  await row('Left', 'home')
})

test('what could not be read is counted and named, and nobody hears that nothing is there', async () => {
  show(`${backup}:`)
  await search('dataset-1.csv')
  await says('There can be more. 4 folders could not be read, or not completely.')
  await user.click(within(notes()).getByText('Which folders'))
  const reasons = within(notes()).getAllByRole('listitem').map((each) => each.textContent)
  expect(reasons).toContain('private: The server refused access to the folder "private".')
  expect(reasons).toHaveLength(4)

  await search('no such thing')
  expect(await pane('Left').findByRole('heading', { name: 'Nothing was found, but there can be something' })).toBeTruthy()
  expect(pane('Left').getByText(/^4 folders could not be read/)).toBeTruthy()
  // More folders than the engine names.
  for (let n = 0; n < 150; n++) node(backup, 'photos').children.set(`secret ${n}`, folder({}, { fails: ['remote_denied', 'no'] }))
  await user.click(button('Left', 'Search again'))
  await waitFor(() => expect(pane('Left').getByText(/^154 folders could not be read/)).toBeTruthy())
  expect(pane('Left').getByText('And 54 more.')).toBeTruthy()

  go(`${printShop}:`)
  await search('poster')
  await says('There can be more. This server never says whether a list is complete.')
})

test('hidden entries are left out as in the folder, and a click searches them too', async () => {
  reports()
  show('local:srv')
  await search('swp')
  expect(await pane('Left').findByRole('heading', { name: 'Nothing here or below fits “swp”' })).toBeTruthy()
  expect(pane('Left').getByText('Hidden files and folders were left out.')).toBeTruthy()
  await user.click(button('Left', 'Search hidden ones too'))
  await row('Left', '\\.report\\.swp')
  expect(pane('Left').getByText('1 entry')).toBeTruthy()
  expect(button('Left', 'Show hidden entries').getAttribute('aria-pressed')).toBe('true')
})

test('it stops when somebody says so, and what was found stays', async () => {
  fake.walks.pace = 1
  show(`${backup}:`)
  await search('a')
  await row('Left', 'daily')
  await user.click(button('Left', 'Stop'))
  await says('There can be more. You have stopped it.')
  expect(names('Left')).toContain('daily')
  await waitFor(() => expect(fake.walks.all).toHaveLength(0))
  expect(document.activeElement).toBe(pane('Left').getByRole('grid'))
})

test('of two searches in a row, only the last one is left', async () => {
  reports()
  fake.delay = 15
  show('local:srv')
  await search('old')
  await search('report')
  await search('txt')
  await says('“txt” in srv: 1 found')
  await hasEnded()
  expect(names('Left')).toEqual(['reports.txt'])
  await waitFor(() => expect(fake.walks.all).toHaveLength(0))
})

test('an object store is asked for no more folders before the user has said so', async () => {
  fake.walks.mostRequests = 4 // the root is one, "assets" three more
  show(`${website}:`)
  await search('page-1.html')
  await says('This has sent 5 requests, and the service may charge for them. Go on?')
  expect(names('Left')).toEqual([])
  expect(pane('Left').queryByText(/^Nothing here or below/)).toBeNull()
  const before = fake.walks.all[0]?.numbers.folders
  await new Promise((resolve) => setTimeout(resolve, 700)) // it is asked for all the time
  expect(fake.walks.all[0]?.numbers.folders).toBe(before)
  await user.click(button('Left', 'Go on'))
  await row('Left', 'page-1.html')
  await hasEnded()
  expect(pane('Left').queryByRole('region', { name: 'Notes' })).toBeNull()

  await user.click(button('Left', 'Search again'))
  await says('Go on?')
  await user.click(button('Left', 'Stop'))
  expect(await pane('Left').findByRole('heading', { name: 'Nothing was found, but there can be something' })).toBeTruthy()
})

test('a server that is away is waited for, and one that wants something gets it here', async () => {
  const connection = fake.connections.find(({ id }) => id === backup)
  if (!connection) throw new Error('no connection')
  fake.walks.pace = 1
  show(`${backup}:`)
  await search('IMG')
  await waitFor(() => expect(fake.walks.all).toHaveLength(1))
  connection.fails = ['remote_unreachable', 'cannot connect to 192.0.2.10:22: no route to host']
  await says('Waiting: Cannot connect to 192.0.2.10:22: no route to host.')
  connection.fails = ['remote_auth_failed', 'the password is wrong']
  expect(await within(notes()).findByRole('button', { name: 'Open Connections' })).toBeTruthy()
  delete connection.fails
  connection.key = { address: '192.0.2.10:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:q8Zr1hT0sVwJmP4nXcD7eLkYbU2fGa9oRiN5tM3xWvE' }
  await user.click(await within(notes()).findByRole('button', { name: 'Review the server key' }))
  fake.walks.pace = Number.POSITIVE_INFINITY
  await user.click(await screen.findByRole('button', { name: 'Trust this key' }))
  await says('520 found')
  await hasEnded()
  expect(pane('Left').queryByRole('alert')).toBeNull()
})

test('a search whose connection was changed meanwhile says that, and not that it has waited', async () => {
  const connection = fake.connections.find(({ id }) => id === backup)
  if (!connection) throw new Error('no connection')
  fake.walks.pace = 0
  show(`${backup}:`)
  await search('IMG')
  await waitFor(() => expect(fake.walks.all).toHaveLength(1))
  connection.fails = ['changed', 'This connection was changed meanwhile and can lead to other files. Begin again.']
  fake.walks.giveUp()
  expect(await pane('Left').findByText(/^This connection was changed meanwhile and can lead to other files\. Begin again\. 1 folder could not be read/)).toBeTruthy()
  expect(pane('Left').queryByText(/for too long/)).toBeNull()
})

test('a search that cannot begin says why, and one that has waited too long says what is missing', async () => {
  show(`${nas}:`)
  expect(await pane('Left').findByText('The server cannot be reached')).toBeTruthy()
  await user.type(field(), 'x{Shift>}{Enter}{/Shift}')
  await says('Waiting: Cannot connect to 192.0.2.80:445')
  fake.walks.giveUp()
  expect(await pane('Left').findByRole('heading', { name: 'Nothing was found, but there can be something' })).toBeTruthy()
  expect(pane('Left').getByText(/^It has waited for too long\. Cannot connect.* 1 folder could not be read/)).toBeTruthy()

  for (let n = 0; n < 16; n++) fake.walks.start({ at: [{ connection: nas, path: '' }], count: true })
  await user.click(button('Left', 'Search again'))
  expect(await pane('Left').findByRole('heading', { name: 'The search has not begun' })).toBeTruthy()
  expect(pane('Left').getByText(/^There are 16 searches and countings already/)).toBeTruthy()
  fake.walks.forget()
  await user.click(button('Left', 'Try again'))
  await says('Waiting: Cannot connect')
  // Then the engine is started again. That is why it has ended, and not the server.
  fake.walks.forget()
  expect(await pane('Left').findByText(/^This search or counting is over: .* started again\.$/)).toBeTruthy()
})

test('an engine that was started again does not know the search any more', async () => {
  fake.walks.pace = 1
  show(`${backup}:`)
  await search('daily')
  await row('Left', 'daily')
  fake.walks.forget()
  await says(/There can be more\. This search or counting is over: .*the engine was started again\./)
  expect(names('Left')).toEqual(['daily'])
})

test('it goes on while another screen is open, and stops when the pane shows another folder', async () => {
  fake.walks.pace = 1
  const { rerender } = show(`${backup}:`)
  await search('*')
  await row('Left', 'daily')
  rerender(<Page isHidden />)
  await waitFor(() => expect(fake.walks.all[0]?.numbers.folders).toBeGreaterThan(3))
  rerender(<Page />)
  expect(bar().textContent).toContain('Stop')
  await user.dblClick(await row('Left', 'photos'))
  await row('Left', '2023 Garden')
  await waitFor(() => expect(fake.walks.all).toHaveLength(0))
  expect(field()).toHaveProperty('value', '')

  // The button for that leads back to the hits, and to the row that was left.
  await user.click(button('Left', 'Back'))
  await says('There can be more. It has stopped because you have opened another folder.')
  const current = pane('Left').getByRole('grid').getAttribute('aria-activedescendant') ?? ''
  expect(document.getElementById(current)?.textContent).toContain('photos')
  expect(names('Left')).toContain('daily')
  // Whoever chooses the folder sees the folder.
  await user.click(button('Left', 'Forward'))
  await row('Left', '2023 Garden')
  await user.click(within(pane('Left').getByRole('navigation', { name: 'Folder' })).getByRole('button', { name: 'Backup server' }))
  await row('Left', 'very slow')
  expect(pane('Left').queryByRole('region', { name: 'Search' })).toBeNull()
})

test('a hit leads to its folder, and is selected there', async () => {
  reports()
  show('local:srv')
  await search('reports.txt')
  await choose('Left', 'reports.txt', 'Go to its folder')
  await row('Left', 'report.pdf')
  expect(address()['left']).toBe('local:srv/2025')
  await waitFor(() => expect(within(pane('Left').getByRole('grid')).getByRole('row', { selected: true }).textContent).toContain('reports.txt'))
  expect(document.activeElement).toBe(pane('Left').getByRole('grid'))

  // One in the folder of the search itself: that takes the place of the hits.
  await user.click(button('Left', 'Folder above'))
  await search('reports')
  await choose('Left', 'reports(?!\\.)', 'Go to its folder')
  await row('Left', 'backup')
  await waitFor(() => expect(within(pane('Left').getByRole('grid')).getByRole('row', { selected: true }).textContent).toContain('reports'))
  expect(pane('Left').queryByRole('region', { name: 'Search' })).toBeNull()
})

test('a hit in a long folder is in sight when somebody goes to it, also if the folder was known already', async () => {
  show(`${backup}:photos/2023 Garden`)
  await search('IMG_00400')
  await hasEnded()
  await choose('Left', 'IMG_00400', 'Go to its folder')
  const chosen = await row('Left', 'IMG_00400')
  expect(chosen.getAttribute('aria-selected')).toBe('true')
  expect(pane('Left').getByRole('grid').getAttribute('aria-activedescendant')).toBe(chosen.id)
  // Whoever goes on and comes back does not begin there again.
  await user.click(button('Left', 'Folder above'))
  await waitFor(() => expect(address()['left']).toBe(`${backup}:photos`))
  await user.dblClick(await row('Left', '2023 Garden'))
  const first = await row('Left', 'IMG_00001')
  await waitFor(() => expect(pane('Left').getByRole('grid').getAttribute('aria-activedescendant')).toBe(first.id))
})

test('a link to the folder that was searched shows the folder and not the hits', async () => {
  reports()
  show(documents, 'local:srv')
  await search('reports.txt', 'Right')
  await hasEnded('Right')
  expect(names('Right')).toEqual(['reports.txt'])
  act(() => navigate('files', { right: 'local:srv' }))
  await row('Right', 'backup')
  expect(pane('Right').queryByRole('region', { name: 'Search' })).toBeNull()
})

test('a link that names both panes shows the folder in each of them, and the back button still leads to the hits', async () => {
  reports()
  show('local:srv', documents)
  await search('reports.txt')
  await hasEnded()
  // As "Open in Files" makes it for a connection with a folder for downloads.
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:photos`, side: 'right' }))
  await row('Right', '2023 Garden')
  await row('Left', 'backup')
  expect(pane('Left').queryByRole('region', { name: 'Search' })).toBeNull()

  await search('reports.txt')
  await hasEnded()
  act(() => navigate('files', { left: 'local:srv', right: documents }))
  await row('Right', 'empty.txt')
  expect(names('Left')).toEqual(['reports.txt'])
})

test('hits from many folders are copied at once, and what is in a folder goes along with it', async () => {
  reports()
  show('local:srv', `${backup}:daily`)
  await search('report')
  await hasEnded()
  await user.keyboard('{Control>}a{/Control}')
  expect(pane('Left').getByText('1 folder and 5 files selected, 3.36 kB without the folders')).toBeTruthy()
  await user.click(button('Left', /^Copy to/))
  await waitFor(() => expect(list()).toHaveLength(1))
  expect(list()[0]?.sources.map(({ path }) => path)).toEqual(['srv/reports', 'srv/2024/old/report.pdf', 'srv/2024/report.pdf', 'srv/2025/report.pdf', 'srv/2025/reports.txt'])
  // What is on its way is not selected any more.
  await waitFor(() => expect(within(pane('Left').getByRole('grid')).queryAllByRole('row', { selected: true })).toEqual([]))
})

test('nothing is moved into the folder that it is in', async () => {
  reports()
  show('local:srv', 'local:srv/2025')
  await search('report')
  await hasEnded()
  await user.click(await row('Left', 'reports.txt'))
  await user.click(button('Left', /^Move to/))
  expect(await screen.findByText('The files are in this folder already.')).toBeTruthy()
  await user.keyboard('{Control>}')
  await user.click(await row('Left', 'Report 1.pdf'))
  await user.keyboard('{/Control}')
  await user.click(button('Left', /^Move to/))
  expect(await screen.findByText('"reports.txt" is in this folder already. Leave it out to move the others.')).toBeTruthy()
  expect(list()).toEqual([])
})

test('what was deleted stays in sight as deleted, and is a normal hit again when it is back', async () => {
  reports()
  show('local:srv', `${backup}:daily`)
  await search('report')
  await hasEnded()
  const reportsFolder = () => row('Left', 'reports(?!\\.)')
  await user.click(await reportsFolder())
  await user.keyboard('{Delete}')
  await waitFor(async () => expect((await reportsFolder()).textContent).toContain('being deleted'))
  // And so is what is in it.
  expect((await row('Left', 'Report 1.pdf')).textContent).toContain('being deleted')
  await work(5)
  await waitFor(async () => expect((await reportsFolder()).textContent).toMatch(/, deleted/))
  // Nothing takes it along any more, also when nobody can see the transfer.
  await user.click(await screen.findByRole('grid', { name: /srv/ }))
  await user.keyboard('{Control>}a{/Control}')
  expect(pane('Left').getByText('4 files of 6 entries selected, 3.31 kB')).toBeTruthy()
  await user.click(within(await line('Last deletion')).getByRole('button', { name: 'Put back' }))
  await work(5)
  await waitFor(async () => expect((await reportsFolder()).textContent).not.toContain('deleted'))
  expect((await row('Left', 'Report 1.pdf')).textContent).not.toContain('deleted')
})

test('what was deleted is no normal hit after a look into another folder, also when the transfer is off the list', async () => {
  reports()
  show('local:srv', `${backup}:daily`)
  const lookAway = async (meanwhile: () => Promise<unknown>) => {
    await user.dblClick(await row('Left', '2024'))
    await row('Left', 'old')
    await meanwhile()
    await user.click(button('Left', 'Back'))
  }
  const clear = () => act(() => store.clearTransfers())
  node('local', 'srv/2025').children.set('reports 2024.txt', file(8))
  await search('2024')
  await hasEnded()
  await user.click(await row('Left', 'reports 2024.txt'))
  await user.keyboard('{Delete}')
  await work(5)
  const isDeleted = () => waitFor(async () => expect((await row('Left', 'reports 2024.txt')).textContent).toMatch(/, deleted/))
  await isDeleted()
  await lookAway(clear)
  await isDeleted()
  await lookAway(async () => {})
  await isDeleted()
  await user.click(await row('Left', 'reports 2024.txt'))
  expect(button('Left', /^Delete/)).toHaveProperty('disabled', true)
})

test('what was deleted before the search is a normal hit, also if the page hears of the deletion only later', async () => {
  reports()
  await store.client.createTransfer({ operation: 'delete', sources: [{ connection: 'local', path: 'srv/2025/reports.txt', kind: 'file' }] })
  await work(5)
  node('local', 'srv/2025').children.set('reports.txt', file(8))
  // The page is loaded again.
  store.stop()
  store = new EngineStore({ session: memorySession(), fetch: fake.fetch, retryFirst: 5, retryMost: 20 })
  let answer = () => {}
  const isSlow = new Promise<void>((resolve) => (answer = resolve))
  const real = store.client.transfers.bind(store.client)
  vi.spyOn(store.client, 'transfers').mockImplementation(async (signal) => {
    await isSlow
    return real(signal)
  })
  await store.signIn(fake.ticket())
  show('local:srv', `${backup}:daily`)
  await search('reports')
  await hasEnded()
  expect(store.getState().transfers.data).toBeNull()
  await act(async () => answer())
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  expect((await row('Left', 'reports\\.txt')).textContent).not.toContain('deleted')
  // One that comes after that counts.
  await user.click(await row('Left', 'reports\\.txt'))
  await user.keyboard('{Delete}')
  await work(5)
  await waitFor(async () => expect((await row('Left', 'reports\\.txt')).textContent).toMatch(/, deleted/))
})

test('what was deleted through another connection to the same folder is no normal hit either, until it is back', async () => {
  node(backup, '').children.set('desk', folder({ 'report 7.txt': file(8), 'report 8.txt': file(8) }))
  const { id: desk } = await store.createConnection({ label: 'Desk', type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'desk' }] })
  show(`${backup}:`, `${desk}:`)
  await search('report 7')
  await hasEnded()
  await user.click(await row('Right', 'report 7.txt'))
  await user.keyboard('{Delete}')
  const hit = () => row('Left', 'report 7.txt')
  await waitFor(async () => expect((await hit()).textContent).toContain('being deleted'))
  await work(5)
  await waitFor(async () => expect((await hit()).textContent).toMatch(/, deleted/))
  await user.click(within(await line('Last deletion')).getByRole('button', { name: 'Put back' }))
  await work(5)
  await waitFor(async () => expect((await hit()).textContent).not.toContain('deleted'))

  // It does not come back with the end of the other connection.
  await user.click(await row('Right', 'report 7.txt'))
  await user.keyboard('{Delete}')
  await work(5)
  await waitFor(async () => expect((await hit()).textContent).toMatch(/, deleted/))
  act(() => navigate('files', { left: `${backup}:`, right: 'local:srv' }))
  await act(() => store.deleteConnection(desk, true))
  await waitFor(() => expect(store.getState().connections.data?.some(({ id }) => id === desk)).toBe(false))
  expect((await hit()).textContent).toMatch(/, deleted/)
})

test('a deletion that did not work, or that nobody knows of any more, leaves a doubt and no lie', async () => {
  reports()
  const { children } = node('local', 'srv/2024')
  const chosen = file(1)
  children.set('report new.txt', chosen)
  show('local:srv', `${backup}:daily`)
  await search('report')
  await hasEnded()
  children.set('report new.txt', file(2)) // somebody writes on, and the engine leaves alone what is not the same any more
  await user.click(await row('Left', 'report new.txt'))
  await user.keyboard('{Control>}')
  await user.click(await row('Left', 'reports.txt'))
  await user.keyboard('{/Control}{Delete}')
  await work(5)
  await waitFor(async () => expect((await row('Left', 'report new.txt')).textContent).toContain('perhaps deleted'))
  expect((await row('Left', 'reports.txt')).textContent).toContain('perhaps deleted')
  await user.click(button('Left', 'Search again'))
  await waitFor(() => expect(names('Left')).not.toContain('reports.txt'))
  expect((await row('Left', 'report new.txt')).textContent).not.toContain('deleted')
  await hasEnded()
  // The same deletion once more. It had ended before this search, and has a new end.
  children.set('report new.txt', chosen)
  act(() => void fake.transfers.control(list()[0]?.id ?? '', 'retry'))
  await work(5)
  await waitFor(async () => expect((await row('Left', 'report new.txt')).textContent).toContain(', deleted'))
})

test('in the hits nothing is made or named, because nobody sees in which folder', async () => {
  reports()
  show('local:srv', 'local:srv/2025')
  await search('report')
  await hasEnded()
  await user.click(await row('Left', 'reports.txt'))
  expect(button('Left', 'New folder')).toHaveProperty('disabled', true)
  expect(button('Left', 'Rename')).toHaveProperty('disabled', true)
  await user.keyboard('{F7}{F2}')
  expect(screen.queryByRole('dialog')).toBeNull()

  // Next to the hits a drop goes nowhere, and into a folder among them it does.
  const data = { types: [] as string[], setData: (type: string) => void data.types.push(type), setDragImage: () => {}, effectAllowed: '', dropEffect: '' }
  const send = (name: 'dragStart' | 'dragOver' | 'drop', on: Element) => {
    const event = createEvent[name](on, { dataTransfer: data })
    fireEvent(on, event)
    return event.defaultPrevented
  }
  send('dragStart', await row('Right', 'report.pdf'))
  expect(send('dragOver', pane('Left').getByRole('grid'))).toBe(false)
  expect(send('dragOver', await row('Left', 'reports(?!\\.)'))).toBe(true)
  send('drop', await row('Left', 'reports(?!\\.)'))
  await waitFor(() => expect(list()[0]?.target).toEqual({ connection: 'local', path: 'srv/reports' }))
  await work(5)

  // But not into one that is gone, whose row is still there.
  await user.click(await row('Left', 'reports(?!\\.)'))
  await user.keyboard('{Delete}')
  await work(5)
  await waitFor(async () => expect((await row('Left', 'reports(?!\\.)')).textContent).toContain(', deleted'))
  send('dragStart', await row('Right', 'report.pdf'))
  expect(send('dragOver', await row('Left', 'reports(?!\\.)'))).toBe(false)
})

test('everything that is selected includes what is still to be found', async () => {
  fake.walks.pace = 1
  show(`${backup}:photos`, `${backup}:daily`)
  await search('Garden')
  await row('Left', '2023 Garden')
  fake.walks.pace = 0
  await user.click(button('Left', 'Back to the folder'))
  fake.walks.pace = 1
  await search('*')
  await row('Left', '2023 Garden')
  fake.walks.pace = 0
  await user.keyboard('{Control>}a{Enter}{/Control}')
  expect(await screen.findByText('You have selected everything, but the search still goes on. Copy it when the list is complete.')).toBeTruthy()
  fake.walks.pace = 1
  await hasEnded()
  expect(pane('Left').getByText(/^1 folder and 520 files selected/)).toBeTruthy()
  expect(list()).toEqual([])
})

test('names and messages from outside are shown as they are', async () => {
  node('local', 'srv').children.set('gpj\u202e', folder({ 'a\u202efdp.exe': file(1), z: folder({}, { fails: ['remote_denied', 'no\u202e'] }) }))
  show('local:srv')
  await search('a\u202e')
  await says('“a\\u202e” in srv: 1 found')
  expect((await row('Left', 'a\\\\u202efdp\\.exe')).textContent).toContain('gpj\\u202e')
  await user.click(within(notes()).getByText('Which folders'))
  expect(within(notes()).getByRole('listitem').textContent).toBe('gpj\\u202e/z: No\\u202e.')
})

test('a new server key can be the reason from the start', async () => {
  show(`${webServer}:`)
  await user.type(field(), 'index{Shift>}{Enter}{/Shift}')
  await user.click(await within(notes()).findByRole('button', { name: 'Review the server key' }))
  await user.click(await screen.findByRole('button', { name: 'Trust this key' }))
  expect(await row('Left', 'index.html')).toBeTruthy()
})

// ---- The sizes of folders

const sizeOf = async (name: string, side: SideName = 'Left') => {
  const cells = within(await row(side, name)).getAllByRole('gridcell')
  return cells[cells.length - 2]
}

test('the size of a folder stands in its row until the list is read again', async () => {
  reports()
  show('local:srv', `${backup}:daily`)
  await choose('Left', '2024', 'Work out the size')
  await waitFor(async () => expect((await sizeOf('2024'))?.textContent).toBe('1.31 kB. 3 files and 1 folder.'))
  expect(pane('Left').getByText('1 folder of 4 entries selected, 1.31 kB')).toBeTruthy()
  // One of them alone says nothing about the others.
  await user.keyboard('{Control>}a{/Control}')
  expect(pane('Left').getByText('4 folders selected')).toBeTruthy()
  await user.click(button('Left', 'Reload'))
  await waitFor(async () => expect((await sizeOf('2024'))?.textContent).toBe(''))
  expect(fake.walks.all).toEqual([])
})

test('what was found in a selected folder counts once', async () => {
  node('local', 'srv').children.set('2024', folder({ '2024.zip': file(1_000_000) }))
  show('local:srv')
  await search('2024')
  await hasEnded()
  await choose('Left', '2024(?!\\.)', 'Work out the size')
  await waitFor(async () => expect((await sizeOf('2024(?!\\.)'))?.textContent).toMatch(/^1\.00 MB/))
  await user.click(await row('Left', '2024(?!\\.)'))
  await user.keyboard('{Control>}a{/Control}')
  expect(pane('Left').getByText('1 folder and 1 file selected, 1.00 MB')).toBeTruthy()
})

test('a size that is not whole says so, and why', async () => {
  show(`${backup}:`)
  await row('Left', 'private')
  await user.click(await row('Left', 'daily'))
  await user.keyboard('{Control>}a{/Control}')
  await choose('Left', 'daily', 'Work out the sizes of 8 folders')
  const text = async (name: string) => (await sizeOf(name))?.textContent
  await waitFor(async () => expect(await text('links')).toMatch(/^at least \d.* MB\. 12 files and 0 folders\. 1 folder could not be read, or not completely\. 3 entries are left out/))
  await waitFor(async () => expect(await text('private')).toBe('–. 1 folder could not be read, or not completely. The server refused access to the folder "private".'))
  await waitFor(async () => expect(await text('daily')).toMatch(/^\d+ GB\. 90 files and 0 folders\.$/))
  expect(pane('Left').getByText(/^8 folders selected, at least \d/)).toBeTruthy()

  node(backup, 'photos').children.set('locked', folder({}, { fails: ['remote_denied', 'no'] }))
  await user.click(await row('Left', 'photos'))
  await choose('Left', 'photos', 'Work out the size')
  await waitFor(async () => expect(await text('photos')).toMatch(/^at least .* 520 files and 1 folder\. 1 folder could not be read, or not completely\. “locked”: No\.$/))
})

test('files without a size are not taken for empty ones, and an FTP server proves nothing', async () => {
  show('c_7yq4d2xj5mce:')
  await choose('Left', 'Shared', 'Work out the size')
  await waitFor(async () => expect((await sizeOf('Shared'))?.textContent).toMatch(/^at least 0 B\. 1 file and 0 folders\. Nobody knows the size of 1 file/))
  node(printShop, '').children.set('jobs', folder({ 'a.pdf': file(1_000) }))
  go(`${printShop}:`)
  await choose('Left', 'jobs', 'Work out the size')
  await waitFor(async () => expect((await sizeOf('jobs'))?.textContent).toBe('at least 1.00 kB. 1 file and 0 folders. This server never says whether a list is complete.'))
})

test('many folders are counted a few at a time, and none any more when the pane leaves', async () => {
  for (let n = 1; n <= 9; n++) node('local', 'srv').children.set(`f${n}`, folder({ a: file(n) }))
  fake.walks.pace = 0
  show('local:srv')
  node('local', 'srv').children.delete('backup')
  await user.click(button('Left', 'Reload'))
  await waitFor(() => expect(names('Left')).toHaveLength(9))
  await user.click(await row('Left', 'f1'))
  await user.keyboard('{Control>}a{/Control}')
  await choose('Left', 'f1', 'Work out the sizes of 9 folders')
  await waitFor(() => expect(fake.walks.all).toHaveLength(4))
  expect((await sizeOf('f9'))?.textContent).toBe('…. This is counted in a moment.')
  // One of those that wait, and one that is counted.
  await user.click(await row('Left', 'f9'))
  await choose('Left', 'f9', 'Stop working out the size')
  expect((await sizeOf('f9'))?.textContent).toBe('')
  await user.click(await row('Left', 'f1'))
  await choose('Left', 'f1', 'Stop working out the size')
  await waitFor(async () => expect((await sizeOf('f1'))?.textContent).toMatch(/^–\. You have stopped it\./))
  await waitFor(() => expect(fake.walks.all).toHaveLength(4))
  fake.walks.pace = 1
  await waitFor(async () => expect((await sizeOf('f8'))?.textContent).toBe('8 B. 1 file and 0 folders.'))
  await waitFor(() => expect(fake.walks.all).toEqual([]))
  // By size, with those of folders.
  await user.click(pane('Left').getByRole('button', { name: 'Size' }))
  await user.click(pane('Left').getByRole('button', { name: 'Size' }))
  expect(names('Left')).toEqual(['f8', 'f7', 'f6', 'f5', 'f4', 'f3', 'f2', 'f1', 'f9'])

  fake.walks.pace = 0
  const start = vi.spyOn(store.client, 'startWalk')
  await user.click(await row('Left', 'f1'))
  await user.keyboard('{Control>}a{/Control}')
  await choose('Left', 'f1', /^Work out the sizes/)
  await waitFor(() => expect(fake.walks.all).toHaveLength(4))
  await user.dblClick(await row('Left', 'f3'))
  await row('Left', 'a')
  await waitFor(() => expect(fake.walks.all).toHaveLength(0))
  expect(start).toHaveBeenCalledTimes(4)
})

test('the question about the cost names the folder, and each one has its own', async () => {
  fake.walks.mostRequests = 1
  node(media, '').children.set('a', folder({ x: folder({ '1': file(5) }) }))
  node(media, '').children.set('b', folder({ x: folder({ '1': file(7) }) }))
  show(`${media}:`)
  await user.click(await row('Left', 'a'))
  await user.keyboard('{Control>}')
  await user.click(await row('Left', 'b'))
  await user.keyboard('{/Control}')
  await choose('Left', 'a', 'Work out the sizes of 2 folders')
  const [first, second] = await waitFor(() => {
    const all = pane('Left').getAllByRole('alert')
    expect(all.map((each) => each.textContent)).toEqual(['a', 'b'].map((name) => `The size of “${name}”: This has sent 1 request, and the service may charge for them. Go on?Go onStop`))
    return all
  })
  if (!first || !second) throw new Error('no questions')
  await user.click(within(first).getByRole('button', { name: 'Go on' }))
  await user.click(within(second).getByRole('button', { name: 'Stop' }))
  await waitFor(async () => expect((await sizeOf('a'))?.textContent).toBe('5 B. 1 file and 1 folder.'))
  expect((await sizeOf('b'))?.textContent).toMatch(/^at least 0 B\. 0 files and 0 folders|^–\. You have stopped it/)
  await waitFor(() => expect(pane('Left').queryAllByRole('alert')).toEqual([]))
})

test('a count that waits for the user asks above the list', async () => {
  const connection = fake.connections.find(({ id }) => id === backup)
  if (!connection) throw new Error('no connection')
  show(`${backup}:`)
  await row('Left', 'daily')
  connection.fails = ['remote_unreachable', 'no route to host']
  await choose('Left', 'daily', 'Work out the size')
  await waitFor(async () => expect((await sizeOf('daily'))?.textContent).toMatch(/^0 B…\. Waiting: No route to host\./))
  connection.fails = ['remote_auth_failed', 'the password is wrong']
  expect(await pane('Left').findByRole('button', { name: 'Open Connections' })).toBeTruthy()

  delete connection.fails
  await waitFor(async () => expect((await sizeOf('daily'))?.textContent).toContain('90 files'))
  expect(pane('Left').queryByRole('alert')).toBeNull()

  // One answer is enough for all, also for a search.
  fake.walks.pace = 0
  await user.keyboard('{Control>}a{/Control}')
  await choose('Left', 'daily', 'Work out the sizes of 8 folders')
  await waitFor(() => expect(fake.walks.all).toHaveLength(4))
  connection.fails = ['remote_auth_failed', 'the password is wrong']
  const waiting = () => pane('Left').getAllByText(/Waiting: The password is wrong\./)
  await waitFor(() => expect(waiting()).toHaveLength(4))
  expect(pane('Left').getAllByRole('button', { name: 'Open Connections' })).toHaveLength(1)
  delete connection.fails
  fake.walks.pace = 1
  await search('daily')
  await says('“daily” in Backup server: 1 found')
  fake.walks.pace = 0
  await choose('Left', 'daily', 'Work out the size')
  await waitFor(() => expect(fake.walks.all).toHaveLength(2))
  connection.fails = ['remote_auth_failed', 'the password is wrong']
  await waitFor(() => expect(waiting()).toHaveLength(1))
  await waitFor(() => expect(within(bar()).getByRole('paragraph').previousElementSibling?.tagName).toBe('svg')) // the search waits too
  expect(pane('Left').getAllByRole('button', { name: 'Open Connections' })).toHaveLength(1)
})
