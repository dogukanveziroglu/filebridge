import { act, createEvent, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, file, find, folder } from '../../fake/tree'
import { formatTime } from '../../lib/format'
import { signedIn } from '../../test/engine'
import styles from './Files.module.css'

// What a search has found, with everything else that the panes can do: the clipboard, second copies, drags, lists as text and
// links. The rows come from many folders, and one can lie in another.

const backup = 'c_k3v7m2q9ab4x'
const website = 'c_h8d3k6v9n2qs'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>
/** The clipboard of the system: what each type of data has. */
let board: Map<string, string>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
  board = new Map()
  document.execCommand = () => press('copy')
  const put = (name: string, child: FakeFolder) => node('local', 'srv').children.set(name, child)
  put('2024', folder({ 'report.pdf': file(1_000), old: folder({ 'report.pdf': file(300) }) }))
  put('2025', folder({ 'report.pdf': file(2_000), 'reports.txt': file(7) }))
  put('reports', folder({ 'Report 1.pdf': file(50) }))
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

/** Sends the event of a key for the clipboard. What the page has written is then on the board. */
function press(type: 'copy' | 'cut' | 'paste'): boolean {
  const written = new Map(type === 'paste' ? board : [])
  const event = new Event(type, { bubbles: true, cancelable: true })
  const clipboardData = {
    get types() {
      return [...written.keys()]
    },
    getData: (kind: string) => written.get(kind) ?? '',
    setData: (kind: string, text: string) => void written.set(kind, text),
  }
  Object.defineProperty(event, 'clipboardData', { value: clipboardData })
  act(() => void document.body.dispatchEvent(event))
  if (type !== 'paste' && event.defaultPrevented) board = written
  return event.defaultPrevented
}

function show(left: string, right: string) {
  act(() => navigate('files', { left, right }, { replace: true }))
  return render(
    <EngineProvider store={store}>
      <FilesScreen />
      <Toasts />
    </EngineProvider>,
  )
}

type SideName = 'Left' | 'Right'
const pane = (side: SideName) => within(screen.getByRole('region', { name: `${side} pane` }))
/** The row with exactly this name, and with `at` the one that was found in this folder. */
const row = (side: SideName, name: string, at?: string) =>
  waitFor(() => {
    const cells = (each: HTMLElement) => within(each).queryAllByRole('gridcell')
    const found = pane(side).getAllByRole('row').find((each) => each.querySelector('bdi')?.textContent === name && (at === undefined || cells(each)[1]?.textContent === at))
    if (!found) throw new Error(`no row ${name} ${at ?? ''}`)
    return found
  })
const grid = (side: SideName) => pane(side).getByRole('grid')
const focus = (side: SideName) => act(() => grid(side).focus())
const isGrey = (each: HTMLElement) => each.classList.contains(styles['leaving'] ?? '')
const isSelected = (each: HTMLElement) => each.getAttribute('aria-selected') === 'true'
const button = (side: SideName, name: RegExp | string) => pane(side).getByRole('button', { name })
const hasEnded = () => waitFor(() => button('Left', 'Search again'))
const address = () => Object.fromEntries(new URLSearchParams(window.location.search))
const list = () => fake.transfers.list()
const wishes = () => list().map(({ operation, on_conflict: rule, sources, target }) => [operation, rule, sources.map(({ path }) => path).join(), target?.path])
const says = async (text: RegExp | string) => {
  const message = await screen.findByText(text)
  await user.click(within(message.parentElement as HTMLElement).getByRole('button', { name: 'Close this message' }))
}
async function choose(target: HTMLElement, item: RegExp | string) {
  await user.pointer({ keys: '[MouseRight]', target })
  await user.click(screen.getByRole('menuitem', { name: item }))
}
async function work(seconds = 5) {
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

async function search(text: string) {
  await waitFor(() => expect(pane('Left').getAllByRole('row').length).toBeGreaterThan(1))
  const field = pane('Left').getByRole('searchbox')
  await user.clear(field)
  await user.type(field, `${text}{Shift>}{Enter}{/Shift}`)
}
/** Selects several rows with the mouse. */
async function select(...rows: Promise<HTMLElement>[]) {
  const [first, ...others] = await Promise.all(rows)
  if (first) await user.click(first)
  await user.keyboard('{Control>}')
  for (const each of others) await user.click(each)
  await user.keyboard('{/Control}')
}

test('what was cut among the hits is marked wherever it is, and goes from many folders at once', async () => {
  show('local:srv', `${backup}:daily`)
  await search('report')
  await hasEnded()
  await select(row('Left', 'reports.txt'), row('Left', 'report.pdf', '2024'))
  expect(press('cut')).toBe(true)
  expect(board.get('text/plain')).toBe('report.pdf\nreports.txt')
  const areCut = async () => [isGrey(await row('Left', 'reports.txt')), isGrey(await row('Left', 'report.pdf', '2024')), isGrey(await row('Left', 'report.pdf', '2025'))]
  expect(await areCut()).toEqual([true, true, false])

  // Nobody sees where a paste would go. What was cut stays cut.
  expect(press('paste')).toBe(true)
  await says('Nothing was pasted, because this pane shows what a search has found, from many folders. Go back to the folder first.')
  await user.pointer({ keys: '[MouseRight]', target: await row('Left', 'reports.txt') })
  expect(screen.getByRole('menuitem', { name: /^Paste/ }).getAttribute('aria-disabled')).toBe('true')
  await user.keyboard('{Escape}')

  // They are the same files for the next search, and in their own folder.
  await user.click(button('Left', 'Search again'))
  await hasEnded()
  expect(await areCut()).toEqual([true, true, false])
  await choose(await row('Left', 'reports.txt'), 'Go to its folder')
  await waitFor(() => expect(address()['left']).toBe('local:srv/2025'))
  await waitFor(async () => expect((await row('Left', 'reports.txt')).textContent).not.toContain('2025'))
  expect(isGrey(await row('Left', 'reports.txt'))).toBe(true)
  expect(isGrey(await row('Left', 'report.pdf'))).toBe(false)
  await user.click(button('Left', 'Back'))
  await hasEnded()

  // The same paths at another connection are other files.
  focus('Right')
  expect(press('paste')).toBe(true)
  await waitFor(() => expect(wishes()).toEqual([['move', 'keep_both', 'srv/2024/report.pdf,srv/2025/reports.txt', 'daily']]))
  await waitFor(async () => expect((await row('Left', 'reports.txt')).textContent).toContain('being moved'))
  await work()
  await waitFor(async () => expect((await row('Left', 'reports.txt')).textContent).toContain(', moved'))
  press('paste')
  await says(/^There is nothing to paste/)

  // Undone, they are normal hits again.
  focus('Left')
  await user.keyboard('{Control>}z{/Control}')
  await waitFor(() => expect(list()).toHaveLength(2))
  await work()
  await waitFor(async () => expect(await areCut()).toEqual([false, false, false]))
  expect((await row('Left', 'report.pdf', '2024')).textContent).not.toContain('moved')
  expect(node('local', 'srv/2024').children.has('report.pdf')).toBe(true)
})

test('a cut into the folder of one of the hits names it, and stays', async () => {
  show('local:srv', 'local:srv/2025')
  await search('report')
  await hasEnded()
  await select(row('Left', 'reports.txt'), row('Left', 'Report 1.pdf'))
  press('cut')
  focus('Right')
  press('paste')
  await says('"reports.txt" is in this folder already. Leave it out to move the others.')
  expect(isGrey(await row('Left', 'Report 1.pdf'))).toBe(true)
  // It is the same file in the other pane, but not if that has the same path at another connection.
  expect(isGrey(await row('Right', 'reports.txt'))).toBe(true)
  node(backup, '').children.set('srv', folder({ 2025: folder({ 'reports.txt': file(7) }) }))
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:srv/2025` }))
  await waitFor(async () => expect(isGrey(await row('Right', 'reports.txt'))).toBe(false))
  act(() => navigate('files', { left: 'local:srv', right: 'local:srv/2025' }))
  await waitFor(async () => expect(isGrey(await row('Right', 'reports.txt'))).toBe(true))
  // Copies are possible, and the one that is there gets a second one.
  await user.click(await row('Left', 'Report 1.pdf'))
  await user.keyboard('{Control>}')
  await user.click(await row('Left', 'reports.txt'))
  await user.keyboard('{/Control}')
  press('copy')
  focus('Right')
  press('paste')
  await waitFor(() => expect(wishes()).toEqual([['copy', 'keep_both', 'srv/reports/Report 1.pdf,srv/2025/reports.txt', 'srv/2025']]))

  // The button of the other pane says into which folder it copies: the one that was searched.
  await user.click(await row('Right', 'report.pdf'))
  await user.click(button('Right', 'Copy to This computer: srv'))
  await waitFor(() => expect(wishes()[0]).toEqual(['copy', 'keep_both', 'srv/2025/report.pdf', 'srv']))
})

test('a second copy of a hit is beside it, in its own folder', async () => {
  show('local:srv', `${backup}:daily`)
  await user.click(screen.getByRole('button', { name: /^If a name exists/ }))
  await user.click(screen.getByRole('menuitemradio', { name: /^Skip it/ }))
  await search('report')
  await hasEnded()
  await user.click(await row('Left', 'reports.txt'))
  await user.keyboard('{Control>}d{/Control}')
  await waitFor(() => expect(wishes()).toEqual([['copy', 'keep_both', 'srv/2025/reports.txt', 'srv/2025']]))
  await work()
  expect(node('local', 'srv/2025').children.has('reports (2).txt')).toBe(true)
  expect(screen.queryByText(/transfer of its own/)).toBeNull()

  // From several folders, each has a transfer. A folder takes along what is in it, as with every other copy.
  await user.keyboard('{Control>}a{/Control}')
  await user.keyboard('{Control>}d{/Control}')
  await says('These are in 4 folders, and each of them has a transfer of its own.')
  expect(wishes().slice(0, 4)).toEqual([
    ['copy', 'keep_both', 'srv/2025/report.pdf,srv/2025/reports.txt', 'srv/2025'],
    ['copy', 'keep_both', 'srv/2024/report.pdf', 'srv/2024'],
    ['copy', 'keep_both', 'srv/2024/old/report.pdf', 'srv/2024/old'],
    ['copy', 'keep_both', 'srv/reports', 'srv'],
  ])
  // They go to different folders, so none of them is named.
  expect(screen.getAllByRole('status').map((each) => each.firstChild?.textContent)).toContain('Copying 5 entries')
  await work()
  // One line has all of them, and new names are no news.
  const line = await screen.findByRole('group', { name: 'Last copy' })
  await waitFor(() => expect(line.textContent).toMatch(/^5 files copied/))
  expect(line.textContent).not.toContain('warnings')
  expect(node('local', 'srv').children.has('reports (2)')).toBe(true)
  expect(node('local', 'srv/2024').children.has('report (2).pdf')).toBe(true)
  expect(isSelected(await row('Left', 'reports.txt'))).toBe(false)
})

test('second copies in an encrypted folder are asked about once, and nobody has agreed to anything else', async () => {
  for (const name of ['private', 'secret']) {
    node('local', 'srv').children.set(name, folder({}))
    await store.createConnection({ label: `Vault ${name}`, type: 'crypt', root: '', options: {}, builds_on: [{ connection: 'local', path: `srv/${name}` }], make_password: true })
    // Somebody has put them there as they are.
    node('local', `srv/${name}`).children.set('report.pdf', file(5)).set('sub', folder({ 'report.pdf': file(6) }))
  }
  show('local:srv', `${backup}:daily`)
  await search('report.pdf')
  await hasEnded()
  await user.click(grid('Left'))
  await user.keyboard('{Control>}a{/Control}')
  const create = vi.spyOn(store.client, 'createTransfer')
  await user.keyboard('{Control>}d{/Control}')
  const asked = async (label: string) => {
    const question = await screen.findByRole('dialog', { name: 'This folder is encrypted' })
    await within(question).findByRole('button', { name: `Open “${label}”` })
    return within(question)
  }
  // The rows are in the order of their folders, and so are the questions.
  await user.click((await asked('Vault private')).getByRole('button', { name: 'Copy without encryption' }))
  await user.click((await asked('Vault secret')).getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  const plain = create.mock.calls.flatMap(([{ unencrypted, target }]) => (unencrypted ? [target?.path] : []))
  expect(plain).toHaveLength(2)
  expect(new Set(plain)).toEqual(new Set(['srv/private', 'srv/private/sub']))
  expect(wishes().filter(([, , , target]) => String(target).startsWith('srv/secret'))).toEqual([])
})

test('of second copies in several folders, only those that have not started stay selected', async () => {
  show('local:srv', `${backup}:daily`)
  await search('report')
  await hasEnded()
  await user.click(grid('Left'))
  await user.keyboard('{Control>}a{/Control}')
  const send = store.client.createTransfer.bind(store.client)
  let left = 2
  vi.spyOn(store.client, 'createTransfer').mockImplementation(async (body) => {
    if (left-- > 0) return send(body)
    throw new EngineError({ code: 'internal', message: 'something is wrong', retryable: false })
  })
  await user.keyboard('{Control>}d{/Control}')
  await says(/^Only 2 entries are being copied\. /)
  expect(wishes().map(([, , sources]) => sources)).toEqual(['srv/2024/old/report.pdf', 'srv/reports'])
  // What goes along with its folder is on its way too.
  const names = ['reports', 'Report 1.pdf', 'reports.txt']
  expect(await Promise.all(names.map(async (name) => isSelected(await row('Left', name))))).toEqual([false, false, true])
  expect(await Promise.all(['2024/old', '2024', '2025'].map(async (at) => isSelected(await row('Left', 'report.pdf', at))))).toEqual([false, true, true])

  // The same key takes only the rest.
  vi.restoreAllMocks()
  focus('Left') // the message had it
  await user.keyboard('{Control>}d{/Control}')
  await waitFor(() => expect(wishes().map(([, , sources]) => sources)).toEqual(['srv/2025/report.pdf,srv/2025/reports.txt', 'srv/2024/report.pdf', 'srv/2024/old/report.pdf', 'srv/reports']))
})

test('a list of hits as text says in which folder each of them is', async () => {
  show('local:srv', `${backup}:daily`)
  await search('report')
  await hasEnded()
  const copyAs = async (target: HTMLElement, form: string) => {
    await choose(target, 'Copy the list as…')
    await user.click(within(screen.getByRole('menu', { name: 'Copy the list as' })).getByRole('menuitem', { name: form }))
  }
  await copyAs(grid('Left'), 'Paths')
  expect(board.get('text/plain')).toBe('/srv/reports\n/srv/reports/Report 1.pdf\n/srv/2024/old/report.pdf\n/srv/2024/report.pdf\n/srv/2025/report.pdf\n/srv/2025/reports.txt')
  await says('The paths of 6 entries can be pasted into another program.')

  await choose(await row('Left', 'reports'), 'Work out the size')
  await waitFor(async () => expect((await row('Left', 'reports')).textContent).toContain('50 B'))
  await select(row('Left', 'reports'), row('Left', 'reports.txt'))
  await copyAs(await row('Left', 'reports.txt'), 'Table')
  const time = formatTime(node('local', 'srv/2025').children.get('reports.txt')?.mtime ?? '')
  expect(board.get('text/plain')?.split('\n').map((each) => each.split('\t').slice(0, 4))).toEqual([
    ['Name', 'Folder', 'Kind', 'Size in bytes'],
    ['reports', '/srv', 'folder', '50'],
    ['reports.txt', '/srv/2025', 'file', '7'],
  ])
  expect(board.get('text/plain')?.endsWith(`\t${time}`)).toBe(true)

  // Whoever has stopped a search does not have all of it.
  fake.walks.pace = 0
  await user.click(button('Left', 'Search again'))
  await user.click(button('Left', 'Stop'))
  fake.walks.pace = 1
  await user.click(button('Left', 'Search again'))
  // Another search begins without a selection, and "Stop" keeps what is selected.
  expect(isSelected(await row('Left', 'reports'))).toBe(false)
  await user.click(await row('Left', 'reports'))
  await user.click(button('Left', 'Stop'))
  expect(isSelected(await row('Left', 'reports'))).toBe(true)
  await copyAs(grid('Left'), 'Names')
  await says(/ The list is not complete\.$/)
})

/** Stands in for the browser during a drag. */
function carrier() {
  const data = new Map<string, string>()
  return {
    setData: (type: string, value: string) => void data.set(type, value),
    setDragImage: () => {},
    get types() {
      return [...data.keys()]
    },
    effectAllowed: '',
    dropEffect: '',
  }
}
let moves = 0
/** Sends an event of a drag, and says whether a drop here would do something. */
function drag(type: 'dragOver' | 'drop', target: Element, dataTransfer: ReturnType<typeof carrier>, shiftKey = false): boolean {
  const event = createEvent[type](target, { dataTransfer })
  Object.defineProperties(event, { shiftKey: { value: shiftKey }, clientX: { value: ++moves }, clientY: { value: 0 } })
  fireEvent(target, event)
  return event.defaultPrevented
}

test('hits can be dropped into the folder that was searched, but not where all of them are', async () => {
  show('local:srv', 'local:srv')
  await row('Right', '2025')
  await search('report')
  await hasEnded()
  await select(row('Left', 'reports.txt'), row('Left', 'report.pdf', '2025'))
  const held = carrier()
  fireEvent.dragStart(await row('Left', 'reports.txt'), { dataTransfer: held })
  expect(drag('dragOver', await row('Right', '2025'), held)).toBe(false)
  expect(drag('dragOver', await row('Right', '2024'), held)).toBe(true)
  expect(drag('dragOver', grid('Right'), held)).toBe(true)
  drag('drop', grid('Right'), held, true)
  await user.click(within(screen.getByRole('dialog', { name: 'Move 2 files to "srv"?' })).getByRole('button', { name: 'Move' }))
  await waitFor(() => expect(wishes()).toEqual([['move', 'keep_both', 'srv/2025/report.pdf,srv/2025/reports.txt', 'srv']]))
})

test('a folder among the hits opens during a drag, and the search goes on until something is dropped there', async () => {
  fake.walks.pace = 1
  node('local', 'srv').children.set('many', folder(Object.fromEntries(Array.from({ length: 400 }, (_, n) => [`${n}`, folder()]))))
  node('local', 'srv').children.set('z reports', folder({ 'Report 2.pdf': file(1) }))
  show('local:srv', `${backup}:daily`)
  await search('report')
  await user.click(await row('Left', 'report.pdf', '2024'))
  const opens = async () => {
    const held = carrier()
    const dragged = await row('Left', 'report.pdf', '2024')
    fireEvent.dragStart(dragged, { dataTransfer: held })
    drag('dragOver', await row('Left', 'z reports'), held)
    await waitFor(() => expect(address()['left']).toBe('local:srv/z reports'), { timeout: 3_000 })
    await waitFor(() => expect(grid('Left').textContent).toContain('Report 2.pdf'))
    expect(dragged.isConnected).toBe(false)
    return held
  }
  await opens()
  const read = fake.walks.all[0]?.numbers.folders ?? 0
  // The drag ends elsewhere. The hits are there again, at the folder that was open, and nothing has stopped them.
  fireEvent.pointerMove(document.body)
  await row('Left', 'reports.txt')
  expect(address()['left']).toBe('local:srv')
  button('Left', 'Stop')
  await waitFor(() => expect(fake.walks.all[0]?.numbers.folders).toBeGreaterThan(read))
  expect(pane('Left').queryByText(/It has stopped/)).toBeNull()
  expect(document.getElementById(grid('Left').getAttribute('aria-activedescendant') ?? '')?.textContent).toMatch(/^z reports, folder/)
  expect(isSelected(await row('Left', 'report.pdf', '2024'))).toBe(true)

  // With the drop, the pane stays where it is, and nobody waits for the hits any more.
  const held = await opens()
  drag('drop', grid('Left'), held)
  await waitFor(() => expect(wishes()).toEqual([['copy', 'keep_both', 'srv/2024/report.pdf', 'srv/z reports']]))
  await waitFor(() => expect(fake.walks.all).toHaveLength(0))
  expect(address()['left']).toBe('local:srv/z reports')
  await user.click(button('Left', 'Back'))
  expect(await pane('Left').findByText(/It has stopped because you have opened another folder\./)).toBeTruthy()
  // What is on its way is not selected there any more.
  expect(isSelected(await row('Left', 'report.pdf', '2024'))).toBe(false)
})

test('sizes are worked out while a drag looks into a folder, and no longer when something is dropped there', async () => {
  show('local:srv', `${backup}:daily`)
  const count = async () => {
    fake.walks.pace = 0
    await choose(await row('Left', '2024'), 'Work out the size')
    await waitFor(() => expect(fake.walks.all).toHaveLength(1))
    const held = carrier()
    fireEvent.dragStart(await row('Left', '2024'), { dataTransfer: held })
    drag('dragOver', await row('Left', '2025'), held)
    await waitFor(() => expect(address()['left']).toBe('local:srv/2025'), { timeout: 3_000 })
    await row('Left', 'reports.txt')
    return held
  }
  await count()
  fireEvent.pointerMove(document.body)
  await row('Left', '2024')
  expect(fake.walks.all).toHaveLength(1)
  fake.walks.pace = 100
  await waitFor(async () => expect((await row('Left', '2024')).textContent).toContain('1.30 kB'))

  const held = await count()
  drag('drop', grid('Left'), held)
  await waitFor(() => expect(wishes()).toEqual([['copy', 'keep_both', 'srv/2024', 'srv/2025']]))
  await waitFor(() => expect(fake.walks.all).toEqual([]))
})

test('"Stop" leads from a silent folder back to the hits, and from one that was searched meanwhile to the folder before', async () => {
  show(`${backup}:`, 'local:srv')
  await search('very slow')
  await hasEnded()
  await user.dblClick(await row('Left', 'very slow'))
  await user.click(await pane('Left').findByRole('button', { name: 'Stop' }))
  await hasEnded()
  expect(address()['left']).toBe(`${backup}:`)
  expect(document.getElementById(grid('Left').getAttribute('aria-activedescendant') ?? '')?.textContent).toContain('very slow')

  await user.dblClick(await row('Left', 'very slow'))
  await waitFor(() => expect(address()['left']).toBe(`${backup}:very slow`))
  await user.type(pane('Left').getByRole('searchbox'), 'x{Shift>}{Enter}{/Shift}')
  await user.click(await pane('Left').findByRole('button', { name: 'Back to the folder' }))
  await user.click(await pane('Left').findByRole('button', { name: 'Stop' }))
  await row('Left', 'daily')
  expect(address()['left']).toBe(`${backup}:`)
})

test('a hit in S3 can be shared like the file in its folder', async () => {
  const tree = fake.connections.find(({ id }) => id === website)?.tree
  tree?.children.set('press', folder({ deep: folder({ 'kit 2026.zip': file(9) }) }))
  show(`${website}:`, 'local:srv')
  await search('kit 2026')
  await hasEnded()
  await choose(await row('Left', 'kit 2026.zip'), 'Share…')
  await user.click(await screen.findByRole('radio', { name: '1 hour' }))
  await user.click(await screen.findByRole('button', { name: 'Make link' }))
  await waitFor(() => expect(fake.links.list(null, null)).toMatchObject([{ connection: website, path: 'press/deep/kit 2026.zip' }]))
})

test('the old versions of a hit are those of the file in its folder', async () => {
  show(`${backup}:`, 'local:srv')
  await search('IMG_00001')
  await hasEnded()
  const asked = vi.spyOn(fake.versions, 'list')
  await choose(await row('Left', 'IMG_00001.jpg'), 'Old versions…')
  await screen.findByRole('heading', { name: 'Old versions of "IMG_00001.jpg"' })
  await waitFor(() => expect(asked).toHaveBeenCalledWith(expect.objectContaining({ connection: backup, path: 'photos/2023 Garden/IMG_00001.jpg' })))
})

test('hits stay when the folder that is shown first goes away, and only the way back leads to where the connection begins', async () => {
  const connection = fake.connections.find(({ id }) => id === backup)
  if (!connection) throw new Error('no connection')
  connection.start = 'photos/2023 Garden'
  store.refresh()
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === backup)?.start).toBe('photos/2023 Garden'))
  show(`${backup}:photos/2023 Garden`, `${backup}:`)
  await search('IMG_00001')
  await hasEnded()
  const note = () => pane('Left').queryByText(/should be shown first does not exist/)

  // Somebody deletes it in the other pane.
  await user.dblClick(await row('Right', 'photos'))
  await user.click(await row('Right', '2023 Garden'))
  await user.keyboard('{Delete}')
  await work()
  await waitFor(async () => expect((await row('Left', 'IMG_00001.jpg')).textContent).toContain('deleted'))
  expect(address()['left']).toBe(`${backup}:photos/2023 Garden`)
  expect(note()).toBeNull()
  await user.click(button('Left', 'Back to the folder'))
  await waitFor(() => expect(address()['left']).toBe(`${backup}:`))
  await waitFor(() => expect(note()).toBeTruthy())
})

test('what a search finds says nothing about the folder that is shown first', async () => {
  const connection = fake.connections.find(({ id }) => id === backup)
  if (!connection) throw new Error('no connection')
  connection.start = 'daily'
  // The server lists the folder, and does not open it.
  node(backup, 'daily').trouble.fails = ['path_not_found', 'there is no folder "daily"']
  store.refresh()
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === backup)?.start).toBe('daily'))
  show(`${backup}:daily`, 'local:srv')
  const note = () => pane('Left').queryByText(/should be shown first does not exist/)
  await waitFor(() => expect(note()).toBeTruthy())
  await search('nothing like that')
  await hasEnded()
  expect(note()).toBeNull()
  await user.click(button('Left', 'Back to the folder'))
  await row('Left', 'daily')
  expect(note()).toBeTruthy()
})

test('once a connection leads somewhere else, the hits and sizes of the old one are gone, also behind "Back"', async () => {
  const nas = fake.connections.find(({ id }) => id === backup)
  if (!nas) throw new Error('no connection')
  const leadTo = async (name: string) => {
    nas.tree = folder({ photos: folder({ 'IMG_00001.jpg': file(1) }) })
    await act(() => store.changeConnection(backup, { options: { user: name }, same_files: true }))
  }
  show(`${backup}:`, 'local:srv')
  const size = async () => within(await row('Left', 'photos')).queryAllByRole('gridcell')[1]?.textContent
  const without = await size()
  fake.walks.pace = 0 // it is still at work when the connection changes
  await choose(await row('Left', 'photos'), 'Work out the size')
  await waitFor(() => expect(fake.walks.all).toHaveLength(1))
  await leadTo('anna')
  await waitFor(() => expect(fake.walks.all).toEqual([]))
  expect(await size()).toBe(without)
  fake.walks.pace = 100

  await search('IMG_00001')
  await user.click(await row('Left', 'IMG_00001.jpg', 'photos'))
  await leadTo('berta')
  await row('Left', 'photos')
  expect(pane('Left').queryByRole('button', { name: /^(Search again|Stop)/ })).toBeNull()
  expect(button('Left', /^Delete/)).toHaveProperty('disabled', true)

  // Somebody has gone on from the hits before.
  await search('IMG_00001')
  await hasEnded()
  await choose(await row('Left', 'IMG_00001.jpg', 'photos'), 'Go to its folder')
  await row('Left', 'IMG_00001.jpg')
  await leadTo('carla')
  await row('Left', 'IMG_00001.jpg')
  await user.click(button('Left', 'Back'))
  await row('Left', 'photos')
  expect(pane('Left').queryByRole('button', { name: 'Search again' })).toBeNull()
})
