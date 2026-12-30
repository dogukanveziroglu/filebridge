import { act, createEvent, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Activity } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, file, find, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'
import styles from './Files.module.css'

// Cut, copy and paste, second copies, new files, and dragging with Shift and over folders.

const backup = 'c_k3v7m2q9ab4x'
const media = 'c_w5t2hn6p3rzd'
const documents = 'local:home/user/Documents'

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
  // happy-dom has no such command. In a browser it sends the event, like the key does.
  document.execCommand = () => press('copy')
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

/** Sends the event of a key for the clipboard. True if the page has taken it. What it has written is then on the board. */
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
  act(() => {
    document.body.dispatchEvent(event)
  })
  if (event.defaultPrevented) board = written
  return event.defaultPrevented
}

function show(left: string, right: string) {
  act(() => navigate('files', { left, right }, { replace: true }))
  return render(shown('visible'))
}

const shown = (mode: 'visible' | 'hidden') => (
  <EngineProvider store={store}>
    <Activity mode={mode}>
      <FilesScreen />
    </Activity>
    <Toasts />
  </EngineProvider>
)

type PaneName = 'Left' | 'Right'
const pane = (side: PaneName) => within(screen.getByRole('region', { name: `${side} pane` }))
const row = (side: PaneName, name: string) => pane(side).findByRole('row', { name: new RegExp(`^${name}(?! \\()`) })
const focus = (side: PaneName) => act(() => pane(side).getByRole('grid').focus())
const list = () => fake.transfers.list()
const names = () => list().map(({ operation, on_conflict: rule, sources, target }) => [operation, rule, sources.map(({ path }) => path).join(), target && `${target.connection}:${target.path}`])
const isGrey = (each: HTMLElement) => each.classList.contains(styles['leaving'] ?? '')
const nextTurn = () => act(() => new Promise((resolve) => setTimeout(resolve, 0)))

function node(connection: string, path: string): FakeFolder {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  const found = tree && find(tree, path)
  if (found?.kind !== 'folder') throw new Error(`no folder ${path}`)
  return found
}

async function work() {
  await act(async () => {
    for (let n = 0; n < 3; n++) fake.transfers.step(1)
  })
}

test('Shift+F7 makes an empty file, and never in the place of something', async () => {
  show('local:srv', documents)
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{Shift>}{F7}{/Shift}')
  const field = within(screen.getByRole('dialog', { name: 'New file in "srv"' })).getByRole('textbox', { name: 'Name' })
  // Somebody has just made one with this name.
  node('local', 'srv').children.set('notes.txt', file(12))
  await user.type(field, 'notes.txt{Enter}')
  expect(await screen.findByText('There is already something with this name here.')).toBeTruthy()
  expect(node('local', 'srv').children.get('notes.txt')).toMatchObject({ size: 12 })
  // The list was too old to know it.
  await row('Left', 'notes.txt')
  await user.clear(field)
  await user.type(field, 'günlük.txt{Enter}')
  expect((await row('Left', 'günlük.txt')).getAttribute('aria-selected')).toBe('true')
  expect(node('local', 'srv').children.get('günlük.txt')).toMatchObject({ kind: 'file', size: 0 })
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(list()).toEqual([])
})

test('a new file whose answer was lost is in the list, and the dialog does not say that nothing has happened', async () => {
  show('local:srv', documents)
  await user.click(await row('Left', 'backup'))
  const original = store.client.createFile.bind(store.client)
  vi.spyOn(store.client, 'createFile').mockImplementationOnce(async (...args) => {
    await original(...args)
    throw new EngineError({ code: 'remote_timeout', message: 'no answer', retryable: true })
  })
  await user.click(pane('Left').getByRole('button', { name: 'New file' }))
  await user.keyboard('a.txt{Enter}')
  expect(await within(screen.getByRole('dialog')).findByText('No answer.')).toBeTruthy()
  await row('Left', 'a.txt')
})

test('Ctrl+D makes a second copy beside the original, whatever is chosen for names that exist', async () => {
  show(documents, documents)
  await user.click(await row('Left', 'empty.txt'))
  // Held down, the key makes one and not thirty.
  fireEvent.keyDown(pane('Left').getByRole('grid'), { key: 'd', ctrlKey: true })
  fireEvent.keyDown(pane('Left').getByRole('grid'), { key: 'd', ctrlKey: true, repeat: true })
  await waitFor(() => expect(list()).toHaveLength(1))
  await work()
  await row('Left', 'empty \\(2\\)')
  expect((await screen.findByRole('group', { name: 'Last copy' })).textContent).toMatch(/^1 file copiedShow/)

  await user.click(screen.getByRole('button', { name: /^If a name exists/ }))
  await user.click(screen.getByRole('menuitemradio', { name: /^Replace it: the old one/ }))
  await user.click(await row('Left', 'empty.txt'))
  await user.keyboard('{Control>}d{/Control}')
  await waitFor(() => expect(list()).toHaveLength(2))
  await work()
  // The button into the other pane does the same if that shows the same folder.
  await user.click(await row('Left', 'empty.txt'))
  const button = pane('Left').getByRole('button', { name: /^Copy to/ })
  expect(button.getAttribute('aria-description')).toBeNull()
  await user.click(button)
  await waitFor(() => expect(list()).toHaveLength(3))
  await work()
  const one = ['copy', 'keep_both', 'home/user/Documents/empty.txt', documents]
  expect(names()).toEqual([one, one, one])
  expect([...node('local', 'home/user/Documents').children.keys()].filter((name) => name.startsWith('empty')).length).toBe(4)
})

test('what was copied is pasted into the open folder, more than once if somebody wants that', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'Contracts'))
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}')
  expect(press('copy')).toBe(true)
  expect(board.get('text/plain')).toBe('Contracts\nProjects')
  // The selection is another one by then.
  await user.click(await row('Left', 'empty.txt'))
  await row('Right', '2023 Garden')
  focus('Right')
  expect(press('paste')).toBe(true)
  await waitFor(() => expect(list()).toHaveLength(1))
  // A program that keeps the clipboard for others can lose our mark, and Windows has two characters for a new line.
  board = new Map([['text/plain', 'Contracts\r\nProjects']])
  await work()
  press('paste')
  await waitFor(() => expect(list()).toHaveLength(2))
  const one = ['copy', 'keep_both', 'home/user/Documents/Contracts,home/user/Documents/Projects', `${backup}:photos`]
  expect(names()).toEqual([one, one])
})

test('a key that is held down pastes once, and the middle button of the mouse never', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'empty.txt'))
  press('copy')
  await row('Right', '2023 Garden')
  focus('Right')
  const target = pane('Right').getByRole('grid')
  // The usual keys, and the first one on a keyboard with Russian letters.
  const keys = [{ key: 'v', ctrlKey: true }, { key: 'Insert', shiftKey: true }, { key: 'м', ctrlKey: true }]
  for (const [index, key] of keys.entries()) {
    fireEvent.keyDown(target, key)
    expect(press('paste')).toBe(true)
    // The engine has answered, so nothing else would stop a second copy.
    await waitFor(() => expect(list()).toHaveLength(index + 1))
    await nextTurn()
    fireEvent.keyDown(target, { ...key, repeat: true })
    expect(press('paste')).toBe(false)
    fireEvent.keyUp(target, key)
  }
  await work()

  // On Linux, the browser pastes at the end of a click with this button. What was cut stays cut.
  await user.click(await row('Left', 'empty.txt'))
  press('cut')
  focus('Right')
  fireEvent.mouseUp(target, { button: 1 })
  expect(press('paste')).toBe(false)
  await nextTurn()
  expect(isGrey(await row('Left', 'empty.txt'))).toBe(true)
  expect(list()).toHaveLength(3)
  fireEvent.mouseUp(target, { button: 0 })
  expect(press('paste')).toBe(true)
  await waitFor(() => expect(names().map(([operation]) => operation)).toContain('move'))
})

test('only what is in the clipboard of the system is pasted', async () => {
  show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  const pasteAndRead = async (text: RegExp) => {
    focus('Right')
    expect(press('paste')).toBe(true)
    await user.click(within((await screen.findByText(text)).parentElement as HTMLElement).getByRole('button', { name: 'Close this message' }))
  }
  await pasteAndRead(/^There is nothing to paste/)

  const others: [Record<string, string>, RegExp][] = [
    [{ 'text/plain': 'a password' }, /something else was copied after these files/],
    // The same name, from another tab or from a file manager.
    [{ 'text/plain': 'empty.txt', 'application/x-filebridge-files': 'another' }, /something else was copied after these files/],
    [{}, /something else was copied after these files/],
  ]
  for (const [data, text] of others) {
    await user.click(await row('Left', 'empty.txt'))
    press('cut')
    await waitFor(async () => expect(isGrey(await row('Left', 'empty.txt'))).toBe(true))
    board = new Map(Object.entries(data))
    await pasteAndRead(text)
    // It does not count any more, and nothing looks as if it did.
    expect(isGrey(await row('Left', 'empty.txt'))).toBe(false)
  }
  await nextTurn()
  expect(list()).toEqual([])
})

test('a text that is marked is copied, and so is one in a field', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'empty.txt'))
  const marked = vi.spyOn(globalThis, 'getSelection').mockReturnValue({ toString: () => 'a text', removeAllRanges: () => {} } as Selection)
  expect(press('copy')).toBe(false)
  marked.mockRestore()
  await user.click(pane('Left').getByRole('searchbox'))
  for (const type of ['copy', 'cut', 'paste'] as const) expect(press(type)).toBe(false)
  // Without a selection, the clipboard stays as it is.
  focus('Right')
  expect(press('copy')).toBe(false)
})

test('a cut only marks the rows, and moves them once', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'empty.txt'))
  press('cut')
  expect((await row('Left', 'empty.txt')).textContent).toContain(', cut')
  await user.keyboard('{Escape}')
  expect(isGrey(await row('Left', 'empty.txt'))).toBe(false)
  focus('Right')
  press('paste')
  expect(await screen.findByText(/^There is nothing to paste/)).toBeTruthy()

  await user.click(await row('Left', 'empty.txt'))
  press('cut')
  // In its own folder there is nothing to do, and it can still go somewhere else.
  press('paste')
  expect(await screen.findByText('The files are in this folder already.')).toBeTruthy()
  // If it cannot begin, it is still there to be pasted.
  const original = store.client.createTransfer.bind(store.client)
  const create = vi.spyOn(store.client, 'createTransfer').mockRejectedValueOnce(new EngineError({ code: 'internal', message: 'broken', retryable: false }))
  await row('Right', '2023 Garden')
  focus('Right')
  press('paste')
  expect(await screen.findByText(/^Nothing was moved\./)).toBeTruthy()
  expect(isGrey(await row('Left', 'empty.txt'))).toBe(true)
  // Once more before the engine has answered, into another folder.
  let answer = () => {}
  create.mockImplementationOnce(async (request) => {
    await new Promise<void>((resolve) => (answer = resolve))
    return original(request)
  })
  press('paste')
  await user.dblClick(await row('Right', '2023 Garden'))
  await row('Right', 'IMG_00001')
  press('paste')
  await act(async () => answer())
  await waitFor(() => expect(list()).toHaveLength(1))
  await nextTurn()
  press('paste')
  await nextTurn()
  expect(create).toHaveBeenCalledTimes(2)
  expect(names()).toEqual([['move', 'keep_both', 'home/user/Documents/empty.txt', `${backup}:photos`]])
  // What the pane has shown there goes along, so that nothing gets below a disk that is not mounted.
  expect(create.mock.calls[1]?.[0]).toMatchObject({ target_has: '2023 Garden', sources: [{ kind: 'file', size: 0 }] })
})

test('of a cut that has started only in part, the next key takes the rest', async () => {
  const papers = node('local', 'home/user/Documents')
  papers.children.clear()
  // So long that they do not fit into one request.
  for (let n = 100; n < 210; n++) papers.children.set(`${n}${'x'.repeat(10_000)}`, file(1))
  show(documents, `${backup}:photos`)
  await row('Left', '100x+')
  focus('Left')
  await user.keyboard('{Control>}a{/Control}')
  press('cut')
  await row('Right', '2023 Garden')
  const send = store.client.createTransfer.bind(store.client)
  const create = vi.spyOn(store.client, 'createTransfer').mockImplementationOnce(send)
  create.mockRejectedValueOnce(new EngineError({ code: 'internal', message: 'broken', retryable: false }))
  focus('Right')
  press('paste')
  await screen.findByText(/^Only \d+ entries are being moved\. /)
  await nextTurn()
  focus('Right')
  press('paste')
  await waitFor(() => expect(list()).toHaveLength(2))
  const paths = list().flatMap(({ sources }) => sources.map(({ path }) => path))
  expect([paths.length, new Set(paths).size]).toEqual([110, 110])
  await nextTurn()
  focus('Right')
  press('paste')
  expect(await screen.findByText(/^There is nothing to paste/)).toBeTruthy()
})

test('nothing is pasted once its connection leads somewhere else', async () => {
  const page = show(`${backup}:`, documents)
  await user.click(await row('Left', 'daily'))
  focus('Left')
  expect(press('cut')).toBe(true)
  page.rerender(shown('hidden')) // the user goes to the connections, and comes back
  await act(() => store.changeConnection(backup, { options: { user: 'anna' } }))
  page.rerender(shown('visible'))
  expect((await row('Left', 'daily')).getAttribute('aria-selected')).toBe('false')
  focus('Right')
  press('paste')
  expect(await screen.findByText(/^There is nothing to paste\./)).toBeTruthy()
  expect(list()).toEqual([])
})

test('nothing is pasted into a folder that has not been read', async () => {
  show(documents, `${backup}:private`)
  await user.click(await row('Left', 'empty.txt'))
  press('copy')
  await pane('Right').findByRole('alert')
  focus('Right')
  press('paste')
  expect(await screen.findByText('Nothing was pasted, because this folder has not been read.')).toBeTruthy()
  await user.pointer({ keys: '[MouseRight]', target: pane('Right').getByRole('grid') })
  expect(screen.getByRole('menuitem', { name: /^Paste "empty\.txt"/ }).getAttribute('aria-disabled')).toBe('true')
  expect(list()).toEqual([])
})

test('the menu copies, cuts and pastes too, and says when the browser does not allow it', async () => {
  show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  const choose = async (side: PaneName, target: HTMLElement, item: RegExp) => {
    await user.pointer({ keys: '[MouseRight]', target })
    await user.click(screen.getByRole('menuitem', { name: item }))
    expect(document.activeElement).toBe(pane(side).getByRole('grid'))
  }
  await user.click(await row('Left', 'Contracts'))
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}')
  await choose('Left', await row('Left', 'Contracts'), /^Cut/)
  expect(board.get('text/plain')).toBe('Contracts\nProjects')
  await choose('Right', pane('Right').getByRole('grid'), /^Paste 2 folders/)
  await waitFor(() => expect(names()).toEqual([['move', 'keep_both', 'home/user/Documents/Contracts,home/user/Documents/Projects', `${backup}:photos`]]))

  document.execCommand = () => false
  await choose('Left', await row('Left', 'empty.txt'), /^Copy ?Ctrl/)
  expect(await screen.findByText('The browser does not let filebridge use the clipboard.')).toBeTruthy()
  await user.pointer({ keys: '[MouseRight]', target: await row('Left', 'empty.txt') })
  expect(screen.getByRole('menuitem', { name: /^Paste/ }).getAttribute('aria-disabled')).toBe('true')
})

test('the list goes into the clipboard as the pane shows it, or only what is selected', async () => {
  show(`${backup}:links`, documents)
  await row('Left', 'dataset-1.csv')
  await user.type(pane('Left').getByRole('searchbox'), 'dataset-1')
  await waitFor(() => expect(pane('Left').getAllByRole('row')).toHaveLength(5))
  const copyAs = async (target: HTMLElement, form: string) => {
    await user.pointer({ keys: '[MouseRight]', target })
    await user.click(screen.getByRole('menuitem', { name: 'Copy the list as…' }))
    await user.click(within(screen.getByRole('menu', { name: 'Copy the list as' })).getByRole('menuitem', { name: form }))
  }
  await copyAs(pane('Left').getByRole('grid'), 'Names')
  expect(board.get('text/plain')).toBe('dataset-1.csv\ndataset-10.csv\ndataset-11.csv\ndataset-12.csv')
  // The server has left something out, so nobody may take this list for all that is there.
  expect(await screen.findByText('The names of 4 entries can be pasted into another program. The list is not complete.')).toBeTruthy()
  await copyAs(await row('Left', 'dataset-11.csv'), 'Paths')
  expect(board.get('text/plain')).toBe('/srv/backup/links/dataset-11.csv')
  expect(await screen.findByText('The paths of "dataset-11.csv" can be pasted into another program.')).toBeTruthy()
  // All of an incomplete list is no more complete if somebody has selected it first.
  focus('Left')
  await user.keyboard('{Control>}a{/Control}')
  await copyAs(await row('Left', 'dataset-11.csv'), 'Paths')
  expect(await screen.findByText('The paths of 4 entries can be pasted into another program. The list is not complete.')).toBeTruthy()
  // This is no copy of files, and not even in the place of one with the same names.
  await user.click(await row('Left', 'dataset-11.csv'))
  press('copy')
  expect(board.get('text/plain')).toBe('dataset-11.csv')
  await copyAs(await row('Left', 'dataset-11.csv'), 'Names')
  expect(board.get('text/plain')).toBe('dataset-11.csv')
  focus('Right')
  press('paste')
  expect(await screen.findByText(/something else was copied after these files/)).toBeTruthy()
  await nextTurn()
  expect(list()).toEqual([])
})

test('a list that could not be read again is not called complete', async () => {
  show(documents, `${backup}:photos`)
  await row('Left', 'empty.txt')
  vi.spyOn(store.client, 'files').mockRejectedValue(new EngineError({ code: 'remote_unreachable', message: 'no answer', retryable: true }))
  await user.click(pane('Left').getByRole('button', { name: 'Reload' }))
  await pane('Left').findByText(/This list is old/)
  await user.pointer({ keys: '[MouseRight]', target: pane('Left').getByRole('grid') })
  await user.click(screen.getByRole('menuitem', { name: 'Copy the list as…' }))
  await user.click(within(screen.getByRole('menu', { name: 'Copy the list as' })).getByRole('menuitem', { name: 'Names' }))
  expect(await screen.findByText(/^The names of \d+ entries can be pasted into another program\. The list is not complete\.$/)).toBeTruthy()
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
/** Sends an event of a drag, and says what a drop here would do: null if nothing. */
function drag(type: 'dragOver' | 'drop', target: Element, dataTransfer: ReturnType<typeof carrier>, shiftKey = false): string | null {
  const event = createEvent[type](target, { dataTransfer })
  // The pointer has moved every time.
  Object.defineProperties(event, { shiftKey: { value: shiftKey }, clientX: { value: ++moves }, clientY: { value: 0 } })
  fireEvent(target, event)
  return event.defaultPrevented ? (event as DragEvent).dataTransfer?.dropEffect ?? '' : null
}

test('with Shift, a drop moves, but only after a question', async () => {
  node(media, 'masters').children.set('a.txt', file(1))
  show(documents, `${backup}:photos`)
  const create = vi.spyOn(store.client, 'createTransfer')
  const dropOn = async (target: HTMLElement) => {
    const held = carrier()
    fireEvent.dragStart(await row('Left', 'empty.txt'), { dataTransfer: held })
    expect(drag('dragOver', target, held, true)).toBe('move')
    expect(drag('dragOver', target, held)).toBe('copy')
    drag('drop', target, held, true)
    fireEvent.dragEnd(await row('Left', 'empty.txt'))
  }
  await row('Right', '2023 Garden')
  await dropOn(pane('Right').getByRole('grid'))
  const question = screen.getByRole('dialog', { name: 'Move "empty.txt" to "photos"?' })
  expect(question.textContent).toContain('The originals go to the trash of "This computer"')
  await user.click(within(question).getByRole('button', { name: 'Cancel' }))
  expect(screen.queryByRole('dialog')).toBeNull()

  await dropOn(await row('Right', '2023 Garden'))
  await user.click(within(screen.getByRole('dialog', { name: 'Move "empty.txt" to "2023 Garden"?' })).getByRole('button', { name: 'Copy' }))
  await waitFor(() => expect(list()).toHaveLength(1))
  await work()
  await dropOn(pane('Right').getByRole('grid'))
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Move' }))
  await waitFor(() => expect(list()).toHaveLength(2))
  expect(names()).toEqual([
    ['move', 'keep_both', 'home/user/Documents/empty.txt', `${backup}:photos`],
    ['copy', 'keep_both', 'home/user/Documents/empty.txt', `${backup}:photos/2023 Garden`],
  ])
  expect(create.mock.calls[1]?.[0]).toMatchObject({ target_has: '2023 Garden' })

  // Within a connection, nothing goes to the trash. Of the folder below the pointer, nobody knows what is in it.
  const held = carrier()
  fireEvent.dragStart(await row('Left', 'Projects'), { dataTransfer: held })
  expect(drag('dragOver', pane('Left').getByRole('grid'), held, true)).toBeNull()
  expect(drag('dragOver', await row('Left', 'Projects'), held, true)).toBeNull()
  drag('drop', await row('Left', 'Contracts'), held, true)
  expect(screen.getByRole('dialog', { name: 'Move "Projects" to "Contracts"?' }).textContent).not.toContain('trash')
  await user.keyboard('{Enter}')
  await waitFor(() => expect(list()).toHaveLength(3))
  expect(create.mock.calls[2]?.[0]).not.toHaveProperty('target_has')
})

test('a drop on the folder that it comes from is a slip of the hand, and does not go into the one around it', async () => {
  node('local', 'home/user').children.set('notes.txt', file(1))
  show(documents, 'local:home/user')
  const held = carrier()
  fireEvent.dragStart(await row('Left', 'empty.txt'), { dataTransfer: held })
  const own = await row('Right', 'Documents')
  expect(drag('dragOver', pane('Right').getByRole('grid'), held)).toBe('copy')
  expect(drag('dragOver', own, held)).toBeNull()
  expect(document.querySelector(`.${styles['over']}`)).toBeNull()
  drag('drop', own, held)
  // Below a file, the folder of the pane is meant.
  expect(drag('dragOver', await row('Right', 'notes.txt'), held)).toBe('copy')
  await nextTurn()
  expect(list()).toEqual([])
  // Nobody may leave the page for a file that is dropped from the desktop, wherever that is.
  const event = createEvent.dragOver(own, { dataTransfer: { types: ['Files'], dropEffect: '' } })
  fireEvent(own, event)
  expect(event.defaultPrevented).toBe(true)
})

test('a folder opens below something that is held over it, and closes again if that is dropped elsewhere', async () => {
  node('local', 'home/user').children.set('Empty', folder())
  const page = show('local:home/user', `${backup}:photos`)
  const address = () => Object.fromEntries(new URLSearchParams(window.location.search))
  const before = address()
  const held = carrier()
  const dragged = await row('Left', 'Pictures')
  fireEvent.dragStart(dragged, { dataTransfer: held })
  drag('dragOver', await row('Right', '2023 Garden'), held)
  await row('Right', 'IMG_00001')
  // The row that is dragged goes away with its folder, so the browser tells nobody about the end.
  drag('dragOver', await row('Left', 'Documents'), held)
  await row('Left', 'Contracts')
  expect(dragged.isConnected).toBe(false)
  expect(address()).toEqual({ left: documents, right: `${backup}:photos/2023 Garden` })
  fireEvent.pointerMove(document.body)
  await row('Left', 'Pictures')
  await row('Right', '2023 Garden')
  expect(address()).toEqual(before)
  expect(pane('Left').getByRole('button', { name: 'Back' })).toHaveProperty('disabled', true)
  // A long list does not jump to its top: it begins at the folder that was open.
  const active = pane('Left').getByRole('grid').getAttribute('aria-activedescendant')
  expect(document.getElementById(active ?? '')?.textContent).toContain('Documents')

  // Another screen hides this one for a while. The panes stay where they are by then.
  await user.dblClick(await row('Left', 'Pictures'))
  await row('Left', '2024 Lisbon')
  page.rerender(shown('hidden'))
  page.rerender(shown('visible'))
  await nextTurn()
  expect(address()['left']).toBe('local:home/user/Pictures')
  await user.click(pane('Left').getByRole('button', { name: 'Back' }))

  // The pane with the drop stays where it is, and its button leads back. Nothing is selected there that is on its way.
  const again = carrier()
  await user.click(await row('Left', 'Pictures'))
  fireEvent.dragStart(await row('Left', 'Pictures'), { dataTransfer: again })
  drag('dragOver', await row('Right', '2023 Garden'), again)
  await row('Right', 'IMG_00001')
  drag('dragOver', await row('Left', 'Empty'), again)
  await pane('Left').findByText('This folder is empty')
  drag('drop', pane('Left').getByRole('grid'), again)
  await row('Right', '2023 Garden')
  await waitFor(() => expect(names()).toEqual([['copy', 'keep_both', 'home/user/Pictures', 'local:home/user/Empty']]))
  expect(address()).toEqual({ left: 'local:home/user/Empty', right: `${backup}:photos` })
  await user.click(pane('Left').getByRole('button', { name: 'Back' }))
  expect((await row('Left', 'Pictures')).getAttribute('aria-selected')).toBe('false')
})

test('what is dragged itself never opens, and nothing opens when the drag is over', async () => {
  show('local:home/user', `${backup}:photos`)
  const { open } = { open: vi.spyOn(store.client, 'files') }
  const held = carrier()
  const dragged = await row('Left', 'Pictures')
  await row('Right', '2023 Garden')
  open.mockClear()
  fireEvent.dragStart(dragged, { dataTransfer: held })
  drag('dragOver', dragged, held)
  await act(() => new Promise((resolve) => setTimeout(resolve, 900)))
  drag('dragOver', await row('Left', 'Documents'), held)
  fireEvent.dragEnd(dragged)
  await act(() => new Promise((resolve) => setTimeout(resolve, 900)))
  expect(open).not.toHaveBeenCalled()
})

test('a server that says nothing can be left again', async () => {
  show(documents, `${backup}:`)
  await user.dblClick(await row('Right', 'very slow'))
  await user.click(await pane('Right').findByRole('button', { name: 'Stop' }))
  await row('Right', 'very slow')
  expect(document.activeElement).toBe(pane('Right').getByRole('grid'))
  // The folder is not lost: the other button leads there.
  expect(pane('Right').getByRole('button', { name: 'Forward' })).toHaveProperty('disabled', false)
})

test('after "Back", a server that says nothing is left in the other direction', async () => {
  show(documents, `${backup}:very slow`)
  const click = async (name: string) => user.click(await pane('Right').findByRole('button', { name }))
  const address = () => new URLSearchParams(window.location.search).get('right')
  await click('Folder above')
  await row('Right', 'very slow')
  await click('Back')
  await click('Stop')
  await row('Right', 'very slow')
  expect(address()).toBe(`${backup}:`)
  // With a folder on both sides, it is the one that was open.
  for (const name of ['photos', 'very slow', 'links']) act(() => navigate('files', { left: documents, right: `${backup}:${name}` }))
  await row('Right', 'dataset-1.csv')
  await click('Back')
  await click('Stop')
  await row('Right', 'dataset-1.csv')
  expect(address()).toBe(`${backup}:links`)
})

test('without a folder before, there is no way back from a silent server', async () => {
  show(documents, `${backup}:very slow`)
  expect(await pane('Right').findByText('Still waiting for Backup server')).toBeTruthy()
  expect(pane('Right').queryByRole('button', { name: 'Stop' })).toBeNull()
  expect(pane('Right').getByRole('button', { name: 'Try again' })).toBeTruthy()
})
