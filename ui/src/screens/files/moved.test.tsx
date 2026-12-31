import { act, createEvent, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Connection } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, file, find, folder } from '../../fake/tree'
import { connections } from '../../fake/world'
import { signedIn } from '../../test/engine'
import { hasMoved, movedError, mustBeSame } from './moved'

// Another window or a command leads a connection to another server while something here is about the old one. Its files can have the same names.

const backup = 'c_k3v7m2q9ab4x'
const media = 'c_w5t2hn6p3rzd' // an object store
const website = 'c_h8d3k6v9n2qs' // one with links
const gate = 'c_j5v8w2n4t6yk'
const behind = 'c_t8h4k7z3f9ws' // is reached through it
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

type PaneName = 'Left' | 'Right'
const pane = (side: PaneName) => within(screen.getByRole('region', { name: `${side} pane` }))
const row = (side: PaneName, name: string) => pane(side).findByRole('row', { name: new RegExp(`^${name}(?! \\()`) })
const list = () => fake.transfers.list()
const connection = (id: string) => {
  const found = fake.connections.find((each) => each.id === id)
  if (!found) throw new Error(`no ${id}`)
  return found
}
function photos(): FakeFolder {
  const found = find(connection(backup).tree, 'photos')
  if (found?.kind !== 'folder') throw new Error('no folder photos')
  return found
}
/** Leads a connection to a server with other files. */
async function lead(id: string, tree: FakeFolder, options: Record<string, string> = { user: 'anna' }) {
  connection(id).tree = tree
  await act(() => store.changeConnection(id, { options, same_files: true }))
}
const nextTurn = () => act(() => new Promise((resolve) => setTimeout(resolve, 0)))

/** Drops something with the pointer and Shift, or files of another program. */
function drop(target: Element, dataTransfer: object, shiftKey: boolean) {
  for (const type of ['dragOver', 'drop'] as const) {
    const event = createEvent[type](target, { dataTransfer })
    Object.defineProperties(event, { shiftKey: { value: shiftKey }, clientX: { value: 1 }, clientY: { value: 1 } })
    fireEvent(target, event)
  }
}
/** Stands in for the browser during a drag of rows. */
function carrier() {
  const data = new Map<string, string>()
  return { setData: (type: string, value: string) => void data.set(type, value), setDragImage: () => {}, get types() { return [...data.keys()] }, effectAllowed: '', dropEffect: '' }
}
const filesOf = (...names: string[]) => ({
  types: ['Files'],
  dropEffect: '',
  effectAllowed: 'all',
  items: names.map((name) => ({ kind: 'file', webkitGetAsEntry: () => null, getAsFile: () => new File(['new'], name) })),
})

test('the choice to replace files does not hold at another server', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'empty.txt'))
  const rule = () => screen.getByRole('button', { name: /^If a name exists/ })
  await user.click(rule())
  await user.click(screen.getByRole('menuitemradio', { name: /^Replace it:/ }))
  expect(rule().textContent).toContain('replace it')
  await lead(backup, folder({ photos: folder({ 'empty.txt': file(77) }) }))
  await row('Right', 'empty.txt')
  expect(await screen.findByText('The choice to replace files was for another folder. From here on, both are kept.')).toBeTruthy()
  expect(rule().textContent).toBe('If a name exists: keep both')
  await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  await waitFor(() => expect(list()).toHaveLength(1))
  expect(list()[0]?.on_conflict).toBe('keep_both')
})

test('the choice to replace files in the left pane does not hold at another server either', async () => {
  show(`${backup}:photos`, documents)
  await user.click(await row('Right', 'empty.txt'))
  const rule = () => screen.getByRole('button', { name: /^If a name exists/ })
  await user.click(rule())
  await user.click(screen.getByRole('menuitemradio', { name: /^Replace it:/ }))
  expect(rule().textContent).toContain('replace it')
  await lead(backup, folder({ photos: folder({ 'empty.txt': file(77) }) }))
  await row('Left', 'empty.txt')
  await waitFor(() => expect(rule().textContent).toBe('If a name exists: keep both'))
})

test('the answer about names that are in use does not hold at another server', async () => {
  photos().children.set('a.txt', file(5))
  show(documents, `${backup}:photos`)
  await row('Right', 'a.txt')
  drop(pane('Right').getByRole('grid'), filesOf('a.txt', 'b.txt'), false)
  const question = await screen.findByRole('dialog', { name: '1 of 2 names is there already' })
  await lead(backup, folder({ photos: folder({ 'a.txt': file(70), 'b.txt': file(71) }) }))
  await user.click(within(question).getByRole('button', { name: 'Replace' }))
  expect(await screen.findByText(/^Nothing was copied\. .* This connection leads somewhere else/)).toBeTruthy()
  expect(store.handOvers.get()).toEqual([])
  expect(list()).toEqual([])
})

test('a question about moving or renaming goes with the old server', async () => {
  show(`${backup}:photos`, documents)
  const garden = await row('Left', '2023 Garden')
  const held = carrier()
  fireEvent.dragStart(garden, { dataTransfer: held })
  await row('Right', 'empty.txt')
  drop(pane('Right').getByRole('grid'), held, true)
  expect(screen.getByRole('dialog', { name: 'Move "2023 Garden" to "Documents"?' })).toBeTruthy()
  const theirs = () => folder({ photos: folder({ '2023 Garden': folder({ 'theirs.txt': file(1) }) }) })
  await lead(backup, theirs())
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

  await user.click(await row('Left', '2023 Garden'))
  await user.keyboard('{F2}')
  expect(screen.getByRole('dialog', { name: 'Rename "2023 Garden"' })).toBeTruthy()
  await lead(backup, theirs(), { user: 'berta' })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await nextTurn()
  expect(list()).toEqual([])
})

test('a drag that has begun at the old server drops nothing, neither for a copy nor for a move', async () => {
  const theirs = () => folder({ photos: folder({ '2023 Garden': folder({ 'theirs.txt': file(1) }) }) })
  show(`${backup}:photos`, documents)
  await row('Right', 'empty.txt')
  const grid = () => pane('Right').getByRole('grid')
  for (const [who, withShift] of [['anna', false], ['berta', true]] as const) {
    const held = carrier()
    fireEvent.dragStart(await row('Left', '2023 Garden'), { dataTransfer: held })
    await lead(backup, theirs(), { user: who })
    await row('Left', '2023 Garden')
    drop(grid(), held, withShift)
    await nextTurn()
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(list()).toEqual([])
  }
  // The next one is about what is there.
  const held = carrier()
  fireEvent.dragStart(await row('Left', '2023 Garden'), { dataTransfer: held })
  drop(grid(), held, false)
  await waitFor(() => expect(list()).toHaveLength(1))
})

test('files that were chosen for a folder do not go to the one with its name at another server', async () => {
  show(`${backup}:photos`, documents)
  await row('Left', '2023 Garden')
  const field = document.querySelector<HTMLInputElement>('section input[type=file]')
  if (!field) throw new Error('no field for files')
  await user.click(pane('Left').getByRole('button', { name: 'Upload…' }))
  await user.click(screen.getByRole('menuitem', { name: 'Files…' }))
  await lead(backup, folder({ photos: folder({}) }))
  await user.upload(field, new File(['new'], 'a.txt'))
  expect(await screen.findByText(/^Nothing was copied\. .* This connection leads somewhere else/)).toBeTruthy()
  expect(store.handOvers.get()).toEqual([])
  expect(list()).toEqual([])
})

test('the answer about a new folder selects nothing at another server', async () => {
  show(`${backup}:photos`, documents)
  await row('Left', '2023 Garden')
  const create = store.client.createFolder.bind(store.client)
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  vi.spyOn(store.client, 'createFolder').mockImplementationOnce(async (...args) => {
    const made = await create(...args)
    await held
    return made
  })
  await user.click(pane('Left').getByRole('button', { name: 'New folder' }))
  await user.keyboard('Spring{Enter}')
  await waitFor(() => expect(photos().children.has('Spring')).toBe(true))
  await lead(backup, folder({ photos: folder({ Spring: folder({ 'theirs.txt': file(1) }) }) }))
  await row('Left', 'Spring')
  await act(async () => answer())
  await nextTurn()
  expect((await row('Left', 'Spring')).getAttribute('aria-selected')).toBe('false')
})

test('the answer about the size does not hold at another store, nor does what waits behind that question', async () => {
  const { children } = connection(media).tree
  const many = () => folder(Object.fromEntries(Array.from({ length: 1_000 }, (_, n) => [`${n}.jpg`, file(1_000)])))
  children.set('photos', many()).set('scans', many())
  const asked = vi.spyOn(store.client, 'size')
  show(`${media}:`, documents)
  for (const each of [await row('Left', 'photos'), await row('Left', 'scans')]) {
    fireEvent.mouseDown(each)
    fireEvent.click(each)
    fireEvent.keyDown(pane('Left').getByRole('grid'), { key: 'Delete' })
  }
  const question = await screen.findByRole('dialog', { name: 'Move "photos" to the trash?' })
  await waitFor(() => expect(within(question).getByRole('status').textContent).not.toBe('Counting'))
  connection(media).root = 'another-bucket'
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === media)?.root).toBe('another-bucket'))
  fireEvent.click(within(question).getByRole('button', { name: 'Move to trash' }), { detail: 0 })
  expect(await screen.findByText(/^Nothing was deleted\. .* This connection leads somewhere else/)).toBeTruthy()
  await nextTurn()
  expect(screen.queryByRole('dialog')).toBeNull()
  // The other store is not even asked how much there is.
  expect(asked.mock.calls.map(([, { path }]) => path)).toEqual(['photos'])
  expect(list()).toEqual([])
})

test('the answer about the size does not hold at another store for a new name either', async () => {
  connection(media).tree.children.set('photos', folder(Object.fromEntries(Array.from({ length: 1_000 }, (_, n) => [`${n}.jpg`, file(1_000)]))))
  show(`${media}:`, documents)
  await user.click(await row('Left', 'photos'))
  await user.keyboard('{F2}')
  await user.keyboard('pictures{Enter}')
  const question = await screen.findByRole('dialog', { name: 'Rename "photos"?' })
  await waitFor(() => expect(within(question).getByRole('status').textContent).not.toBe('Counting'))
  connection(media).root = 'another-bucket'
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === media)?.root).toBe('another-bucket'))
  fireEvent.click(within(question).getByRole('button', { name: 'Rename' }), { detail: 0 })
  expect(await screen.findByText(/This connection leads somewhere else/)).toBeTruthy()
  await nextTurn()
  expect(list()).toEqual([])
})

test('nobody says of the first folder of another server that it does not exist', async () => {
  connection(backup).start = 'photos/2019'
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === backup)?.start).toBe('photos/2019'))
  show(`${backup}:photos/2019`, documents)
  const note = () => pane('Left').queryByText(/should be shown first does not exist/)
  await waitFor(() => expect(note()).toBeTruthy())
  await lead(backup, folder({ photos: folder({ 2019: folder({ 'a.jpg': file(1) }) }) }))
  await waitFor(() => expect(note()).toBeNull())
})

test('behind another jump server, the same address is another server', async () => {
  delete connection(behind).key
  show(`${behind}:`, documents)
  const rows = () => pane('Left').findAllByRole('row')
  await waitFor(async () => expect((await rows()).length).toBeGreaterThan(1))
  await user.click((await rows())[1] as HTMLElement)
  const remove = () => pane('Left').getByRole('button', { name: /^Delete/ })
  expect(remove()).toHaveProperty('disabled', false)
  const where = () => store.getState().connections.data?.find(({ id }) => id === behind)?.where
  const before = where()
  connection(behind).tree = folder({ other: folder({}) })
  await act(() => store.changeConnection(gate, { options: { host: 'gate2.example.com' }, same_files: true }))
  expect(where()).toBe(before)
  // Its key is new, so nothing of the server behind it is known, and least of all what was there before.
  expect(await pane('Left').findByText('The key of the jump server “Office gateway” needs your approval')).toBeTruthy()
  expect(await rows()).toHaveLength(1)
  expect(remove()).toHaveProperty('disabled', true)
})

test('no link is made to the file of that name at another service, and one that is there stays', async () => {
  show(`${website}:`, documents)
  const share = async () => {
    await user.pointer({ keys: '[MouseRight]', target: await row('Left', 'press kit.zip') })
    await user.click(screen.getByRole('menuitem', { name: 'Share…' }))
    return within(screen.getByRole('dialog')).findByRole('button', { name: 'Make link' })
  }
  const move = async (root: string) => {
    connection(website).root = root
    act(() => store.refresh())
    await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === website)?.root).toBe(root))
  }
  const make = await share()
  await move('another-bucket')
  await user.click(make)
  expect(await within(screen.getByRole('dialog')).findByText(/^This connection leads somewhere else/)).toBeTruthy()
  expect(fake.links.list(null, null)).toEqual([])
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }))

  await user.click(await share())
  const link = await within(screen.getByRole('dialog')).findByRole('textbox', { name: 'Link' })
  await move('one-more-bucket')
  await nextTurn()
  expect(link.isConnected).toBe(true)
})

test('a connection leads somewhere else also if the address is in a secret, which looks the same', () => {
  const [first] = connections()
  if (!first) throw new Error('the world has no connection')
  const jump: Connection = { ...first, id: 'c_jump', type: 'ssh', where: 'jump', options: { host: { value: 'jump' } } }
  const bucket: Connection = { ...first, id: 'c_bucket', type: 'azureblob', where: 'one', options: { sas_url: { set: true } } }
  const nas: Connection = { ...first, id: 'c_nas', type: 'sftp', where: 'nas', options: { host: { value: 'nas' }, jump: { value: 'c_jump' } } }
  const all = [jump, bucket, nas]
  const now = (id: string, change: Partial<Connection>) => all.map((each) => (each.id === id ? { ...each, ...change } : each))

  expect(hasMoved('c_bucket', all, now('c_bucket', { where: 'two' }))).toBe(true)
  expect(hasMoved('c_bucket', all, now('c_bucket', { root: 'photos' }))).toBe(true)
  expect(hasMoved('c_bucket', all, now('c_bucket', { options: { ...bucket.options, encoding: { value: 'Slash' } } }))).toBe(true)
  // Behind another jump server, the same address can be another one.
  expect(hasMoved('c_nas', all, now('c_jump', { where: 'another jump' }))).toBe(true)

  expect(hasMoved('c_bucket', all, now('c_bucket', { label: 'Photos', note: 'new' }))).toBe(false)
  expect(hasMoved('c_bucket', all, now('c_nas', { where: 'elsewhere' }))).toBe(false)
  expect(hasMoved('c_bucket', null, all)).toBe(false)
  expect(() => mustBeSame('c_bucket', all, now('c_bucket', { where: 'two' }))).toThrow(movedError)
})

test('a connection that is built on another one has moved once with that, and not again when its own mark follows', () => {
  const [first] = connections()
  if (!first) throw new Error('the world has no connection')
  const nas: Connection = { ...first, id: 'c_nas', where: 'nas' }
  const vault: Connection = { ...first, id: 'c_vault', type: 'crypt', where: 'vault', builds_on: [{ connection: 'c_nas', path: 'v' }] }
  const answered = [{ ...nas, where: 'elsewhere' }, vault]
  const read = [{ ...nas, where: 'elsewhere' }, { ...vault, where: 'vault elsewhere' }]
  expect([hasMoved('c_vault', [nas, vault], answered), hasMoved('c_vault', answered, read), hasMoved('c_vault', [nas, vault], read)]).toEqual([true, false, true])
  // With another option of its own, it can show other files of the same folder.
  const parts = (name: string, where: string): Connection => ({ ...vault, type: 'chunker', where, options: { name_format: { value: name } } })
  expect([hasMoved('c_vault', [nas, parts('*.a', 'one')], [nas, parts('*.b', 'two')]), hasMoved('c_vault', [nas, parts('*.a', 'one')], [nas, parts('*.a', 'two')])]).toEqual([true, false])
})
