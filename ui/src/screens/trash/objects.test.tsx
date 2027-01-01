import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { TrashScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { type FakeNode, file, find, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'

const media = 'c_w5t2hn6p3rzd' // copies what is deleted
const website = 'c_h8d3k6v9n2qs' // keeps versions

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

const tree = (connection: string) => {
  const found = fake.connections.find(({ id }) => id === connection)
  if (!found) throw new Error('no such connection')
  return found.tree
}
const node = (connection: string, path: string): FakeNode | null => find(tree(connection), path)

/** Shows the trash after somebody has deleted these. */
function show(...things: [connection: string, name: string, node: FakeNode][]) {
  for (const [connection, name, what] of things) {
    tree(connection).children.set(name, what)
    fake.transfers.create({ operation: 'delete', sources: [{ connection, path: name }] })
    for (let n = 0; n < 5; n++) fake.transfers.step(1)
  }
  render(
    <EngineProvider store={store}>
      <TrashScreen />
      <Toasts />
    </EngineProvider>,
  )
}
const work = () =>
  act(async () => {
    for (let n = 0; n < 20; n++) fake.transfers.step(1)
  })
const row = async (name: string) => within(await screen.findByRole('grid', { name: 'Trash' })).findByRole('row', { name: new RegExp(`^${name}`) })
const button = (name: string) => screen.getByRole('button', { name })

test('what a bucket keeps says so in the place of a folder, and comes back', async () => {
  show([media, 'copied', folder({ 'a.jpg': file(5), 'b.jpg': file(6) })], [website, 'hidden', folder({ 'a.jpg': { ...file(1000), earlier: 3 } })])
  expect((await row('hidden')).textContent).toMatch(/kept by the bucket until \d+ \w+ \d{4}/)
  expect((await row('copied')).textContent).not.toContain('kept by')
  expect((await row('copied')).textContent).toContain('11 B')

  await user.click(await row('hidden'))
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'hidden' })
  expect(dialog.textContent).toMatch(/Is nowkept by the bucket until \d+ \w+ \d{4}Deleted/)
  expect(dialog.textContent).not.toContain('Is now in')
  expect(dialog.textContent).toContain('Earlier versions3, 3.00 kB')
  expect(dialog.textContent).toContain('After that, the rules of the bucket can delete it for good.')
  expect(dialog.textContent).toContain('The bucket has kept earlier versions of it too. They go with it if you delete it for good.')
  await user.click(within(dialog).getByRole('button', { name: 'Put back' }))
  await work()
  await waitFor(() => expect(node(website, 'hidden/a.jpg')).toMatchObject({ size: 1000, earlier: 3 }))

  await user.click(await row('copied'))
  await user.keyboard('{Enter}')
  expect(screen.getByRole('dialog', { name: 'copied' }).textContent).toMatch(/Is now inMedia archive: \.filebridge-trash\/[\w-]+Deleted.*Files2Size11 B/)
})

test('the question names the earlier versions that go with it', async () => {
  show([website, 'a.jpg', { ...file(1000), earlier: 3 }], [website, 'b.jpg', { ...file(1000), earlier: 2 }])
  await user.click(await row('a'))
  await user.keyboard('{Delete}')
  const one = await screen.findByRole('dialog', { name: 'Delete "a.jpg" for good?' })
  expect(one.textContent).toContain('It has 1.00 kB.With it go 3 earlier versions, 3.00 kB.')
  await user.keyboard('{Escape}')

  // Of a whole trash, the engine has added them up.
  await user.click(button('Empty the trash'))
  const all = await screen.findByRole('dialog', { name: /^Delete 2 things for good\?/ })
  await waitFor(() => expect(all.textContent).toContain('With them go 5 earlier versions, 5.00 kB.'))
})

test('the question says that older versions of a copy can stay', async () => {
  show([media, 'a.jpg', file(5)], [website, 'b.jpg', file(5)])
  const stays = 'older ones can stay in it under the old names.'
  await user.click(await row('b'))
  await user.keyboard('{Delete}')
  expect((await screen.findByRole('dialog', { name: 'Delete "b.jpg" for good?' })).textContent).not.toContain(stays)
  await user.keyboard('{Escape}')
  await user.click(await row('a'))
  await user.keyboard('{Delete}')
  expect((await screen.findByRole('dialog', { name: 'Delete "a.jpg" for good?' })).textContent).toContain(stays)
  await user.keyboard('{Escape}')
  await user.click(button('Empty the trash'))
  expect((await screen.findByRole('dialog', { name: /^Delete 2 things for good\?/ })).textContent).toContain(stays)
})

test('what is locked stays, and nobody is sent to another program for it', async () => {
  show([website, 'contract.pdf', { ...file(5), locked: '3 March 2031' }])
  const [entry] = fake.trash.page({}, null).entries
  fake.transfers.eraseTrash({ ids: [entry?.id ?? ''] })
  await work()
  await waitFor(async () => expect((await row('contract')).textContent).toContain('It cannot be deleted for good here'))
  await user.click(await row('contract'))
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'contract.pdf' })
  expect(dialog.textContent).toContain('"contract.pdf" is locked by the bucket until 3 March 2031, so it stays.')
  expect(dialog.textContent).not.toContain('with another program')
  await user.click(within(dialog).getByRole('button', { name: 'Take off the list' }))
  const question = await screen.findByRole('dialog', { name: 'Take "contract.pdf" off the list?' })
  expect(question.textContent).toContain('The bucket keeps it, and only the console of the service can bring it back or delete it then.')
  expect(question.textContent).not.toContain('It is in the folder')
})

test('after a try to delete it for good, what is left of a hidden folder still comes back', async () => {
  show([website, 'box', folder({ 'kept.txt': file(5) })], [media, 'copied', folder({ 'a.txt': file(5) })])
  fake.trash.edit(() => ({ incomplete: true, size: null }))
  await waitFor(async () => expect((await row('box')).textContent).toContain('A part of it may be gone'))
  await user.click(await row('copied'))
  await user.keyboard('{Enter}')
  const copied = screen.getByRole('dialog', { name: 'copied' })
  expect(copied.textContent).toContain('It cannot be put back any more, only deleted for good.')
  expect(within(copied).getByRole('button', { name: 'Put back' })).toHaveProperty('disabled', true)
  await user.keyboard('{Escape}')
  await user.click(await row('box'))
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'box' })
  expect(dialog.textContent).toContain('What is left can still be put back.')
  await user.click(within(dialog).getByRole('button', { name: 'Put back' }))
  await work()
  await waitFor(() => expect(node(website, 'box/kept.txt')?.kind).toBe('file'))
})

test('what the bucket has deleted by itself can go off the list', async () => {
  show([website, 'a.jpg', file(5)])
  fake.trash.edit(() => ({ problem: payload('path_not_found', '"a.jpg" is not in the bucket any more: its rules or another program have deleted it for good') }))
  await waitFor(async () => expect((await row('a')).textContent).toContain('Not found at its place'))
  await user.click(await row('a'))
  await user.keyboard('{Enter}')
  await user.click(button('Take off the list'))
  const question = await screen.findByRole('dialog', { name: 'Take "a.jpg" off the list?' })
  expect(question.textContent).toContain('The bucket does not have it in the trash any more: its rules or another program have deleted it, or somebody has brought it back.')
  expect(question.textContent).not.toContain('If a disk is only away')
})

test('of what is not in the bucket any more, nobody says that it is kept, or where it is', async () => {
  show([website, 'a.jpg', file(5)], [media, 'b.jpg', file(5)])
  fake.trash.edit(() => ({ until: null, problem: payload('path_not_found', 'it is not in the bucket any more') }))
  const facts = async (name: string) => {
    await waitFor(async () => expect((await row(name)).textContent).toContain('Not found at its place'))
    await user.click(await row(name))
    await user.keyboard('{Enter}')
    const text = (await screen.findByRole('dialog', { name: `${name}.jpg` })).textContent
    await user.keyboard('{Escape}')
    return text
  }
  const hidden = await facts('a')
  expect(hidden).toContain('Is nownot found')
  expect(hidden).not.toMatch(/kept by the bucket|It stays there/)
  const copied = await facts('b')
  expect(copied).toMatch(/Should be inMedia archive: \.filebridge-trash\//)
  expect(copied).not.toContain('Is now in')
})

test('the list follows a cancelled deletion until its copies are gone', async () => {
  const many = folder(Object.fromEntries(Array.from({ length: 5_000 }, (_, n) => [`${n}.jpg`, file(1)])))
  tree(media).children.set('large', many)
  const { id } = fake.transfers.create({ operation: 'delete', sources: [{ connection: media, path: 'large' }] })
  for (let n = 0; n < 60 && fake.transfers.get(id).objects?.phase !== 'removing'; n++) fake.transfers.step(1)
  fake.transfers.control(id, 'cancel')
  show()
  await screen.findByText(/^Nothing that was deleted is in the trash/)
  await work()
  expect((await row('large')).textContent).toContain('5.00 kB')
})

test('nothing of a deletion can be put back as long as the rest is on its way, and the button says why', async () => {
  const many = folder(Object.fromEntries(Array.from({ length: 25_000 }, (_, n) => [`${n}.jpg`, file(1)])))
  tree(website).children.set('large', many).set('small', file(5))
  // Another one that is done stays as it is.
  tree(media).children.set('other', file(5))
  fake.transfers.create({ operation: 'delete', sources: [{ connection: media, path: 'other' }] })
  for (let n = 0; n < 5; n++) fake.transfers.step(1)
  const { id } = fake.transfers.create({ operation: 'delete', sources: ['large', 'small'].map((path) => ({ connection: website, path })) })
  const isAtIt = () => fake.transfers.get(id).files.done === 1 && fake.transfers.get(id).warnings.length === 1
  for (let n = 0; n < 60 && !isAtIt(); n++) fake.transfers.step(1)
  expect(isAtIt()).toBe(true)
  show()
  await waitFor(() => expect(store.getState().transfers.data?.find((each) => each.id === id)?.warnings).toHaveLength(1))
  const back = () => button('Put back')
  await user.click(await row('small'))
  await waitFor(() => expect(back().getAttribute('aria-disabled')).toBe('true'))
  expect(back().getAttribute('aria-description')).toBe('The rest of this deletion is still on its way to the trash. You can put it back when that has ended. If it is paused, resume it first')
  await user.click(back())
  ;(await screen.findByRole('grid', { name: 'Trash' })).focus()
  await user.keyboard('{Control>}{Enter}{/Control}')
  await user.click(await row('small'))
  await user.keyboard('{Enter}')
  const dialog = screen.getByRole('dialog', { name: 'small' })
  expect(within(dialog).getByRole('button', { name: 'Put back' })).toHaveProperty('disabled', true)
  expect(dialog.textContent).toContain('You can put it back when that has ended.')
  await user.click(within(dialog).getAllByRole('button', { name: 'Close' }).at(-1) ?? dialog)
  expect(fake.transfers.list().some(({ operation }) => operation === 'restore')).toBe(false)
  await user.click(await row('other'))
  expect(back().getAttribute('aria-disabled')).toBeNull()

  await work()
  await user.click(await row('small'))
  await waitFor(() => expect(back().getAttribute('aria-disabled')).toBeNull())
  await user.click(back())
  await work()
  await waitFor(() => expect(node(website, 'small')?.kind).toBe('file'))
})

test('the question says it too if the copy is further down in the list than anybody has read', async () => {
  const stays = 'older ones can stay in it under the old names.'
  tree(media).children.set('old.txt', file(5))
  fake.transfers.create({ operation: 'delete', sources: [{ connection: media, path: 'old.txt' }] })
  for (let n = 0; n < 5; n++) fake.transfers.step(1)
  for (const isOld of [false, true]) {
    for (let n = 0; n < 205; n++) fake.trash.put('local', `${n}.txt`, file(5), new Date().toISOString(), isOld)
  }
  expect(fake.trash.page({ replaced: false }, null).entries.some(({ way }) => way === 'copy')).toBe(false)
  show()
  const question = async (name: string) => {
    await user.click(await screen.findByRole('button', { name }))
    const text = (await screen.findByRole('dialog', { name: /for good\?$/ })).textContent
    await user.keyboard('{Escape}')
    return text
  }
  await row('204')
  await user.click(button('Empty the trash'))
  const open = await screen.findByRole('dialog', { name: /for good\?$/ })
  expect(open.textContent).toContain(stays)
  // The back button of the browser changes the list behind the question.
  act(() => navigate('trash', { connection: website }))
  await screen.findByText(/^Nothing from "Website bucket" is in the trash|^Nothing that was deleted from "Website bucket"/)
  expect(open.textContent).toContain(stays)
  await user.click(within(open).getByRole('button', { name: 'Keep them' }))
  // Nothing of these can be in a bucket.
  act(() => navigate('trash', { connection: 'local' }))
  await row('204')
  expect(await question('Empty the trash of "This computer"')).not.toContain(stays)
  act(() => navigate('trash', { connection: 'local', show: 'replaced' }))
  await row('204')
  expect(await question('Delete all old versions of "This computer"')).not.toContain(stays)
  // A run of a job can have replaced something in one.
  act(() => navigate('trash', { show: 'replaced' }))
  await row('204')
  expect(await question('Delete all old versions')).toContain(stays)
})
