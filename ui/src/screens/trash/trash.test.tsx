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
