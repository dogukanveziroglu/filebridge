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
import { aReplacing, aTransfer, counts } from '../transfers/samples'
import { describeTransfer, together } from './Lines'

// Copies that give new files the names of old ones. Nobody can undo such a copy with one key, so nothing but
// the buttons and keys for copying may start one.

const backup = 'c_k3v7m2q9ab4x'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
  // Two of the three files are at the server too.
  const style = file(30, 9) // at one time, or a second can pass between two of them
  node('local', 'srv').children.set('site', folder({ 'about.html': file(9, 1), 'index.html': file(200, 1), 'style.css': { ...style } }))
  node(backup, '').children.set('site', folder({ 'index.html': file(100, 9), 'style.css': { ...style } }))
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

function show(left = 'local:srv', right = `${backup}:`) {
  act(() => navigate('files', { left, right }, { replace: true }))
  return render(
    <EngineProvider store={store}>
      <FilesScreen />
      <Toasts />
    </EngineProvider>,
  )
}

function node(connection: string, path: string): FakeFolder {
  const tree = fake.connections.find(({ id }) => id === connection)?.tree
  const found = tree && find(tree, path)
  if (found?.kind !== 'folder') throw new Error(`no folder ${path}`)
  return found
}

const pane = (side: 'Left' | 'Right') => within(screen.getByRole('region', { name: `${side} pane` }))
/** The row with this name, and not one like "name (2)", which can come up at any moment. */
const row = (side: 'Left' | 'Right', name: string) => pane(side).findByRole('row', { name: new RegExp(`^${name}(?! \\()`) })
const copyButton = () => pane('Left').getByRole('button', { name: /^Copy to/ })
const ruleButton = () => screen.getByRole('button', { name: /^If a name exists/ })
const list = () => fake.transfers.list()
const restores = () => list().filter(({ operation }) => operation === 'restore')
const undo = () => user.keyboard('{Control>}z{/Control}')
const address = () => window.location.pathname + window.location.search

async function choose(name: RegExp) {
  await user.click(ruleButton())
  await user.click(screen.getByRole('menuitemradio', { name }))
}

/** Waits until something has been asked for, and lets the fake engine finish it. */
async function work(count: number) {
  await waitFor(() => expect(list()).toHaveLength(count))
  await act(async () => {
    for (let n = 0; n < 6; n++) fake.transfers.step(1)
  })
}

async function copySite(name = 'site') {
  await user.click(await row('Left', name))
  await user.click(copyButton())
}

async function deleteOne(name: string) {
  await user.click(await row('Left', name))
  await user.keyboard('{Delete}')
}

test('the user can choose what happens to a file with the same name, and the button says when that holds', async () => {
  show()
  await row('Left', 'site')
  expect(copyButton().dataset['tip']).toBe('Ctrl+Enter')
  await user.click(ruleButton())
  expect(screen.getAllByRole('menuitemradio').map((item) => item.textContent)).toEqual([
    'Keep both: the new one becomes "name (2)"',
    'Skip it: what is there stays, and the new one is left out',
    'Replace it: the old one goes to the trash',
    'Replace it only if the new one is newer, or has another size at the same time: the old one goes to the trash',
  ])
  await user.click(screen.getByRole('menuitemradio', { name: /^Replace it:/ }))
  expect(ruleButton().textContent).toBe('If a name exists: replace it (only with "Copy to")')
  // The button that does it says so too.
  expect(copyButton().getAttribute('aria-description')).toBe('Replaces files that have the same name. The old ones go to the trash.')
  await choose(/^Replace it only/)
  expect(ruleButton().textContent).toBe('If a name exists: replace it if newer (only with "Copy to")')
  expect(copyButton().getAttribute('aria-description')).toBe(
    'Replaces files of the same name that are older, or have the same time and another size. They go to the trash.',
  )
})

test('a copy replaces files, says how many, and leads to the old ones', async () => {
  show()
  await choose(/^Replace it:/)
  await copySite()
  await work(1)
  expect(list()[0]).toMatchObject({ operation: 'copy', on_conflict: 'replace', files: { done: 3, replaced: 2 } })
  const last = await screen.findByRole('group', { name: 'Last copy' })
  await waitFor(() => expect(last.textContent).toContain('3 files copied, 2 replaced'))
  expect(within(last).queryByRole('button', { name: 'Put back' })).toBeNull()
  await user.click(within(last).getByRole('link', { name: 'Old versions' }))
  expect(address()).toBe(`/trash?connection=${backup}&show=replaced`)
})

test('an update says how many files were unchanged', async () => {
  show()
  await choose(/^Replace it only/)
  await copySite()
  await work(1)
  const line = () => screen.findByRole('group', { name: 'Last copy' })
  await waitFor(async () => expect((await line()).textContent).toContain('2 files copied, 1 replaced, 1 unchanged'))
  await copySite()
  await work(2)
  await waitFor(async () => expect((await line()).textContent).toContain('Everything was up to date: 3 files'))
  expect(within(await line()).queryByRole('link', { name: 'Old versions' })).toBeNull()
})

/** Stands in for the browser during a drag. */
function carrier() {
  const data = new Map<string, string>()
  let image: string | null = null
  return {
    setData: (type: string, value: string) => void data.set(type, value),
    setDragImage: (element: Element) => void (image = element.textContent),
    get types() {
      return [...data.keys()]
    },
    get image() {
      return image
    },
    effectAllowed: '',
    dropEffect: '',
  }
}

/** Lets go of a row over another one, and returns what the pointer has carried. */
async function drop(name: string, onto: Element): Promise<string | null> {
  const dataTransfer = carrier()
  fireEvent.dragStart(await row('Left', name), { dataTransfer })
  fireEvent.dragOver(onto, { dataTransfer })
  fireEvent.drop(onto, { dataTransfer })
  return dataTransfer.image
}

test.each([
  [/^Replace it:/, 'A drop keeps both: site', 'keep_both'],
  [/^Replace it only/, 'A drop keeps both: site', 'keep_both'],
  [/^Skip it/, 'site', 'skip'],
  [/^Keep both/, 'site', 'keep_both'],
])('a drop never replaces anything, and says so before the user lets go: %s', async (rule, carried, onConflict) => {
  show()
  await choose(rule)
  await row('Right', 'photos')
  expect(await drop('site', pane('Right').getByRole('grid'))).toBe(carried)
  await work(1)
  expect(list()[0]).toMatchObject({ on_conflict: onConflict, files: { replaced: 0 } })
  expect(node(backup, 'site').children.get('index.html')).toMatchObject({ size: 100 })
})

test('neither a move nor a new name replaces anything', async () => {
  node('local', 'home/user/Desktop').children.set('backup', file(3))
  show('local:srv', 'local:home/user/Desktop')
  await choose(/^Replace it:/)
  await row('Right', 'backup')
  await user.click(await row('Left', 'backup'))
  await user.click(pane('Left').getByRole('button', { name: /^Move to/ }))
  await work(1)
  expect(list()[0]).toMatchObject({ operation: 'move', on_conflict: 'keep_both' })
  await user.click(await row('Left', 'site'))
  await user.keyboard('{F2}{Control>}a{/Control}web{Enter}')
  await work(2)
  expect(list()[0]).toMatchObject({ operation: 'move', name: 'web', on_conflict: 'fail' })
  expect(node('local', 'home/user/Desktop').children.get('backup')).toMatchObject({ kind: 'file' })
  expect(fake.trash.page({}, null).entries).toEqual([])
})

test('the choice to replace ends with the page', async () => {
  const { unmount } = show()
  await choose(/^Skip it/)
  await choose(/^Replace it:/)
  // It lasts as long as the page, also for the next copy.
  await copySite()
  await work(1)
  expect(ruleButton().textContent).toBe('If a name exists: replace it (only with "Copy to")')
  expect(sessionStorage).not.toHaveLength(0)
  expect(JSON.stringify([sessionStorage, localStorage])).not.toMatch(/replace|update/)
  unmount()
  show()
  expect(ruleButton().textContent).toBe('If a name exists: keep both')
})

/** Selects something and copies it with the keys, as somebody does from habit. */
async function copyByKeys(side: 'Left' | 'Right', name: string) {
  await user.click(await row(side, name))
  await user.keyboard('{Control>}{Enter}{/Control}')
}
const isReplacing = () => ruleButton().textContent?.includes('replace it')

test('a copy the other way does not replace anything', async () => {
  show()
  await choose(/^Replace it:/)
  await copyByKeys('Left', 'site')
  await work(1)
  expect(list()[0]).toMatchObject({ on_conflict: 'replace' })
  await user.click(await row('Right', 'site'))
  expect(ruleButton().textContent).toBe('If a name exists: keep both')
  expect(pane('Right').getByRole('button', { name: /^Copy to/ }).getAttribute('aria-description')).toBeNull()
  await copyByKeys('Right', 'site')
  await work(2)
  expect(list()[0]).toMatchObject({ target: { connection: 'local', path: 'srv' }, on_conflict: 'keep_both', files: { replaced: 0 } })
  expect(node('local', 'srv/site').children.get('index.html')).toMatchObject({ size: 200 })
  // Where the choice was made, it still holds.
  await copyByKeys('Left', 'site')
  await work(3)
  expect(list()[0]).toMatchObject({ target: { connection: backup }, on_conflict: 'replace' })
})

test.each([
  ['another folder', `${backup}:photos`],
  ['another server', 'c_7yq4d2xj5mce:'],
])('the choice to replace ends when the target is %s, and the page says so', async (_, place) => {
  show()
  await user.click(await row('Left', 'site'))
  await choose(/^Replace it:/)
  act(() => navigate('files', { left: 'local:srv', right: place }))
  expect(await screen.findByText('The choice to replace files was for another folder. From here on, both are kept.')).toBeTruthy()
  expect(isReplacing()).toBe(false)
  // Also in the first folder, because nobody thinks of it any more.
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:` }))
  await row('Right', 'photos')
  await copyByKeys('Left', 'site')
  await work(1)
  expect(list()[0]).toMatchObject({ on_conflict: 'keep_both', files: { replaced: 0 } })
  // It can be made again.
  await choose(/^Replace it only/)
  await copyByKeys('Left', 'site')
  await work(2)
  expect(list()[0]).toMatchObject({ on_conflict: 'update' })
})

test('files from several folders can be replaced in one', async () => {
  show()
  await choose(/^Replace it:/)
  await copySite()
  await work(1)
  act(() => navigate('files', { left: 'local:srv/site', right: `${backup}:` }))
  await copySite('index')
  await work(2)
  expect(list()[0]).toMatchObject({ on_conflict: 'replace' })
  expect(screen.queryByText(/From here on/)).toBeNull()
})

test('the choice can come before the user has gone to the files, or from the pane with the target', async () => {
  show()
  // Nobody can tell yet which pane is the target, so it holds for both of them.
  await user.click(await row('Right', 'daily'))
  await user.keyboard('{Escape}')
  await choose(/^Replace it:/)
  act(() => navigate('files', { left: 'local:srv/site', right: `${backup}:` }))
  expect(await screen.findByText('From here on, files are replaced only in "Backup server".')).toBeTruthy()
  expect(isReplacing()).toBe(false)
  await copySite('index')
  await work(1)
  expect(list()[0]).toMatchObject({ target: { connection: backup }, on_conflict: 'replace' })
})

test('the button speaks of the copy that can come next, also while somebody looks at the target', async () => {
  show()
  await user.click(await row('Left', 'site'))
  await row('Right', 'photos')
  act(() => pane('Right').getByRole('grid').focus())
  await choose(/^Replace it:/)
  expect(ruleButton().textContent).toBe('If a name exists: replace it (only with "Copy to")')
  await user.click(ruleButton())
  expect(screen.getByRole('menuitemradio', { name: /^Replace it:/ }).getAttribute('aria-checked')).toBe('true')
  await user.keyboard('{Escape}')
  await user.click(copyButton())
  await work(1)
  expect(list()[0]).toMatchObject({ target: { connection: backup }, on_conflict: 'replace' })
})

test('Ctrl+Z after a copy that has replaced files puts nothing back, also nothing older, and says why', async () => {
  show()
  await deleteOne('backup')
  await work(1)
  await choose(/^Replace it:/)
  await copySite()
  await work(2)
  await screen.findByRole('link', { name: 'Old versions' })
  // Whoever is in a hurry presses the key again before he can have read the answer.
  await undo()
  await undo()
  const [why] = await screen.findAllByText(
    'A copy that has replaced files cannot be undone in one step. The old versions went to the trash, and what is still there can be put back one by one.',
  )
  expect(why).toBeTruthy()
  await user.click(screen.getAllByRole('button', { name: 'Old versions' })[0] as HTMLElement)
  expect(address()).toBe(`/trash?connection=${backup}&show=replaced`)
  act(() => navigate('files', { left: 'local:srv', right: `${backup}:` }))
  act(() => pane('Left').getByRole('grid').focus())
  await undo()
  expect(restores()).toEqual([])

  // What is deleted after it comes back, and after that the key is about the copy again.
  await deleteOne('site')
  await work(3)
  await waitFor(() => expect(store.getState().transfers.data?.[0]).toMatchObject({ operation: 'delete', state: 'finished' }))
  await undo()
  await work(4)
  await row('Left', 'site')
  await undo()
  expect(restores()).toHaveLength(1)
  expect(restores()[0]?.sources).toEqual([{ connection: 'local', path: 'srv/site' }])
})

test('the old versions are only offered when the copy has ended', async () => {
  node('local', 'srv/site').children.set('film.iso', file(90_000_000_000, 1))
  show()
  await choose(/^Replace it:/)
  await copySite()
  await work(1)
  const last = await screen.findByRole('group', { name: 'Last copy' })
  await waitFor(() => expect(last.textContent).toContain('2 replaced'))
  // Until then nobody can put them back or delete them for good.
  expect(within(last).queryByRole('link', { name: 'Old versions' })).toBeNull()
  await act(async () => void fake.transfers.control(list()[0]?.id ?? '', 'cancel'))
  await within(last).findByRole('link', { name: 'Old versions' })
})

test('Ctrl+Z is about the copy that has just begun, and says that one can cancel it', async () => {
  node('local', 'srv').children.set('film.iso', file(90_000_000_000, 1))
  show()
  await deleteOne('backup')
  await work(1)
  await choose(/^Replace it:/)
  await copySite('film')
  await waitFor(() => expect(list()).toHaveLength(2))
  vi.useFakeTimers({ shouldAdvanceTime: true, advanceTimeDelta: 500 })
  try {
    // Whoever gets no answer at once presses the key again.
    for (let n = 0; n < 2; n++) fireEvent.keyDown(pane('Left').getByRole('grid'), { key: 'z', ctrlKey: true })
    expect(await screen.findByText('Nothing was put back, because the copy has not ended yet. You can cancel it.')).toBeTruthy()
  } finally {
    vi.useRealTimers()
  }
  expect(restores()).toEqual([])
  await user.click(screen.getByRole('button', { name: 'Show it' }))
  expect(address()).toBe(`/transfers?id=${list()[0]?.id}`)
})

test('Ctrl+Z waits for the end of a copy, and what was deleted before stays where it is', async () => {
  show()
  await deleteOne('backup')
  await work(1)
  await choose(/^Replace it:/)
  node('local', 'srv').children.set('new.txt', file(3))
  await user.click(await pane('Left').findByRole('button', { name: 'Reload' }))
  await copySite('new')
  await undo()
  await work(2)
  expect(await screen.findByText('The last copy has replaced nothing, so there is nothing to put back.')).toBeTruthy()
  expect(restores()).toEqual([])
})

test('a copy that has replaced nothing, or was refused, does not keep the key from what was deleted before', async () => {
  show()
  await deleteOne('backup')
  await work(1)
  await choose(/^Replace it:/)
  vi.spyOn(store.client, 'createTransfer').mockRejectedValueOnce(new EngineError({ ...payload('in_use', 'it is in use') }))
  await copySite()
  await screen.findByText(/^"site" was not copied/)
  node(backup, 'site').children.clear()
  await copySite()
  await work(2)
  await waitFor(() => expect(store.getState().transfers.data?.[0]?.state).toBe('finished'))
  await undo()
  await work(3)
  await row('Left', 'backup')
})

test('if the answer to such a copy was lost, or it is off the list, the key says where to look', async () => {
  show()
  await deleteOne('backup')
  await work(1)
  await choose(/^Replace it:/)
  const createTransfer = store.client.createTransfer.bind(store.client)
  vi.spyOn(store.client, 'createTransfer').mockImplementationOnce(async (request) => {
    await createTransfer(request)
    throw new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  })
  await copySite()
  await screen.findByText(/The copy may have started all the same/)
  await work(2)
  await undo()
  const perhaps = 'If it has replaced files, the old versions went to the trash.'
  expect(await screen.findByText(`Nothing was put back. The answer to the last copy was lost. ${perhaps}`)).toBeTruthy()

  await copySite()
  await work(3)
  await waitFor(() => expect(store.getState().transfers.data?.[0]?.state).toBe('finished'))
  act(() => fake.transfers.remove(list()[0]?.id ?? ''))
  await waitFor(() => expect(store.getState().transfers.data).toHaveLength(2))
  await undo()
  expect(await screen.findByText(`Nothing was put back. The last copy is not in the list of transfers any more. ${perhaps}`)).toBeTruthy()
  expect(restores()).toEqual([])
})

test('the words for a copy that replaces', () => {
  const text = (...args: Parameters<typeof aTransfer>) => describeTransfer(aTransfer(...args)).text
  expect(describeTransfer(aReplacing())).toEqual({ text: '12 files copied, 9 replaced', tone: 'ok' })
  const update = { on_conflict: 'update', files: counts(12, 12, 0, 0, { unchanged: 9_988 }) }
  expect(describeTransfer(aTransfer(update))).toEqual({ text: '12 files copied, 9,988 unchanged', tone: 'ok' })
  const nothing = counts(0, 0, 0, 0, { unchanged: 10_000 })
  expect(describeTransfer(aTransfer({ ...update, files: nothing }))).toEqual({ text: 'Everything was up to date: 10,000 files', tone: 'ok' })
  expect(describeTransfer(aTransfer({ ...update, files: nothing, scanned: false })).tone).toBe('danger')
  expect(describeTransfer(aTransfer({ ...update, files: counts(2, 0, 2, 0, { unchanged: 8 }), warnings: ['w'] }))).toEqual({
    text: '0 files copied, 8 unchanged, 2 skipped, with warnings',
    tone: 'warn',
  })
  expect(text({ files: counts(4, 2, 0, 2, { replaced: 1 }) })).toBe('2 files copied, 1 replaced, 2 failed')
  const now = { state: 'active' as const, finished_at: null }
  expect(text({ ...now, files: counts(500, 3, 0, 0, { replaced: 2, unchanged: 1_000 }) })).toBe('3 of 500 files copied, 2 replaced, 1,000 unchanged')
  expect(text({ state: 'cancelled', files: counts(500, 3, 0, 0, { replaced: 2 }) })).toBe('Cancelled: 3 files copied, 2 replaced')
  // A very large copy has several transfers.
  const whole = together([aReplacing(), aReplacing({ files: counts(1, 1, 0, 0, { replaced: 1, unchanged: 5 }) })])
  expect(whole && describeTransfer(whole).text).toBe('13 files copied, 10 replaced, 5 unchanged')
})
