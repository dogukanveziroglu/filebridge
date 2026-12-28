import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, file, files, find, folder, other } from '../../fake/tree'
import { signedIn } from '../../test/engine'
import { freeSpaceText } from './DeleteOriginals'

// Moves to another connection: everything is copied, and then the originals go to the trash beside their old place.

const backup = 'c_k3v7m2q9ab4x'
const team = 'c_7yq4d2xj5mce'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
  const { children } = node('local', 'srv')
  children.set('site', folder({ 'about.html': file(9_000), 'index.html': file(200_000) }))
  children.set('notes.txt', file(1_000))
})
afterEach(async () => {
  // Messages outlive a page of this test file.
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
const row = (side: 'Left' | 'Right', name: string) => pane(side).findByRole('row', { name: new RegExp(`^${name}(?! \\()`) })
const noRow = (side: 'Left' | 'Right', name: string) =>
  waitFor(() => expect(pane(side).queryByRole('row', { name: new RegExp(`^${name}(?! \\()`) })).toBeNull())
const moveButton = () => pane('Left').getByRole('button', { name: /^Move to/ })
const line = (name = 'Last move') => screen.findByRole('group', { name })
const says = (text: string, name?: string) => waitFor(async () => expect((await line(name)).textContent).toContain(text))
const list = () => fake.transfers.list()
const latest = () => list()[0]
const step = (times: number) =>
  act(async () => {
    for (let n = 0; n < times; n++) fake.transfers.step(1)
  })
const undo = () => user.keyboard('{Control>}z{/Control}')

/** Selects the first of these rows, and the others too, and presses the button. */
async function move(...names: string[]) {
  const before = list().length
  for (const [n, name] of names.entries()) {
    if (n > 0) await user.keyboard('{Control>}')
    await user.click(await row('Left', name))
    if (n > 0) await user.keyboard('{/Control}')
  }
  await user.click(moveButton())
  await waitFor(() => expect(list()).toHaveLength(before + 1))
}

test('the button says what becomes of the originals, and both halves can be followed to the end', async () => {
  show()
  const note = 'The originals go to the trash of "This computer". They take up space there until you delete them for good.'
  expect(moveButton().getAttribute('aria-description')).toBe(note)
  expect(moveButton().dataset['tip']).toBe(`Move to Backup server. ${note}`)
  await move('site', 'notes')
  expect(latest()).toMatchObject({ operation: 'move', on_conflict: 'keep_both', target: { connection: backup, path: '' } })
  expect(screen.queryByRole('dialog')).toBeNull()
  expect((await row('Left', 'site')).textContent).toContain('being moved')
  await says('Reading the folders: 0 files so far')

  await step(1)
  await says('of 3 files copied')
  await step(2)
  await says('All files are copied. Looking at the originals once more')
  const bar = within(await line()).getByRole('progressbar')
  expect(Number(bar.getAttribute('aria-valuenow'))).toBeLessThan(100)
  expect((await line()).textContent).not.toMatch(/100%|verifying/)
  expect(screen.getByText('All files are copied. Moving the originals to the trash')).toBeTruthy() // for screen readers

  await step(5)
  await says('2 entries moved. The originals (210 kB) are in the trash')
  await noRow('Left', 'site')
  await row('Right', 'site')
  expect(within(await line()).getByRole('button', { name: 'Put the originals back' }).dataset['tip']).toBe('Ctrl+Z')
  expect(within(await line()).getByRole('link', { name: 'Show details' })).toBeTruthy()
})

test('within one connection the button says nothing about a trash', async () => {
  show('local:srv', 'local:media/usb')
  await row('Left', 'site')
  expect(moveButton().getAttribute('aria-description')).toBeNull()
})

test('the menu moves to another connection too, and a drop stays a copy', async () => {
  show()
  await user.pointer({ keys: '[MouseRight]', target: await row('Left', 'notes') })
  await user.click(screen.getByRole('menuitem', { name: /^Move to Backup server/ }))
  await waitFor(() => expect(latest()).toMatchObject({ operation: 'move' }))
})

test('Ctrl+Z puts the originals back, and says where the copies are', async () => {
  show()
  await move('site', 'notes')
  await step(8)
  await says('2 entries moved')
  await undo()
  await waitFor(() => expect(latest()).toMatchObject({ operation: 'restore' }))
  await step(3)
  await says('2 entries put back. The copies are still in "Backup server".', 'Last restore')
  await row('Left', 'site')
  await row('Right', 'site')
  // The move is over, and there was nothing before it.
  await undo()
  expect(list()).toHaveLength(2)
})

test('Ctrl+Z during a move says that it has not ended, and brings nothing older back', async () => {
  show()
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await step(2)
  await move('site')
  await undo()
  expect(await screen.findByText('Nothing was put back, because the move has not ended yet. You can cancel it.')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Show it' }))
  expect(window.location.search).toContain(latest()?.id)
  expect(list()).toHaveLength(2)
})

test.each<[string, string]>([
  ['within one connection', 'local:media/usb'],
  ['to another one', `${backup}:`],
])('a second press before the first one has its answer brings nothing older back, after a move %s', async (_, right) => {
  show('local:srv', right)
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await step(2)
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  const create = store.client.createTransfer.bind(store.client)
  vi.spyOn(store.client, 'createTransfer').mockImplementationOnce(async (request) => {
    const transfer = await create(request)
    await held
    return transfer
  })
  await user.click(await row('Left', 'notes'))
  await user.click(moveButton())
  await undo()
  await undo()
  await act(async () => answer())
  await screen.findByText(/^(This key does not take back a move|Nothing was put back, because the move has not ended yet)/)
  await waitFor(() => expect(list().map(({ operation }) => operation)).toEqual(['move', 'delete']))
})

test('Ctrl+Z says that nothing of a move is in the trash, and only the next one is about what was before', async () => {
  node('local', 'srv').children.set('linked', folder({ link: other('link') }))
  show()
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await step(2)
  await move('linked')
  await step(4)
  await says('Nothing was moved: Nothing of "srv/linked" was copied, because something in it cannot be')
  await undo()
  await screen.findByText('Nothing of the last move is left to put back.')
  expect(list()).toHaveLength(2)
  await undo()
  await waitFor(() => expect(latest()).toMatchObject({ operation: 'restore' }))
})

test('Ctrl+Z after a move within one connection brings no older deletion back, however often', async () => {
  show('local:srv', 'local:media/usb')
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await step(2)
  await move('notes')
  await step(2)
  await says('1 entry moved')
  for (let n = 0; n < 2; n++) {
    await user.click(await row('Left', 'site'))
    await undo()
    await screen.findByText('This key does not take back a move within one connection. Move it back yourself.')
    await user.click(screen.getByRole('button', { name: 'Close this message' }))
  }
  expect(list().map(({ operation }) => operation)).toEqual(['move', 'delete'])
})

test('a lost answer to a move leads to the trash, and to no older deletion', async () => {
  show()
  await user.click(await row('Left', 'notes'))
  vi.spyOn(store.client, 'createTransfer').mockRejectedValueOnce(
    new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true }),
  )
  await user.click(moveButton())
  await screen.findByText(/The move may have started all the same/)
  await undo()
  expect(await screen.findByText(/^The answer to the last move was lost\. If it has happened, you can put everything back from the trash/)).toBeTruthy()
})

test('the line says why the only one has stayed, and offers no deletion then', async () => {
  show()
  await move('site', 'notes')
  await step(1)
  await step(2)
  node('local', 'srv/site').children.set('new.html', file(1))
  await step(6)
  await says('1 of 2 entries moved. "site" stays where it is: "srv/site/new.html" is new, or was changed')
  await row('Left', 'site')
  expect(within(await line()).getByRole('button', { name: 'Put the originals back' })).toBeTruthy()
  expect(within(await line()).queryByRole('button', { name: /^Delete the originals/ })).toBeNull()
  expect(screen.queryByText(/To free the space/)).toBeNull()
})

test('what was left out because of its name says so', async () => {
  node(backup, '').children.set('site', folder())
  show()
  await user.click(screen.getByRole('button', { name: /^If a name exists/ }))
  await user.click(screen.getByRole('menuitemradio', { name: /^Skip/ }))
  await move('site')
  await step(4)
  await says('Nothing was moved: "site" exists already at the target.')
  expect(node('local', 'srv').children.has('site')).toBe(true)
})

test('the originals can be deleted for good, after a question with their size', async () => {
  show()
  // Something else that is in the trash has to stay there.
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await step(2)
  await move('site', 'notes')
  await step(8)
  await user.click(await screen.findByRole('button', { name: 'Delete the originals…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Delete 2 things for good?' })
  expect(dialog.textContent).toContain(
    'They were moved from "This computer: srv" to "Backup server". Every copy was verified, but nobody has looked at the copies since.',
  )
  expect(dialog.textContent).toContain('The files have 210 kB.')
  await user.click(within(dialog).getByRole('button', { name: 'Delete for good' }))
  await waitFor(() => expect(latest()).toMatchObject({ operation: 'erase', files: { total: 2 } }))
  await step(3)
  await says('2 entries moved. Nothing is left to put back')
  expect(within(await line()).queryByRole('button', { name: /originals/ })).toBeNull()
  expect((await store.client.trash()).entries.map(({ path }) => path)).toEqual(['srv/backup'])
  expect(node(backup, 'site').children.size).toBe(2)
})

test('if the originals are others by the time of the yes, the question has the new numbers', async () => {
  show()
  await move('site', 'notes')
  await step(8)
  await user.click(await screen.findByRole('button', { name: 'Delete the originals…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Delete 2 things for good?' })
  vi.spyOn(store.client, 'eraseTrash').mockRejectedValueOnce(new EngineError({ code: 'changed', message: 'there are others', retryable: false }))
  await user.click(within(dialog).getByRole('button', { name: 'Delete for good' }))
  await waitFor(() => expect(screen.getByRole('dialog').textContent).toContain('The trash has changed meanwhile. This is what would go now.'))
  expect(list()).toHaveLength(1)
})

test('what nobody could see in the trash is not deleted from the line', async () => {
  show()
  await move('notes')
  await step(8)
  await screen.findByRole('button', { name: 'Delete the originals…' })
  // The server has shown nothing there when the engine looked.
  fake.trash.edit(() => ({ seal: '' }))
  await user.click(screen.getByRole('button', { name: 'Delete the originals…' }))
  await screen.findByText(/^None of the originals can be deleted from here\./)
  expect(screen.queryByRole('dialog')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Open the trash' }))
  expect(window.location.pathname).toBe('/trash')
})

/** Presses the button that deletes the originals for good and says yes. Returns what the question has said. */
async function deleteOriginals(): Promise<string> {
  const before = list().length
  await user.click(await screen.findByRole('button', { name: 'Delete the originals…' }))
  const dialog = await screen.findByRole('dialog', { name: /^Delete \d+ things? for good\?$/ })
  const said = dialog.textContent ?? ''
  await user.click(within(dialog).getByRole('button', { name: 'Delete for good' }))
  await waitFor(() => expect(list()).toHaveLength(before + 1))
  await step(3)
  return said
}

/** Makes the team server one of another type. */
async function makeTeam(type: string) {
  for (const each of fake.connections) if (each.id === team) each.type = type
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === team)?.type).toBe(type))
}

test.each([
  ['webdav', 'folders'],
  ['drive', 'anything'],
])('on a server of the type "%s", nobody is told to delete %s by hand before filebridge has looked', async (type, what) => {
  await makeTeam(type)
  node(team, 'Templates').children.set('letter.odt', file(5_000))
  node(team, '').trouble = {}
  show(`${team}:`, `${backup}:`)
  await move('Templates')
  await step(8)
  await says('1 entry moved. The original (5.00 kB) is in the trash')
  await screen.findByRole('button', { name: 'Delete the originals…' })
  expect(screen.queryByText(/To free the space/)).toBeNull()
  expect(await deleteOriginals()).toContain(
    `On this server, filebridge cannot delete ${what} for good. It looks at the originals once more, and then says what to delete on the server itself.`,
  )
  const said = await screen.findByText(/To free the space, delete exactly this on the server itself, and nothing beside it: ".*"\. After that, choose it on the page “Trash” and take it off the list\.$/)
  // The folder around it can have something that is in no list.
  expect(said.textContent).toMatch(/"\.filebridge-trash\/[\d_-]+_a+1\/Templates"/)
  // The same offer again would lead nowhere.
  expect(screen.queryByRole('button', { name: /^Delete the originals/ })).toBeNull()
  expect(within(await line('Last move')).getByRole('button', { name: 'Put the originals back' })).toBeTruthy()
})

test('if somebody can change why an original has stayed in the trash, another try is offered', async () => {
  await makeTeam('drive')
  node(team, 'Templates').children.set('letter.odt', file(5_000))
  node(team, '').trouble = {}
  show(`${team}:`, `${backup}:`)
  await move('Templates')
  await step(8)
  const read = store.client.trash.bind(store.client)
  const trash = vi.spyOn(store.client, 'trash').mockImplementation(async (...which) => {
    const page = await read(...which)
    return { ...page, entries: page.entries.map((entry) => ({ ...entry, problem: entry.problem && { ...entry.problem, retryable: true } })) }
  })
  await deleteOriginals()
  await waitFor(async () => expect((await trash.mock.results.at(-1)?.value)?.entries).toMatchObject([{ problem: { code: 'cannot_erase' } }]))
  expect(await screen.findByRole('button', { name: 'Delete the originals…' })).toBeTruthy()
  expect(screen.queryByText(/To free the space/)).toBeNull()
})

test.each([
  ['a folder', 'Templates', (place: string) => node(team, place).children.set('new.odt', file(7))],
  ['a file', 'letter', (place: string) => node(team, place.slice(0, place.lastIndexOf('/'))).children.set('letter.odt', file(7))],
])('what was written into %s in the trash is seen before anybody deletes it by hand', async (_, name, write) => {
  await makeTeam('drive')
  node(team, '').children.set('letter.odt', file(5_000))
  node(team, '').trouble = {}
  show(`${team}:`, `${backup}:`)
  await move(name)
  await step(8)
  write(fake.trash.placesOf(latest()?.id ?? '')[0] ?? '')
  await deleteOriginals()
  await screen.findByText(/^Look at the originals in the trash before you delete them for good\./)
  expect(screen.getByText(/may have been written after it was copied, so nothing was deleted/)).toBeTruthy()
  expect(screen.queryByText(/To free the space/)).toBeNull()
})

test('over WebDAV, single files can be deleted for good', async () => {
  show(`${team}:Minutes`, `${backup}:`)
  await move('Week 01')
  await step(8)
  expect(await deleteOriginals()).not.toContain('filebridge cannot delete')
  await says('1 entry moved. Nothing is left to put back', 'Last move')
  expect(screen.queryByText(/To free the space/)).toBeNull()
})

test('if nobody knows whether an original is in the trash, the line says so and leads there', async () => {
  show()
  await move('site', 'notes')
  await step(8)
  fake.trash.edit(({ path }) => ({ unclear: path === 'srv/site' }))
  act(() => store.refresh())
  await says('2 entries moved. 1 of 2 originals is in the trash (1.00 kB), and nobody knows whether 1 more is. Look for it at its old place too')
  expect(await screen.findByText(/^Look at the originals in the trash before you delete them for good\./)).toBeTruthy()
})

test('an original that was put back has not always stayed where it is', async () => {
  show()
  await move('site')
  const [there, name] = await untilGone()
  node('local', `${there}/${name}`).children.set('late.html', file(1))
  await step(3)
  await says('0 of 1 entry moved. "srv/site" went to the trash, but "srv/site/late.html" was written at the last moment')
  // Another program puts it back, so the line is still there.
  await act(async () => void fake.transfers.restore(latest()?.id ?? ''))
  await step(3)
  expect(node('local', 'srv/site').children.has('late.html')).toBe(true)
  act(() => store.refresh())
  await says('0 of 1 entry moved. "srv/site" went to the trash, but "srv/site/late.html" was written at the last moment, and the target does not have that. Put "srv/site" back, and copy it again with the rule that replaces older files (--update) (it is not in the trash any more).')
})

test('a cancelled move says where the originals are', async () => {
  show()
  await move('site')
  await step(1)
  await act(() => store.cancelTransfer(latest()?.id ?? ''))
  await says('files are copied. The originals are where they were')
  expect(within(await line()).queryByRole('button', { name: /originals/ })).toBeNull()
})

test('an original that goes after the cancellation is seen too', async () => {
  show()
  await move('site')
  await step(3)
  await says('Looking at the originals once more')
  await step(1)
  await act(() => store.cancelTransfer(latest()?.id ?? ''))
  await noRow('Left', 'site')
  // It stands for what a slow server does by then. Only the end of the last look makes the pane read again.
  node('local', 'srv').children.set('late.txt', file(1))
  await step(1)
  expect(await row('Left', 'late')).toBeTruthy()
  await says('Cancelled: 2 of 2 files are copied. The original is in the trash')
})

test('while a move waits for its target, an original on its way is not shown where it was', async () => {
  node(backup, '').children.set('there', folder())
  show('local:srv', `${backup}:there`)
  await move('site')
  await untilGone()
  node(backup, '').children.delete('there')
  await step(1)
  await says('All files are copied. The move needs you: There is no "there". It is not known yet whether "/srv/site" got to the trash as it was copied.')
  await noRow('Left', 'site')
  expect(await row('Left', 'notes')).toBeTruthy()
})

/** Moves folders of a WebDAV server, whose originals filebridge cannot delete for good. */
async function moveFromTeam(count: number) {
  const { children } = node(team, '')
  node(team, '').trouble = {}
  const names = Array.from({ length: count }, (_, n) => `F${n + 1}`)
  for (const name of names) children.set(name, folder({ a: file(1) }))
  show(`${team}:`, `${backup}:`)
  await move(...names)
}

test('nobody is told to delete the folder of the trash by hand while an original is on its way into it', async () => {
  await moveFromTeam(6)
  for (let n = 0; n < 20 && latest()?.originals?.done !== 4; n++) await step(1)
  await act(() => store.cancelTransfer(latest()?.id ?? ''))
  await says('4 of 6 originals are in the trash. It is not known yet whether "F')
  // The answer of the trash would be there by then.
  await act(() => store.client.trash({ transfer: latest()?.id ?? '' }))
  expect(screen.queryByText(/To free the space/)).toBeNull()
  expect(within(await line()).getByRole('button', { name: 'Put the originals back' })).toBeTruthy()
})

/** Goes on until the first original is in the trash, before anybody looks at it there, and returns its folder and name. */
async function untilGone(): Promise<[string, string]> {
  const id = latest()?.id ?? ''
  for (let n = 0; n < 20 && fake.trash.placesOf(id).length === 0; n++) await step(1)
  const [place = ''] = fake.trash.placesOf(id)
  const slash = place.lastIndexOf('/')
  return [place.slice(0, slash), place.slice(slash + 1)]
}

test.each<[string, string, () => Promise<void>]>([
  ['with another program', team, () => moveFromTeam(1)],
  ['with filebridge', 'local', async () => (show(), move('site'))],
])('an original that nobody could see in the trash has to be looked at before somebody deletes it %s', async (_, connection, begin) => {
  await begin()
  const [there, name] = await untilGone()
  node(connection, there).children.delete(name)
  await step(3)
  await says('1 entry moved, with warnings. The original')
  const said = await screen.findByText(/^Look at the originals in the trash before you delete them for good\./)
  expect(screen.queryByText(/To free the space/)).toBeNull()
  await user.click(within(said).getByRole('link', { name: 'Open the trash' }))
  expect(window.location.pathname + window.location.search).toBe(`/trash?connection=${connection}`)
})

test('while the originals are on their way back, nobody is told to delete them, nor that something is wrong with them', async () => {
  await moveFromTeam(9)
  for (let n = 0; n < 20 && latest()?.state !== 'finished'; n++) await step(1)
  const id = latest()?.id ?? ''
  await deleteOriginals()
  await screen.findByText(/To free the space/)
  const read = vi.spyOn(store.client, 'trash')
  // Another program has asked for that, so the line of the move is still there.
  await act(async () => void fake.transfers.restore(id))
  await step(2)
  // Eight are back, and the last one is still there. The page hears of that when it reads the list again.
  act(() => store.refresh())
  await waitFor(() => expect(screen.queryByText(/To free the space/)).toBeNull())
  await waitFor(() => expect(read).toHaveBeenCalled())
  await says('9 entries moved. 1 of 9 originals is in the trash')
  expect(screen.queryByText(/^Look at the originals/)).toBeNull()
})

test('what went along without a copy is said before somebody deletes the original', async () => {
  const thesis = () => folder({ '2026-01-01_000000_abcdefghijkl': folder({ thesis: file(9) }) })
  const text = 'went to the trash with a trash in it that was there already. What is in that was not copied.'
  node(team, '').trouble = {}
  node(team, '').children.set('Old', folder({ '.filebridge-trash': thesis() }))
  node('local', 'srv/site').children.set('.filebridge-trash', thesis())
  const { unmount } = show(`${team}:`, `${backup}:`)
  await move('Old')
  await step(8)
  expect(await deleteOriginals()).toContain(`"Old" ${text}`)
  expect((await screen.findByText(/To free the space, delete exactly this/)).textContent).toContain(`"Old" ${text} The originals cannot be deleted from here. To free the space`)
  unmount()

  show()
  await move('site')
  await step(8)
  await user.click(await screen.findByRole('button', { name: 'Delete the originals…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Delete 1 thing for good?' })
  expect(within(dialog).getByRole('listitem').textContent).toBe(`"/srv/site" ${text}`)
})

test('Ctrl+Z does not give up an original that is still on its way, and brings nothing older back', async () => {
  show()
  await user.click(await row('Left', 'backup'))
  await user.keyboard('{Delete}')
  await waitFor(() => expect(list()).toHaveLength(1))
  await step(2)
  await move('site')
  await untilGone()
  const id = latest()?.id ?? ''
  await act(() => store.cancelTransfer(id))
  await says('Cancelled: 2 of 2 files are copied. It is not known yet whether "/srv/site" got to the trash as it was copied.')
  for (let n = 0; n < 2; n++) {
    await user.click(await row('Left', 'notes'))
    await undo()
    await screen.findByText(/^Nothing was put back\. It is not known yet whether "\/srv\/site" got to the trash/)
    await user.click(screen.getByRole('button', { name: 'Close this message' }))
  }
  expect(list()).toHaveLength(2)
  await step(1)
  await says('The original is in the trash')
  await user.click(await row('Left', 'notes'))
  await undo()
  await waitFor(() => expect(latest()).toMatchObject({ operation: 'restore', sources: [{ path: 'srv/site' }] }))
})

test('Ctrl+Z puts back what is in the trash, and the rest with another press', async () => {
  for (let n = 0; n < 5; n++) node('local', 'srv').children.set(`m${n}`, folder({ a: file(1) }))
  show()
  await move('m0', 'm1', 'm2', 'm3', 'm4')
  for (let n = 0; n < 20 && latest()?.originals?.done !== 4; n++) await step(1)
  await act(() => store.cancelTransfer(latest()?.id ?? ''))
  await says('4 of 5 originals are in the trash. It is not known yet whether "/srv/m4"')
  await undo()
  await screen.findByText(/^Not everything can be put back yet\. It is not known yet whether "\/srv\/m4"/)
  await waitFor(() => expect(latest()).toMatchObject({ operation: 'restore', files: { total: 4 } }))
  await step(3)
  await undo()
  await waitFor(() => expect(latest()).toMatchObject({ operation: 'restore', files: { total: 1 } }))
})

/** Folders "m0", "m1" and so on beside the others, each with one file in it. */
const manyFolders = (count: number) => {
  const names = Array.from({ length: count }, (_, n) => `m${n}`)
  for (const name of names) node('local', 'srv').children.set(name, folder({ a: file(1) }))
  return names
}
/** Goes on until so many originals are in the trash and nobody has to look at them any more. */
async function untilDone(count: number) {
  for (let n = 0; n < 20 && latest()?.originals?.done !== count; n++) await step(1)
}
const eraseAll = () => fake.transfers.eraseTrash({ all: { seen: fake.trash.page({}, null).totals?.seen ?? '' } })
/** Holds the answer to the next request of this kind until the result is called. */
function slowly(method: 'createTransfer' | 'trash' | 'transferItems'): () => Promise<void> {
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  const ask = store.client[method].bind(store.client) as (...args: unknown[]) => Promise<unknown>
  vi.spyOn(store.client, method as 'trash').mockImplementationOnce((async (...args: unknown[]) => {
    const result = await ask(...args)
    await held
    return result
  }) as never)
  return () => act(async () => answer())
}

test('after a cancellation, nobody says that originals are where they were if they can be gone for good', async () => {
  show()
  await move(...manyFolders(9))
  await untilDone(4)
  await act(() => store.cancelTransfer(latest()?.id ?? ''))
  await step(2)
  await says('originals are in the trash')
  act(() => void eraseAll())
  await step(3)
  act(() => store.refresh())
  await says('Cancelled: 9 of 9 files are copied. Nothing is left to put back')
  expect((await line()).textContent).not.toContain('where they were')
})

test('if a part of an original is still there, the line does not say that it is gone', async () => {
  node('local', 'srv').children.set('big', folder(files(3_000, (n) => `${n}`, 10)))
  show()
  await move('big')
  for (let n = 0; n < 99 && latest()?.state !== 'finished'; n++) await step(1)
  await user.click(await screen.findByRole('button', { name: 'Delete the originals…' }))
  await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete for good' }))
  await waitFor(() => expect(latest()).toMatchObject({ operation: 'erase' }))
  await step(2)
  await act(() => store.cancelTransfer(latest()?.id ?? ''))
  act(() => store.refresh())
  const [there] = fake.trash.page({}, null).entries
  expect(node('local', there?.place ?? '').children.size).toBeGreaterThan(0)
  await says('1 entry moved. Nothing is left to put back')
  await user.click(await row('Left', 'notes'))
  await undo()
  await screen.findByText('Nothing of the last move is left to put back.')
})

test('while a move is paused, what has gone already is not shown where it was', async () => {
  show()
  await move(...manyFolders(9))
  await untilDone(4)
  await act(async () => {
    await store.pauseTransfer(latest()?.id ?? '')
  })
  await step(2)
  const { done = 0 } = latest()?.originals ?? {}
  expect(done).toBeLessThan(9)
  await waitFor(() => expect(pane('Left').queryAllByRole('row', { name: /^m\d/ })).toHaveLength(9 - done))
  expect((await row('Left', 'm8')).textContent).toContain('being moved')
})

test('while a move waits for a server, what has gone already is not shown where it was', async () => {
  show()
  await move(...manyFolders(9))
  await untilDone(4)
  const target = fake.connections.find(({ id }) => id === backup)
  if (target) target.fails = ['remote_unreachable', 'no route to host']
  await step(3)
  expect(latest()?.state).toBe('waiting')
  const there = [...node('local', 'srv').children.keys()].filter((name) => name.startsWith('m'))
  expect(there.length).toBeLessThan(6)
  await waitFor(() => expect(pane('Left').queryAllByRole('row', { name: /^m\d/ })).toHaveLength(there.length))
})

test('while a move within one connection is paused, what has gone already is not shown where it was', async () => {
  show('local:srv', 'local:media/usb')
  await move(...manyFolders(10))
  await step(2)
  await act(async () => {
    await store.pauseTransfer(latest()?.id ?? '')
  })
  await step(1)
  const there = [...node('local', 'srv').children.keys()].filter((name) => name.startsWith('m'))
  expect(there.length).toBeLessThan(10)
  await waitFor(() => expect(pane('Left').queryAllByRole('row', { name: /^m\d/ })).toHaveLength(there.length))
})

test('the question about the originals stays when the answer to something else comes', async () => {
  show()
  await move('site')
  await step(8)
  const button = await screen.findByRole('button', { name: 'Delete the originals…' })
  const answer = slowly('createTransfer')
  await user.click(await row('Left', 'notes'))
  await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  await user.click(button)
  const question = await screen.findByRole('dialog', { name: 'Delete 1 thing for good?' })
  await answer()
  await screen.findByRole('group', { name: 'Last copy', hidden: true })
  expect(screen.getByRole('dialog')).toBe(question)
  await user.click(within(question).getByRole('button', { name: 'Keep it' }))
  // The offer is still there. The next answer takes the line away.
  expect(within(await line('Earlier move')).getByRole('button', { name: 'Delete the originals…' })).toBeTruthy()
  await step(5)
  await user.click(await row('Left', 'backup'))
  await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  await waitFor(() => expect(screen.queryByRole('group', { name: 'Earlier move' })).toBeNull())
})

test('an answer to something else that comes before the question does not take that away', async () => {
  show()
  await move('site')
  await step(8)
  const button = await screen.findByRole('button', { name: 'Delete the originals…' })
  const [created, counted] = [slowly('createTransfer'), slowly('trash')]
  await user.click(await row('Left', 'notes'))
  await user.click(pane('Left').getByRole('button', { name: /^Copy to/ }))
  await user.click(button)
  await created()
  await line('Last copy')
  await counted()
  expect(await screen.findByRole('dialog', { name: 'Delete 1 thing for good?' })).toBeTruthy()
})

test('nobody finds the question about the originals who has gone on to another page before it came', async () => {
  show()
  await move('site')
  await step(8)
  const answer = slowly('trash')
  await user.click(await screen.findByRole('button', { name: 'Delete the originals…' }))
  act(() => navigate('transfers', {}))
  await answer()
  act(() => navigate('files'))
  expect(await screen.findByRole('button', { name: 'Delete the originals…' })).toHaveProperty('disabled', false)
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('if the trash does not answer once at the end of a move, the originals can be deleted a little later', async () => {
  show()
  await move('site')
  const noAnswer = new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  const read = vi.spyOn(store.client, 'trash').mockRejectedValueOnce(noAnswer)
  await step(8)
  await says('1 entry moved')
  await waitFor(() => expect(read).toHaveBeenCalled())
  expect(await screen.findByRole('button', { name: 'Delete the originals…' })).toBeTruthy()
})

test('if the list of what has failed does not answer once, the line says the reason a little later', async () => {
  node('local', 'srv/site').trouble = { refuses: 'permission denied' }
  show()
  await move('site')
  const noAnswer = new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  vi.spyOn(store.client, 'transferItems').mockRejectedValueOnce(noAnswer)
  await step(8)
  // One that has failed can have been in the trash, and only the list knows that.
  await says('0 of 1 entry moved')
  expect((await line()).textContent).not.toContain('Nothing was moved')
  await says('Nothing was moved: ')
  await says('Change its rights, and try again')
})

test('the erase of other things does not make the line read the trash again and again', async () => {
  const ids = Array.from({ length: 40 }, (_, n) => fake.trash.put(backup, `old/${n}`, folder(files(900, (each) => `${each}`, 10)), new Date().toISOString()))
  show()
  await move('site')
  await step(8)
  await screen.findByRole('button', { name: 'Delete the originals…' })
  const read = vi.spyOn(store.client, 'trash')
  const { id } = fake.transfers.eraseTrash({ ids })
  const erased = () => store.getState().transfers.data?.find((each) => each.id === id)
  let seen = 0
  for (let n = 0; n < 99 && fake.transfers.get(id).state !== 'finished'; n++) {
    await step(1)
    await waitFor(() => expect(erased()).toEqual(fake.transfers.get(id)))
    seen++
  }
  expect(seen).toBeGreaterThan(20)
  // Once when it begins, and once when it ends.
  expect(read.mock.calls.length).toBeLessThan(5)
})

test('after another try, the line does not say the reason of the one before', async () => {
  node('local', 'srv/site').trouble = { refuses: 'permission denied' }
  show()
  await move('site', 'notes')
  await step(8)
  await says('Change its rights, and try again')
  node('local', 'srv/site').trouble = {}
  node('local', 'srv/site').children.set('new.html', file(1))
  const answer = slowly('transferItems')
  await act(() => store.retryTransfer(latest()?.id ?? ''))
  await step(5)
  expect(latest()?.state).toBe('finished')
  await says('1 of 2 entries moved, 1 was not')
  expect((await line()).textContent).not.toContain('Change its rights')
  await answer()
  await says('"srv/site/new.html" is new, or was changed')
})

test('where somebody has to look first, the line does not offer the deletion that was just refused', async () => {
  show()
  await move('site')
  await step(8)
  const [place = ''] = fake.trash.placesOf(latest()?.id ?? '')
  node('local', place).children.set('late.html', file(1))
  await deleteOriginals()
  await screen.findByText(/^Look at the originals in the trash before you delete them for good\./)
  await waitFor(() => expect(screen.queryByRole('button', { name: 'Delete the originals…' })).toBeNull())
  expect(within(await line()).getByRole('button', { name: 'Put the originals back' })).toBeTruthy()
})

test('of many originals only the first ones are named, and the folder around them never is', () => {
  const places = Array.from({ length: 40 }, (_, n) => `srv/.filebridge-trash/1/m${n}`)
  expect(freeSpaceText(places)).toBe(
    'The originals cannot be deleted from here. To free the space, delete exactly these on the server itself, and nothing beside them: ' +
      '"srv/.filebridge-trash/1/m0", "srv/.filebridge-trash/1/m1", "srv/.filebridge-trash/1/m2", and 37 more that the page “Trash” has. ' +
      'After that, choose them on the page “Trash” and take them off the list.',
  )
})

test('what was taken off the list is not deleted by hand with the others', async () => {
  await moveFromTeam(2)
  await step(8)
  const id = latest()?.id ?? ''
  const [first = '', second = ''] = fake.trash.placesOf(id)
  node(team, first).children.set('late.txt', file(7))
  await deleteOriginals()
  await screen.findByText(/^Look at the originals in the trash/)
  const own = fake.trash.page({ transfer: id }, null).entries.find(({ place }) => place === first)
  await act(async () => {
    await store.forgetTrash({ ids: [own?.id ?? ''] })
  })
  act(() => store.refresh())
  const said = (await screen.findByText(/To free the space, delete exactly this/)).textContent ?? ''
  expect(said).toContain(`and nothing beside it: "${second}". After that`)
  expect(said).not.toContain(first)
})

test('those that are in the trash too are told apart from those that have stayed, also when the others are back', async () => {
  // There can be so many of them that the engine shows them on more than one page.
  const read = store.client.transferItems.bind(store.client)
  vi.spyOn(store.client, 'transferItems').mockImplementation(async (transfer, { cursor, ...query } = {}, signal) => {
    const { items } = await read(transfer, query, signal)
    const at = Number(cursor ?? 0)
    return { items: items.slice(at, at + 1), next: at + 1 < items.length ? String(at + 1) : null }
  })
  show()
  await move(...manyFolders(4))
  const id = latest()?.id ?? ''
  for (let n = 0; n < 20 && fake.trash.placesOf(id).length < 4; n++) await step(1)
  const places = fake.trash.placesOf(id)
  for (const place of places.slice(0, 2)) node('local', place).children.set('late.html', file(1))
  await step(3)
  await says('2 of 4 entries moved. 2 are in the trash too, but you have to look at them first')
  const good = fake.trash.page({ transfer: id }, null).entries.filter(({ place }) => places.indexOf(place) >= 2)
  act(() => void fake.transfers.restoreTrash(good.map((entry) => entry.id)))
  await step(3)
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().transfers.data?.find((each) => each.id === id)?.in_trash).toBe(2))
  await says('2 of 4 entries moved. 2 are in the trash too, but you have to look at them first')
  expect((await line()).textContent).not.toContain('were not')
})

test('nobody says that nothing was moved if one of those that have failed is gone from the trash', async () => {
  show()
  await move(...manyFolders(2))
  const id = latest()?.id ?? ''
  await step(3)
  node('local', 'srv/m0').children.set('new.html', file(1))
  for (let n = 0; n < 20 && fake.trash.placesOf(id).length < 1; n++) await step(1)
  node('local', fake.trash.placesOf(id)[0] ?? '').children.set('late.html', file(1))
  await step(3)
  const [late] = fake.trash.page({ transfer: id }, null).entries
  // The first try only looks at it.
  for (let n = 0; n < 2; n++) {
    act(() => void fake.transfers.eraseTrash({ ids: [late?.id ?? ''] }))
    await step(3)
  }
  expect(fake.trash.placesOf(id)).toEqual([])
  act(() => store.refresh())
  await says('0 of 2 entries moved. "srv/m1" went to the trash, but')
  expect((await line()).textContent).not.toContain('Nothing was moved')
})

test('the key and the button ask for the way back of a move only once, also if it became several transfers', async () => {
  // Names of more than 1 MB do not fit into one request.
  const names = ['a', 'b'].map((each) => each.repeat(600_000))
  node('local', 'srv').children.set('many', folder(Object.fromEntries(names.map((name) => [name, file(1)]))))
  show('local:srv/many')
  await waitFor(() => expect(pane('Left').getAllByRole('row').length).toBeGreaterThan(2))
  await user.click(pane('Left').getAllByRole('row').at(-1) as HTMLElement)
  await user.keyboard('{Control>}a{/Control}')
  await user.click(moveButton())
  await waitFor(() => expect(list()).toHaveLength(2))
  await step(9)
  const back = await screen.findByRole('button', { name: 'Put the originals back' })
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  const restore = store.client.restoreTransfer.bind(store.client)
  const asked = vi.spyOn(store.client, 'restoreTransfer').mockImplementation(async (id) => {
    await held
    return restore(id)
  })
  await user.click(back)
  await undo()
  await act(async () => answer())
  await line('Last restore')
  // The second wish would come after the first one.
  await act(() => store.client.trash())
  expect(asked).toHaveBeenCalledTimes(2)
  expect(screen.queryByText(/Another transfer still works/)).toBeNull()
})
