import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { TrashScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Location } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { file, find, folder } from '../../fake/tree'
import { formatBytes } from '../../lib/format'
import { signedIn } from '../../test/engine'

const backup = 'c_k3v7m2q9ab4x'
const documents = 'home/user/Documents'
const local = (path: string) => ({ connection: 'local', path })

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

/** Lets the fake engine finish what was asked for. */
const work = () =>
  act(async () => {
    for (let n = 0; n < 60; n++) fake.transfers.step(1)
  })

function remove(...sources: Location[]) {
  fake.transfers.create({ operation: 'delete', sources })
  for (let n = 0; n < 60; n++) fake.transfers.step(1)
}

const list = () => screen.findByRole('grid', { name: 'Trash' })
const row = async (name: string) => within(await list()).findByRole('row', { name: new RegExp(`^${name}`) })
const names = () =>
  screen
    .getAllByRole('row')
    .slice(1)
    .map((each) => each.querySelector('bdi')?.textContent)
const putBack = () => screen.getByRole('button', { name: 'Put back' })

test('it shows what was deleted everywhere, the newest first, and brings back what is selected', async () => {
  remove(local(`${documents}/empty.txt`), local(`${documents}/Contracts`))
  remove({ connection: backup, path: 'daily/backup-001.tar.zst' })
  show()
  expect((await row('backup-001')).textContent).toMatch(/Backup server: daily.*920 MB$/)
  expect(names()).toEqual(['backup-001.tar.zst', 'Contracts', 'empty.txt'])
  expect((await row('Contracts')).textContent).toContain(`This computer: ${documents}`)
  expect(putBack()).toHaveProperty('disabled', true)

  await user.click(await row('Contracts'))
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}')
  expect(screen.getByText('2 of 3 entries selected')).toBeTruthy()
  await user.click(putBack())
  expect(await screen.findByText('Putting back 2 entries')).toBeTruthy()
  // They are on their way, and nobody can ask for them once more.
  await waitFor(async () => expect((await row('empty')).textContent).toContain('being put back'), { timeout: 3000 })
  expect(putBack()).toHaveProperty('disabled', true)
  await work()
  await waitFor(() => expect(names()).toEqual(['backup-001.tar.zst']), { timeout: 3000 })
  expect((await store.client.files('local', documents, null)).entries.map(({ name }) => name)).toContain('Contracts')
  await user.click(screen.getByRole('button', { name: 'Show details' }))
  expect(window.location.search).toBe(`?id=${fake.transfers.list()[0]?.id}`)
})

test('the trash of a single connection, by its address or by choice', async () => {
  remove(local(`${documents}/empty.txt`))
  remove({ connection: backup, path: 'photos' })
  act(() => navigate('trash', { connection: backup }))
  show()
  await row('photos')
  expect(names()).toEqual(['photos'])
  await user.click(screen.getByRole('button', { name: 'Backup server' }))
  await user.click(screen.getByRole('menuitemradio', { name: 'Media archive' }))
  expect(await screen.findByText('Nothing from "Media archive" is in the trash')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Media archive' }))
  // Nothing can be deleted at a server that only leads to others.
  expect(screen.queryByRole('menuitemradio', { name: 'Office gateway' })).toBeNull()
  screen.getByRole('menuitemradio', { name: 'Lab gateway' })
  await user.click(screen.getByRole('menuitemradio', { name: 'All connections' }))
  await row('empty')
  expect(names()).toEqual(['photos', 'empty.txt'])
  expect(window.location.search).toBe('')
})

test('the details say where a thing is now, and keep up with it', async () => {
  remove(local(`${documents}/empty.txt`))
  show()
  await user.click(await row('empty'))
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'empty.txt' })
  expect(dialog.textContent).toMatch(/Is now inThis computer: home\/user\/Documents\/\.filebridge-trash\/[\w-]+Deleted/)
  expect(within(dialog).getByRole('link', { name: 'Show the transfer that has deleted it' })).toBeTruthy()
  // Another program puts it back.
  const [entry] = fake.trash.page({}, null).entries
  act(() => void fake.transfers.restoreTrash([entry?.id ?? '']))
  await work()
  expect(await within(dialog).findByText('It is not in the trash any more.', {}, { timeout: 3000 })).toBeTruthy()
  expect(within(dialog).getByRole('button', { name: 'Put back' })).toHaveProperty('disabled', true)
})

test('a long trash comes page by page', async () => {
  const picture = (n: number) => local(`home/user/Pictures/2024 Lisbon/IMG_${String(n + 1).padStart(5, '0')}.jpg`)
  remove(...Array.from({ length: 450 }, (_, n) => picture(n)))
  show()
  const grid = await list()
  // 200, the header, and the row that stands for the rest.
  await waitFor(() => expect(grid.getAttribute('aria-rowcount')).toBe('202'))
  expect(screen.getByText(/^200 entries\. 450 are in the trash, and more of them come/)).toBeTruthy()
  act(() => grid.focus())
  await user.keyboard('{End}')
  await waitFor(() => expect(grid.getAttribute('aria-rowcount')).toBe('402'))
  await user.keyboard('{End}')
  await waitFor(() => expect(grid.getAttribute('aria-rowcount')).toBe('451'))
  await user.keyboard('{Control>}a{Enter}{/Control}')
  await waitFor(() => expect(fake.transfers.list()[0]?.sources).toHaveLength(450))
})

test('a refusal leads to the transfer that is in the way', async () => {
  remove(local(`${documents}/empty.txt`))
  show()
  await user.click(await row('empty'))
  const [entry] = fake.trash.page({}, null).entries
  const { id } = fake.transfers.restoreTrash([entry?.id ?? ''])
  await user.click(putBack())
  expect(await screen.findByText(/^Nothing was put back\. It is still in use\./)).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Show it' }))
  expect(window.location.search).toBe(`?id=${id}`)
})

test('if the answer to a restore is lost, it does not say that nothing was put back', async () => {
  remove(local(`${documents}/empty.txt`))
  show()
  await user.click(await row('empty'))
  const restoreTrash = store.client.restoreTrash.bind(store.client)
  vi.spyOn(store.client, 'restoreTrash').mockImplementationOnce(async (body) => {
    await restoreTrash(body)
    throw new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  })
  await user.click(putBack())
  const said = await screen.findByText(/^The engine cannot be reached\..*Putting back may have started all the same, so look at the transfers/)
  expect(said.textContent).not.toContain('Nothing')
  // It has, and the list says so.
  await waitFor(async () => expect((await row('empty')).textContent).toContain('being put back'))
  expect(putBack()).toHaveProperty('disabled', true)
})

test('a second click before the list is read again is no second wish', async () => {
  remove(local(`${documents}/empty.txt`), local(`${documents}/Contracts`))
  show()
  await user.click(await row('empty'))
  // The list cannot be read again, so only this screen knows what was asked for.
  vi.spyOn(store.client, 'trash').mockReturnValue(new Promise(() => {}))
  await user.click(putBack())
  // The keys go on from the list, because the button cannot be used any more.
  expect(document.activeElement).toBe(await list())
  await user.click(putBack())
  await user.keyboard('{Control>}{Enter}{/Control}')
  await screen.findByText('Putting back 1 entry')
  expect((await row('empty')).textContent).toContain('being put back')
  await user.keyboard('{Control>}{Enter}{/Control}')
  // Something else is another wish, and need not wait for the first one.
  await user.click(await row('Contracts'))
  await user.click(putBack())
  await waitFor(() => expect(fake.transfers.list().filter(({ operation }) => operation === 'restore')).toHaveLength(2))
  expect(screen.queryByText(/still in use/)).toBeNull()
})

test('it says why something could not be put back, and offers it again', async () => {
  remove(local(`${documents}/empty.txt`))
  show()
  await user.click(await row('empty'))
  vi.spyOn(fake.trash, 'step').mockReturnValue({ state: 'failed', error: payload('remote_denied', 'permission denied') })
  await user.click(putBack())
  await screen.findByText('Putting back 1 entry')
  await work()
  expect(await screen.findByText('Putting back has failed for 1 entry: Permission denied.')).toBeTruthy()
  await waitFor(() => expect(putBack()).toHaveProperty('disabled', false), { timeout: 3000 })
  await user.click(screen.getAllByRole('button', { name: 'Show details' }).at(-1) ?? putBack())
  expect(window.location.search).toBe(`?id=${fake.transfers.list()[0]?.id}`)
})

test('a restore that has to wait is followed to its end', async () => {
  remove(local(`${documents}/empty.txt`))
  show()
  await user.click(await row('empty'))
  await user.click(putBack())
  await screen.findByText('Putting back 1 entry')
  const id = fake.transfers.list()[0]?.id ?? ''
  act(() => fake.transfers.editTransfer(id, { state: 'waiting', reason: payload('remote_unreachable', 'no route to host') }))
  expect(await screen.findByText('Putting back has to wait. It goes on by itself as soon as it can.', {}, { timeout: 3000 })).toBeTruthy()
  act(() => fake.transfers.editTransfer(id, { state: 'active', reason: null }))
  await work()
  expect(await screen.findByText('1 entry is back', {}, { timeout: 3000 })).toBeTruthy()
})

test('it tells that something has come back under another name', async () => {
  remove(local(`${documents}/empty.txt`))
  show()
  await user.click(await row('empty'))
  await user.click(putBack())
  await screen.findByText('Putting back 1 entry')
  const id = fake.transfers.list()[0]?.id ?? ''
  act(() => fake.transfers.editTransfer(id, { warnings: ['"empty.txt" exists already there, so it is called "empty (2).txt" now.'] }))
  await work()
  expect(await screen.findByText('"empty.txt" exists already there, so it is called "empty (2).txt" now.', {}, { timeout: 3000 })).toBeTruthy()
})

test('a trash that cannot be read is not called empty', async () => {
  const read = vi.spyOn(fake.trash, 'page').mockImplementation(() => {
    throw new Error('broken')
  })
  show()
  expect(await screen.findByText('The trash could not be read')).toBeTruthy()
  expect(screen.queryByText('The trash is empty')).toBeNull()
  read.mockRestore()
  await user.click(screen.getByRole('button', { name: 'Try again' }))
  expect(await screen.findByText('The trash is empty')).toBeTruthy()
})

/**
 * Moves things to another connection, and returns the id of the move. `late` gets a new file in the trash before the
 * last look: that of the folders among them.
 */
function moveAway(paths: readonly string[], late: readonly string[] = []): string {
  const { id } = fake.transfers.create({ operation: 'move', sources: paths.map(local), target: { connection: backup, path: 'photos' } })
  while (fake.trash.placesOf(id).length === 0) fake.transfers.step(1)
  for (const place of fake.trash.placesOf(id)) {
    const there = find(fake.connections[0]?.tree ?? folder(), place)
    if (there?.kind === 'folder' && late.some((name) => place.endsWith(`/${name}`))) there.children.set('late.txt', file(1))
  }
  for (let n = 0; n < 10; n++) fake.transfers.step(1)
  return id
}

test('the original of a move says where its copy went, and leads to the move', async () => {
  moveAway([`${documents}/Contracts`])
  show()
  const contracts = await row('Contracts')
  expect(contracts.textContent).toContain('moved')
  expect(contracts.querySelector('[data-tip^="moved"]')?.getAttribute('data-tip')).toBe('moved. Its copy went to "Backup server: photos/Contracts".')
  // The files of an original were counted, also if it is a folder.
  const { size = null } = fake.trash.page({}, null).entries[0] ?? {}
  expect(size).toBeGreaterThan(0)
  expect(within(contracts).getAllByRole('gridcell').at(-1)?.textContent).toBe(formatBytes(size))
  expect(screen.getByText(/^What was deleted, or moved to another connection, is in a folder of filebridge beside its old place/)).toBeTruthy()
  await user.click(contracts)
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'Contracts' })
  expect(dialog.textContent).toMatch(/Moved\d{4}-/)
  expect(dialog.textContent).not.toContain('Deleted')
  expect(dialog.textContent).toContain('This is the original of something that was moved. Its copy went to "Backup server: photos/Contracts" and was verified then.')
  expect(within(dialog).getByRole('link', { name: 'Show the move' })).toBeTruthy()
  expect(dialog.textContent).toContain(`Size${formatBytes(size)}`)
  await user.click(within(dialog).getByRole('button', { name: 'Delete for good' }))
  expect(screen.getByRole('dialog', { name: 'Delete "Contracts" for good?' }).textContent).toContain(`It has ${formatBytes(size)}.`)
})

test('where filebridge cannot delete the originals, the question says so, and only a try says what to do instead', async () => {
  const team = 'c_7yq4d2xj5mce'
  for (const each of fake.connections) if (each.id === team) each.type = 'drive'
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === team)?.type).toBe('drive'))
  fake.transfers.create({ operation: 'move', sources: [{ connection: team, path: 'Minutes/Week 01.md' }], target: { connection: backup, path: 'photos' } })
  for (let n = 0; n < 10; n++) fake.transfers.step(1)
  show()
  const details = async () => {
    await user.click(await row('Week 01'))
    await user.keyboard('{Enter}')
    return screen.getByRole('dialog', { name: 'Week 01.md' })
  }
  const byHand = 'You can delete it there with another program, and then take it off the list.'
  const before = await details()
  expect(before.textContent).not.toContain(byHand)
  await user.click(within(before).getByRole('button', { name: 'Delete for good' }))
  const question = screen.getByRole('dialog', { name: 'Delete "Week 01.md" for good?' })
  expect(question.textContent).toContain('On this server, filebridge cannot delete anything for good. It looks at the originals once more')
  await user.click(within(question).getByRole('button', { name: 'Delete for good' }))
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(2))
  await work()
  await waitFor(async () => expect((await row('Week 01')).textContent).toContain('It cannot be deleted for good here'), { timeout: 3000 })
  expect((await details()).textContent).toContain(byHand)
})

test('an original of which a part is gone behaves like everything else of which a part is gone', async () => {
  moveAway([`${documents}/Contracts`], ['Contracts'])
  fake.trash.edit(() => ({ incomplete: true, problem: payload('remote_denied', 'permission denied') }))
  show()
  const contracts = await row('Contracts')
  expect(contracts.textContent).toContain('A part of it may be gone')
  await user.click(contracts)
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'Contracts' })
  expect(dialog.textContent).not.toContain('Look at it before you delete it')
  expect(within(dialog).getByRole('heading', { name: 'The last try has failed: Access was refused' })).toBeTruthy()
  await user.click(within(dialog).getAllByRole('button', { name: 'Close' })[0] ?? dialog)
  await user.click(screen.getByRole('button', { name: 'Empty the trash' }))
  expect(screen.getByRole('dialog', { name: 'Delete 1 thing for good?' }).textContent).not.toContain('This does not touch')
})

test('an original with something new in it has to be looked at, and "Empty the trash" leaves it', async () => {
  moveAway([`${documents}/Contracts`, `${documents}/empty.txt`], ['Contracts'])
  show()
  expect((await row('Contracts')).textContent).toContain('Look at it before you delete it')
  await user.click(await row('Contracts'))
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'Contracts' })
  expect(within(dialog).getByRole('heading', { name: 'Look at it before you delete it' })).toBeTruthy()
  expect(dialog.textContent).toContain('late.txt" was written at the last moment, and the target does not have that.')
  expect(dialog.textContent).toContain('This is the original of something that was moved.')
  expect(dialog.textContent).not.toContain('was verified then')
  expect(dialog.textContent).not.toContain('The last try has failed')
  await user.click(within(dialog).getAllByRole('button', { name: 'Close' })[0] ?? dialog)

  await user.click(screen.getByRole('button', { name: 'Empty the trash' }))
  const question = screen.getByRole('dialog', { name: 'Delete 1 thing for good?' })
  expect(question.textContent).toContain('This does not touch 1 other thing, because')
  await user.click(within(question).getByRole('button', { name: 'Delete for good' }))
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(2))
  await work()
  await waitFor(() => expect(names()).toEqual(['Contracts']), { timeout: 3000 })
})

test('whoever deletes things that he has chosen reads first which of them have to be looked at', async () => {
  moveAway([`${documents}/Contracts`, `${documents}/empty.txt`], ['Contracts'])
  show()
  await user.click(await row('empty'))
  await user.keyboard('{Control>}a{/Control}')
  await user.click(screen.getByRole('button', { name: 'Delete for good' }))
  const question = screen.getByRole('dialog', { name: 'Delete 2 things for good?' })
  const [named, ...others] = within(question).getAllByRole('listitem')
  expect(others).toEqual([])
  expect(named?.textContent).toMatch(/^"Contracts": ".*Contracts" went to the trash, but ".*late\.txt" was written at the last moment, and the target does not have that\./)
  expect(question.textContent).toMatch(/for good\?Look at this before you delete it:"Contracts"/)
  expect(question.textContent).toContain('Nobody can bring them back.')
  await user.click(screen.getByRole('button', { name: /^Keep (it|them)$/ }))

  // The others need no such word.
  await user.click(await row('empty'))
  await user.click(screen.getByRole('button', { name: 'Delete for good' }))
  expect(screen.getByRole('dialog', { name: 'Delete "empty.txt" for good?' }).textContent).not.toContain('Look at')
})

test('the warnings of a move come before its originals go for good', async () => {
  const id = moveAway([`${documents}/Contracts`, `${documents}/empty.txt`])
  const about = (name: string) => `"/${documents}/${name}" went to the trash with 1 thing in it that was there already. It was not copied.`
  const renamed = '"empty.txt" exists already at the target, so the copy is called "empty (2).txt".'
  act(() => fake.transfers.editTransfer(id, { warnings: [renamed, about('Contracts')] }))
  show()
  const warnings = (name: string) => within(screen.getByRole('dialog', { name })).queryAllByRole('listitem').map(({ textContent }) => textContent)
  await user.click(await row('Contracts'))
  await user.click(screen.getByRole('button', { name: 'Delete for good' }))
  expect(warnings('Delete "Contracts" for good?')).toEqual([about('Contracts')])
  await user.click(screen.getByRole('button', { name: /^Keep (it|them)$/ }))
  await user.click(await row('empty'))
  await user.click(screen.getByRole('button', { name: 'Delete for good' }))
  expect(warnings('Delete "empty.txt" for good?')).toEqual([])
  await user.click(screen.getByRole('button', { name: /^Keep (it|them)$/ }))
  await user.click(screen.getByRole('button', { name: 'Empty the trash' }))
  expect(warnings('Delete 2 things for good?')).toEqual([about('Contracts')])
})

test('what was deleted on the server itself goes off the list in the way that the line below the panes says', async () => {
  const id = moveAway([`${documents}/Contracts`])
  const [place = ''] = fake.trash.placesOf(id)
  const operation = place.slice(0, place.lastIndexOf('/'))
  const trash = find(fake.connections[0]?.tree ?? folder(), operation.slice(0, operation.lastIndexOf('/')))
  if (trash?.kind === 'folder') trash.children.delete(operation.slice(operation.lastIndexOf('/') + 1))
  show()
  await user.click(await row('Contracts'))
  await user.click(screen.getByRole('button', { name: 'Delete for good' }))
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete for good' }))
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(2))
  await work()
  await waitFor(async () => expect((await row('Contracts')).textContent).toContain('Not found at its place'), { timeout: 3000 })
  await user.pointer({ keys: '[MouseRight]', target: await row('Contracts') })
  await user.click(screen.getByRole('menuitem', { name: 'Take off the list' }))
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Take off the list' }))
  expect(await screen.findByText('The trash is empty')).toBeTruthy()
})
