import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { type FakeFolder, file, find, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'
import { aDelete, aMove, aRename, aRestore, counts as files } from '../transfers/samples'
import { describeTransfer } from './Lines'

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

function show(left: string, right: string) {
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
const noRow = (side: 'Left' | 'Right', name: string) =>
  waitFor(() => expect(pane(side).queryByRole('row', { name: new RegExp(`^${name}(?! \\()`) })).toBeNull())
const button = (side: 'Left' | 'Right', name: RegExp | string) => pane(side).getByRole('button', { name })
const line = (name = 'Last deletion') => screen.findByRole('group', { name })
const list = () => fake.transfers.list()

function node(connection: string, path: string): FakeFolder {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  const found = tree && find(tree, path)
  if (found?.kind !== 'folder') throw new Error(`no folder ${path}`)
  return found
}

/** Waits until something has been asked for, and lets the fake engine do it. */
async function work(count: number) {
  await waitFor(() => expect(list()).toHaveLength(count))
  await act(async () => {
    fake.transfers.step(1)
    fake.transfers.step(1)
  })
}

/** Keeps all new transfers on their way to the engine, or their answers on the way back, until `answer` is called. */
function hold(what: 'requests' | 'answers') {
  let open = () => {}
  const held = new Promise<void>((resolve) => (open = resolve))
  const original = store.client.createTransfer.bind(store.client)
  const create = vi.spyOn(store.client, 'createTransfer').mockImplementation(async (request) => {
    if (what === 'requests') await held
    const transfer = await original(request)
    await held
    return transfer
  })
  return { create, answer: () => act(async () => open()) }
}

const lost = () => new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })

/** The connection to the engine breaks after it has got the next request of this kind. */
function loseAnswer(what: 'createTransfer' | 'restoreTransfer') {
  const original = store.client[what].bind(store.client) as (request: unknown) => Promise<unknown>
  vi.spyOn(store.client, what).mockImplementationOnce(async (request: unknown) => {
    await original(request)
    throw lost()
  })
}

const restores = () => list().filter(({ operation }) => operation === 'restore')
const grid = (side: 'Left' | 'Right') => pane(side).getByRole('grid')
const selectedIn = (side: 'Left' | 'Right') =>
  pane(side)
    .getAllByRole('row')
    .filter((each) => each.getAttribute('aria-selected') === 'true')
    .map((each) => each.querySelector('bdi')?.textContent)

async function deleteOne(name: string) {
  await user.click(await row('Left', name))
  await user.keyboard('{Delete}')
}

test('F2 gives a file a new name, and then that row is selected', async () => {
  show(documents, `${backup}:`)
  // A rule for copies must not turn a rename into something else.
  await user.click(screen.getByRole('button', { name: /^If a name exists/ }))
  await user.click(screen.getByRole('menuitemradio', { name: /^Skip/ }))
  await user.click(await row('Left', 'empty'))
  await user.keyboard('{F2}')
  const field = within(screen.getByRole('dialog', { name: 'Rename "empty.txt"' })).getByRole<HTMLInputElement>('textbox', { name: 'New name' })
  expect(document.activeElement).toBe(field)
  expect([field.selectionStart, field.selectionEnd]).toEqual([0, 5]) // without the end of the name
  await user.clear(field)
  await user.type(field, 'full.txt{Enter}')
  await work(1)
  expect(list()[0]).toMatchObject({ operation: 'move', name: 'full.txt', on_conflict: 'fail', target: { path: 'home/user/Documents' } })
  expect((await row('Left', 'full')).getAttribute('aria-selected')).toBe('true')
  await noRow('Left', 'empty')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(document.activeElement).toBe(pane('Left').getByRole('grid'))
  expect(document.getElementById(document.activeElement?.getAttribute('aria-activedescendant') ?? '')?.textContent).toContain('full.txt')
  expect((await line('Last rename')).textContent).toContain('Renamed to "full.txt"')
})

test('a line break in the old name does not cost the end of the name', async () => {
  node('local', 'home/user/Documents').children.set('two\nlines.txt', file(1))
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'two'))
  await user.keyboard('{F2}')
  const field = screen.getByRole<HTMLInputElement>('textbox', { name: 'New name' })
  expect(field.value.slice(field.selectionStart ?? 0, field.selectionEnd ?? 0)).toBe('twolines')
  expect(screen.getByText('The old name has a line break. The new one will not have it.')).toBeTruthy()
})

test('a name that is taken stays in the dialog, whoever knows of it', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  await user.click(button('Left', 'Rename'))
  const field = screen.getByRole('textbox', { name: 'New name' })
  await user.clear(field)
  await user.keyboard('{Enter}')
  expect(screen.getByText('Type a name.')).toBeTruthy()
  await user.type(field, 'Contracts{Enter}')
  expect(screen.getByText('There is already something with this name here.')).toBeTruthy()
  expect(list()).toEqual([])

  // The list is older than this one.
  node('local', 'home/user/Documents').children.set('late.txt', file(1))
  await user.clear(field)
  await user.type(field, 'late.txt{Enter}')
  await work(1)
  expect(await screen.findByText('There is already something with this name here.')).toBeTruthy()
  expect(field).toHaveProperty('value', 'late.txt')
  expect(document.activeElement).toBe(field)
  // The dialog has said it, so the list of transfers has nothing to report.
  expect(list()).toEqual([])
  expect(screen.queryByRole('group', { name: 'Last rename' })).toBeNull()

  // The old name is no mistake, and nothing to do.
  await user.clear(field)
  await user.type(field, 'empty.txt{Enter}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(list()).toEqual([])
})

test('a question about a name does not outlive its folder', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  await user.keyboard('{F2}')
  expect(screen.getByRole('dialog')).toBeTruthy()
  // As with the back button of the browser. With another folder below it, the name would be a move.
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:` }))
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('only a single thing with a name of its own can be renamed', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'Contracts'))
  expect(button('Left', 'Rename')).toHaveProperty('disabled', false)
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}{F2}')
  expect(button('Left', 'Rename')).toHaveProperty('disabled', true)
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('F7 makes a folder, which both panes show and one has selected', async () => {
  show('local:srv', 'local:srv')
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{F7}')
  await user.type(within(screen.getByRole('dialog', { name: 'New folder in "srv"' })).getByRole('textbox', { name: 'Name' }), 'photos{Enter}')
  expect((await row('Left', 'photos')).getAttribute('aria-selected')).toBe('true')
  expect((await row('Right', 'photos')).getAttribute('aria-selected')).toBe('false')
  expect(node('local', 'srv').children.get('photos')?.kind).toBe('folder')
  await waitFor(() => expect(document.activeElement).toBe(pane('Left').getByRole('grid')))
})

test('where a folder cannot be made, the dialog says so and keeps the name', async () => {
  show('c_w5t2hn6p3rzd:', 'local:srv')
  await row('Left', 'masters')
  await user.click(button('Left', 'New folder'))
  const field = screen.getByRole('textbox', { name: 'Name' })
  const refusal = new EngineError({ code: 'remote_denied', message: 'the key may not write here', retryable: false })
  vi.spyOn(store.client, 'createFolder').mockRejectedValueOnce(refusal)
  await user.type(field, 'photos{Enter}')
  expect((await screen.findByRole('alert')).textContent).toContain('The key may not write here.')
  expect(field).toHaveProperty('value', 'photos')
  // The same name works as soon as the key may.
  await user.type(field, '{Enter}')
  await row('Left', 'photos')
})

test('Del puts things into the trash without a question, and the line brings them back', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'Contracts'))
  await user.keyboard('{Control>}')
  await user.click(await row('Left', 'empty'))
  await user.keyboard('{/Control}{Delete}')
  // On their way out, they are marked, and the same key does not take them again.
  const leaving = await row('Left', 'empty.txt .*being deleted')
  expect(leaving.className).toContain('leaving')
  await user.click(leaving)
  expect(button('Left', 'Delete')).toHaveProperty('disabled', true)
  await user.keyboard('{Delete}')
  await work(1)
  expect(list()[0]).toMatchObject({ operation: 'delete', target: null, sources: [{ path: 'home/user/Documents/Contracts' }, { path: 'home/user/Documents/empty.txt' }] })
  await noRow('Left', 'empty')
  await noRow('Left', 'Contracts')
  const last = await line()
  expect(last.textContent).toContain('2 entries moved to the trash')
  // The trash itself is nothing that the user has made.
  expect(pane('Left').getByText('8 entries')).toBeTruthy()

  await user.click(within(last).getByRole('button', { name: 'Put back' }))
  await work(2)
  await row('Left', 'empty')
  await row('Left', 'Contracts')
  expect((await line('Last restore')).textContent).toContain('2 entries put back')
  expect(screen.queryByRole('group', { name: 'Last deletion' })).toBeNull()
})

test('a marked row stays marked until the folder has been read again', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  await user.keyboard('{Meta>}{Backspace}{/Meta}')
  await row('Left', 'empty.txt .*being deleted')
  // The answer about the folder is on its way as long as nobody lets it through.
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  const original = store.client.files.bind(store.client)
  const read = vi.spyOn(store.client, 'files').mockImplementation(async (...args) => {
    await held
    return original(...args)
  })
  await work(1)
  await waitFor(() => expect(store.getState().transfers.data?.[0]?.state).toBe('finished'))
  await waitFor(() => expect(read).toHaveBeenCalled())
  expect(pane('Left').getByRole('row', { name: /^empty.txt .*being deleted/ })).toBeTruthy()
  await act(async () => answer())
  await noRow('Left', 'empty')
})

test('no row stays marked if the folder cannot be read again', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await row('Left', 'empty.txt .*being deleted')
  vi.spyOn(store.client, 'files').mockRejectedValue(new EngineError({ code: 'remote_error', message: 'broken', retryable: true }))
  await work(1)
  expect(await pane('Left').findByText(/This list is old or not complete/)).toBeTruthy()
  expect(pane('Left').queryByText(/being deleted/)).toBeNull()
})

test('while something is put back, what has its name now can be used', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(1)
  await noRow('Left', 'empty')
  node('local', 'home/user/Documents').children.set('empty.txt', file(7))
  await user.click(within(await line()).getByRole('button', { name: 'Put back' }))
  await waitFor(() => expect(restores()).toHaveLength(1))
  await user.click(pane('Left').getByRole('button', { name: /Read the folder again|Refresh|Reload/ }))
  const present = await row('Left', 'empty')
  expect(present.className).not.toContain('leaving')
  expect(present.textContent).not.toContain('being put back')
})

test('a folder that a restore makes again appears in the pane that shows the one above it', async () => {
  show('local:home/user', `${documents}/Contracts`)
  const [first] = [...node('local', 'home/user/Documents/Contracts').children.keys()]
  await user.click(await row('Right', first ?? ''))
  await user.keyboard('{Delete}')
  await work(1)
  // Somebody deletes the folder in which it was, and the things in it come back.
  const read = vi.spyOn(store.client, 'files')
  await user.keyboard('{Control>}z{/Control}')
  await waitFor(() => expect(restores()).toHaveLength(1))
  read.mockClear()
  await work(2)
  await waitFor(() => expect(read.mock.calls.map(([, path]) => path)).toContain('home/user'))
})

test('Ctrl+Z puts back what was deleted last, and then what was deleted before', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  await user.keyboard('{Delete}')
  await work(1)
  await noRow('Left', 'empty')
  await user.click(await row('Left', 'Contracts'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(2))
  // Whoever has slipped is faster than the server.
  await user.keyboard('{Control>}z{/Control}')
  // Held down for too long, the key means one deletion and not all of them.
  fireEvent.keyDown(grid('Left'), { key: 'z', ctrlKey: true, repeat: true })
  await work(2)
  await work(3)
  await row('Left', 'Contracts')
  expect(restores()).toHaveLength(1)
  expect(pane('Left').queryByRole('row', { name: /^empty/ })).toBeNull()
  await user.keyboard('{Control>}z{/Control}')
  await work(4)
  await row('Left', 'empty')
  await user.keyboard('{Control>}z{/Control}')
  expect(list()).toHaveLength(4)
})

test('in the filter, Ctrl+Z belongs to the text', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  await user.keyboard('{Delete}')
  await work(1)
  await line()
  await user.click(pane('Left').getByRole('searchbox'))
  await user.keyboard('{Control>}z{/Control}')
  expect(list()).toHaveLength(1)
})

test('things move to the other pane if it shows the same connection', async () => {
  show('local:home/user/Downloads', 'local:srv')
  await row('Right', 'backup')
  await user.click(await row('Left', 'latest')) // a link, which cannot be copied
  await user.click(button('Left', 'Move to This computer: srv'))
  await work(1)
  expect(list()[0]).toMatchObject({ operation: 'move', on_conflict: 'keep_both', target: { connection: 'local', path: 'srv' } })
  await row('Right', 'latest')
  await noRow('Left', 'latest')
  expect((await line('Last move')).textContent).toContain('1 entry moved')
})

test('a move waits while the disk of its target may be away', async () => {
  node('local', 'media/usb').children.set('photos', folder())
  show('local:srv', 'local:media/usb')
  await row('Right', 'photos')
  node('local', 'media/usb').children.clear()
  await user.click(await row('Left', 'backup'))
  await user.click(button('Left', /^Move to/))
  await work(1)
  await waitFor(async () => expect((await line('Last move')).textContent).toContain(
    'The move needs you: "photos" is not in the target folder any more, so its disk may not be mounted.',
  ))
  expect(node('local', 'srv').children.has('backup')).toBe(true)
})

test('the menu has everything that the keys can do', async () => {
  show('local:home/user/Documents/Projects', 'local:srv')
  await user.pointer({ keys: '[MouseRight]', target: await row('Left', 'website') })
  const items = () => screen.getAllByRole('menuitem').map((item) => item.textContent)
  expect(items()).toEqual([
    'OpenEnter',
    'Work out the size',
    'Copy to This computer: srvCtrl+Enter',
    'Move to This computer: srv',
    'CutCtrl+X',
    'CopyCtrl+C',
    'PasteCtrl+V',
    'RenameF2',
    'DuplicateCtrl+D',
    'DeleteDel',
    'PreviewF3',
    'DetailsAlt+Enter',
    'New folderF7',
    'New fileShift+F7',
    'Upload files…',
    'Upload a folder…',
    'Copy the list as…',
    'Select allCtrl+A',
    'Reload',
    'New encrypted folder…',
    'Open as encrypted folder…',
    'Add as a connection…',
  ])
  await user.click(screen.getByRole('menuitem', { name: /^Delete/ }))
  await work(1)
  await noRow('Left', 'website')
})

test('a rename does not hide a copy that still runs', async () => {
  show('local:home/user/Downloads', `${backup}:`)
  await user.click(await row('Left', 'recording'))
  await user.click(button('Left', /^Copy to/))
  await line('Last copy')
  await user.click(await row('Left', 'driver'))
  await user.keyboard('{Delete}')
  await work(2)
  expect((await line('Last deletion')).textContent).toContain('1 entry moved to the trash')
  expect((await line('Earlier copy')).textContent).toContain('0 of 1 file copied')
  // What has ended makes room for what comes next.
  await user.click(await row('Left', 'latest'))
  await user.keyboard('{Delete}')
  await work(3)
  await waitFor(() => expect(screen.getAllByRole('group', { name: /deletion|copy/ })).toHaveLength(2))
  await user.click(within(await line('Earlier copy')).getByRole('button', { name: 'Hide this line' }))
  expect(screen.queryByRole('group', { name: 'Earlier copy' })).toBeNull()
})

test('something that another transfer works with stays, and the message leads there', async () => {
  const { id } = fake.transfers.create({ sources: [{ connection: 'local', path: 'home/user/Documents/Contracts' }], target: { connection: backup, path: '' } })
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'Contracts'))
  await user.keyboard('{Delete}')
  expect(await screen.findByText('"Contracts" was not deleted: another transfer still works with it.')).toBeTruthy()
  // It is still selected, because nothing has happened.
  expect(button('Left', 'Delete')).toHaveProperty('disabled', false)
  await user.click(screen.getByRole('button', { name: 'Show it' }))
  expect(window.location.pathname + window.location.search).toBe(`/transfers?id=${id}`)
})

test('the line says why a thing could not be deleted', async () => {
  show(`${backup}:`, 'local:srv')
  await user.click(await row('Left', 'photos'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  node(backup, 'photos').trouble.fails = ['cannot_move', 'the folder "photos" cannot be renamed there']
  await work(1)
  await waitFor(async () =>
    expect((await line()).textContent).toContain('Nothing was deleted: The folder "photos" cannot be renamed there.'),
  )
  expect(within(await line()).queryByRole('button', { name: 'Put back' })).toBeNull()
  // It is still there, and so it is not marked any more.
  await row('Left', 'photos .*folder')
  await waitFor(() => expect(pane('Left').queryByText(/being deleted/)).toBeNull())
})

test('an empty folder with a trash says where everything is', async () => {
  show('local:srv', `${backup}:`)
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{Delete}')
  await work(1)
  expect(await pane('Left').findByText('This folder is empty')).toBeTruthy()
  expect(pane('Left').getByText('What was deleted here is in the trash.')).toBeTruthy()
  expect(pane('Left').getByText('0 entries')).toBeTruthy()
  await user.click(button('Left', 'Show hidden entries'))
  await row('Left', '\\.filebridge-trash')
  await user.click(button('Left', 'Show hidden entries'))
  await user.click(button('Left', 'Open the trash'))
  expect(window.location.pathname + window.location.search).toBe('/trash?connection=local')
})

test('without an answer, nobody claims that nothing was deleted', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  fake.offline = true
  fireEvent.keyDown(pane('Left').getByRole('grid'), { key: 'Delete' })
  expect((await screen.findByText(/^The engine cannot be reached.*The deletion may have started/)).textContent).not.toContain('Nothing')
})

test('Ctrl+Z is about the deletion that the engine has not answered to yet, and not about an older one', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(1)
  await noRow('Left', 'empty')
  const { answer } = hold('answers')
  await deleteOne('Contracts')
  await user.keyboard('{Control>}z{/Control}')
  await work(2)
  await answer()
  await work(3)
  expect(restores()).toMatchObject([{ sources: [{ path: expect.stringMatching(/\/Contracts$/) }] }])
  await row('Left', 'Contracts')
  expect(pane('Left').queryByRole('row', { name: /^empty/ })).toBeNull()
})

test('Ctrl+Z brings nothing older back if the last deletion was refused meanwhile', async () => {
  const { id } = fake.transfers.create({ sources: [{ connection: 'local', path: 'home/user/Documents/Contracts' }], target: { connection: backup, path: '' } })
  fake.transfers.control(id, 'pause')
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(2)
  await noRow('Left', 'empty')
  const { answer } = hold('requests')
  await deleteOne('Contracts')
  await user.keyboard('{Control>}z{/Control}')
  await answer()
  await screen.findByText(/^"Contracts" was not deleted/)
  expect(restores()).toEqual([])
  // Now it is known that nothing has come of it.
  await user.keyboard('{Control>}z{/Control}')
  await work(3)
  await row('Left', 'empty')
})

test('Ctrl+Z leads to the trash if the last deletion was taken off the list', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(1)
  await noRow('Left', 'empty')
  await deleteOne('Contracts')
  await work(2)
  await noRow('Left', 'Contracts')
  act(() => fake.transfers.remove(list()[0]?.id ?? ''))
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  act(() => grid('Left').focus())
  await user.keyboard('{Control>}z{/Control}')
  expect(await screen.findByText(/^The last deletion is not in the list of transfers any more/)).toBeTruthy()
  expect(restores()).toEqual([])
  await user.click(screen.getByRole('button', { name: 'Open the trash' }))
  expect(window.location.pathname + window.location.search).toBe('/trash')
  // Once this is said, the key goes on to the one before.
  act(() => navigate('files', { left: documents, right: `${backup}:` }))
  act(() => grid('Left').focus())
  await user.keyboard('{Control>}z{/Control}')
  await work(2)
  await row('Left', 'empty')
})

test('Ctrl+Z during a deletion that fails then does not say that something is gone', async () => {
  show(documents, `${backup}:`)
  vi.spyOn(fake.trash, 'step').mockReturnValue({ state: 'failed', error: payload('remote_denied', 'permission denied') })
  await deleteOne('empty')
  await user.keyboard('{Control>}z{/Control}')
  await work(1)
  expect(await screen.findByText('The last deletion has taken nothing away, so there is nothing to put back.')).toBeTruthy()
  expect(restores()).toEqual([])
})

test('Ctrl+Z does not put back something older if what was deleted last is gone for good', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(1)
  await noRow('Left', 'empty')
  await deleteOne('Contracts')
  await work(2)
  await noRow('Left', 'Contracts')
  const [last] = fake.trash.page({}, null).entries
  act(() => void fake.transfers.eraseTrash({ ids: [last?.id ?? ''] }))
  await work(3)
  await waitFor(() => expect(store.getState().transfers.data?.find(({ id }) => id === last?.transfer)?.in_trash).toBe(0))
  await user.keyboard('{Control>}z{/Control}')
  expect(await screen.findByText(/^Nothing of the last deletion is left to put back\./)).toBeTruthy()
  expect(restores()).toEqual([])
  // Once this is said, the key goes on to the one before.
  await user.keyboard('{Control>}z{/Control}')
  await work(4)
  await row('Left', 'empty')
})

test('Ctrl+Z does not put back something older if the answer to the last deletion was lost', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(1)
  await noRow('Left', 'empty')
  loseAnswer('createTransfer')
  await deleteOne('Contracts')
  await screen.findByText(/The deletion may have started all the same/)
  await work(2)
  await user.keyboard('{Control>}z{/Control}')
  expect(await screen.findByText(/^The answer to the last deletion was lost\. If it has happened/)).toBeTruthy()
  expect(restores()).toEqual([])
})

test('a wish waits for the one before it, and only the same one is refused', async () => {
  show(documents, `${backup}:`)
  const { answer, create } = hold('requests')
  await deleteOne('empty')
  await user.keyboard('{Delete}') // a double click, so to say
  expect(button('Left', 'Delete').getAttribute('aria-busy')).toBe('true')
  await user.click(await row('Left', 'Contracts'))
  // The button is about what is selected now.
  expect(button('Left', 'Delete').getAttribute('aria-busy')).toBeNull()
  await user.click(button('Left', 'Delete'))
  await user.click(await row('Left', 'Projects'))
  expect(create).toHaveBeenCalledTimes(1)
  await answer()
  await waitFor(() => expect(list()).toHaveLength(2))
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(2))
  expect(list().map(({ sources }) => sources.map(({ path }) => path.slice(path.lastIndexOf('/') + 1)))).toEqual([['Contracts'], ['empty.txt']])
  // What was selected since stays selected.
  await waitFor(() => expect(screen.queryAllByRole('group', { name: /deletion$/ })).toHaveLength(2))
  expect(selectedIn('Left')).toEqual(['Projects'])
})

test('"Put back" works while something else is being asked for', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(1)
  await noRow('Left', 'empty')
  const { answer } = hold('requests')
  await user.click(await row('Left', 'Contracts'))
  await user.keyboard('{Control>}{Enter}{Enter}{/Control}')
  await user.click(within(await line()).getByRole('button', { name: 'Put back' }))
  await answer()
  await waitFor(() => expect(restores()).toHaveLength(1))
  // The key for the copy was pressed twice, and that is one copy.
  expect(list().filter(({ operation }) => operation === 'copy')).toHaveLength(1)
})

test('a lost answer to "Put back" is no claim that nothing was put back', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(1)
  loseAnswer('restoreTransfer')
  await user.click(within(await line()).getByRole('button', { name: 'Put back' }))
  const message = await screen.findByText(/Putting back may have started all the same/)
  expect(message.textContent).not.toContain('Nothing')
  await work(2)
  await row('Left', 'empty')
})

test('a thing whose end nobody knows is not called undeleted', async () => {
  const step = fake.trash.step.bind(fake.trash)
  vi.spyOn(fake.trash, 'step').mockImplementation((...args) => ({
    ...step(...args),
    state: 'failed',
    error: payload('remote_timeout', 'the server did not say what has become of it'),
  }))
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await work(1)
  await noRow('Left', 'empty')
  const last = await line()
  await waitFor(() => expect(last.textContent).toContain('Not certain: 1 entry may be in the trash'))
  expect(last.textContent).not.toContain('Nothing')
  expect(within(last).getByRole('button', { name: 'Put back' })).toBeTruthy()
})

test('a new row does not take the place of what was selected while the folder was read again', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  const original = store.client.files.bind(store.client)
  vi.spyOn(store.client, 'files').mockImplementation(async (...args) => {
    await held
    return original(...args)
  })
  await user.keyboard('{F7}Zebra{Enter}')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await user.keyboard('{Control>}a{/Control}')
  const before = selectedIn('Left')
  expect(before.length).toBeGreaterThan(5)
  await act(async () => answer())
  await row('Left', 'Zebra')
  expect(selectedIn('Left')).toEqual(before)
})

test('after a rename that has failed, nobody waits for the new name', async () => {
  vi.spyOn(fake.trash, 'step').mockReturnValue({ state: 'failed', error: payload('remote_denied', 'permission denied') })
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  await user.keyboard('{F2}{Control>}a{/Control}zz.txt{Enter}')
  await work(1)
  await waitFor(async () => expect((await line('Last rename')).textContent).toContain('Not renamed: Permission denied.'))
  // Somebody else makes a file of that name.
  node('local', 'home/user/Documents').children.set('zz.txt', file(1))
  await user.click(button('Left', 'Reload'))
  await row('Left', 'zz')
  expect(selectedIn('Left')).toEqual(['empty.txt'])
})

test('the focus goes to the list when a button has done its work', async () => {
  show(documents, 'local:srv')
  await row('Right', 'backup')
  await user.click(await row('Left', 'empty'))
  await user.click(button('Left', /^Move to/))
  expect(document.activeElement).toBe(grid('Left'))
  await work(1)
  await user.click(await row('Left', 'Budget 2026.xlsx'))
  await user.click(button('Left', /^Copy to/))
  expect(document.activeElement).toBe(grid('Left'))
  await work(2)
  await deleteOne('Contracts')
  await work(3)
  const last = await line()
  await user.click(within(last).getByRole('button', { name: 'Put back' }))
  await work(4)
  await waitFor(() => expect(last.isConnected).toBe(false))
  await waitFor(() => expect(document.activeElement).toBe(grid('Left')))
  const hide = within(await line('Last restore')).getByRole('button', { name: 'Hide this line' })
  await user.click(hide)
  await waitFor(() => expect(document.activeElement).toBe(grid('Left')))
})

test('a transfer that leaves the list before anybody has seen its end has ended', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await row('Left', 'empty.txt .*being deleted')
  act(() => void (fake.offline = true))
  fake.transfers.step(1)
  fake.transfers.step(1)
  fake.transfers.remove(list()[0]?.id ?? '')
  act(() => void (fake.offline = false))
  await noRow('Left', 'empty')
  expect(await row('Left', 'Contracts')).toBeTruthy()
})

test('a step that ends after its transfer was cancelled is seen too', async () => {
  show(documents, `${backup}:`)
  await deleteOne('empty')
  await waitFor(() => expect(list()).toHaveLength(1))
  await act(async () => {
    fake.transfers.step(1)
    fake.transfers.control(list()[0]?.id ?? '', 'cancel')
  })
  // The folder was read again, and the file is still there.
  await waitFor(() => expect(pane('Left').queryByText(/being deleted/)).toBeNull())
  await row('Left', 'empty')
  await act(async () => fake.transfers.step(1))
  await noRow('Left', 'empty')
  expect((await line()).textContent).toContain('Cancelled: 1 entry moved to the trash')
})

test('the newest line is at the top, where there is always room for it', async () => {
  show('local:home/user/Downloads', `${backup}:`)
  for (const [n, name] of ['recording', 'driver'].entries()) {
    await user.click(await row('Left', name))
    await user.keyboard('{Control>}{Enter}{/Control}')
    await waitFor(() => expect(screen.queryAllByRole('group', { name: /copy$/ })).toHaveLength(n + 1))
  }
  await deleteOne('latest')
  await line()
  expect(screen.getAllByRole('group', { name: /^(Last|Earlier)/ }).map((each) => each.getAttribute('aria-label'))).toEqual([
    'Last deletion',
    'Earlier copy',
    'Earlier copy',
  ])
})

test('a new folder that the pane does not show is not made without a word', async () => {
  show(documents, `${backup}:`)
  await user.click(await row('Left', 'empty'))
  await user.keyboard('{F7}.secret{Enter}')
  expect(await screen.findByText('The folder ".secret" was made, but hidden entries are not shown.')).toBeTruthy()
  // And it does not take the selection when it comes into sight.
  await user.click(button('Left', 'Show hidden entries'))
  await row('Left', '\\.secret')
  expect(selectedIn('Left')).toEqual(['empty.txt'])
  await user.type(pane('Left').getByRole('searchbox'), 'empty{Enter}')
  await user.keyboard('{F7}Plans{Enter}')
  expect(await screen.findByText('The folder "Plans" was made, but the filter hides it.')).toBeTruthy()
})

test('nobody has to wait in front of a dialog for a server that hangs', async () => {
  let answer = { good: () => {}, bad: () => {} }
  const original = store.client.createFolder.bind(store.client)
  vi.spyOn(store.client, 'createFolder').mockImplementation(async (...args) => {
    await new Promise<void>((resolve, reject) => {
      answer = { good: resolve, bad: () => reject(new EngineError({ code: 'remote_timeout', message: 'no answer', retryable: true })) }
    })
    return original(...args)
  })
  show('local:srv', `${backup}:`)
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{F7}first{Enter}')
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Do not wait' }))
  expect(screen.queryByRole('dialog')).toBeNull()
  await act(async () => answer.bad())
  expect(await screen.findByText('New folder in "srv": There was no answer in time. No answer.')).toBeTruthy()

  await user.keyboard('{F7}second{Enter}')
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Close' }))
  await user.click(await row('Left', 'backup'))
  // The next question stays, and keeps the focus, when the first one is answered.
  await user.keyboard('{F7}thi')
  await act(async () => answer.good())
  await row('Left', 'second')
  expect(selectedIn('Left')).toEqual(['backup'])
  expect(screen.getByRole('dialog').contains(document.activeElement)).toBe(true)
  await user.keyboard('rd')
  expect(screen.getByRole('textbox', { name: 'Name' })).toHaveProperty('value', 'third')
})

test('every operation has its own words in the line', () => {
  const now = { state: 'active' as const, finished_at: null, files: files(500, 3) }
  const text = (...args: Parameters<typeof describeTransfer>) => describeTransfer(...args).text
  expect(text(aMove(now))).toBe('3 of 500 entries moved')
  expect(text(aDelete(now))).toBe('3 of 500 entries moved to the trash')
  expect(text(aRestore(now))).toBe('3 of 500 entries put back')
  expect(text(aRename(now))).toBe('Renaming')
  const waiting = { state: 'waiting' as const, finished_at: null }
  expect(text(aDelete({ ...waiting, reason: payload('remote_unreachable', '') }))).toBe('The deletion is waiting: The server cannot be reached')
  expect(text(aRestore({ ...waiting, reason: payload('trust_required', '') }))).toBe('Putting back needs you: The server key needs your approval')
  expect(describeTransfer(aRename())).toEqual({ text: 'Renamed to "b.jpg"', tone: 'ok' })
  expect(describeTransfer(aRename({ files: files(1, 0, 0, 1) }), payload('exists', 'x'))).toEqual({
    text: 'Not renamed: there is already something called "b.jpg" here.',
    tone: 'danger',
  })
  // As long as nobody knows why, it can also be that the answer was lost.
  expect(text(aRename({ files: files(1, 0, 0, 1) }))).toBe('The renaming has failed')
  const timeout = payload('remote_timeout', 'it is at one of two places')
  expect(text(aRename({ files: files(1, 0, 0, 1) }), timeout)).toBe('The renaming has failed: It is at one of two places.')
  expect(text(aMove({ files: files(2, 0, 0, 2) }))).toBe('The move has failed')
  expect(text(aDelete({ files: files(2, 0, 0, 2), in_trash: 0 }))).toBe('Nothing was deleted')
  expect(describeTransfer(aDelete({ files: files(1, 0, 0, 1), in_trash: 1 }), timeout)).toEqual({
    text: 'Not certain: 1 entry may be in the trash',
    tone: 'danger',
  })
  expect(text(aDelete({ files: files(4, 1, 0, 3), in_trash: 3 }))).toBe('1 entry moved to the trash, 3 failed, but 2 of them may be in the trash')
  expect(text(aDelete({ files: files(3, 2, 0, 1), in_trash: 3 }), timeout)).toBe('2 entries moved to the trash, 1 failed, but may be in the trash')
  expect(text(aMove({ files: files(3, 1, 1, 1) }), payload('changed', 'it is another file now'))).toBe(
    '1 entry moved, 1 skipped, 1 failed: It is another file now.',
  )
  expect(describeTransfer(aDelete({ in_trash: 0 }))).toEqual({ text: '2 entries deleted, and nothing is left to put back', tone: null })
  expect(describeTransfer(aMove({ warnings: ['w'] }))).toEqual({ text: '2 entries moved, with warnings', tone: 'warn' })
})

test('something in which a program has saved a file that was not sent stays, and the message says what helps', async () => {
  fake.changes.add(backup, 'photos/new.jpg', { state: 'failed', reason: payload('remote_denied', 'you may not write there') })
  show(`${backup}:`, documents)
  await user.click(await row('Left', 'photos'))
  await user.keyboard('{Delete}')
  const text = await screen.findByText(/^Nothing was deleted\. It is still in use\. A program has saved "photos\/new\.jpg" in a mounted folder, .* look at what was not sent and decide there\.$/)
  expect(text.textContent).not.toContain('transfer')
  await user.click(screen.getByRole('button', { name: 'Show the files' }))
  expect(window.location.pathname).toBe('/unsent')
})
