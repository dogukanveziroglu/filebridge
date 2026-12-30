import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Activity } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate, useScreen } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Size, Transfer } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { type FakeNode, file, find, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'
import { aDelete, aRename, counts } from '../transfers/samples'
import { describeTransfer } from './Lines'

const media = 'c_w5t2hn6p3rzd' // copies what is deleted
const website = 'c_h8d3k6v9n2qs' // keeps versions
const backup = 'c_k3v7m2q9ab4x'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
  put(media, 'photos', many(1_000))
  put(media, 'few', many(999))
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

/** As in the app, another page hides the screen and does not end it. */
function Files() {
  return (
    <Activity mode={useScreen() === 'files' ? 'visible' : 'hidden'}>
      <FilesScreen />
    </Activity>
  )
}

function show(left: string, right: string) {
  act(() => navigate('files', { left, right }, { replace: true }))
  render(
    <EngineProvider store={store}>
      <Files />
      <Toasts />
    </EngineProvider>,
  )
}

const tree = (connection: string) => {
  const found = fake.connections.find(({ id }) => id === connection)
  if (!found) throw new Error('no such connection')
  return found.tree
}
const node = (connection: string, path: string): FakeNode | null => find(tree(connection), path)
const put = (connection: string, name: string, what: FakeNode) => void tree(connection).children.set(name, what)
const many = (count: number) => folder(Object.fromEntries(Array.from({ length: count }, (_, n) => [`${n}.jpg`, file(1_000)])))

const left = () => within(screen.getByRole('region', { name: 'Left pane' }))
const row = (name: string) => left().findByRole('row', { name: new RegExp(`^${name}`) })
const list = () => fake.transfers.list()
/** The entries in the trash of a transfer. */
const inTrash = (transfer: string) => fake.trash.page({ transfer }, null).entries.map(({ id }) => id)
const work = (steps = 2) =>
  act(async () => {
    for (let n = 0; n < steps; n++) fake.transfers.step(1)
  })
const counting = (name: string) => screen.findByRole('dialog', { name })
/** The question, when the engine has counted. On a slow computer, the dialog is there before that. */
const question = async (name: string) => {
  const dialog = await counting(name)
  await waitFor(() => expect(within(dialog).getByRole('status').textContent).not.toBe('Counting'))
  return dialog
}
/** Answers with a key. */
const answer = (name: string) => fireEvent.click(screen.getByRole('button', { name }), { detail: 0 })
/** Nothing is asked for, also not a moment later. */
const nothingStarts = async () => {
  await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
  expect(list()).toHaveLength(0)
}

/** Keeps the engine counting. `go` gives the answer for the next folder. */
function slowly() {
  const size = store.client.size.bind(store.client)
  let open = () => {}
  const spy = vi.spyOn(store.client, 'size').mockImplementation(async (id, what, signal) => {
    await new Promise<void>((resolve, reject) => {
      open = resolve
      signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    })
    return size(id, what, signal)
  })
  return { spy, go: () => act(async () => open()) }
}

test('from 1,000 files on, a deletion asks first, and Enter does not say yes', async () => {
  show(`${media}:`, 'local:srv')
  await user.click(await row('photos'))
  await user.keyboard('{Delete}')
  const dialog = await question('Move "photos" to the trash?')
  expect(dialog.textContent).toContain('"photos" has 1,000 files, 1.00 MB. This service cannot rename, so it copies every file, and then the original goes.')
  expect(dialog.textContent).toContain('That is about 1,014 requests, and it can charge for them. If the bucket keeps versions, the old ones stay under the old name and take up space.')
  expect(dialog.textContent).toContain('Files with an encryption key or rights of their own get those of the bucket. So do files with a storage class that filebridge does not know')
  expect(document.activeElement).toBe(within(dialog).getByRole('button', { name: 'Cancel' }))
  await user.keyboard('{Enter}')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await nothingStarts()

  // A click that comes before anybody can have read it does not count either.
  await user.click(await row('photos'))
  const early = new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 })
  Object.defineProperty(early, 'timeStamp', { value: performance.now() + 100 })
  await user.keyboard('{Delete}')
  await question('Move "photos" to the trash?')
  fireEvent(screen.getByRole('button', { name: 'Move to trash' }), early)
  await nothingStarts()
  answer('Move to trash')
  await waitFor(() => expect(list()).toHaveLength(1))
  expect(list()[0]).toMatchObject({ operation: 'delete', sources: [{ connection: media, path: 'photos' }] })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

test('fewer files, versions and other servers need no question, and the key for undoing works at once', async () => {
  put(website, 'photos', many(5_000))
  const size = vi.spyOn(store.client, 'size')
  show(`${website}:`, `${media}:`)
  await user.click(await row('photos'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await work(5)
  await waitFor(() => expect(screen.getByRole('group', { name: 'Last deletion' }).textContent).toContain('1 entry moved to the trash'))
  await user.keyboard('{Control>}z{/Control}')
  await waitFor(() => expect(list()).toHaveLength(2))
  await work(5)
  expect(node(website, 'photos')?.kind).toBe('folder')
  expect(size).toHaveBeenCalledTimes(1)

  act(() => navigate('files', { left: `${media}:`, right: 'local:srv' }))
  await user.click(await row('few'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(3))
  expect(size).toHaveBeenCalledTimes(2)

  act(() => navigate('files', { left: `${backup}:`, right: 'local:srv' }))
  await user.click(await row('photos'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(4))
  expect(size).toHaveBeenCalledTimes(2)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

test('while the engine counts, the dialog says so, and closing it ends that', async () => {
  const { spy, go } = slowly()
  show(`${media}:`, 'local:srv')
  await user.click(await row('few'))
  await user.keyboard('{Control>}')
  await user.click(await row('photos'))
  await user.keyboard('{/Control}{Delete}')
  const dialog = await counting('Move 2 entries to the trash?')
  expect(dialog.textContent).toContain('Counting what is in 2 entries…')
  expect(within(dialog).getByRole('button', { name: 'Move to trash' })).toHaveProperty('disabled', true)
  await go()
  await waitFor(() => expect(dialog.textContent).toMatch(/Counting what is in 2 entries… (999|1,000) files so far\./))
  await user.click(within(dialog).getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(spy.mock.calls.at(-1)?.[2]?.aborted).toBe(true)
  await nothingStarts()
  // The same wish is a new one, and not a double click.
  await user.click(await row('few'))
  await user.keyboard('{Delete}')
  expect(await counting('Move "few" to the trash?')).toBeTruthy()
  await go()
  await waitFor(() => expect(list()).toHaveLength(1))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

test('a question that comes when the user has gone to another page says so there, and waits', async () => {
  const { spy, go } = slowly()
  show(`${media}:`, 'local:srv')
  await user.click(await row('photos'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(spy).toHaveBeenCalledTimes(1))
  act(() => navigate('transfers'))
  await go()
  const text = '"photos" is not moved to the trash yet, because filebridge has to ask you something first.'
  await screen.findByText(text)
  await nothingStarts()
  await user.click(screen.getByRole('button', { name: 'Show the question' }))
  expect(window.location.pathname).toBe('/files')
  await question('Move "photos" to the trash?')
  answer('Move to trash')
  await waitFor(() => expect(list()).toHaveLength(1))
  await waitFor(() => expect(screen.queryByText(text)).toBeNull())
})

test('whoever goes away from the open dialog is asked before anything begins, and otherwise what is small goes on', async () => {
  const { spy, go } = slowly()
  show(`${media}:`, 'local:srv')
  await user.click(await row('few'))
  await user.keyboard('{Delete}')
  await counting('Move "few" to the trash?')
  act(() => navigate('transfers'))
  await go()
  await screen.findByText(/^"few" is not moved to the trash yet, /)
  await nothingStarts()
  act(() => navigate('files'))
  await question('Move "few" to the trash?')
  answer('Cancel')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(/^"few" is not moved/)).toBeNull()
  await nothingStarts()

  // Nobody has seen the dialog, however long the counting takes.
  await user.click(await row('few'))
  fireEvent.keyDown(left().getByRole('grid'), { key: 'Delete' })
  act(() => navigate('transfers'))
  await waitFor(() => expect(spy).toHaveBeenCalledTimes(2))
  await act(() => new Promise((resolve) => setTimeout(resolve, 400)))
  await go()
  await waitFor(() => expect(list()).toHaveLength(1))
})

test('a screen reader hears the question when the engine has counted, and only once if it opens with that', async () => {
  const { go } = slowly()
  show(`${media}:`, 'local:srv')
  await user.click(await row('photos'))
  await user.keyboard('{Delete}')
  const status = async () => within(await counting('Move "photos" to the trash?')).getByRole('status').textContent
  expect(await status()).toBe('Counting')
  await go()
  await waitFor(async () => expect(await status()).toMatch(/^"photos" has 1,000 files.*such as NEARLINE\.$/))
  answer('Cancel')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

  vi.restoreAllMocks()
  // However slow this computer is, the answer is there before the dialog that waits for it.
  const later = globalThis.setTimeout
  vi.spyOn(globalThis, 'setTimeout').mockImplementation(((run: () => void, ms?: number) => later(run, ms === 300 ? 60_000 : ms)) as typeof setTimeout)
  await user.click(await row('photos'))
  await user.keyboard('{Delete}')
  expect(await status()).toBe('')
})

test('what nobody could count to the end is asked about too, and says "at least"', async () => {
  fake.mostCounted = 400
  show(`${media}:`, 'local:srv')
  await user.click(await row('few'))
  await user.keyboard('{Delete}')
  const dialog = await question('Move "few" to the trash?')
  expect(dialog.textContent).toContain('"few" has at least 400 files, 400 kB.')
  expect(dialog.textContent).toMatch(/That is at least \d+ requests/)
})

test('of single files, the engine is asked only for the first', async () => {
  put(media, 'loose', many(1_200))
  const size = vi.spyOn(store.client, 'size')
  show(`${media}:loose`, 'local:srv')
  await row('0\\.jpg')
  left().getByRole('grid').focus()
  await user.keyboard('{Control>}a{/Control}{Delete}')
  const dialog = await question('Move 1,200 entries to the trash?')
  expect(dialog.textContent).toContain('These 1,200 entries have 1,200 files, 1.20 MB.')
  expect(dialog.textContent).toContain('about 18,000 requests')
  expect(size).toHaveBeenCalledTimes(1)
})

test('it asks too if nobody knows which kind of connection it is', async () => {
  show(`${media}:`, `${backup}:`)
  const state = store.getState()
  vi.spyOn(store, 'getState').mockReturnValue({ ...state, connections: { ...state.connections, data: null } })
  await user.click(await row('photos'))
  await user.keyboard('{Delete}')
  expect(await question('Move "photos" to the trash?')).toBeTruthy()
  answer('Cancel')
  await nothingStarts()
})

test('a new name asks after it was typed, and no leads back to it', async () => {
  show(`${media}:`, 'local:srv')
  await user.click(await row('photos'))
  await user.keyboard('{F2}')
  const field = screen.getByRole('textbox', { name: 'New name' })
  await user.clear(field)
  await user.type(field, 'pictures{Enter}')
  await question('Rename "photos"?')
  answer('Cancel')
  await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Rename "photos"?' })).toBeNull())
  expect(field).toHaveProperty('value', 'pictures')
  expect(document.activeElement).toBe(field)
  await nothingStarts()

  await user.keyboard('{Enter}')
  const dialog = await question('Rename "photos"?')
  fireEvent.click(within(dialog).getByRole('button', { name: 'Rename' }), { detail: 0 })
  await waitFor(() => expect(list()).toHaveLength(1))
  await work(6)
  expect([node(media, 'photos'), node(media, 'pictures')?.kind]).toEqual([null, 'folder'])
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

test('nobody renames or deletes what a connection has under the same names once it leads somewhere else', async () => {
  show(`${media}:`, 'local:srv')
  const leads = (root: string) => act(() => store.changeConnection(media, { root, same_files: true }))
  await user.click(await row('few'))
  await user.keyboard('{F2}')
  await user.type(screen.getByRole('textbox', { name: 'New name' }), ' ones')
  await leads('archive')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

  // The question is about the old place, and a yes cannot count for the new one.
  for (const [key, name, yes] of [
    ['{Delete}', 'Move "photos" to the trash?', 'Move to trash'],
    ['{F2}', 'Rename "photos"?', 'Rename'],
  ] as const) {
    await user.click(await row('photos'))
    await user.keyboard(key)
    if (key === '{F2}') await user.type(screen.getByRole('textbox', { name: 'New name' }), ' 2{Enter}')
    const dialog = await question(name)
    await leads(`archive/${name.length}`)
    fireEvent.click(within(dialog).getByRole('button', { name: yes }), { detail: 0 })
    await screen.findByText(/leads somewhere else since you have begun/)
    await nothingStarts()
    await user.click(screen.getByRole('button', { name: 'Close this message' }))
  }
})

test('a move within the store asks, and one to another connection does not', async () => {
  const size = vi.spyOn(store.client, 'size')
  put(media, 'archive', folder())
  show(`${media}:`, `${media}:archive`)
  await user.click(await row('photos'))
  await user.click(left().getByRole('button', { name: 'Move to Media archive: archive' }))
  await question('Move "photos"?')
  answer('Move')
  await waitFor(() => expect(list()).toHaveLength(1))
  expect(size).toHaveBeenCalledWith(media, { path: 'photos', kind: 'folder', for: 'move' }, expect.anything())

  // The engine refuses that at once, and a copy there does not concern the store.
  act(() => navigate('files', { left: `${media}:`, right: 'local:srv' }))
  await user.click(await row('few'))
  await user.click(left().getByRole('button', { name: 'Move to This computer: srv' }))
  await waitFor(() => expect(list()).toHaveLength(2))
  expect(size).toHaveBeenCalledTimes(1)
})

test('if the size cannot be read, it asks, and says that nobody knows how much it is', async () => {
  const answered = vi.spyOn(store.client, 'size')
  answered.mockRejectedValue(new EngineError({ code: 'remote_timeout', message: 'the service does not answer', retryable: true }))
  show(`${media}:`, 'local:srv')
  await user.click(await row('few'))
  await user.keyboard('{Delete}')
  expect((await question('Move "few" to the trash?')).textContent).toContain('Nobody knows how much "few" has: the service does not answer. This service cannot rename')
  answer('Cancel')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await nothingStarts()
  await user.click(await row('few'))
  await user.keyboard('{Delete}')
  await question('Move "few" to the trash?')
  answer('Move to trash')
  await waitFor(() => expect(list()).toHaveLength(1))
})

test('if something cannot be done or the engine is not there, nothing starts, and the message says why', async () => {
  show(`${media}:`, 'local:srv')
  await user.click(await row('cold storage'))
  await user.keyboard('{Delete}')
  const text = await screen.findByText(/^Nothing was deleted\. It cannot be moved\. "reel-1\.mov" is archived \(GLACIER\)/)
  expect(text.textContent).not.toContain('may have started')

  vi.spyOn(store.client, 'size').mockRejectedValueOnce(new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true }))
  await user.click(await row('photos'))
  await user.keyboard('{Delete}')
  // Only the question has no answer, so nobody has to look for a transfer.
  expect((await screen.findByText(/^Nothing was deleted\. The engine cannot be reached\./)).textContent).not.toContain('may have started')

  await user.click(await row('cold storage'))
  await user.keyboard('{F2}')
  await user.type(screen.getByRole('textbox', { name: 'New name' }), ' 2{Enter}')
  expect((await screen.findByRole('alert')).textContent).toContain('is archived (GLACIER)')
  await nothingStarts()
})

test('one thing that cannot go does not hold up the others, and the transfer says why it has stayed', async () => {
  show(`${media}:`, 'local:srv')
  await user.click(await row('few'))
  await user.keyboard('{Control>}')
  await user.click(await row('cold storage'))
  await user.keyboard('{/Control}{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await work(5)
  expect([node(media, 'few'), node(media, 'cold storage')?.kind]).toEqual([null, 'folder'])
  await waitFor(() => expect(screen.getByRole('group', { name: 'Last deletion' }).textContent).toMatch(/1 failed: "reel-1\.mov" is archived/))
})

test('two questions come one after the other, and none of them is lost', async () => {
  const answers: ((size: Size) => void)[] = []
  vi.spyOn(store.client, 'size').mockImplementation(() => new Promise((resolve) => answers.push(resolve)))
  const large: Size = { way: 'copy', objects: 5_000, bytes: 1, complete: true, requests: 5_035, refused: null }
  show(`${media}:`, 'local:srv')
  // Both in one go: after a moment, the dialog of the first one is in the way of the second.
  for (const each of [await row('photos'), await row('few')]) {
    fireEvent.mouseDown(each)
    fireEvent.click(each)
    fireEvent.keyDown(left().getByRole('grid'), { key: 'Delete' })
  }
  await waitFor(() => expect(answers).toHaveLength(1))
  await act(async () => answers[0]?.(large))
  await question('Move "photos" to the trash?')
  answer('Cancel')
  await waitFor(() => expect(answers).toHaveLength(2))
  await act(async () => answers[1]?.(large))
  await question('Move "few" to the trash?')
  answer('Move to trash')
  await waitFor(() => expect(list().map(({ sources }) => sources[0]?.path)).toEqual(['few']))
})

test('the line follows a long rename, and says what a cancellation still does', async () => {
  put(media, 'large', many(6_000))
  show(`${media}:`, 'local:srv')
  await user.click(await row('large'))
  await user.keyboard('{Delete}')
  await question('Move "large" to the trash?')
  answer('Move to trash')
  await waitFor(() => expect(list()).toHaveLength(1))
  const line = () => screen.getByRole('group', { name: 'Last deletion' }).textContent
  await work(1)
  await waitFor(() => expect(line()).toContain('Counting'))
  await work(2)
  await waitFor(() => expect(line()).toContain('Copying on the server: 2,000 of 6,000'))
  await row('large .*being deleted')
  const [{ id } = { id: '' }] = list()
  await act(() => store.cancelTransfer(id))
  await waitFor(() => expect(line()).toContain('Cancelled. The copies are being removed. The originals were not touched.'))
  await work(2)
  await waitFor(() => expect(line()).toContain('Cancelled: 0 entries moved to the trash'))
  expect(node(media, 'large')?.kind).toBe('folder')
})

test('after the last moment for a way back, the key for undoing waits for the rest', async () => {
  put(media, 'large', many(25_000))
  show(`${media}:`, 'local:srv')
  await user.click(await row('large'))
  await user.keyboard('{Delete}')
  await question('Move "large" to the trash?')
  answer('Move to trash')
  await waitFor(() => expect(list()).toHaveLength(1))
  for (let n = 0; n < 60 && list()[0]?.objects?.phase !== 'removing'; n++) await work(1)
  left().getByRole('grid').focus()
  await user.keyboard('{Control>}z{/Control}')
  await screen.findByText(/has not ended yet\. It cannot be cancelled any more, so wait, and press the key again when it has ended\.$/, undefined, { timeout: 5_000 })
  await act(() => store.cancelTransfer(list()[0]?.id ?? ''))
  const line = () => screen.getByRole('group', { name: 'Last deletion' }).textContent
  await waitFor(() => expect(line()).toContain('Cancelled. The rest goes to the trash too.'))
  left().getByRole('grid').focus()
  await user.keyboard('{Control>}z{/Control}')
  await screen.findByText(/^Nothing was put back\. The rest goes to the trash too\./)
  await work(5)
  await waitFor(() => expect(line()).toContain('Cancelled: 1 entry moved to the trash'))
  await user.keyboard('{Control>}z{/Control}')
  await waitFor(() => expect(list()).toHaveLength(2))
  expect(list()[0]).toMatchObject({ operation: 'restore' })
})

test('whoever presses the key for undoing at a paused deletion hears that it has to be resumed first', async () => {
  put(media, 'large', many(25_000))
  show(`${media}:`, 'local:srv')
  await user.click(await row('large'))
  await user.keyboard('{Delete}')
  await question('Move "large" to the trash?')
  answer('Move to trash')
  await waitFor(() => expect(list()).toHaveLength(1))
  for (let n = 0; n < 60 && list()[0]?.objects?.phase !== 'removing'; n++) await work(1)
  const [{ id } = { id: '' }] = list()
  await act(() => store.pauseTransfer(id))
  left().getByRole('grid').focus()
  const press = () => user.keyboard('{Control>}z{/Control}')
  await press()
  await screen.findByText(/It cannot be cancelled any more, so resume it, and press the key again when it has ended\.$/, undefined, { timeout: 5_000 })

  // One that waits for the user does not go on by itself either.
  const [paused] = store.getState().transfers.data ?? []
  const reason = { code: 'remote_auth_failed', message: 'wrong key', retryable: false } as const
  const state = store.getState()
  const data = paused ? [{ ...paused, state: 'waiting', reason } satisfies Transfer] : []
  const waits = vi.spyOn(store, 'getState').mockReturnValue({ ...state, transfers: { ...state.transfers, data } })
  await press()
  await screen.findByText(/so see what it needs from you, and press the key again when it has ended\.$/, undefined, { timeout: 5_000 })
  waits.mockRestore()
})

test('after a cancellation, nobody says that everything goes to the trash if only some has begun', async () => {
  const names = Array.from({ length: 12 }, (_, n) => `v${n + 10}`)
  for (const name of names) put(website, name, many(1_500))
  show(`${website}:`, 'local:srv')
  await user.click(await row('v10'))
  await user.keyboard('{Shift>}')
  await user.click(await row('v21'))
  await user.keyboard('{/Shift}{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  for (let n = 0; n < 60 && list()[0]?.objects?.phase !== 'removing'; n++) await work(1)
  await act(() => store.cancelTransfer(list()[0]?.id ?? ''))
  const line = () => screen.getByRole('group', { name: 'Last deletion' }).textContent
  await waitFor(() => expect(line()).toContain('Cancelled. What is on its way still goes to the trash. What has not begun stays where it is.'))
  await work(20)
  const stays = names.filter((name) => node(website, name) !== null).length
  expect(stays).toBeGreaterThan(0)
  await waitFor(() => expect(line()).toContain(`Cancelled: ${12 - stays} entries moved to the trash`))
})

test('a refusal can come when all copies are there, and then nobody may say that nothing was done', () => {
  const failure = { code: 'remote_denied', message: 'all of it is at "b", but 12 files are still at the old place too', retryable: false } as const
  const text = (transfer: Transfer, isInStore: boolean) => describeTransfer(transfer, failure, undefined, 0, null, isInStore).text
  const rename = aRename({ files: counts(1, 0, 0, 1) })
  expect(text(rename, false)).toBe('Not renamed: All of it is at "b", but 12 files are still at the old place too.')
  expect(text(rename, true)).toBe('The renaming has failed: All of it is at "b", but 12 files are still at the old place too.')
  const deletion = aDelete({ files: counts(1, 0, 0, 1), in_trash: 0 })
  expect(text(deletion, true)).toMatch(/^The deletion has failed: /)
  // The trash has it then.
  expect(text({ ...deletion, in_trash: 1 }, true)).toBe('Not certain: 1 entry may be in the trash')
  expect(describeTransfer(deletion, { ...failure, code: 'cannot_move' }, undefined, 0, null, true).text).toMatch(/^Nothing was deleted: /)
})

test('the line of a cancelled deletion says what is in the trash, and what becomes of the rest', () => {
  const warnings = ['The copies of "photos/a" are being removed. The originals are all there.']
  const text = (change: Partial<Transfer>) => describeTransfer(aDelete({ state: 'cancelled', warnings, ...change }))
  expect(text({ files: counts(3, 0) })).toEqual({ text: 'Cancelled. The copies are being removed. The originals were not touched.', tone: 'warn' })
  expect(text({ files: counts(3, 1, 0, 1) })).toEqual({
    text: 'Cancelled: 1 entry moved to the trash, 1 failed. The copies of the others are being removed. Their originals were not touched.',
    tone: 'danger',
  })
  expect(text({ files: counts(3, 1), warnings: [] }).text).toBe('Cancelled: 1 entry moved to the trash')
})

const right = () => within(screen.getByRole('region', { name: 'Right pane' }))
const bring = (from: ReturnType<typeof left>, what: string) => from.getByRole('button', { name: new RegExp(`^${what} to`) })
const isOff = (button: HTMLElement) => button.getAttribute('aria-disabled') === 'true'
const nowhere = 'There is no folder "one"; in an object store, a folder goes with the last thing in it.'

test('a folder goes with the last thing in it, and both panes show that', async () => {
  put(media, 'one', folder({ 'a.txt': file(5) }))
  put(media, 'two', folder({ 'b.txt': file(5) }))
  show(`${media}:one`, `${media}:two`)
  await user.click(await row('a.txt'))
  await user.click(bring(left(), 'Move'))
  await waitFor(() => expect(list()).toHaveLength(1))
  await work()
  const gone = await left().findByText('This folder does not exist')
  expect(gone.closest('[role="alert"]')?.textContent).toContain(nowhere)
  expect(left().queryByRole('row', { name: /^a\.txt/ })).toBeNull()
  // Nothing can go into it, and nothing in it can go anywhere.
  await user.click(await right().findByRole('row', { name: /^a\.txt/ }))
  await waitFor(() => expect(['Move', 'Copy'].map((what) => isOff(bring(right(), what)))).toEqual([true, true]))
  await user.click(bring(right(), 'Move'))
  expect(list()).toHaveLength(1)
  for (const name of [/^Move to/, /^Copy to/, 'Delete', 'New folder', 'Rename']) expect(left().getByRole('button', { name })).toHaveProperty('disabled', true)

  // The one above has no row for it. Whoever makes it again there can move everything back.
  await user.click(left().getByRole('button', { name: 'Go to the folder above' }))
  await row('two')
  expect(left().queryByRole('row', { name: /^one/ })).toBeNull()
  await user.keyboard('{F7}')
  await user.type(screen.getByRole('textbox', { name: 'Name' }), 'one{Enter}')
  await user.dblClick(await row('one'))
  await left().findByText('This folder is empty')
  await user.click(await right().findByRole('row', { name: /^a\.txt/ }))
  await waitFor(() => expect(isOff(bring(right(), 'Move'))).toBe(false))
  await user.click(bring(right(), 'Move'))
  await waitFor(() => expect(list()).toHaveLength(2))
  await work()
  await row('a.txt')
  expect(node(media, 'two/b.txt')?.kind).toBe('file')
})

test('a pane that shows the folder above hears of it too, and so does one with the same folder', async () => {
  put(website, 'one', folder({ 'a.txt': file(5) }))
  show(`${website}:one`, `${website}:`)
  await user.click(await row('a.txt'))
  await right().findByRole('row', { name: /^one/ })
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await work()
  await left().findByText('This folder does not exist')
  await waitFor(() => expect(right().queryByRole('row', { name: /^one/ })).toBeNull())
  // What comes back brings its folder along.
  await user.keyboard('{Control>}z{/Control}')
  await waitFor(() => expect(list()).toHaveLength(2))
  await work()
  await row('a.txt')
  await right().findByRole('row', { name: /^one/ })

  act(() => navigate('files', { left: `${website}:one`, right: `${website}:one` }))
  await user.click(await row('a.txt'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(3))
  await work()
  await left().findByText('This folder does not exist')
  await right().findByText('This folder does not exist')
  await user.click(right().getByRole('button', { name: 'Go to the folder above' }))
  await right().findByRole('row', { name: /^assets/ })
  await user.keyboard('{F7}')
  await user.type(screen.getByRole('textbox', { name: 'Name' }), 'one{Enter}')
  await left().findByText('This folder is empty')
})

test('a folder also goes with the last thing in its trash, and both panes show that', async () => {
  put(media, 'one', folder({ 'a.txt': file(5), 'b.txt': file(5) }))
  show(`${media}:one`, `${media}:`)
  await row('a.txt')
  const { id } = fake.transfers.create({ operation: 'delete', sources: ['a.txt', 'b.txt'].map((name) => ({ connection: media, path: `one/${name}` })) })
  await work(6)
  await left().findByText('This folder is empty')
  await right().findByRole('row', { name: /^one/ })
  const read = vi.spyOn(store.client, 'files')
  act(() => void fake.transfers.eraseTrash({ ids: inTrash(id) }))
  await work(6)
  expect(node(media, 'one')).toBeNull()
  await left().findByText('This folder does not exist')
  await waitFor(() => expect(right().queryByRole('row', { name: /^one/ })).toBeNull())
  expect(read.mock.calls.length).toBeLessThanOrEqual(2)
})

test('a folder that has gone with the first things of a paused erase is not shown any more', async () => {
  put(media, 'one', folder({ 'a.txt': file(5) }))
  put(media, 'large', many(5_000))
  const deleted = ['one/a.txt', 'large'].map((path) => fake.transfers.create({ operation: 'delete', sources: [{ connection: media, path }] }).id)
  await work(20)
  show(`${media}:one`, `${media}:`)
  await left().findByText('This folder is empty')
  const { id } = fake.transfers.eraseTrash({ ids: deleted.flatMap(inTrash) })
  for (let n = 0; n < 60 && fake.transfers.get(id).files.done === 0; n++) await act(async () => fake.transfers.step(0.1))
  await waitFor(() => expect(store.getState().transfers.data?.[0]?.files.done).toBe(1))
  await act(() => store.pauseTransfer(id))
  expect(fake.transfers.get(id)).toMatchObject({ state: 'paused', files: { done: 1, total: 2 } })
  await left().findByText('This folder does not exist')
  await waitFor(() => expect(right().queryByRole('row', { name: /^one/ })).toBeNull())
})

test('whoever moves something into a folder that has just gone reads why, and not that a disk is missing', async () => {
  put(media, 'one', folder({ 'a.txt': file(5) }))
  put(media, 'two', folder({ 'b.txt': file(5) }))
  show(`${media}:two`, `${media}:one`)
  await right().findByRole('row', { name: /^a\.txt/ })
  // Another program is faster, and no transfer says so.
  tree(media).children.delete('one')
  await user.click(await row('b.txt'))
  await user.click(bring(left(), 'Move'))
  await waitFor(() => expect(list()).toHaveLength(1))
  await work()
  await waitFor(() =>
    expect(screen.getByRole('group', { name: 'Last move' }).textContent).toContain(
      'Nothing was moved: The target cannot be used: there is no folder "one"; in an object store, a folder goes with the last thing in it, so make it first.',
    ),
  )
  await right().findByText('This folder does not exist')
  expect(node(media, 'two/b.txt')?.kind).toBe('file')
})

test('as long as nobody can stop the rest, the key and the line put nothing back, also not a part', async () => {
  put(website, 'large', many(25_000))
  put(website, 'small', folder({ 'a.txt': file(5) }))
  show(`${website}:`, 'local:srv')
  await user.click(await row('large'))
  await user.keyboard('{Control>}')
  await user.click(await row('small'))
  await user.keyboard('{/Control}{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  for (let n = 0; n < 60 && !(list()[0]?.files.done === 1 && list()[0]?.objects?.phase === 'removing'); n++) await work(1)
  await act(() => store.cancelTransfer(list()[0]?.id ?? ''))
  const line = () => within(screen.getByRole('group', { name: 'Last deletion' }))
  await waitFor(() => expect(screen.getByRole('group', { name: 'Last deletion' }).textContent).toContain('Cancelled: 1 entry moved to the trash. The rest goes to the trash too.'))
  expect(line().queryByRole('button', { name: 'Put back' })).toBeNull()
  left().getByRole('grid').focus()
  await user.keyboard('{Control>}z{/Control}')
  await screen.findByText('Nothing was put back. The rest goes to the trash too. Press the key again when that has ended.')
  expect(list()).toHaveLength(1)
  await work(5)
  await user.click(await line().findByRole('button', { name: 'Put back' }))
  await waitFor(() => expect(list()).toHaveLength(2))
  await work(8)
  expect(['large', 'small'].map((name) => node(website, name)?.kind)).toEqual(['folder', 'folder'])
})

test('a folder of which a deletion was paused in the middle is read again, because a part of it can have gone', async () => {
  put(website, 'large', many(25_000))
  const read = vi.spyOn(store.client, 'files')
  show(`${website}:large`, 'local:srv')
  await row('0\\.jpg')
  const deletion = fake.transfers.create({ operation: 'delete', sources: [{ connection: website, path: 'large' }] })
  for (let n = 0; n < 60 && list()[0]?.objects?.phase !== 'removing'; n++) await work(1)
  const reads = () => read.mock.calls.filter(([connection]) => connection === website).length
  await waitFor(() => expect(store.getState().transfers.data?.[0]?.objects?.phase).toBe('removing'))
  const before = reads()
  await act(() => store.pauseTransfer(deletion.id))
  await waitFor(() => expect(reads()).toBeGreaterThan(before))
})

test('a folder is not read twice only because the connections come after the transfers', async () => {
  put(media, 'one', folder({ 'a.txt': file(5) }))
  fake.transfers.create({ operation: 'delete', sources: [{ connection: media, path: 'one/a.txt' }] })
  await work()
  await waitFor(() => expect(store.getState().transfers.data?.[0]?.state).toBe('finished'))
  const state = store.getState()
  const late = vi.spyOn(store, 'getState').mockReturnValue({ ...state, connections: { ...state.connections, data: null } })
  const read = vi.spyOn(store.client, 'files')
  show(`${media}:`, 'local:srv')
  await row('one')
  late.mockRestore()
  act(() => store.refresh())
  await left().findByRole('button', { name: /^Connection: Media archive/ })
  await waitFor(() => expect(store.getState().link.state).toBe('online'))
  expect(read.mock.calls.filter(([connection]) => connection === media)).toHaveLength(1)
})
