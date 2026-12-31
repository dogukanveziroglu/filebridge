import { act, createEvent, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Connection, NewTransfer, Transfer } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, file, find, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'
import { openAddress, useHandedAddress } from '../connections/address'
import { counts } from '../transfers/samples'
import styles from './Files.module.css'
import { describeTransfer, together } from './Lines'

const backup = 'c_k3v7m2q9ab4x'
const documents = 'local:home/user/Documents'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(async () => {
  // Messages outlive a page of this test file.
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

function show(left?: string, right?: string) {
  act(() => navigate('files', { left, right }, { replace: true }))
  return render(
    <EngineProvider store={store}>
      <FilesScreen />
      <Toasts />
    </EngineProvider>,
  )
}

const pane = (side: 'Left' | 'Right') => within(screen.getByRole('region', { name: `${side} pane` }))
/** The row with this name, and not one like "name (2)", which can come up at any moment. */
const row = (side: 'Left' | 'Right', name: string) => pane(side).findByRole('row', { name: new RegExp(`^${name}(?! \\()`) })
const names = (side: 'Left' | 'Right') =>
  pane(side)
    .getAllByRole('row')
    .slice(1)
    .map((each) => each.querySelector('bdi')?.textContent)
/** The row that the keys act on. */
const currentRow = (side: 'Left' | 'Right') =>
  document.getElementById(pane(side).getByRole('grid').getAttribute('aria-activedescendant') ?? '')?.textContent
const copyButton = (side: 'Left' | 'Right') => pane(side).getByRole('button', { name: /^Copy to/ })
const address = () => Object.fromEntries(new URLSearchParams(window.location.search))
const sources = (transfer: Transfer | undefined) => transfer?.sources.map(({ path }) => path.split('/').at(-1))

function node(connection: string, path: string): FakeFolder {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  const found = tree && find(tree, path)
  if (found?.kind !== 'folder') throw new Error(`no folder ${path}`)
  return found
}

test('a server that only leads to others is never the first one, because it has no files', async () => {
  const gate = fake.connections.findIndex(({ type }) => type === 'ssh')
  fake.connections.splice(1, 0, ...fake.connections.splice(gate, 1))
  store.refresh()
  await waitFor(() => expect(store.getState().connections.data?.[1]?.type).toBe('ssh'))
  show()
  await row('Right', 'daily')
  expect(address()['right']).toBe(`${backup}:`)
})

test('without an address, it shows the home folder of this computer and the first server', async () => {
  show()
  await row('Left', 'Documents')
  await row('Right', 'daily')
  expect(address()).toEqual({ left: 'local:home/user', right: `${backup}:` })
  // Other disks are outside of it.
  await user.click(within(pane('Left').getByRole('navigation', { name: 'Folder' })).getByRole('button', { name: 'This computer' }))
  await row('Left', 'media')
  await user.click(pane('Right').getByRole('button', { name: /^Connection/ }))
  await user.click(screen.getByRole('menuitemradio', { name: 'This computer' }))
  await row('Right', 'Documents')
  expect(address()).toEqual({ left: 'local:', right: 'local:home/user' })
})

test('the keys work without a click, also after the browser went back', async () => {
  show('local:', `${backup}:`)
  await row('Left', 'home')
  expect(currentRow('Left')).toContain('home')
  await user.keyboard('{Enter}')
  await row('Left', 'user')
  expect(currentRow('Left')).toContain('user')
  act(() => navigate('files', { left: 'local:', right: `${backup}:` }, { replace: true }))
  await row('Left', 'home')
  await user.keyboard('{Control>}f{/Control}')
  expect(document.activeElement).toBe(pane('Left').getByRole('searchbox'))
})

test('the keyboard opens a folder, goes up to it again, and back', async () => {
  show('local:', `${backup}:`)
  await user.click(await row('Left', 'home'))
  await user.keyboard('{Enter}')
  await row('Left', 'user')
  expect(address()).toEqual({ left: 'local:home', right: `${backup}:` })
  await user.keyboard('{ArrowDown}{Enter}')
  await row('Left', 'Documents')
  await user.keyboard('{Backspace}')
  await row('Left', 'user')
  expect(document.activeElement).toBe(pane('Left').getByRole('grid'))
  expect(currentRow('Left')).toContain('user')
  await user.keyboard('{Alt>}{ArrowLeft}{/Alt}')
  await row('Left', 'Documents')
  await user.click(pane('Left').getByRole('button', { name: 'Forward' }))
  await row('Left', 'user')
  // The same folder is in the list twice, and this must be the second one.
  await user.click(pane('Left').getByRole('button', { name: 'Back' }))
  await row('Left', 'Documents')
  expect(pane('Right').getByRole('button', { name: 'Back' })).toHaveProperty('disabled', true)
})

test('a typed path opens, and one outside of the connection says so', async () => {
  show('local:', `${backup}:`)
  await user.click(await row('Right', 'daily'))
  await user.keyboard('/')
  const field = pane('Right').getByRole('textbox', { name: 'Path' })
  expect(field).toHaveProperty('value', '/srv/backup')
  await user.clear(field)
  await user.type(field, '/etc{Enter}')
  expect(pane('Right').getByRole('alert').textContent).toContain('/srv/backup')
  await user.clear(field)
  await user.type(field, '/srv/backup/photos/{Enter}')
  await row('Right', '2023 Garden')
  expect(document.activeElement).toBe(pane('Right').getByRole('grid'))
})

test('the address of a server in the path field goes to the connections, and never into the address of the page', async () => {
  show('local:home', `${backup}:`)
  await user.click(pane('Left').getByRole('button', { name: /^Type a path/ }))
  await user.clear(pane('Left').getByRole('textbox', { name: 'Path' }))
  await user.type(pane('Left').getByRole('textbox', { name: 'Path' }), 'sftp://ada:geheim@nas.example.com/photos{Enter}')
  await waitFor(() => expect(window.location.pathname).toBe('/connections'))
  expect(window.location.search).toBe('')
  const taken: string[] = []
  const List = () => {
    useHandedAddress((text) => taken.push(text))
    return null
  }
  render(<List />)
  expect(taken).toEqual(['sftp://ada:geheim@nas.example.com/photos'])
  openAddress('smb://nas.example.com/media')
  expect(taken).toHaveLength(2)
  render(<List />) // and each is taken once
  expect(taken).toHaveLength(2)
})

test('a name that the filter does not find can be looked for in the folders below', async () => {
  show('local:home', `${backup}:`)
  await row('Right', 'daily')
  await user.type(pane('Right').getByPlaceholderText('Filter'), 'garden')
  await user.click(await pane('Right').findByRole('button', { name: 'Search the folders below too' }))
  expect((await row('Right', '2023 Garden')).textContent).toContain('photos')
})

test('as long as there is no server, the files say how one is added', async () => {
  show('local:home', `${backup}:`)
  await row('Right', 'daily')
  expect(screen.queryByRole('button', { name: 'Add a server or a cloud service' })).toBeNull()
  fake.connections.splice(0, fake.connections.length, ...fake.connections.filter(({ built_in: isBuiltIn }) => isBuiltIn))
  store.refresh()
  await user.click(await screen.findByRole('button', { name: 'Add a server or a cloud service' }))
  expect(window.location.pathname + window.location.search).toBe('/connections?add=')
})

test('a folder into which files are just copied is not called empty', async () => {
  node(backup, '').children.set('new', folder({}))
  show(`${backup}:photos/2023 Garden`, `${backup}:new`)
  await pane('Right').findByText('This folder is empty')
  await user.click(await row('Left', 'IMG_0412.jpg').catch(() => pane('Left').getAllByRole('row')[1] as HTMLElement))
  await user.keyboard('{Control>}a{Enter}{/Control}')
  await waitFor(() => expect(fake.transfers.list()).not.toHaveLength(0))
  await waitFor(() => {
    act(() => fake.transfers.step(0.1))
    expect(pane('Right').getByText('Something is on its way into this folder')).toBeTruthy()
  })
})

test('a new window begins where the last one was, also if the browser has forgotten everything', async () => {
  const { unmount } = show(documents, `${backup}:photos`)
  await user.click(await row('Right', '2023 Garden')) // so the right side is the one in use
  await waitFor(() => expect(fake.lastShown).toEqual({ left: { connection: 'local', path: 'home/user/Documents' }, right: { connection: backup, path: 'photos' }, active: 'right' }), { timeout: 3000 })
  const kept = fake.lastShown
  unmount()
  store.stop()
  sessionStorage.clear()
  ;({ fake, store } = await signedIn())
  fake.lastShown = kept
  await store.signIn(fake.ticket())
  show()
  await row('Right', '2023 Garden')
  expect(address()).toEqual({ left: documents, right: `${backup}:photos` })
  // The side that was in use is in use again, and that is what the next window hears.
  fake.lastShown = { left: null, right: null, active: 'left' }
  await waitFor(() => expect(fake.lastShown).toEqual(kept), { timeout: 3000 })
})

test('if the folder of the last window is gone, the one above it is there, and a connection that is gone is no beginning', async () => {
  fake.lastShown = { left: { connection: 'c_gone', path: 'x' }, right: { connection: backup, path: 'photos/old/older/oldest' }, active: 'left' }
  store.stop()
  await store.signIn(fake.ticket())
  show()
  await row('Right', '2023 Garden')
  expect(address()).toEqual({ left: 'local:home/user', right: `${backup}:photos` })
  // Nobody has to go back through folders that do not exist.
  expect(pane('Right').getByRole<HTMLButtonElement>('button', { name: 'Back' }).disabled).toBe(true)
  // Whoever goes to a folder that is not there wants to know that.
  act(() => navigate('files', { left: 'local:home/user', right: `${backup}:photos/nothing` }))
  await pane('Right').findByText('This folder does not exist')
  expect(address()['right']).toBe(`${backup}:photos/nothing`)
})

test('the list fills while a copy runs, and nothing that somebody has done there is lost', async () => {
  const names5 = ['a.bin', 'b.bin', 'c.bin', 'd.bin', 'e.bin']
  node('local', 'srv').children.set('many', folder(Object.fromEntries(names5.map((name) => [name, file(500_000_000)]))))
  node(backup, '').children.set('new', folder({ 'z.txt': file(3), 'zz.txt': file(3) }))
  vi.useFakeTimers({ shouldAdvanceTime: true, advanceTimeDelta: 50 }) // before the first look, because the pauses begin at its end
  show('local:srv/many', `${backup}:new`)
  await user.click(await row('Left', 'a.bin'))
  await user.keyboard('{Control>}a{Enter}{/Control}')
  await waitFor(() => expect(fake.transfers.list()).not.toHaveLength(0))
  await user.click(await row('Right', 'z.txt'))
  const looks = vi.spyOn(store.client, 'files')
  const done = () => fake.transfers.list()[0]?.files.done ?? 0
  const copyUntil = (count: number) =>
    act(() => {
      for (let n = 0; n < 1000 && done() < count; n++) fake.transfers.step(0.5)
    })
  node(backup, 'new').children.set('fb-of-a-crash.partial', file(1)) // it looks like the files that are just being copied
  try {
    copyUntil(1)
    await act(() => vi.advanceTimersByTimeAsync(3_500)) // the folder has just been read
    await waitFor(() => expect(names('Right')).toEqual(['a.bin', 'z.txt', 'zz.txt']))
    expect(looks).toHaveBeenCalledTimes(1)
    // The next one comes at once, but the next look waits.
    copyUntil(2)
    await act(() => vi.advanceTimersByTimeAsync(2_000))
    expect(looks).toHaveBeenCalledTimes(1)
    await act(() => vi.advanceTimersByTimeAsync(1_500))
    await waitFor(() => expect(names('Right')).toEqual(['a.bin', 'b.bin', 'z.txt', 'zz.txt']))
    expect((await row('Right', 'z.txt')).getAttribute('aria-selected')).toBe('true')
    expect(currentRow('Right')).toContain('z.txt')
    // A look that fails says nothing: the list is as good as before.
    looks.mockRejectedValueOnce(new Error('cut off'))
    copyUntil(3)
    await act(() => vi.advanceTimersByTimeAsync(3_500))
    expect(looks).toHaveBeenCalledTimes(3)
    expect(names('Right')).toEqual(['a.bin', 'b.bin', 'z.txt', 'zz.txt'])
    expect(pane('Right').queryByRole('alert')).toBeNull()
    // Nobody looks at the page, so nobody asks the server.
    const isHidden = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    act(() => void document.dispatchEvent(new Event('visibilitychange')))
    copyUntil(4)
    await act(() => vi.advanceTimersByTimeAsync(20_000))
    expect(looks).toHaveBeenCalledTimes(3)
    isHidden.mockRestore()
    act(() => void document.dispatchEvent(new Event('visibilitychange')))
    await waitFor(() => expect(names('Right')).toEqual(['a.bin', 'b.bin', 'c.bin', 'd.bin', 'z.txt', 'zz.txt']))
    // After the end, it is read once more, and then nothing asks any more.
    copyUntil(5)
    act(() => {
      for (let n = 0; n < 10 && fake.transfers.list()[0]?.state === 'active'; n++) fake.transfers.step(1)
    })
    expect(fake.transfers.list()[0]?.state).toBe('finished')
    await waitFor(() => expect(names('Right')).toEqual(['a.bin', 'b.bin', 'c.bin', 'd.bin', 'e.bin', 'fb-of-a-crash.partial', 'z.txt', 'zz.txt']))
    const all = looks.mock.calls.filter(([connection]) => connection === backup).length
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(looks.mock.calls.filter(([connection]) => connection === backup)).toHaveLength(all)
  } finally {
    vi.useRealTimers()
    looks.mockRestore()
  }
})

test('the path field stays while the user is in another window, and goes at a click elsewhere', async () => {
  show('local:home', `${backup}:`)
  await user.click(pane('Left').getByRole('button', { name: /^Type a path/ }))
  const field = pane('Left').getByRole('textbox', { name: 'Path' })
  expect(document.activeElement).toBe(field)
  fireEvent.blur(field) // the window has lost the focus, but the field is still the active element
  expect(field.isConnected).toBe(true)
  await user.click(await row('Left', 'user'))
  expect(field.isConnected).toBe(false)
  expect(address()['left']).toBe('local:home')
})

test('once a connection leads somewhere else, nothing of the old one can be used under its name', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Right', 'daily'))
  const isUsable = () => !pane('Right').getByRole<HTMLButtonElement>('button', { name: /^Delete/ }).disabled
  expect(isUsable()).toBe(true)
  const nas = fake.connections.find(({ id }) => id === backup)
  if (!nas) throw new Error('there is no such connection')

  let answer = () => {}
  const isSlow = new Promise<void>((resolve) => (answer = resolve))
  const read = store.client.files.bind(store.client)
  vi.spyOn(store.client, 'files').mockImplementation(async (...what) => {
    await isSlow
    return read(...what)
  })
  nas.tree = folder({ daily: folder({}), 'other.txt': file(1) })
  await act(() => store.changeConnection(backup, { options: { user: 'anna' }, same_files: true }))
  await waitFor(() => expect(pane('Right').queryByRole('row', { name: /^daily/ })).toBeNull())
  expect(isUsable()).toBe(false)
  answer()
  expect((await row('Right', 'daily')).getAttribute('aria-selected')).toBe('false')
  await row('Right', 'other.txt')
  expect(isUsable()).toBe(false)
})

test('the button copies exactly the selected rows, and shows the transfer', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'Contracts'))
  await user.keyboard('{Control>}')
  await user.click(await row('Left', 'empty.txt'))
  await user.keyboard('{/Control}')
  expect(pane('Left').getByText(/^1 folder and 1 file of \d+ entries selected, 0 B without the folders$/)).toBeTruthy()
  await user.click(copyButton('Left'))
  const last = await screen.findByRole('group', { name: 'Last copy' })
  expect(fake.transfers.list()).toHaveLength(1)
  expect(fake.transfers.list()[0]).toMatchObject({
    sources: [
      { connection: 'local', path: 'home/user/Documents/Contracts' },
      { connection: 'local', path: 'home/user/Documents/empty.txt' },
    ],
    target: { connection: backup, path: 'photos' },
    on_conflict: 'keep_both',
  })
  // The same key must not copy it all again.
  expect(copyButton('Left')).toHaveProperty('disabled', true)
  act(() => {
    for (let n = 0; n < 60; n++) fake.transfers.step(1)
  })
  await waitFor(() => expect(last.textContent).toContain('39 files copied'))
  // The other pane shows what has arrived without being asked.
  await row('Right', 'empty.txt')
})

test('links and special files are neither files nor folders', async () => {
  show('local:home/user/Downloads', `${backup}:`)
  const link = await row('Left', 'latest\\.iso .*symbolic link, cannot be copied')
  await row('Left', 'scanner\\.sock .*special file, cannot be copied')
  await user.dblClick(link)
  expect(address()['left']).toBe('local:home/user/Downloads')
  expect(pane('Left').getByText(/^1 link or special file of 6 entries selected$/)).toBeTruthy()

  await user.click(copyButton('Left'))
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(1))
  act(() => fake.transfers.step(1))
  expect((await screen.findByRole('group', { name: 'Last copy' })).textContent).toContain('0 files copied, 1 skipped')
})

test('the menu copies the row below the pointer and not what was selected before', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'Contracts'))
  await user.pointer({ keys: '[MouseRight]', target: await row('Left', 'empty.txt') })
  await user.click(screen.getByRole('menuitem', { name: /^Copy to/ }))
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(1))
  expect(sources(fake.transfers.list()[0])).toEqual(['empty.txt'])
})

test('Ctrl+Enter copies the other way too, with the rule that was chosen', async () => {
  show('local:srv/backup', `${backup}:daily`)
  await user.click(screen.getByRole('button', { name: /^If a name exists/ }))
  await user.click(screen.getByRole('menuitemradio', { name: /^Skip/ }))
  await user.click(await row('Right', 'backup-002'))
  await user.keyboard('{Shift>}{ArrowDown}{ArrowDown}{/Shift}{Control>}{Enter}{/Control}')
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(1))
  expect(sources(fake.transfers.list()[0])).toEqual(['backup-002.tar.zst', 'backup-003.tar.zst', 'backup-004.tar.zst'])
  expect(fake.transfers.list()[0]).toMatchObject({ target: { connection: 'local', path: 'srv/backup' }, on_conflict: 'skip' })
})

test('a row that the filter hides is not copied, even if it was selected before', async () => {
  show('local:home/user/Downloads', `${backup}:`)
  await user.click(await row('Left', 'recording'))
  await user.keyboard('{Control>}a{/Control}')
  await user.type(pane('Left').getByLabelText('Filter this folder'), 'REC')
  await waitFor(() => expect(names('Left')).toEqual(['recording.mkv']))
  expect(pane('Left').getByText(/^1 file of \d+ entries selected/)).toBeTruthy()
  await user.click(copyButton('Left'))
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(1))
  expect(sources(fake.transfers.list()[0])).toEqual(['recording.mkv'])
})

test('hidden files are counted until they are shown', async () => {
  show('local:home/user', `${backup}:`)
  await row('Left', 'Documents')
  expect(names('Left')).toEqual(['Desktop', 'Documents', 'Downloads', 'Pictures'])
  expect(pane('Left').getByText('4 entries · 1 hidden')).toBeTruthy()
  await user.click(pane('Left').getByRole('button', { name: 'Show hidden entries' }))
  expect(names('Left')[0]).toBe('.config')
})

test('two quick clicks make one transfer', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty.txt'))
  let answer = () => {}
  const create = vi.spyOn(store.client, 'createTransfer').mockImplementation(
    (body: NewTransfer) => new Promise((resolve) => (answer = () => resolve(fake.transfers.create(body)))),
  )
  fireEvent.click(copyButton('Left'))
  fireEvent.click(copyButton('Left'))
  fireEvent.keyDown(pane('Left').getByRole('grid'), { key: 'Enter', ctrlKey: true })
  await act(async () => answer())
  expect(create).toHaveBeenCalledTimes(1)
})

test('a copy that the engine refuses says so and keeps the selection', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty.txt'))
  fake.connections.splice(1, 1)
  await user.click(copyButton('Left'))
  expect(await screen.findByText(/^Nothing was copied\./)).toBeTruthy()
  expect(copyButton('Left')).toHaveProperty('disabled', false)
  expect(screen.queryByRole('group', { name: 'Last copy' })).toBeNull()
})

test('without an answer, nobody claims that nothing was copied', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty.txt'))
  fake.offline = true
  await user.click(copyButton('Left'))
  expect((await screen.findByText(/may have started/)).textContent).not.toContain('Nothing was copied')
})

test('nothing is copied to a pane whose folder could not be read', async () => {
  show(documents, `${backup}:private`)
  await user.click(await row('Left', 'empty.txt'))
  await pane('Right').findByText('Access was refused')
  for (const button of [copyButton('Left'), pane('Left').getByRole('button', { name: /^Move to/ })]) {
    await waitFor(() => expect(button.getAttribute('aria-disabled')).toBe('true'))
    expect(button.getAttribute('aria-description')).toBe('The other pane has no folder that could be read. Open one there first')
    await user.click(button)
  }
  expect(screen.queryByText(/^The other pane has no folder/)).toBeNull()
  // A key has no other place to say it.
  await user.click(await row('Left', 'empty.txt'))
  await user.keyboard('{Control>}{Enter}{/Control}')
  expect(await screen.findByText(/^The other pane has no folder/)).toBeTruthy()
  await user.pointer({ keys: '[MouseRight]', target: await row('Left', 'empty.txt') })
  const items = (await screen.findAllByRole('menuitem')).filter((each) => each.getAttribute('aria-disabled') === 'true').map((each) => each.textContent)
  expect(items).toEqual([expect.stringMatching(/^Copy to/), expect.stringMatching(/^Move to/), expect.stringMatching(/^Paste/)])
  expect(fake.transfers.list()).toEqual([])
})

test('nothing is copied to a pane that is still being read, and nobody says that it cannot be read', async () => {
  const read = store.client.files.bind(store.client)
  vi.spyOn(store.client, 'files').mockImplementation((id, ...more) => (id === backup ? new Promise(() => {}) : read(id, ...more)))
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty.txt'))
  await user.click(copyButton('Left'))
  expect(await screen.findByText('The folder in the other pane is still being read. Try again in a moment.')).toBeTruthy()
  expect(fake.transfers.list()).toEqual([])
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
type Carrier = ReturnType<typeof carrier>

/** What a drop here would do: null if the page leaves that to the browser. */
function dragOver(target: Element, dataTransfer: Carrier): string | null {
  const event = createEvent.dragOver(target, { dataTransfer })
  fireEvent(target, event)
  return event.defaultPrevented ? (event as DragEvent).dataTransfer?.dropEffect ?? '' : null
}

test('dragging copies into the folder below the pointer, or into that of the pane', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'Contracts'))
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}')
  const dragged = carrier()
  fireEvent.dragStart(await row('Left', 'Contracts'), { dataTransfer: dragged })
  expect(dragOver(await row('Right', 'photos'), dragged)).toBe('copy')
  fireEvent.drop(await row('Right', 'photos'), { dataTransfer: dragged })
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(1))
  expect(fake.transfers.list()[0]?.target).toEqual({ connection: backup, path: 'photos' })
  expect(sources(fake.transfers.list()[0])).toEqual(['Contracts', 'Projects'])

  // A row that is not selected is dragged alone, and next to the folders it goes to the pane.
  const alone = carrier()
  fireEvent.dragStart(await row('Left', 'empty.txt'), { dataTransfer: alone })
  const grid = pane('Right').getByRole('grid')
  expect(dragOver(grid, alone)).toBe('copy')
  fireEvent.drop(grid, { dataTransfer: alone })
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(2))
  expect(fake.transfers.list()[0]?.target).toEqual({ connection: backup, path: '' })
  expect(sources(fake.transfers.list()[0])).toEqual(['empty.txt'])
})

test('a small slip with the mouse copies nothing, and neither does a drag from elsewhere', async () => {
  show(documents, `${backup}:`)
  const dragged = carrier()
  const projects = await row('Left', 'Projects')
  fireEvent.dragStart(projects, { dataTransfer: dragged })
  // On itself, and next to it in its own folder. On another folder there it is fine.
  expect(dragOver(projects, dragged)).toBeNull()
  expect(dragOver(pane('Left').getByRole('grid'), dragged)).toBeNull()
  expect(dragOver(await row('Left', 'Contracts'), dragged)).toBe('copy')

  // Something else that uses a type like ours, for example from another tab.
  const foreign = carrier()
  foreign.setData('application/x-filebridge.1.0', '')
  expect(dragOver(await row('Right', 'photos'), foreign)).toBeNull()
  fireEvent.drop(await row('Right', 'photos'), { dataTransfer: foreign })
  // A file from the desktop would take the place of the page if nobody refused it.
  const desktop = carrier()
  desktop.setData('Files', '')
  expect(dragOver(screen.getByRole('button', { name: /^If a name exists/ }), desktop)).toBe('none')
  expect(fake.transfers.list()).toEqual([])
})

test('an incomplete list says so, also when nothing is in it', async () => {
  node(backup, 'daily').children.clear()
  node(backup, 'daily').trouble.warnings = ['5 entries are left out.', 'and one more thing']
  show(`${backup}:links`, `${backup}:daily`)
  await row('Left', 'dataset-12')
  expect(pane('Left').getByRole('note').textContent).toContain('This list is not complete. 3 entries are left out')
  expect((await pane('Right').findByRole('note')).textContent).toContain('5 entries are left out.')
  expect(pane('Right').getByText(/^That does not mean that the folder is empty/)).toBeTruthy()
  expect(pane('Right').queryByText('This folder is empty')).toBeNull()
})

test('only a folder that was read completely is called empty', async () => {
  show('local:media/usb', `${backup}:`)
  await pane('Left').findByText('This folder is empty')
  expect(pane('Left').queryByRole('note')).toBeNull()
})

test('unreadable and missing folders have their own words, and can be tried again', async () => {
  show(`${backup}:private`, 'local:home/nobody')
  await pane('Left').findByText('Access was refused')
  await pane('Right').findByText('This folder does not exist')
  for (const side of ['Left', 'Right'] as const) expect(pane(side).queryByText('This folder is empty')).toBeNull()
  delete node(backup, 'private').trouble.fails
  await user.click(pane('Left').getByRole('button', { name: 'Try again' }))
  await pane('Left').findByText('This folder is empty')
  await user.click(pane('Right').getByRole('button', { name: 'Go to the folder above' }))
  await row('Right', 'user')
})

/** What a person has chosen for a connection, and the list knows it. */
async function choose(label: string, details: Partial<Connection>) {
  const connection = fake.connections.find((each) => each.label === label)
  if (!connection) throw new Error(`there is no ${label}`)
  Object.assign(connection, details)
  store.refresh()
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === connection.id)).toMatchObject(details))
}

test('if the folder that is shown first is gone, the pane shows where the connection begins, and says so', async () => {
  await choose('Backup server', { start: 'photos/2019' })
  show('local:home/user', `${backup}:photos/2019`)
  await row('Right', 'daily')
  expect(address()).toEqual({ left: 'local:home/user', right: `${backup}:` })
  expect(pane('Right').getByRole('status', { name: '' }).textContent).toContain('The folder that should be shown first does not exist: photos/2019. Here the connection begins.')
  // The way back does not end at the folder that is gone.
  expect(pane('Right').getByRole<HTMLButtonElement>('button', { name: 'Back' }).disabled).toBe(true)
  await user.click(await row('Right', 'photos'))
  await user.keyboard('{Enter}')
  await waitFor(() => expect(address()['right']).toBe(`${backup}:photos`))
  expect(pane('Right').queryByText(/should be shown first/)).toBeNull()

  // Another folder that is gone is only an error, and nobody leaves it.
  act(() => navigate('files', { left: `${backup}:photos/2019`, right: `${backup}:photos/2018` }))
  await pane('Right').findByRole('heading', { name: 'This folder does not exist' })
  await row('Left', 'daily')
  expect(address()).toEqual({ left: `${backup}:`, right: `${backup}:photos/2018` })
  await user.click(pane('Left').getByRole('button', { name: 'Choose another one…' }))
  expect(window.location.pathname + window.location.search).toBe(`/connections?change=${backup}`)
})

test('the message about the first folder goes when another one is chosen, and when the folder is there again', async () => {
  const message = () => pane('Right').queryByText(/should be shown first/)
  const isAt = (path: string) => waitFor(() => expect(address()['right']).toBe(`${backup}:${path}`))
  await choose('Backup server', { start: 'photos/2019' })
  show('local:home/user', `${backup}:photos/2019`)
  await row('Right', 'daily')
  expect(message()).toBeTruthy()
  await choose('Backup server', { start: 'photos' })
  await waitFor(() => expect(message()).toBeNull())

  // Another program makes it, and the user finds it with its path.
  await choose('Backup server', { start: 'photos/2019' })
  expect(message()).toBeTruthy()
  node(backup, 'photos').children.set('2019', folder({ 'a.jpg': file(1, 1) }))
  act(() => navigate('files', { left: 'local:home/user', right: `${backup}:photos/2019` }))
  await row('Right', 'a.jpg')
  act(() => navigate('files', { left: 'local:home/user', right: `${backup}:` }))
  await row('Right', 'daily')
  expect(message()).toBeNull()

  // Some servers list what they do not open. Without the message, nobody would know why a click there leads nowhere.
  await choose('Backup server', { start: 'photos' })
  const { trouble } = node(backup, 'photos')
  trouble.fails = ['path_not_found', 'gone']
  await user.dblClick(await row('Right', 'photos'))
  await waitFor(() => expect(message()).toBeTruthy())
  await row('Right', 'photos')
  expect(message()).toBeTruthy()
  delete trouble.fails

  // Or the user makes it there.
  await choose('Backup server', { start: 'new' })
  act(() => navigate('files', { left: 'local:home/user', right: `${backup}:new` }))
  await isAt('')
  await row('Right', 'daily')
  expect(message()).toBeTruthy()
  await user.click(pane('Right').getByRole('button', { name: 'New folder' }))
  await user.type(within(await screen.findByRole('dialog')).getByRole('textbox', { name: 'Name' }), 'new{Enter}')
  await row('Right', 'new')
  expect(message()).toBeNull()
  await user.dblClick(await row('Right', 'new'))
  await isAt('new')
  await user.click(pane('Right').getByRole('button', { name: 'Back' }))
  await isAt('')
  await row('Right', 'daily')
  expect(message()).toBeNull()
  expect(pane('Right').getByRole<HTMLButtonElement>('button', { name: 'Forward' }).disabled).toBe(false)
})

test('a folder for downloads that cannot be read says whose it is, and the home folder is one click away', async () => {
  await choose('Backup server', { download_to: '/home/user/Downloads/NAS' })
  show('local:home/user/Downloads/NAS', `${backup}:`)
  await pane('Left').findByRole('heading', { name: 'This folder does not exist' })
  expect(pane('Left').getByText(/^“Backup server” has this folder for downloads\./)).toBeTruthy()
  await user.click(pane('Left').getByRole('button', { name: 'Go to the home folder' }))
  await row('Left', 'Documents')
  expect(address()).toEqual({ left: 'local:home/user', right: `${backup}:` })
  // The same path on a server is another folder.
  act(() => navigate('files', { left: `${backup}:home/user/Downloads/NAS`, right: `${backup}:` }))
  await pane('Left').findByRole('heading', { name: 'This folder does not exist' })
  expect(pane('Left').queryByText(/for downloads/)).toBeNull()
  expect(pane('Left').queryByRole('button', { name: 'Go to the home folder' })).toBeNull()
})

test('a sign-in that has ended leads to the page for a new one', async () => {
  show('c_d4s8n2k6v9xr:', `${backup}:`)
  await pane('Left').findByText('The server refused the sign-in')
  await row('Right', 'daily')
  // The list that is there already says it as well. This server has a password, and no page for a sign-in.
  const server = fake.connections.find(({ id }) => id === backup)
  if (server) server.fails = ['remote_auth_failed', 'the password is wrong']
  await user.click(pane('Right').getByRole('button', { name: 'Reload' }))
  await user.click(await pane('Right').findByRole('button', { name: 'Open Connections' }))
  expect(window.location.pathname + window.location.search).toBe(`/connections?at=${backup}`)
  expect(pane('Left').queryByRole('button', { name: 'Open Connections' })).toBeNull() // it has nothing for that service
  await user.click(pane('Left').getByRole('button', { name: 'Sign in again' }))
  expect(window.location.search).toBe('?sign_in=c_d4s8n2k6v9xr&from=files')
})

test('a service with a password leads to both: a new sign-in, and the place for a new password', async () => {
  const cloud = fake.connections.find(({ id }) => id === 'c_d4s8n2k6v9xr')
  Object.assign(cloud ?? {}, { type: 'iclouddrive', options: { apple_id: { value: 'me' }, password: { set: true }, trust_token: { set: true } } })
  store.refresh()
  show('c_d4s8n2k6v9xr:', `${backup}:`)
  await user.click(await pane('Left').findByRole('button', { name: 'Open Connections' }))
  expect(window.location.pathname + window.location.search).toBe('/connections?at=c_d4s8n2k6v9xr')
  expect(pane('Left').getByRole('button', { name: 'Sign in again' })).toBeDefined()
})

test('a client id that has stopped working leads to the fields for another one', async () => {
  show('c_g7h2p5w9q3xk:', `${backup}:`)
  await pane('Left').findByText('The service does not accept the client id')
  await user.click(pane('Left').getByRole('button', { name: 'Sign in with another client id' }))
  expect(window.location.search).toBe('?sign_in=c_g7h2p5w9q3xk&client=new&from=files')
})

test('when a second reading fails, the old list stays and is called old', async () => {
  show(documents, `${backup}:daily`)
  await row('Right', 'backup-001')
  node(backup, 'daily').trouble.fails = ['remote_timeout', 'the server did not answer for 30 seconds']
  await user.click(pane('Right').getByRole('button', { name: 'Reload' }))
  const alert = await pane('Right').findByRole('alert')
  expect(alert.textContent).toContain('This list is old or not complete')
  expect(names('Right')).toContain('backup-001.tar.zst')
})

test('when the engine is back, the folder appears by itself', async () => {
  show(documents, `${backup}:`)
  await row('Right', 'daily')
  fake.offline = true
  await user.dblClick(await row('Right', 'daily'))
  await pane('Right').findByText('The engine cannot be reached')
  await waitFor(() => expect(store.getState().link.state).toBe('unreachable'))
  fake.offline = false
  await row('Right', 'backup-001')
  expect(pane('Right').queryByRole('alert')).toBeNull()
})

test('a slow folder says who is slow, and can be asked again', async () => {
  const files = vi.spyOn(store.client, 'files')
  show(`${backup}:slow`, 'local:')
  await row('Right', 'home')
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] })
  try {
    // The clock of the first attempt still belongs to the real time.
    files.mockClear()
    await act(async () => fireEvent.click(pane('Left').getByRole('button', { name: 'Folder above' })))
    await act(async () => fireEvent.click(pane('Left').getByRole('button', { name: 'Back' })))
    expect(pane('Left').getByText('Loading…')).toBeTruthy()
    act(() => void vi.advanceTimersByTime(7000))
    expect(pane('Left').getByText('Still waiting for Backup server')).toBeTruthy()
    expect(pane('Left').getByText('7 s')).toBeTruthy()
    const before = files.mock.calls.length
    await act(async () => fireEvent.click(pane('Left').getByRole('button', { name: 'Try again' })))
    expect(files).toHaveBeenCalledTimes(before + 1)
    act(() => void vi.advanceTimersByTime(1000))
    expect(pane('Left').getByText('Loading…')).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
})

test('a new server key is asked about right there, and then the folder appears', async () => {
  show('local:', 'c_a6n3g5z2wq7t:')
  await user.click(await pane('Right').findByRole('button', { name: 'Review the server key' }))
  await user.click(screen.getByRole('button', { name: 'Trust this key' }))
  await row('Right', 'www')
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a key that has changed is more than an old list', async () => {
  show('local:', `${backup}:`)
  await row('Right', 'daily')
  const connection = fake.connections.find(({ id }) => id === backup)
  const known = fake.connections.find(({ key }) => key?.old_fingerprint)?.key
  if (!connection || !known) throw new Error('the fake engine has no such connection')
  connection.key = known
  await user.click(pane('Right').getByRole('button', { name: 'Reload' }))
  const alert = await pane('Right').findByRole('alert')
  expect(within(alert).getByRole('heading').textContent).toBe('The key of this server has changed, and this list is old')
  expect(names('Right')).toContain('daily')
})

test('a connection that is gone is not taken for an empty one', async () => {
  show('local:', 'c_deleted:photos')
  await pane('Right').findByText('This connection no longer exists')
  await user.click(pane('Right').getByRole('button', { name: /^Connection/ }))
  await user.click(screen.getByRole('menuitemradio', { name: 'Backup server' }))
  await row('Right', 'daily')
  expect(address()).toEqual({ left: 'local:', right: `${backup}:` })
})

test('both panes are the same after a reload', async () => {
  const page = show(documents, `${backup}:`)
  await user.dblClick(await row('Left', 'Projects'))
  await row('Left', 'website')
  await user.click(pane('Right').getByRole('button', { name: 'Name' }))
  await user.type(pane('Right').getByLabelText('Filter this folder'), 'da')
  await waitFor(() => expect(names('Right')).toEqual(['damaged', 'daily']))
  page.unmount()
  render(
    <EngineProvider store={store}>
      <FilesScreen />
    </EngineProvider>,
  )
  await row('Left', 'website')
  await row('Right', 'daily')
  expect(names('Right')).toEqual(['damaged', 'daily'])
  await user.click(pane('Left').getByRole('button', { name: 'Back' }))
  await row('Left', 'Contracts')
})

test('a link to one pane leaves the other one where it is', async () => {
  show(documents, `${backup}:`)
  await row('Left', 'Contracts')
  act(() => navigate('files', { right: 'local:media' }))
  await row('Right', 'usb')
  expect(address()).toEqual({ left: documents, right: 'local:media' })
})

test('names that the engine cannot be asked for are left out, and the message says why', async () => {
  const { children } = node('local', 'srv')
  children.set('good.txt', file(1))
  children.set('bad\ufffd.txt', file(1))
  const original = store.client.files.bind(store.client)
  vi.spyOn(store.client, 'files').mockImplementation(async (...args) => {
    const page = await original(...args)
    return {
      ...page,
      entries: page.entries.map((entry) => (entry.name.includes('\ufffd') ? { ...entry, path_b64: 'c3J2L2JhZP8' } : entry)),
    }
  })
  show('local:srv', `${backup}:`)
  await user.click(await row('Left', 'good'))
  await user.keyboard('{Control>}a{Enter}{/Control}')
  // The message goes away. The line of the copy stays, and never looks like a complete success.
  const line = () => screen.getByRole('group', { name: 'Last copy' })
  await waitFor(() => expect(screen.getAllByText(/^"bad\\ufffd.txt" was not copied: /)).toHaveLength(2))
  expect(sources(fake.transfers.list()[0])).toEqual(['backup', 'good.txt'])
  act(() => fake.transfers.step(1))
  act(() => fake.transfers.step(1))
  act(() => fake.transfers.step(1))
  await waitFor(() => expect(line().textContent).toContain('1 file copied'))
  expect(line().querySelector(`.${styles['ok']}`)).toBeNull()
  expect(line().querySelector(`.${styles['warn']}`)).not.toBeNull()
  await user.click(within(line()).getByRole('button', { name: 'Hide this line' }))
  expect(screen.getAllByText(/^"bad\\ufffd.txt" was not copied: /)).toHaveLength(1)
})

test('20,000 entries arrive in pages and only a few rows exist', async () => {
  show('c_w5t2hn6p3rzd:thumbnails', 'local:')
  await pane('Left').findByText('20,000 entries')
  expect(pane('Left').getAllByRole('row').length).toBeLessThan(60)
})

/** Changes the width of the window between wide and narrow. */
function layout() {
  const listeners = new Set<() => void>()
  let narrow = true
  vi.spyOn(window, 'matchMedia').mockImplementation(
    (media) =>
      ({
        media,
        get matches() {
          return narrow
        },
        addEventListener: (_: string, listener: () => void) => void listeners.add(listener),
        removeEventListener: (_: string, listener: () => void) => void listeners.delete(listener),
      }) as unknown as MediaQueryList,
  )
  return (next: boolean) =>
    act(() => {
      narrow = next
      for (const listener of listeners) listener()
    })
}

test('a narrow window has one pane, and still copies to the other one', async () => {
  layout()
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'empty.txt'))
  expect(screen.queryByRole('region', { name: 'Right pane' })).toBeNull()
  await user.click(copyButton('Left'))
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(1))
  expect(fake.transfers.list()[0]?.target).toEqual({ connection: backup, path: 'photos' })
  await user.click(screen.getByRole('tab', { name: 'Backup server: photos' }))
  await row('Right', '2023 Garden')
  // A link from another screen brings its pane to the front.
  act(() => navigate('files', { left: 'local:media' }))
  await row('Left', 'usb')
  // One with both panes says which one it is about, once.
  act(() => navigate('files', { left: documents, right: `${backup}:photos`, side: 'right' }))
  await row('Right', '2023 Garden')
  expect(address()).toEqual({ left: documents, right: `${backup}:photos` })
  await user.click(screen.getByRole('tab', { name: 'This computer: Documents' }))
  await row('Left', 'empty.txt')
})

test('a pane keeps its place while the other one is shown, and when the window changes', async () => {
  const setNarrow = layout()
  const page = show('local:home/user/Downloads', `${backup}:daily`)
  await user.click(await row('Left', 'recording'))
  const list = pane('Left').getByRole('grid')
  await user.click(screen.getByRole('tab', { name: /^Backup server/ }))
  await user.click(await row('Right', 'backup-003'))
  await user.click(screen.getByRole('tab', { name: /^This computer/ }))
  expect(pane('Left').getByRole('grid')).toBe(list)
  expect(currentRow('Left')).toContain('recording')
  setNarrow(false)
  expect(pane('Left').getByRole('grid')).toBe(list)
  expect(currentRow('Right')).toContain('backup-003')
  await user.click(await row('Right', 'backup-004'))
  setNarrow(true)
  expect(screen.queryByRole('region', { name: 'Left pane' })).toBeNull()

  // The pane that was in use comes back after a reload.
  page.unmount()
  render(
    <EngineProvider store={store}>
      <FilesScreen />
    </EngineProvider>,
  )
  await row('Right', 'backup-004')
  expect(screen.queryByRole('region', { name: 'Left pane' })).toBeNull()
})

test('the target of a copy is named with its connection', async () => {
  show('local:home/user/Documents/Contracts', `${backup}:Contracts`)
  await pane('Right').findByText('This folder does not exist')
  expect(copyButton('Left').textContent).toBe('Copy to Backup server: Contracts')
  expect(copyButton('Right').textContent).toBe('Copy to This computer: Contracts')
  expect(pane('Left').getByRole('grid', { name: 'Files in This computer: Contracts' })).toBeTruthy()
})

/** Makes a folder of the fake engine arrive in pages, one for each call of the result. */
function inPages(...pages: string[][]) {
  const answers: (() => void)[] = []
  const entry = (name: string) => ({ name, path: `srv/${name}`, kind: 'file' as const, size: 1, mtime: null })
  const original = store.client.files.bind(store.client)
  vi.spyOn(store.client, 'files').mockImplementation(async (id, path, cursor, signal) => {
    if (path !== 'srv') return original(id, path, cursor, signal)
    const at = Number(cursor)
    await new Promise<void>((resolve) => answers.push(resolve))
    const next = at + 1 < pages.length ? String(at + 1) : null
    return { entries: (pages[at] ?? []).map(entry), complete: true, warnings: [], next }
  })
  return async () => {
    await waitFor(() => expect(answers).toHaveLength(1))
    await act(async () => answers.shift()?.())
  }
}

test('everything that is selected includes what is still being read, and nothing is copied before', async () => {
  const nextPage = inPages(['a', 'b'], ['c'], ['d'])
  show('local:srv', `${backup}:`)
  await nextPage()
  await user.click(await row('Left', 'a'))
  await user.keyboard('{Control>}a{Enter}{/Control}')
  expect(await screen.findByText(/^You have selected everything, but this folder is still being read/)).toBeTruthy()
  expect(fake.transfers.list()).toEqual([])
  await nextPage()
  expect(pane('Left').getByText('Reading… 3 files selected, 3 B so far')).toBeTruthy()
  await nextPage()
  expect(pane('Left').getByText('4 files selected, 4 B')).toBeTruthy()
  await user.click(copyButton('Left'))
  await waitFor(() => expect(sources(fake.transfers.list()[0])).toEqual(['a', 'b', 'c', 'd']))
})

test('a part that was selected while a folder is read stays a part, and says so', async () => {
  const nextPage = inPages(['a1', 'b1'], ['a2', 'b2'], ['a3'])
  show('local:srv', `${backup}:`)
  await nextPage()
  await user.type(pane('Left').getByLabelText('Filter this folder'), 'a')
  await waitFor(() => expect(names('Left')).toEqual(['a1']))
  // Everything that matches, and not everything that comes later without a filter.
  await user.keyboard('{Enter}{Control>}a{/Control}')
  await nextPage()
  await waitFor(() => expect(names('Left')).toEqual(['a1', 'a2']))
  await user.clear(pane('Left').getByLabelText('Filter this folder'))
  await nextPage()
  await waitFor(() => expect(names('Left')).toHaveLength(5))
  expect(pane('Left').getByText('2 files of 5 entries selected, 2 B')).toBeTruthy()
  await user.click(copyButton('Left'))
  await waitFor(() => expect(sources(fake.transfers.list()[0])).toEqual(['a1', 'a2']))
})

test('a click on the only row that is there does not select the rest of the folder', async () => {
  const nextPage = inPages(['a'], ['b'])
  show('local:srv', `${backup}:`)
  await nextPage()
  await user.click(await row('Left', 'a'))
  await nextPage()
  expect(await pane('Left').findByText('1 file of 2 entries selected, 1 B')).toBeTruthy()
})

test('the keys go on in the list after a button in its place has done its work', async () => {
  show(`${backup}:private`, 'c_a6n3g5z2wq7t:')
  await pane('Left').findByText('Access was refused')
  delete node(backup, 'private').trouble.fails
  node(backup, 'private').children.set('plan.txt', file(1))
  pane('Left').getByRole('button', { name: 'Try again' }).focus()
  await user.keyboard('{Enter}')
  await row('Left', 'plan')
  await waitFor(() => expect(document.activeElement).toBe(pane('Left').getByRole('grid')))
  expect(currentRow('Left')).toContain('plan')

  await user.type(pane('Left').getByLabelText('Filter this folder'), 'nothing')
  const clear = await pane('Left').findByRole('button', { name: 'Clear the filter' })
  act(() => clear.focus())
  await user.keyboard('{Enter}')
  await row('Left', 'plan')
  await waitFor(() => expect(document.activeElement).toBe(pane('Left').getByRole('grid')))

  await user.click(await pane('Right').findByRole('button', { name: 'Review the server key' }))
  await user.click(screen.getByRole('button', { name: 'Trust this key' }))
  await row('Right', 'www')
  await waitFor(() => expect(document.activeElement).toBe(pane('Right').getByRole('grid')))
})

test('the start and the end of a copy are said, and not the numbers in between', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'Contracts'))
  await row('Right', '2023 Garden')
  const said = () => screen.getAllByRole('status').map((each) => each.textContent).join('')
  expect(said()).toBe('')
  await user.click(copyButton('Left'))
  await waitFor(() => expect(said()).toBe('Copying 1 entry to Backup server: photos'))
  act(() => fake.transfers.step(1))
  act(() => fake.transfers.step(1))
  await waitFor(() => expect(screen.getByRole('group', { name: 'Last copy' }).textContent).toMatch(/of 38 files copied/))
  expect(said()).toBe('Copying 1 entry to Backup server: photos')
  act(() => {
    for (let n = 0; n < 60; n++) fake.transfers.step(1)
  })
  await waitFor(() => expect(said()).toBe('38 files copied'))
})

test('without any connection it leads to the screen that makes one', async () => {
  fake.connections.length = 0
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().connections.data).toEqual([]))
  show()
  expect(await pane('Left').findByText('There are no connections yet')).toBeTruthy()
})

test('connections that cannot be read are an error and not a lack of connections', async () => {
  const failed = await signedIn()
  store.stop()
  store = failed.store
  vi.spyOn(store, 'getState').mockReturnValue({
    ...store.getState(),
    connections: { data: null, error: Object.assign(new Error(), { code: 'store_locked', message: 'the store is locked', retryable: false }) as never },
  })
  show()
  expect((await pane('Left').findByRole('alert')).textContent).toContain('The connections are locked')
  expect(pane('Left').queryByText('There are no connections yet')).toBeNull()
})

test('a finished transfer with failed files is not called a success', () => {
  const transfer = fake.transfers.create({ sources: [{ connection: 'local', path: 'srv' }], target: { connection: backup, path: '' } })
  const files = counts(5, 3, 1, 1)
  expect(describeTransfer({ ...transfer, state: 'finished', files })).toEqual({
    text: '3 files copied, 1 skipped, 1 failed',
    tone: 'danger',
  })
  const none = counts(0, 0)
  expect(describeTransfer({ ...transfer, state: 'finished', scanned: true, files: none }).tone).toBe('warn')
  const reason = { code: 'trust_required' as const, message: '', retryable: false }
  expect(describeTransfer({ ...transfer, state: 'waiting', reason })).toEqual({
    text: 'The copy needs you: The server key needs your approval',
    tone: 'danger',
  })
})

test('a finished transfer that did not look at everything is not called a success', () => {
  const transfer = fake.transfers.create({ sources: [{ connection: 'local', path: 'srv' }], target: { connection: backup, path: '' } })
  const files = counts(5, 5)
  expect(describeTransfer({ ...transfer, state: 'finished', scanned: true, files })).toEqual({ text: '5 files copied', tone: 'ok' })
  expect(describeTransfer({ ...transfer, state: 'finished', scanned: false, files })).toEqual({
    text: 'Not complete: 5 files copied',
    tone: 'danger',
  })
  expect(describeTransfer({ ...transfer, state: 'finished', scanned: true, files, warnings: ['x'] })).toEqual({
    text: '5 files copied, with warnings',
    tone: 'warn',
  })
})

test('a copy of several transfers is as good as the worst of them', () => {
  const request = { sources: [{ connection: 'local', path: 'srv' }], target: { connection: backup, path: '' } }
  const finished = (done: number, failed: number): Transfer => ({
    ...fake.transfers.create(request),
    state: 'finished',
    scanned: true,
    files: counts(done + failed, done, 0, failed),
  })
  const [bad, good] = [finished(13_785, 500), finished(5_715, 0)]
  const described = (...parts: Transfer[]) => {
    const copy = together(parts)
    return copy && describeTransfer(copy)
  }
  expect(described(bad, good)).toEqual({ text: '19,500 files copied, 500 failed', tone: 'danger' })
  expect(described({ ...good, scanned: false }, good)?.tone).toBe('danger')
  expect(described(good, { ...good, state: 'cancelled' })?.text).toMatch(/^Cancelled/)
  expect(described(good, { ...good, state: 'active' })?.text).toBe('11,430 of 11,430 files copied')
  const reason = { code: 'remote_auth_failed' as const, message: '', retryable: false }
  expect(described({ ...good, state: 'active' }, { ...good, state: 'waiting', reason })?.text).toMatch(/^The copy needs you/)
  expect(described({ ...good, state: 'new state' as never }, good)?.tone).toBeNull()
  expect(together([])).toBeNull()
})

test('the line follows all transfers of a very large copy', async () => {
  const { children } = node('local', 'srv')
  // Names so long that not all of them fit into one request.
  for (let n = 0; n < 5_000; n++) children.set(`${n} ${'x'.repeat(230)}`, file(1))
  show('local:srv', `${backup}:`)
  await user.click(await row('Left', '0 x'))
  await user.keyboard('{Control>}a{Enter}{/Control}')
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(2))
  const [second, first] = fake.transfers.list()
  if (!first || !second) throw new Error('there are two')
  const files = counts(10, 10)
  act(() => {
    fake.transfers.editTransfer(first.id, { state: 'finished', scanned: true, files: { ...files, done: 7, failed: 3 } })
    fake.transfers.editTransfer(second.id, { state: 'finished', scanned: true, files })
  })
  const line = await screen.findByRole('group', { name: 'Last copy' })
  await waitFor(() => expect(line.textContent).toContain('17 files copied, 3 failed'))
  expect(within(line).getByRole('link', { name: 'Show the transfers' })).toBeTruthy()
  // What is known about the rest is not enough for the whole.
  act(() => fake.transfers.remove(first.id))
  await waitFor(() => expect(screen.queryByRole('group', { name: 'Last copy' })).toBeNull())
})
