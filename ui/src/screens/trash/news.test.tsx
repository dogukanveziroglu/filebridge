import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { TrashScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import type { EngineClient } from '../../engine/client'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Trash, TrashEntry } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { daysAgo, type FakeNode, file, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'
import { withNews } from './news'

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

const put = (path: string, node: FakeNode = file(1000)) => fake.trash.put('local', path, node, daysAgo(3))
const erases = () => fake.transfers.list().filter(({ operation }) => operation === 'erase')
const row = async (name: string) =>
  within(await screen.findByRole('grid', { name: 'Trash' })).findByRole('row', { name: new RegExp(`^${name}`) })
const press = (name: string) => user.click(screen.getByRole('button', { name }))
const answer = (name: string) => user.click(within(screen.getByRole('dialog')).getByRole('button', { name }))
const isNew = payload('changed', 'something else is in its place')
const markOf = async (id: string) => (await store.client.trash({})).entries.find((entry) => entry.id === id)?.mark

// What is inside goes with its folder, if it is really there. Through a link it is not, and would go only if it was chosen.
test('nobody deletes a folder with something new in it before he has read of that, and nothing else is chosen by that', async () => {
  const id = put('srv/photos', folder({ bin: folder({ 'a.jpg': file(5), 'b.jpg': file(6) }) }))
  const [photos] = fake.trash.withIds([id])
  const [a] = [put(`${photos?.place}/bin/a.jpg`), put(`${photos?.place}/bin/b.jpg`)]
  show()
  await user.click(await row('photos'))
  await press('Delete for good')
  const first = screen.getByRole('dialog', { name: 'Delete "photos" for good?' })
  expect(first.textContent).not.toContain('Look at')
  // Somebody else finds it while the question is open, and as many things are inside as before.
  fake.trash.setProblem(a, isNew)
  const sent = vi.spyOn(store.client, 'eraseTrash')
  await answer('Delete for good')
  await waitFor(() => expect(first.isConnected).toBe(false)) // or nobody who hears the page notices that it is another one
  const question = screen.getByRole('dialog', { name: 'Delete "photos" for good?' })
  expect(question.textContent).toMatch(/Look at this before you delete it:.*a\.jpg": Something else is in its place\./)
  expect(question.textContent).toMatch(/2 more things .+ inside of it and go too/)
  expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Keep it' }))
  expect(erases()).toEqual([])
  const mark = await markOf(a)
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(sent.mock.calls.map(([request]) => request)).toEqual([
    { ids: [id], holds: { [id]: 2 }, marks: {} },
    { ids: [id], holds: { [id]: 2 }, marks: { [a]: mark } },
  ])
})

// The list of the page does not say what is inside of a folder, so the user hears of that only when he has said yes.
test('what was new before the page was opened is no change', async () => {
  const id = put('srv/photos', folder({ 'a.jpg': file(5) }))
  const [photos] = fake.trash.withIds([id])
  fake.trash.setProblem(put(`${photos?.place}/a.jpg`), isNew)
  show()
  await user.click(await row('photos'))
  await press('Delete for good')
  const first = screen.getByRole('dialog', { name: 'Delete "photos" for good?' })
  await answer('Delete for good')
  await waitFor(() => expect(first.isConnected).toBe(false))
  const question = screen.getByRole('dialog', { name: 'Delete "photos" for good?' })
  expect(question.textContent).toContain('a.jpg": Something else is in its place.')
  expect(question.textContent).not.toContain('has changed meanwhile')
})

// Two windows are open, and another program writes twice. The second time, the reason is the same, and only the file another one.
test('what is new once more is another question, also if the reason is the same', async () => {
  const id = put('srv/a.txt')
  fake.trash.setProblem(id, isNew)
  show()
  await user.click(await row('a\\.txt'))
  await press('Delete for good')
  const first = screen.getByRole('dialog', { name: 'Delete "a.txt" for good?' })
  expect(first.textContent).not.toContain('has changed meanwhile')
  fake.trash.edit(() => ({ size: 7 })) // the other window has found it
  await answer('Delete for good')
  await waitFor(() => expect(first.isConnected).toBe(false))
  const question = screen.getByRole('dialog', { name: 'Delete "a.txt" for good?' })
  expect(question.textContent).toContain('The trash has changed meanwhile. This is what would go now.Look at this before you delete it:"a.txt": Something else is in its place.')
  expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Keep it' }))
  expect(erases()).toEqual([])
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
})

test('the question says what is new in the chosen things themselves', async () => {
  const [a, b] = [put('srv/a.txt'), put('srv/b.txt')]
  fake.trash.setProblem(a, isNew)
  fake.trash.setProblem(b, payload('remote_denied', 'somebody else owns it'))
  show()
  await user.click(await row('b\\.txt'))
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}')
  await press('Delete for good')
  const question = screen.getByRole('dialog', { name: 'Delete 2 things for good?' })
  const sent = vi.spyOn(store.client, 'eraseTrash')
  expect(question.textContent).toContain('Look at this before you delete it:"a.txt": Something else is in its place.')
  expect(question.textContent).not.toContain('owns it')
  // One more was found since.
  fake.trash.setProblem(b, payload('changed', 'it has grown'))
  const marks = [await markOf(a), await markOf(b)]
  await answer('Delete for good')
  await waitFor(() => expect(screen.getByRole('dialog').textContent).toContain('Look at these before you delete them:'))
  expect(screen.getByRole('dialog').textContent).toContain('"b.txt": It has grown.')
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  expect(sent.mock.calls.map(([request]) => request.marks)).toEqual([{ [a]: marks[0] }, { [a]: marks[0], [b]: marks[1] }])
})

test('the page can be older than the question, and does not take back what that says', async () => {
  const id = put('srv/photos', folder({ bin: folder({ 'a.jpg': file(5), 'b.jpg': file(6) }) }))
  const [photos] = fake.trash.withIds([id])
  const [a, b] = [put(`${photos?.place}/bin/a.jpg`), put(`${photos?.place}/bin/b.jpg`)]
  show()
  await user.click(await row('photos'))
  await press('Delete for good')
  // The original of a move of which a part can be gone is like everything else, and the engine wants to hear of it all the same.
  fake.trash.edit((entry) => (entry.id === b ? { moved_to: { connection: 'nas', path: 'b.jpg' }, incomplete: true } : {}))
  for (const each of [id, a, b]) fake.trash.setProblem(each, isNew)
  const read = store.client.trash.bind(store.client)
  const list = vi.spyOn(store.client, 'trash').mockImplementation((which, signal) =>
    which?.replaced === undefined ? read(which, signal) : new Promise(() => {}),
  )
  await answer('Delete for good')
  await waitFor(() => expect(screen.getByRole('dialog').textContent).toContain('Look at these before you delete them:'))
  const names = within(screen.getByRole('dialog')).getAllByRole('listitem').map(({ textContent }) => textContent)
  expect(names).toEqual(['"photos"', `"${photos?.place}/bin/b.jpg"`, `"${photos?.place}/bin/a.jpg"`].map((name) => `${name}: Something else is in its place.`))
  await answer('Delete for good')
  await waitFor(() => expect(erases()).toHaveLength(1))
  list.mockRestore()
})

test('if nobody can read what is new, the refusal says it', async () => {
  const a = put('srv/a.txt')
  show()
  await user.click(await row('a\\.txt'))
  await press('Delete for good')
  fake.trash.setProblem(a, isNew)
  const read = vi.spyOn(store.client, 'trash').mockRejectedValue(new Error('the connection is lost'))
  await answer('Delete for good')
  expect((await within(screen.getByRole('dialog')).findByRole('alert')).textContent).toContain('since you have looked at the trash')
  expect(erases()).toEqual([])
  read.mockRestore()
})

test('what is new is looked for in the whole list, and only inside of the chosen things', async () => {
  const entry = (id: string, place: string, more: Partial<TrashEntry> = {}) =>
    ({ id, connection: 'local', path: id, place, holds: 0, problem: null, mark: '', ...more }) as TrashEntry
  const [old, now] = [entry('k', 'bin/k'), entry('k', 'bin/above/bin/k', { holds: 3 })]
  const pages: Record<string, Trash> = {
    first: { entries: [entry('beside', 'bin/above/bin/k2/a', { problem: isNew, mark: 'x' }), entry('fine', 'bin/above/bin/k/b')], next: 'second', totals: null },
    second: { entries: [entry('new', 'bin/above/bin/k/a', { problem: isNew, mark: 'y' }), now], next: 'third', totals: null },
    third: { entries: [entry('denied', 'bin/above/bin/k/c', { problem: payload('remote_denied', 'no') })], next: null, totals: null },
  }
  const trash = vi.fn<EngineClient['trash']>(({ cursor } = {}) => Promise.resolve(pages[cursor ?? 'first'] as Trash))
  const found = await withNews({ trash } as unknown as EngineClient, [old])
  const placesOf = (entries: readonly TrashEntry[]) => entries.map(({ id, place }) => [id, place])
  expect([placesOf(found.entries), placesOf(found.inside)]).toEqual([[['k', now.place]], [['new', 'bin/above/bin/k/a']]])
  expect(trash.mock.calls.map(([which]) => which)).toEqual(
    [null, 'second', 'third'].map((cursor) => ({ connection: 'local', cursor })),
  )
})

test('nobody is sent to another program if filebridge can do it as soon as he has changed something', async () => {
  const never = payload('cannot_erase', 'nobody knows how this server deletes')
  fake.trash.setProblem(put('srv/a.txt'), never)
  fake.trash.setProblem(put('srv/b.txt'), { ...never, message: 'the disk is full', retryable: true })
  show()
  for (const [name, isSent] of [['a.txt', true], ['b.txt', false]] as const) {
    await user.dblClick(await row(name))
    const details = screen.getByRole('dialog', { name })
    expect(details.textContent).toContain('The last try has failed: It cannot be deleted for good here')
    expect(details.textContent?.includes('You can delete it there with another program')).toBe(isSent)
    await user.keyboard('{Escape}')
  }
})
