import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { TrashScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { daysAgo, type FakeFolder, type FakeNode, file, files, find, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'

const backup = 'c_k3v7m2q9ab4x'
const team = 'c_7yq4d2xj5mce'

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

/** A tab that gets no event stream, so that it only sees what it asks for. */
async function withoutEvents(pollEvery: number) {
  store.stop()
  ;({ fake, store } = await signedIn({ place: () => Promise.resolve(false), pollEvery }))
}

const noAnswer = () => new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })

/** Lets the fake engine work. */
const work = (seconds = 10) =>
  act(async () => {
    for (let n = 0; n < seconds; n++) fake.transfers.step(1)
  })

const put = (path: string, node: FakeNode = file(1000), connection = 'local') => fake.trash.put(connection, path, node, daysAgo(3))
const inTrash = () => fake.trash.page({}, null).entries.map(({ path }) => path.split('/').at(-1))
const erases = () => fake.transfers.list().filter(({ operation }) => operation === 'erase')

const list = () => screen.findByRole('grid', { name: 'Trash' })
const row = async (name: string) => within(await list()).findByRole('row', { name: new RegExp(`^${name}`) })
const button = (name: string) => screen.getByRole('button', { name })
const press = (name: string) => user.click(button(name))
const answer = (name: string) => user.click(within(screen.getByRole('dialog')).getByRole('button', { name }))

test('one entry goes for good, after a question that begins at the other button', async () => {
  put('srv/a.txt')
  put('srv/b.txt', file(48_200_000_000))
  show()
  await user.click(await row('b\\.txt'))
  await press('Delete for good')
  const question = screen.getByRole('dialog', { name: 'Delete "b.txt" for good?' })
  expect(question.textContent).toContain('It has 48.2 GB.')
  expect(question.textContent).toContain('Nobody can bring it back.')
  // Enter deletes nothing.
  expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Keep it' }))
  await user.keyboard('{Enter}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(erases()).toEqual([])

  // The key asks the same.
  act(() => document.querySelector<HTMLElement>('[role="grid"]')?.focus())
  await user.keyboard('{Delete}')
  await answer('Delete for good')
  await waitFor(async () => expect((await row('b\\.txt')).textContent).toContain('being deleted for good'))
  // Nobody can ask for anything else by now.
  for (const name of ['Put back', 'Delete for good']) expect(button(name)).toHaveProperty('disabled', true)
  await work()
  expect(await screen.findByText('1 entry deleted for good')).toBeTruthy()
  await waitFor(() => expect(screen.queryByRole('row', { name: /^b\.txt/ })).toBeNull())
  expect(inTrash()).toEqual(['a.txt'])
})

test('before the list is read again, nobody can ask for the same entry once more, and after a cancellation one can', async () => {
  put('srv/a.txt')
  show()
  await user.click(await row('a\\.txt'))
  // The list takes its time, so only this page knows what was asked for.
  let read = () => {}
  const slow = new Promise<void>((resolve) => (read = resolve))
  const trash = store.client.trash.bind(store.client)
  vi.spyOn(store.client, 'trash').mockImplementation(async (...which) => {
    await slow
    return trash(...which)
  })
  await user.keyboard('{Delete}')
  await answer('Delete for good')
  await waitFor(async () => expect((await row('a\\.txt')).textContent).toContain('being deleted for good'))
  await user.keyboard('{Delete}')
  expect(screen.queryByRole('dialog')).toBeNull()
  await act(async () => void fake.transfers.control(erases()[0]?.id ?? '', 'cancel'))
  read()
  await waitFor(() => expect(button('Delete for good')).toHaveProperty('disabled', false))
  expect((await row('a\\.txt')).textContent).not.toContain('being deleted')
})

test('an entry is free again if another tab has stopped its erase and taken that off the list', async () => {
  await withoutEvents(20)
  put('srv/a.txt')
  show()
  await user.click(await row('a\\.txt'))
  await user.keyboard('{Delete}')
  await answer('Delete for good')
  await waitFor(async () => expect((await row('a\\.txt')).textContent).toContain('being deleted for good'))
  const id = erases()[0]?.id ?? ''
  fake.transfers.control(id, 'cancel')
  fake.transfers.remove(id)
  await waitFor(async () => expect((await row('a\\.txt')).textContent).not.toContain('being deleted'))
  expect(button('Put back')).toHaveProperty('disabled', false)
})

test('the key does nothing without a selection', async () => {
  put('srv/a.txt')
  show()
  await row('a\\.txt')
  act(() => document.querySelector<HTMLElement>('[role="grid"]')?.focus())
  await user.keyboard('{Delete}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(button('Delete for good')).toHaveProperty('disabled', true)
})

test('the question counts all chosen entries, and names what goes with them', async () => {
  put('srv/plans/old.txt')
  fake.transfers.create({ operation: 'delete', sources: [{ connection: 'local', path: 'srv/plans' }] })
  await work()
  put('srv/a.txt')
  show()
  expect((await row('plans')).textContent).toContain('1 other entry inside')
  await user.click(await row('a\\.txt'))
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}')
  await press('Delete for good')
  const question = screen.getByRole('dialog', { name: 'Delete 2 things for good?' })
  expect(question.textContent).toContain('The files have 1.00 kB. Nobody has counted the other 1, such as folders.')
  expect(question.textContent).toContain('1 more thing of the trash, such as an old version of a file, is inside of them and goes too. Put it back first if you want to keep it.')
  await answer('Delete for good')
  await work()
  await waitFor(() => expect(inTrash()).toEqual([]))
})

test('emptying the trash takes what the choice of the connection shows, also what is not read yet', async () => {
  put('srv/a.txt')
  for (let n = 0; n < 250; n++) put(`daily/${n}.txt`, file(1000), backup)
  act(() => navigate('trash', { connection: backup }))
  show()
  expect(await screen.findByText(/^200 entries\. 250 are in the trash/)).toBeTruthy()
  await press('Empty the trash of "Backup server"')
  const question = screen.getByRole('dialog', { name: 'Delete 250 things for good?' })
  expect(question.textContent).toContain('This empties the trash of "Backup server".')
  expect(question.textContent).toContain('The files have 250 kB.')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work()
  expect(await screen.findByText('250 entries deleted for good')).toBeTruthy()
  expect(inTrash()).toEqual(['a.txt'])
  // The button says why there is nothing more to do, and keeps the focus.
  await waitFor(() => expect(button('Empty the trash of "Backup server"').getAttribute('aria-description')).toBe('Nothing that was deleted is in the trash'))
})

test('what comes into the trash while the question is open stays', async () => {
  put('srv/a.txt')
  show()
  await row('a\\.txt')
  await press('Empty the trash')
  put('media/b.txt')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work()
  await waitFor(() => expect(inTrash()).toEqual(['b.txt']))
})

test('numbers that are old lead to a new question, and nothing is deleted before', async () => {
  const first = put('srv/a.txt')
  put('media/b.txt')
  const { id } = fake.transfers.restoreTrash([first])
  show()
  await waitFor(async () => expect((await row('a\\.txt')).textContent).toContain('being put back'))
  await press('Empty the trash')
  const before = screen.getByRole('dialog', { name: 'Delete 1 thing for good?' }).textContent
  expect(before).toContain('This does not touch 1 other thing, because another transfer works with it')
  expect(before).not.toContain('meanwhile')
  await act(async () => void fake.transfers.control(id, 'cancel'))
  await answer('Delete for good')
  const question = await screen.findByRole('dialog', { name: 'Delete 2 things for good?' })
  expect(question.textContent).toContain('The trash has changed meanwhile. This is what would go now.')
  expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Keep them' }))
  expect(erases()).toEqual([])
  await answer('Delete for good')
  await work()
  await waitFor(() => expect(inTrash()).toEqual([]))
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('if the new numbers cannot be read, the refusal is said and not that this has failed', async () => {
  const first = put('srv/a.txt')
  put('media/b.txt')
  const { id } = fake.transfers.restoreTrash([first])
  show()
  await waitFor(async () => expect((await row('a\\.txt')).textContent).toContain('being put back'))
  await press('Empty the trash')
  await act(async () => void fake.transfers.control(id, 'cancel'))
  const read = vi.spyOn(store.client, 'trash').mockRejectedValue(noAnswer())
  await answer('Delete for good')
  const question = await screen.findByRole('dialog')
  await waitFor(() => expect(within(question).getByRole('alert').textContent).toMatch(/not seen|changed/i))
  expect(question.textContent).not.toContain('may have happened')
  expect(erases()).toEqual([])
  read.mockRestore()
})

test('what the question has left out does not go in the place of something else', async () => {
  const notes = put('srv/notes.txt')
  const offer = put('media/offer.txt')
  const { id } = fake.transfers.restoreTrash([notes])
  show()
  await waitFor(async () => expect((await row('notes')).textContent).toContain('being put back'))
  await press('Empty the trash')
  expect(screen.getByRole('dialog', { name: 'Delete 1 thing for good?' }).textContent).toContain('does not touch 1 other thing')
  // Another tab changes its mind. There is one thing again, but another one.
  await act(async () => {
    fake.transfers.control(id, 'cancel')
    fake.transfers.restoreTrash([offer])
  })
  await work()
  expect(inTrash()).toEqual(['notes.txt'])
  await answer('Delete for good')
  expect((await screen.findByText('The trash has changed meanwhile. This is what would go now.'))).toBeTruthy()
  expect(erases()).toEqual([])
  await answer('Keep it')
  expect(inTrash()).toEqual(['notes.txt'])
})

test('the answer is about the connection of the question, wherever the page has gone meanwhile', async () => {
  put('srv/a.txt')
  put('daily/b.txt', file(1), backup)
  act(() => navigate('trash', { connection: 'local' }))
  show()
  await row('a\\.txt')
  await press('Empty the trash of "This computer"')
  // The back button of the browser works below a dialog too.
  act(() => navigate('trash', { connection: backup }))
  await row('b\\.txt')
  expect(screen.getByRole('dialog').textContent).toContain('This empties the trash of "This computer".')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work()
  expect(inTrash()).toEqual(['b.txt'])
})

test('while something is being deleted, one can stop that', async () => {
  put('srv/cache', folder(files(5000, (n) => `${n}`, 10)))
  put('srv/a.txt')
  show()
  await row('cache')
  await press('Empty the trash')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work(3)
  const line = await screen.findByRole('group', { name: 'Deleting for good' })
  await waitFor(() => expect(line.textContent).toContain('Deleting for good: 1 of 2 entries · 2,000 files and folders gone since it last started · a.txt and cache'))
  await waitFor(() => expect(button('Empty the trash').getAttribute('aria-description')).toContain('Other transfers work with what is in the trash'))
  await press('Stop')
  expect(await screen.findByText(/^Stopped\. 1 entry is gone for good\. What the server is doing now may still be finished\. Everything else stays in the trash; of a folder/)).toBeTruthy()
  expect(fake.transfers.list()[0]).toMatchObject({ state: 'cancelled' })
  await waitFor(() => expect(screen.queryByRole('group', { name: 'Deleting for good' })).toBeNull())
  // The focus goes on from the list and not from the top of the page.
  await waitFor(async () => expect(document.activeElement).toBe(await list()))

  // A part of the folder is gone, so it can only be deleted.
  await waitFor(async () => expect((await row('cache')).textContent).toContain('A part of it may be gone'))
  await user.click(await row('cache'))
  expect(button('Put back')).toHaveProperty('disabled', true)
  expect(button('Delete for good')).toHaveProperty('disabled', false)
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'cache' })
  expect(dialog.textContent).toContain('It cannot be put back any more, only deleted for good.')
  expect(within(dialog).getByRole('button', { name: 'Put back' })).toHaveProperty('disabled', true)
  await answer('Delete for good')
  expect(screen.getByRole('dialog', { name: 'Delete "cache" for good?' })).toBeTruthy()
})

test('a stop that comes too late does not say that something was stopped', async () => {
  put('srv/a.txt')
  show()
  await user.click(await row('a\\.txt'))
  await press('Delete for good')
  await answer('Delete for good')
  await screen.findByRole('group', { name: 'Deleting for good' })
  // It ends while the request is on its way.
  const controlTransfer = store.client.controlTransfer.bind(store.client)
  vi.spyOn(store.client, 'controlTransfer').mockImplementationOnce((id, action) => {
    for (let n = 0; n < 3; n++) fake.transfers.step(1)
    return controlTransfer(id, action)
  })
  await press('Stop')
  expect(await screen.findByText('It had ended already, so nothing was stopped.')).toBeTruthy()
  expect(await screen.findByText('1 entry deleted for good')).toBeTruthy()
  expect(screen.queryByText(/^Stopped/)).toBeNull()
})

test('a screen reader hears one erase after the other', async () => {
  const [one, other] = [put('srv/a.txt'), put('media/b.txt')]
  show()
  await row('a\\.txt')
  act(() => void [one, other].map((id) => fake.transfers.eraseTrash({ ids: [id] })))
  const status = () => screen.getAllByRole('status').map((each) => [...each.querySelectorAll('p')].map((line) => line.textContent))
  await waitFor(() => expect(status()).toContainEqual(['Deleting for good: 1 entry.', 'Deleting for good: 1 entry.']))
})

test('the line says why an erase has to wait, and only those of the chosen connection are there', async () => {
  const id = put('daily/a.txt', file(1), backup)
  show()
  await row('a\\.txt')
  act(() => void fake.transfers.eraseTrash({ ids: [id] }))
  const line = await screen.findByRole('group', { name: 'Deleting for good' })
  const transfer = fake.transfers.list()[0]?.id ?? ''
  act(() => fake.transfers.editTransfer(transfer, { state: 'waiting', reason: payload('remote_unreachable', 'no route to host') }))
  await waitFor(() => expect(line.textContent).toContain('Deleting for good has to wait (The server cannot be reached): 0 of 1 entry'))
  act(() => fake.transfers.editTransfer(transfer, { state: 'paused', reason: null }))
  await waitFor(() => expect(line.textContent).toContain('Deleting for good is paused: 0 of 1 entry'))
  act(() => navigate('trash', { connection: 'local' }))
  expect(screen.queryByRole('group', { name: 'Deleting for good' })).toBeNull()
  act(() => navigate('trash', { connection: backup }))
  expect(screen.getByRole('group', { name: 'Deleting for good' })).toBeTruthy()
})

test('it says why something could not be deleted, at the entry too', async () => {
  put('flyers', folder({ 'a.pdf': file(5) }), team) // WebDAV
  show()
  await user.click(await row('flyers'))
  await press('Delete for good')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  await work()
  expect(await screen.findByText(/^Deleting for good has failed for 1 entry: Over WebDAV, filebridge deletes only files for good/)).toBeTruthy()
  await waitFor(async () => expect((await row('flyers')).textContent).toContain('It cannot be deleted for good here'))
  // Nothing has happened to it, so it can still come back.
  expect(button('Put back')).toHaveProperty('disabled', false)
  // Whoever needs the space has another way.
  await user.keyboard('{Enter}')
  expect(screen.getByRole('dialog', { name: 'flyers' }).textContent).toContain('You can delete it there with another program')
})

test('if another transfer is in the way of one, the message says that nothing was deleted, and leads there', async () => {
  const id = put('srv/a.txt')
  put('media/b.txt')
  show()
  await user.click(await row('b\\.txt'))
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}')
  await press('Delete for good')
  const other = fake.transfers.restoreTrash([id])
  await answer('Delete for good')
  expect(await screen.findByText('Nothing was deleted for good. It is still in use. "a.txt" is on its way back already.')).toBeTruthy()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(erases()).toEqual([])
  await press('Show it')
  expect(window.location.search).toBe(`?id=${other.id}`)
})

test('any other refusal is in the question, which stays open', async () => {
  put('srv/a.txt')
  show()
  await user.click(await row('a\\.txt'))
  await press('Delete for good')
  vi.spyOn(store.client, 'eraseTrash').mockRejectedValueOnce(new EngineError({ code: 'store_save_failed', message: 'the disk is full', retryable: false }))
  await answer('Delete for good')
  expect((await within(screen.getByRole('dialog')).findByRole('alert')).textContent).toContain('The disk is full.')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
})

test('what has turned out to be inside of an entry since the question does not go with it', async () => {
  const id = put('srv/photos', folder({ 'a.jpg': file(5) }))
  show()
  await user.click(await row('photos'))
  await press('Delete for good')
  expect(screen.getByRole('dialog').textContent).not.toContain('inside of it')
  const [photos] = fake.trash.withIds([id])
  put(`${photos?.place}/b.jpg`)
  await answer('Delete for good')
  await waitFor(() => expect(screen.getByRole('dialog').textContent).toMatch(/The trash has changed meanwhile\..*1 more thing .+ inside of it and goes too/))
  expect(erases()).toEqual([])
  expect((await screen.findByRole('row', { name: /^photos/, hidden: true })).textContent).toContain('1 other entry inside')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
})

test('if the answer is lost, nothing says that the thing stays, and the list says what has become of it', async () => {
  await withoutEvents(60_000)
  put('srv/a.txt')
  show()
  await user.click(await row('a\\.txt'))
  await press('Delete for good')
  const eraseTrash = store.client.eraseTrash.bind(store.client)
  vi.spyOn(store.client, 'eraseTrash').mockImplementationOnce(async (what) => {
    await eraseTrash(what)
    throw noAnswer()
  })
  await answer('Delete for good')
  const said = await screen.findByText(/^The engine cannot be reached\..*Deleting for good may have started all the same, so look at the transfers/)
  expect(said.textContent).not.toContain('Nothing')
  // A second yes would need another question, with the numbers of then.
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await waitFor(async () => expect((await row('a\\.txt')).textContent).toContain('being deleted for good'))
  expect(await screen.findByRole('group', { name: 'Deleting for good' })).toBeTruthy()
})

const missing = payload('path_not_found', 'there is no folder')

test('what another tab has taken off the list goes here too, at the latest when somebody wants something of it', async () => {
  const [one, other] = [put('srv/a.txt'), put('srv/b.txt')]
  put('srv/c.txt')
  fake.trash.edit(() => ({ problem: missing }))
  show()
  await row('a\\.txt')
  // No transfer changes, so nothing tells this tab.
  fake.trash.drop([one])
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  await waitFor(() => expect(screen.queryByRole('row', { name: /^a\.txt/ })).toBeNull())

  await user.click(await row('b\\.txt'))
  fake.trash.drop([other])
  await press('Delete for good')
  await answer('Delete for good')
  expect((await within(screen.getByRole('dialog')).findByRole('alert')).textContent).toContain('It is not in the trash any more.')
  await waitFor(() => expect(screen.queryByRole('row', { name: /^b\.txt/, hidden: true })).toBeNull())
})

test('an entry goes off the list here too if only the answer to that was lost', async () => {
  const id = put('srv/a.txt')
  fake.trash.setProblem(id, missing)
  show()
  await user.dblClick(await row('a\\.txt'))
  await answer('Take off the list')
  const forgetTrash = store.client.forgetTrash.bind(store.client)
  vi.spyOn(store.client, 'forgetTrash').mockImplementationOnce(async (which) => {
    await forgetTrash(which)
    throw noAnswer()
  })
  await answer('Take off the list')
  await screen.findByText(/^It may have happened all the same/)
  await user.keyboard('{Enter}')
  await waitFor(() => expect(screen.queryByRole('row', { name: /^a\.txt/ })).toBeNull())
})

test('if only the others cannot be taken off the list, nobody is offered to keep what is off it', async () => {
  const id = put('srv/a.txt')
  put('srv/b.txt')
  fake.trash.edit(() => ({ problem: missing }))
  show()
  await user.pointer({ keys: '[MouseRight]', target: await row('a\\.txt') })
  await user.click(screen.getByRole('menuitem', { name: 'Take off the list' }))
  await user.click(screen.getByRole('checkbox'))
  const forgetTrash = store.client.forgetTrash.bind(store.client)
  vi.spyOn(store.client, 'forgetTrash').mockImplementation(async (which) => {
    if (which.missing) throw new EngineError({ code: 'internal', message: 'the database is busy', retryable: false })
    return forgetTrash(which)
  })
  await answer('Take off the list')
  expect(
    await screen.findByText('1 entry taken off the list. The others may still be there: Something went wrong inside filebridge. The database is busy.'),
  ).toBeTruthy()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(fake.trash.page({}, null).entries.map((entry) => entry.id)).not.toContain(id)
  await waitFor(() => expect(screen.queryByRole('row', { name: /^a\.txt/ })).toBeNull())
  expect(await row('b\\.txt')).toBeTruthy()
})

test('an entry that is missing can be taken off the list, alone or with all others', async () => {
  for (const name of ['a', 'b', 'c']) put(`srv/${name}.txt`)
  put('daily/d.txt', file(1), backup)
  const fine = put('srv/e.txt')
  fake.trash.edit(({ id }) => (id === fine ? {} : { problem: missing }))
  act(() => navigate('trash', { connection: 'local' }))
  show()
  expect((await row('a\\.txt')).textContent).toContain('Not found at its place')

  // One without a problem has nothing of that.
  await user.pointer({ keys: '[MouseRight]', target: await row('e\\.txt') })
  expect(screen.queryByRole('menuitem', { name: 'Take off the list' })).toBeNull()
  await user.keyboard('{Escape}')
  await user.pointer({ keys: '[MouseRight]', target: await row('a\\.txt') })
  await user.click(screen.getByRole('menuitem', { name: 'Take off the list' }))
  const question = screen.getByRole('dialog', { name: 'Take "a.txt" off the list?' })
  expect(question.textContent).toContain('Do this only if you have deleted it yourself. If a disk is only away, connect that first.')
  expect(question.textContent).toContain('No file is touched.')
  expect(within(question).getByRole('checkbox')).toHaveProperty('checked', false)
  expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Keep it' }))
  await answer('Take off the list')
  expect(await screen.findByText('1 entry taken off the list')).toBeTruthy()
  await waitFor(() => expect(screen.queryByRole('row', { name: /^a\.txt/ })).toBeNull())

  // From the details, and this time all of them.
  await user.dblClick(await row('b\\.txt'))
  expect(screen.getByRole('dialog').textContent).toContain('The last try has failed: It does not existThere is no folder.')
  await answer('Take off the list')
  await user.click(screen.getByRole('checkbox', { name: 'Also all others that were not found at their places, deleted or replaced' }))
  await answer('Take off the list')
  expect(await screen.findByText('2 entries taken off the list')).toBeTruthy()
  // Not those of another connection.
  expect(inTrash()).toEqual(['e.txt', 'd.txt'])
  act(() => navigate('trash', {}))
  await user.dblClick(await row('d\\.txt'))
  await answer('Take off the list')
  expect(screen.getByRole('dialog', { name: 'Take "d.txt" off the list?' })).toBeTruthy()
  // There is no other one.
  expect(screen.queryByRole('checkbox')).toBeNull()
  await answer('Keep it')
})

test('the chosen entry goes off the list with all others, also if it can be somewhere else', async () => {
  const chosen = put('srv/a.txt')
  put('srv/b.txt')
  fake.trash.edit(({ id }) => ({ problem: payload('path_not_found', 'There is no folder.'), unclear: id === chosen }))
  show()
  await user.dblClick(await row('a\\.txt'))
  await answer('Take off the list')
  await user.click(screen.getByRole('checkbox'))
  await answer('Take off the list')
  expect(await screen.findByText('2 entries taken off the list')).toBeTruthy()
  expect(inTrash()).toEqual([])
})

test('what has failed for another reason is still there, and the question says where', async () => {
  const id = put('srv/a.txt')
  fake.trash.edit(() => ({ problem: payload('remote_denied', 'permission denied') }))
  show()
  await user.dblClick(await row('a\\.txt'))
  await answer('Take off the list')
  const question = screen.getByRole('dialog', { name: 'Take "a.txt" off the list?' })
  expect(question.textContent).toMatch(/What is still there takes up space.*It is in the folder "srv\/\.filebridge-trash\/[^/]+"\./)
  expect(question.textContent).not.toContain('deleted it yourself')
  expect(screen.queryByRole('checkbox')).toBeNull()
  // Somebody has tried again meanwhile.
  fake.trash.setProblem(id, null)
  await answer('Take off the list')
  expect(await within(question).findByRole('alert')).toBeTruthy()
  expect(inTrash()).toEqual(['a.txt'])
})

test('only what is whole is put back', async () => {
  put('srv/a.txt')
  put('srv/cache', folder())
  fake.trash.edit(({ kind }) => ({ incomplete: kind === 'folder' }))
  show()
  await row('cache')
  act(() => document.querySelector<HTMLElement>('[role="grid"]')?.focus())
  await user.keyboard('{Control>}a{Enter}{/Control}')
  expect(await screen.findByText('Putting back 1 entry')).toBeTruthy()
  await work()
  expect(inTrash()).toEqual(['cache'])
})

const isFolder = (node: FakeNode | null | undefined): node is FakeFolder => node?.kind === 'folder'
const contentsOf = (path: string) => {
  const node = find(fake.connections.find(({ id }) => id === 'local')?.tree ?? folder(), path)
  if (!isFolder(node)) throw new Error(`no folder ${path}`)
  return node.children
}

/** Moves something in "srv" to another connection, to the end, and returns where the original is in the trash. */
async function moveAway(name: string): Promise<string> {
  const { id } = fake.transfers.create({ operation: 'move', sources: [{ connection: 'local', path: `srv/${name}` }], target: { connection: backup, path: '' } })
  await work()
  return fake.trash.placesOf(id)[0] ?? ''
}
const eraseAll = () => fake.transfers.eraseTrash({ all: { seen: fake.trash.page({}, null).totals?.seen ?? '' } })

test('a question that is open says what the engine finds out meanwhile about an original, and begins again', async () => {
  contentsOf('srv').set('plans', folder({ a: file(5) }))
  const place = await moveAway('plans')
  show()
  await user.click(await row('plans'))
  await press('Delete for good')
  const before = screen.getByRole('dialog', { name: 'Delete "plans" for good?' }).textContent
  expect(before).not.toMatch(/Look at this|meanwhile/)
  // A script empties the trash, and the engine finds something that the copy does not have.
  contentsOf(place).set('late.txt', file(7))
  act(() => void eraseAll())
  await work()
  await waitFor(() => expect(screen.getByRole('dialog').textContent).toContain('Look at this before you delete it:'))
  const question = screen.getByRole('dialog', { name: 'Delete "plans" for good?' })
  expect(question.textContent).toContain('"plans": Something in "srv/plans" may have been written after it was copied')
  expect(question.textContent).toContain('The trash has changed meanwhile. This is what would go now.')
  expect(question.textContent).toContain('It has 12 B.')
  expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Keep it' }))
  expect(contentsOf(place).has('late.txt')).toBe(true)
  // Whoever has read that can still say yes.
  await answer('Delete for good')
  await work()
  await waitFor(() => expect(inTrash()).toEqual([]))
})

test('a yes to an original of which the page has not heard yet that it has to be looked at deletes nothing', async () => {
  contentsOf('srv').set('plans', folder({ a: file(5) }))
  const place = await moveAway('plans')
  show()
  await user.click(await row('plans'))
  await press('Delete for good')
  let read = () => {}
  const slow = new Promise<void>((resolve) => (read = resolve))
  const trash = store.client.trash.bind(store.client)
  vi.spyOn(store.client, 'trash').mockImplementation(async (...which) => {
    await slow
    return trash(...which)
  })
  contentsOf(place).set('late.txt', file(7))
  act(() => void eraseAll())
  await work()
  await answer('Delete for good')
  expect(erases()).toHaveLength(1) // that of somebody else
  expect(screen.getByRole('dialog').textContent).not.toContain('Look at this')
  read()
  await waitFor(() => expect(screen.getByRole('dialog').textContent).toContain('Look at this before you delete it:'))
  expect(contentsOf(place).has('late.txt')).toBe(true)
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(2))
})

test.each(['moved', 'deleted'])('what was taken off the list and can be nowhere else keeps the folder around it that was %s, and both questions say so', async (how) => {
  contentsOf('srv').set('docs', folder({ a: file(5), log: folder({ b: file(3) }) }))
  const place = await moveAway('docs/log')
  contentsOf(place).set('late.txt', file(7))
  act(() => void eraseAll())
  await work()
  if (how === 'moved') await moveAway('docs')
  else fake.transfers.create({ operation: 'delete', sources: [{ connection: 'local', path: 'srv/docs' }] })
  await work()
  show()
  await user.pointer({ keys: '[MouseRight]', target: await row('log') })
  await user.click(screen.getByRole('menuitem', { name: 'Take off the list' }))
  const question = screen.getByRole('dialog', { name: 'Take "log" off the list?' })
  expect(question.textContent).toContain('Something in this can be nowhere else, and goes with what is around it in the trash. Look for it before you delete that for good:"srv/docs/log" is inside of "docs"')
  await answer('Take off the list')
  await waitFor(() => expect(screen.queryByRole('row', { name: /^log/ })).toBeNull())
  // An erase of everything leaves it.
  await waitFor(async () => expect((await row('docs')).textContent).toContain('Look at it before you delete it'))
  await waitFor(() => expect(button('Empty the trash').getAttribute('aria-description')).toContain('you have to look at it first'))
  await user.click(await row('docs'))
  await press('Delete for good')
  expect(screen.getByRole('dialog', { name: 'Delete "docs" for good?' }).textContent).toContain(
    'Look at this before you delete it:"docs": "srv/docs/log" is inside of it, and may have something that is nowhere else.',
  )
})

test('something that is around nothing, or that somebody has only deleted, is taken off the list as before', async () => {
  contentsOf('srv').set('plans', folder({ a: file(5) }))
  const place = await moveAway('plans')
  contentsOf(place).set('late.txt', file(7))
  act(() => void eraseAll())
  await work()
  show()
  await user.dblClick(await row('plans'))
  await answer('Take off the list')
  expect(screen.getByRole('dialog', { name: 'Take "plans" off the list?' }).textContent).not.toContain('can be nowhere else')
})

test('an original that nobody could look at says so in its details too, without a problem', async () => {
  contentsOf('srv').set('plans', folder({ a: file(5) }))
  await moveAway('plans')
  fake.trash.edit(() => ({ seal: '' }))
  const page = store.client.trash.bind(store.client)
  // An engine that has nothing to say about it.
  vi.spyOn(store.client, 'trash').mockImplementation(async (...which) => {
    const { entries, ...rest } = await page(...which)
    return { ...rest, entries: entries.map((entry) => ({ ...entry, problem: null })) }
  })
  show()
  await user.dblClick(await row('plans'))
  expect(screen.getByRole('dialog', { name: 'plans' }).textContent).toContain(
    'Look at it before you delete it: Nobody knows whether all of it has got here, so look at its old place too.',
  )
})

test('the question before something goes off the list follows what the engine finds out', async () => {
  const id = put('srv/a.txt')
  fake.trash.setProblem(id, missing)
  show()
  await user.dblClick(await row('a\\.txt'))
  await answer('Take off the list')
  expect(screen.getByRole('dialog').textContent).toContain('Do this only if you have deleted it yourself.')
  // Its disk is back, and another program has tried again.
  fake.trash.setProblem(id, payload('remote_denied', 'permission denied'))
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  await waitFor(() => expect(screen.getByRole('dialog').textContent).toContain('What is still there takes up space'))
  expect(screen.getByRole('dialog').textContent).not.toContain('deleted it yourself')
})

test('the question before something goes off the list says what has got around it since', async () => {
  contentsOf('srv').set('docs', folder({ a: file(5), log: folder({ b: file(3) }) }))
  const place = await moveAway('docs/log')
  contentsOf(place).set('late.txt', file(7))
  act(() => void eraseAll())
  await work()
  show()
  await user.dblClick(await row('log'))
  await answer('Take off the list')
  expect(screen.getByRole('dialog', { name: 'Take "log" off the list?' }).textContent).not.toContain('is inside of')
  act(() => void fake.transfers.create({ operation: 'delete', sources: [{ connection: 'local', path: 'srv/docs' }] }))
  await work()
  await waitFor(() => expect(screen.getByRole('dialog', { name: 'Take "log" off the list?' }).textContent).toContain('"srv/docs/log" is inside of "docs"'))
})
