import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { TransfersScreen } from '.'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import type { Transfer } from '../../engine/types'
import { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { daysAgo, file, files, find, folder } from '../../fake/tree'
import { memorySession, signedIn } from '../../test/engine'
import { Actions } from './Actions'
import { aTransfer, counts } from './samples'
import { TransferDetail } from './TransferDetail'

const downloads = 'home/user/Downloads'
const local = (path: string) => ({ connection: 'local', path })
const usb = local('media/usb')
const newServer = { connection: 'c_a6n3g5z2wq7t', path: '' }
const nas = { connection: 'c_z3m5x7c2h6fq', path: '' }
const small = local(`${downloads}/sources.tar.zst`)
const contracts = local('home/user/Documents/Contracts')
const photos = local('home/user/Pictures/2024 Lisbon')

let fake: FakeEngine
let store: EngineStore
const user = userEvent.setup()

beforeEach(async () => {
  navigate('transfers', {})
  ;({ fake, store } = await signedIn())
})
afterEach(() => store.stop())

function show() {
  render(
    <EngineProvider store={store}>
      <TransfersScreen />
      <Toasts />
    </EngineProvider>,
  )
}

/** Waits until the page has heard from its event stream what the fake engine has done. */
const heard = () => vi.waitFor(() => expect(store.getState().transfers.data).toEqual(fake.transfers.list()), { timeout: 5000 })

/** Lets the fake engine work. */
async function step(times = 1) {
  await act(async () => {
    for (let n = 0; n < times; n++) fake.transfers.step(1)
    await heard()
  })
}

const rows = () => screen.queryAllByRole('listitem').filter((item) => item.querySelector('[data-transfer]'))
const titles = () => rows().map((row) => within(row).getByRole('link').querySelector('bdi')?.textContent)
const rowOf = (name: string) => {
  const row = screen.getByRole('link', { name }).closest('li')
  if (!row) throw new Error(`${name} is not in the list`)
  return within(row)
}
const detail = () => screen.getByRole('region', { name: 'State' }).textContent

test('without transfers it says how to start one', async () => {
  show()
  expect(screen.getByRole('heading', { name: 'No transfers' })).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Open Files' }))
  expect(window.location.pathname).toBe('/files')
})

test('transfers that could not be read are not reported as none', async () => {
  store.stop()
  store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => (url === '/v1/transfers' ? Promise.resolve(new Response('{}', { status: 500 })) : fake.fetch(url, init)),
  })
  show()
  await act(() => store.signIn(fake.ticket()))
  expect(await screen.findByText('The transfers could not be read')).toBeTruthy()
  expect(screen.queryByText('No transfers')).toBeNull()
})

test('the newest is first, and a row stays where it is whatever happens to its transfer', async () => {
  fake.transfers.create({ sources: [small], target: usb })
  fake.transfers.create({ sources: [contracts], target: nas })
  fake.transfers.create({ sources: [photos], target: usb })
  await step()
  show()
  const order = ['2024 Lisbon', 'Contracts', 'sources.tar.zst']
  expect(titles()).toEqual(order)
  expect(rowOf('sources.tar.zst').getByRole('link').textContent).toContain('From This computer: home/user/Downloadsto This computer: media/usb')
  expect(rowOf('sources.tar.zst').getByText(/67%/)).toBeTruthy()
  expect(rowOf('Contracts').getByText('Waiting')).toBeTruthy()
  expect(rowOf('Contracts').getByText(/The server cannot be reached/)).toBeTruthy()

  await step(5)
  expect(rowOf('sources.tar.zst').getByText('Copied')).toBeTruthy()
  expect(rowOf('sources.tar.zst').queryByRole('progressbar')).toBeNull()
  expect(titles()).toEqual(order)
})

test('files that failed and warnings never look like success', async () => {
  const failed = fake.transfers.create({ sources: [contracts], target: usb })
  const warned = fake.transfers.create({ sources: [small], target: usb })
  await step(5)
  show()
  act(() => {
    fake.transfers.edit(failed.id, (_, n) => (n === 0 ? { state: 'failed', error: payload('remote_denied', 'no') } : null))
    fake.transfers.editTransfer(warned.id, { warnings: ['An unfinished copy of "x" could not be deleted'] })
  })
  expect(await rowOf('Contracts').findByText('Not complete')).toBeTruthy()
  expect(rowOf('Contracts').getByText('1 failed')).toBeTruthy()
  expect(rowOf('sources.tar.zst').getByText('Copied, with warnings')).toBeTruthy()
  expect(screen.queryByText('Copied')).toBeNull()

  await user.click(screen.getByRole('link', { name: 'sources.tar.zst' }))
  expect(detail()).toContain('An unfinished copy of "x" could not be deleted')
})

test('a limit for one transfer, while it runs, and the limits for all of them', async () => {
  const { id } = fake.transfers.create({ sources: [photos], target: usb })
  await step()
  show()
  // Nobody has set one, so the page says nothing about it.
  expect(screen.queryByRole('region', { name: 'Speed' })).toBeNull()
  await user.click(screen.getByRole('link', { name: '2024 Lisbon' }))
  await user.click(screen.getByRole('button', { name: 'Limit the speed…' }))
  const dialog = within(screen.getByRole('dialog', { name: 'Limit this transfer' }))
  await user.selectOptions(dialog.getByRole('combobox', { name: 'Speed' }), '500 kB/s')
  await user.click(dialog.getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(detail()).toContain('limit 500 kB/s'))
  expect(fake.transfers.get(id).speed_limit).toBe(500_000)
  expect(screen.queryByRole('dialog')).toBeNull()

  await user.click(screen.getByRole('link', { name: 'All transfers' }))
  expect(rowOf('2024 Lisbon').getByText(/limit 500 kB\/s/)).toBeTruthy()
  await act(() => store.setSpeed({ up: 2_000_000, down: 0, times: [] }))
  const note = within(screen.getByRole('region', { name: 'Speed' }))
  expect(note.getByRole('status').textContent).toBe('Speed: at most 2 MB/s up, no limit down.')
  await user.click(note.getByRole('button', { name: 'No limit for an hour' }))
  await waitFor(() => expect(fake.speed.off).toBe(true))
})

test('pause, resume and cancel, which asks first', async () => {
  fake.transfers.create({ sources: [photos], target: usb })
  await step()
  show()
  const row = rowOf('2024 Lisbon')
  expect(row.getByRole('button', { name: 'Pause' }).dataset['tip']).toContain('go on where they were')
  await user.click(row.getByRole('button', { name: 'Pause' }))
  expect(await row.findByText('Paused')).toBeTruthy()
  // The same button, so that the keyboard can go on from there.
  expect(document.activeElement).toBe(row.getByRole('button', { name: 'Resume' }))
  await user.keyboard('{Enter}')
  expect(await row.findByText('Copying')).toBeTruthy()

  await user.click(row.getByRole('button', { name: 'Cancel' }))
  const dialog = within(screen.getByRole('dialog', { name: 'Cancel this transfer?' }))
  await user.click(dialog.getByRole('button', { name: 'Keep the transfer' }))
  expect(fake.transfers.list()[0]?.state).toBe('active')
  await user.click(row.getByRole('button', { name: 'Cancel' }))
  await user.click(screen.getByRole('button', { name: 'Cancel the transfer' }))
  expect(await row.findByText('Cancelled')).toBeTruthy()
})

test('the question about cancelling goes away when there is nothing left to cancel', async () => {
  const { id } = fake.transfers.create({ sources: [small], target: usb })
  await step()
  show()
  await user.click(screen.getByRole('button', { name: 'Cancel' }))
  expect(screen.getByRole('dialog').textContent).toContain('Nothing else will be copied.')
  await step(5)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.getByText('Copied')).toBeTruthy()

  // Nor does it come back when the transfer runs again.
  fake.transfers.edit(id, () => ({ state: 'failed', error: payload('remote_denied', 'no') }))
  await user.click(await screen.findByRole('button', { name: 'Retry the one that failed' }))
  expect(await screen.findByText('Copying')).toBeTruthy()
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a transfer that went well is removed at once, one with failed files only after a question', async () => {
  const failed = fake.transfers.create({ sources: [contracts], target: usb })
  fake.transfers.create({ sources: [small], target: usb })
  await step(5)
  fake.transfers.edit(failed.id, (_, n) => (n < 3 ? { state: 'failed', error: payload('remote_denied', 'no') } : null))
  show()
  await user.click(rowOf('sources.tar.zst').getByRole('button', { name: 'Remove from the list' }))
  await waitFor(() => expect(titles()).toEqual(['Contracts']))
  await user.click(rowOf('Contracts').getByRole('button', { name: 'Remove from the list' }))
  const dialog = within(screen.getByRole('dialog', { name: 'Remove this transfer from the list?' }))
  expect(dialog.getByText(/3 of 38 files failed/)).toBeTruthy()
  expect(dialog.getByText('No file is deleted.')).toBeTruthy()
  await user.click(dialog.getByRole('button', { name: 'Remove from the list' }))
  await screen.findByRole('heading', { name: 'No transfers' })
})

test('failed files go back into the queue', async () => {
  const { id } = fake.transfers.create({ sources: [contracts], target: usb })
  await step(5)
  fake.transfers.edit(id, (_, n) => (n < 3 ? { state: 'failed', error: payload('remote_denied', 'no') } : null))
  show()
  await user.click(await screen.findByRole('button', { name: 'Retry the 3 that failed' }))
  expect(await screen.findByText('Copying')).toBeTruthy()
  await step(5)
  expect(screen.getByText('Copied')).toBeTruthy()
})

test('another try leaves a copy alone that the server has damaged, and says why', async () => {
  const { id } = fake.transfers.create({ sources: [small], target: usb, on_conflict: 'skip' })
  await step(5)
  fake.transfers.edit(id, () => ({ state: 'failed', error: payload('changed', 'it is not the copy that was verified') }))
  show()
  await user.click(await screen.findByRole('button', { name: 'Retry the one that failed' }))
  expect(await screen.findByText(/Look at the file at the target, and delete it/i)).toBeTruthy()
  expect(fake.transfers.get(id)).toMatchObject({ state: 'finished', files: { failed: 1 } })
  await user.click(screen.getByRole('button', { name: 'Close this message' }))
})

test('an action that fails is reported, and the transfer shows what is true', async () => {
  const { id } = fake.transfers.create({ sources: [photos], target: usb })
  await step()
  show()
  vi.spyOn(fake.transfers, 'control').mockImplementation(() => fake.transfers.get('nothing'))
  await user.click(screen.getByRole('button', { name: 'Pause' }))
  expect(await screen.findByText(/It no longer exists in filebridge/)).toBeTruthy()
  expect(fake.transfers.get(id).state).toBe('active')
  expect(screen.getByText('Copying')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Close this message' }))
})

test('a server key that needs an approval can be approved right there', async () => {
  fake.transfers.create({ sources: [small], target: newServer })
  await step()
  show()
  expect(screen.getByText('Needs you')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Review the server key' }))
  await user.click(await screen.findByRole('button', { name: 'Do not connect' }))
  expect(screen.getByText('Needs you')).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Review the server key' }))
  await user.click(await screen.findByRole('button', { name: 'Trust this key' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await step(5)
  expect(screen.getByText('Copied')).toBeTruthy()
})

test('a paused transfer says what becomes of half-copied files', async () => {
  fake.transfers.create({ sources: [small], target: usb })
  await step()
  show()
  await user.click(screen.getByRole('link', { name: 'sources.tar.zst' }))
  expect(detail()).not.toContain('half copied')
  const pause = screen.getByRole('button', { name: 'Pause' })
  expect(pause.getAttribute('aria-description')).toBe('Files that are only half copied go on where they were, or begin anew if the server cannot do that.')
  await user.click(pause)
  await waitFor(() => expect(detail()).toContain('Files that are only half copied go on where they were, or begin anew if the server cannot do that.'))
})

test('all that ended well is removed at once, and what somebody has to look at stays', async () => {
  const failed = fake.transfers.create({ sources: [contracts], target: usb })
  await step(5)
  act(() => fake.transfers.edit(failed.id, (_, n) => (n === 0 ? { state: 'failed', error: payload('remote_denied', 'no') } : null)))
  show()
  expect(await rowOf('Contracts').findByText('Not complete')).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Remove finished ones' })).toBeNull()
  fake.transfers.create({ sources: [small], target: usb })
  await step(5)
  fake.transfers.create({ sources: [photos], target: usb })
  await step(1)
  await waitFor(() => expect(titles()).toEqual(['2024 Lisbon', 'sources.tar.zst', 'Contracts']))
  await user.click(screen.getByRole('button', { name: 'Remove finished ones' }))
  await waitFor(() => expect(titles()).toEqual(['2024 Lisbon', 'Contracts']))
  expect(screen.queryByRole('button', { name: 'Remove finished ones' })).toBeNull()
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Transfers' })))
})

test('what somebody has chosen is a note in the details, and keeps nothing in the list', async () => {
  fake.transfers.create({ sources: [small], target: local(downloads), on_conflict: 'keep_both' })
  const { id } = fake.transfers.create({ sources: [small], target: local(downloads), on_conflict: 'keep_both' })
  await step(5)
  show()
  await waitFor(() => expect(titles()).toHaveLength(2))
  expect(screen.getAllByText('Copied')).toHaveLength(2)
  expect(screen.queryByText(/warning/)).toBeNull()
  act(() => navigate('transfers', { id }))
  const note = await screen.findByText(/^"sources\.tar\.zst" exists already at the target, so the copy is called "sources\.tar \(\d\)\.zst"\.$/)
  expect(note.closest('div')?.className).toContain('notes')
  act(() => navigate('transfers', {}))
  await user.click(screen.getByRole('button', { name: 'Remove finished ones' }))
  expect(await screen.findByRole('heading', { name: 'No transfers' })).toBeTruthy()
  expect(screen.queryByRole('alert')).toBeNull()
})

test('a refused sign-in waits for the user, who can try again', async () => {
  const connection = fake.connections.find(({ id }) => id === nas.connection)
  if (!connection) throw new Error('the fake engine has no NAS')
  connection.fails = ['remote_auth_failed', 'the password is wrong']
  fake.transfers.create({ sources: [small], target: nas })
  await step()
  show()
  const resume = vi.spyOn(store.client, 'controlTransfer')
  await user.click(screen.getByRole('link', { name: 'sources.tar.zst' }))
  expect(detail()).toContain('The password is wrong.')
  expect(detail()).toContain('enter the new one under Connections')
  expect(screen.getByRole('link', { name: 'Open Connections' }).getAttribute('href')).toBe(`/connections?at=${nas.connection}`)
  await user.click(screen.getByRole('button', { name: 'Try again' }))
  expect(resume.mock.calls.map(([id, action]) => [id, action])).toEqual([[expect.any(String), 'resume']])
})

test('a transfer whose client id was refused leads to the fields for another one', async () => {
  fake.transfers.create({ sources: [small], target: { connection: 'c_g7h2p5w9q3xk', path: '' } })
  await step()
  show()
  await user.click(screen.getByRole('link', { name: 'sources.tar.zst' }))
  const link = await screen.findByRole('link', { name: 'Sign in to “Old photos” with another client id' })
  expect(link.getAttribute('href')).toBe('/connections?sign_in=c_g7h2p5w9q3xk&client=new')
  expect(detail()).toContain('Sign in again with another client id, or with a new secret. Then the transfer goes on by itself.')
})

test('between two services, nobody is told that both have refused their client id', async () => {
  fake.transfers.create({ sources: [{ connection: 'c_d4s8n2k6v9xr', path: 'Holidays.xlsx' }], target: { connection: 'c_g7h2p5w9q3xk', path: '' } })
  const work = fake.connections.find(({ id }) => id === 'c_d4s8n2k6v9xr')
  if (!work) throw new Error('the fake engine has no OneDrive')
  delete work.fails
  await step()
  show()
  await user.click(screen.getByRole('link', { name: 'Holidays.xlsx' }))
  expect(await screen.findByRole('link', { name: 'Sign in again to “Old photos”' })).toBeDefined()
  expect(screen.getByRole('link', { name: 'Sign in again to “Work files”' })).toBeDefined()
})

test('between two services, only one of which has a client id, there is no doubt which one was refused', async () => {
  const work = fake.connections.find(({ id }) => id === 'c_d4s8n2k6v9xr')
  if (!work) throw new Error('the fake engine has no OneDrive')
  delete work.fails
  Object.assign(work, { type: 'iclouddrive', label: 'Apple', options: { trust_token: { set: true } } })
  await act(async () => store.refresh())
  await waitFor(() => expect(store.getState().connections.data?.some(({ label }) => label === 'Apple')).toBe(true))
  fake.transfers.create({ sources: [{ connection: 'c_d4s8n2k6v9xr', path: 'Holidays.xlsx' }], target: { connection: 'c_g7h2p5w9q3xk', path: '' } })
  await step()
  show()
  await user.click(screen.getByRole('link', { name: 'Holidays.xlsx' }))
  expect(await screen.findByRole('link', { name: 'Sign in again to “Apple”' })).toBeDefined()
  expect(screen.getByRole('link', { name: 'Sign in to “Old photos” with another client id' })).toBeDefined()
})

test('a transfer that waits for a sign-in leads to it, and goes on by itself afterwards', async () => {
  const { id } = fake.transfers.create({ sources: [small], target: { connection: 'c_d4s8n2k6v9xr', path: '' } })
  await step()
  show()
  await user.click(screen.getByRole('link', { name: 'sources.tar.zst' }))
  const link = await screen.findByRole('link', { name: 'Sign in again to “Work files”' })
  expect(link.getAttribute('href')).toBe('/connections?sign_in=c_d4s8n2k6v9xr')
  // It has no password that could be entered there.
  expect(screen.queryByRole('link', { name: 'Open Connections' })).toBeNull()
  const draft = await store.client.createDraft({ connection: 'c_d4s8n2k6v9xr' })
  fake.drafts.browser(true)
  await store.client.draft(draft.id)
  await step(5)
  expect(fake.transfers.get(id).state).not.toBe('waiting')
})

test('an opened transfer shows its files, reads more as needed, and filters them', async () => {
  const { id } = fake.transfers.create({ sources: [photos], target: usb }, 90_000_000_000)
  await step(60)
  fake.transfers.edit(id, (_, n) => {
    if (n === 0) return { state: 'failed', error: payload('remote_denied', 'the server refused to write the file'), attempts: 3 }
    return n === 1 ? { state: 'skipped' } : null
  })
  show()
  // With failed files, the link leads to them.
  await user.click(screen.getByRole('link', { name: '2024 Lisbon' }))
  expect(window.location.search).toBe(`?id=${id}&show=failed`)
  const list = await screen.findByRole('grid', { name: 'Files of this transfer' })
  expect(list.getAttribute('aria-rowcount')).toBe('2') // with the header
  expect(within(list).getByText('Failed: The server refused to write the file.')).toBeTruthy()
  await user.click(within(list).getByRole('button', { name: 'Details' }))
  const dialog = screen.getByRole('dialog', { name: 'IMG_00001.jpg' })
  expect(dialog.textContent).toContain('Access was refused. The server refused to write the file.')
  expect(dialog.textContent).toContain('Failed attempts3')
  await user.click(within(dialog).getAllByRole('button', { name: 'Close' })[0] ?? dialog)

  await user.click(screen.getByRole('tab', { name: /All/ }))
  expect(window.location.search).toBe(`?id=${id}`)
  const all = await screen.findByRole('grid')
  // One page of 200, the header and the row that stands for the rest.
  await waitFor(() => expect(all.getAttribute('aria-rowcount')).toBe('202'))
  expect(within(all).getAllByText(/Same checksum \(SHA-256\)|Read back and compared/).length).toBeGreaterThan(5)
  all.focus()
  await user.keyboard('{End}')
  await waitFor(() => expect(all.getAttribute('aria-rowcount')).toBe('402'))
  // One page for each time, and not all of them at once.
  await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
  expect(all.getAttribute('aria-rowcount')).toBe('402')
  await user.keyboard('{End}')
  await waitFor(() => expect(all.getAttribute('aria-rowcount')).toBe('602'))
})

test('the files follow the transfer, also through a break', async () => {
  const { id } = fake.transfers.create({ sources: [small], target: usb })
  await step()
  navigate('transfers', { id })
  show()
  expect(await screen.findByText('Copying 67%')).toBeTruthy()
  await act(async () => {
    fake.offline = true
    for (let n = 0; n < 5; n++) fake.transfers.step(1) // nobody hears of it
    await new Promise((resolve) => setTimeout(resolve, 10))
  })
  expect(screen.getByText('Copying 67%')).toBeTruthy()
  await act(async () => {
    fake.offline = false
    await heard()
  })
  expect(detail()).toContain('Copied · 1 file')
  expect(await within(screen.getByRole('grid')).findByText('Copied', {}, { timeout: 3000 })).toBeTruthy()
  expect(screen.queryByText(/Copying/)).toBeNull()
})

test('files that cannot be read are not reported as none', async () => {
  const { id } = fake.transfers.create({ sources: [small], target: usb })
  await step(5)
  const read = vi.spyOn(fake.transfers, 'items').mockImplementation(() => ({ ...fake.transfers.get('nothing'), items: [], next: null }))
  navigate('transfers', { id })
  show()
  expect(await screen.findByText('The files of this transfer could not be read')).toBeTruthy()
  read.mockRestore()
  await user.click(screen.getByRole('button', { name: 'Try again' }))
  expect(await screen.findByRole('grid')).toBeTruthy()
})

test('an opened transfer that is removed says so, and the way back is there', async () => {
  const { id } = fake.transfers.create({ sources: [small], target: usb })
  await step(5)
  navigate('transfers', { id })
  show()
  expect(await screen.findByRole('heading', { name: 'sources.tar.zst' })).toBe(document.activeElement)
  act(() => fake.transfers.remove(id))
  expect(await screen.findByRole('heading', { name: 'This transfer is not in the list' })).toBeTruthy()
  await user.click(screen.getByRole('button', { name: 'Show all transfers' }))
  expect(screen.getByRole('heading', { name: 'No transfers' })).toBeTruthy()
})

test('back in the list, the focus is on the transfer that was open', async () => {
  fake.transfers.create({ sources: [small], target: usb })
  fake.transfers.create({ sources: [contracts], target: usb })
  await step(5)
  show()
  await user.click(screen.getByRole('link', { name: 'sources.tar.zst' }))
  await user.click(screen.getByRole('link', { name: 'All transfers' }))
  expect(document.activeElement).toBe(screen.getByRole('link', { name: 'sources.tar.zst' }))
})

test('the link of a transfer tells screen readers its state too', async () => {
  const { id } = fake.transfers.create({ sources: [contracts], target: usb })
  fake.transfers.create({ sources: [small], target: newServer })
  await step(5)
  fake.transfers.edit(id, (_, n) => (n < 5 ? { state: 'failed', error: payload('remote_denied', 'no') } : null))
  show()
  const description = (name: string) =>
    document.getElementById(screen.getByRole('link', { name }).getAttribute('aria-describedby') ?? '')?.textContent
  await waitFor(() => expect(description('Contracts')).toMatch(/^Not complete · 5 failed/))
  expect(description('sources.tar.zst')).toMatch(/^Needs you · The server key needs your approval/)
})

test('the focus stays at the transfer whose button has gone, or goes to the next one', async () => {
  const { id } = fake.transfers.create({ sources: [contracts], target: usb })
  fake.transfers.create({ sources: [small], target: usb })
  await step(5)
  fake.transfers.edit(id, (_, n) => (n === 0 ? { state: 'failed', error: payload('remote_denied', 'no') } : null))
  fake.transfers.create({ sources: [photos], target: usb })
  await step()
  show()
  const link = (name: string) => screen.getByRole('link', { name })
  const press = async (name: string, row = screen as unknown as ReturnType<typeof rowOf>) => {
    act(() => row.getByRole('button', { name }).focus())
    await user.keyboard('{Enter}')
  }
  expect(titles()).toEqual(['2024 Lisbon', 'sources.tar.zst', 'Contracts'])
  await press('Retry the one that failed')
  await waitFor(() => expect(document.activeElement).toBe(link('Contracts')))
  await press('Cancel', rowOf('2024 Lisbon'))
  await press('Cancel the transfer')
  await waitFor(() => expect(document.activeElement).toBe(link('2024 Lisbon')))
  await press('Remove from the list', rowOf('2024 Lisbon'))
  await waitFor(() => expect(document.activeElement).toBe(link('sources.tar.zst')))
  await step(5)
  await press('Remove from the list', rowOf('Contracts'))
  await waitFor(() => expect(document.activeElement).toBe(link('sources.tar.zst')))
  await press('Remove from the list')
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Transfers' })))
})

test('after an open transfer was removed, the focus is on the title of the list', async () => {
  const { id } = fake.transfers.create({ sources: [small], target: usb })
  await step(5)
  navigate('transfers', { id })
  show()
  act(() => screen.getByRole('button', { name: 'Remove from the list' }).focus())
  await user.keyboard('{Enter}')
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Transfers' })))
})

test('a connection that another program has made is read as soon as a transfer uses it', async () => {
  show()
  const made = await store.client.createConnection({ label: 'From elsewhere', type: 'local', root: '/', options: {} })
  const read = vi.spyOn(store.client, 'connections')
  act(() => void fake.transfers.create({ sources: [small], target: { connection: made.id, path: '' } }))
  expect(await screen.findByText('From elsewhere')).toBeTruthy()
  // Once is enough, also for one that nobody knows.
  act(() => void fake.transfers.create({ sources: [small], target: { connection: 'c_deleted', path: '' } }))
  expect(await screen.findByText('Unknown connection')).toBeTruthy()
  await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
  expect(read).toHaveBeenCalledTimes(2)
})

const gone = local('home/user/Downloads/driver-package.zip')

test('what a transfer has deleted can be put back from the list and from its details', async () => {
  fake.transfers.create({ operation: 'delete', sources: [gone, contracts] })
  await step(2)
  show()
  const title = 'driver-package.zip and Contracts'
  expect(rowOf(title).getByRole('link').textContent).toContain('From This computer: home/userto the trash')
  expect(rowOf(title).getByText('In the trash')).toBeTruthy()
  await user.click(screen.getByRole('link', { name: title }))
  expect(detail()).toContain('ToThe trash')
  expect(detail()).not.toContain('If a name exists already')

  // The place in the trash is what one needs if everything else fails.
  const list = await screen.findByRole('grid', { name: 'Entries of this transfer' })
  await user.click(within(await within(list).findByRole('row', { name: /^driver/ })).getByRole('button', { name: 'Details' }))
  const dialog = screen.getByRole('dialog', { name: 'driver-package.zip' })
  expect(dialog.textContent).toMatch(/In the trashThis computer: home\/user\/Downloads\/\.filebridge-trash\/[^/]+\/driver-package\.zip/)
  expect(dialog.textContent).toContain('Moved by the server itself, so there was nothing to compare')
  expect(within(dialog).queryByText('To')).toBeNull()
  await user.click(within(dialog).getAllByRole('button', { name: 'Close' })[0] ?? dialog)

  // The way back is another transfer, and that is the one to look at now.
  await user.click(screen.getByRole('button', { name: 'Put back' }))
  await waitFor(() => expect(window.location.search).toBe(`?id=${fake.transfers.list()[0]?.id}`))
  await step(2)
  expect(detail()).toContain('Put back · 2 entries')
  expect(detail()).toContain('To2 folders')
  await user.click(screen.getByRole('link', { name: 'All transfers' }))
  await waitFor(() => expect(screen.getByText('Nothing left to put back')).toBeTruthy())
  expect(screen.queryByRole('button', { name: 'Put back' })).toBeNull()
})

test('the questions about a deletion do not speak of copies', async () => {
  const sources = Array.from({ length: 12 }, (_, n) => local(`home/user/Pictures/2025 Mountains/IMG_${String(n + 1).padStart(5, '0')}.jpg`))
  fake.transfers.create({ operation: 'delete', sources })
  await step(2) // eight of them
  show()
  expect(screen.getByRole('button', { name: 'Pause' }).getAttribute('aria-description')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Cancel' }))
  expect(screen.getByRole('dialog').textContent).toContain('8 entries are in the trash already and stay there. You can put them back.')
  await user.click(screen.getByRole('button', { name: 'Cancel the transfer' }))
  // What is there can still come back.
  expect(await screen.findByRole('button', { name: 'Put back' })).toBeTruthy()
})

test('removing a deletion from the list says that the trash stays', async () => {
  fake.transfers.create({ operation: 'delete', sources: [gone, local('home/user/nothing')] })
  await step(2)
  show()
  await user.click(screen.getByRole('button', { name: 'Remove from the list' }))
  const dialog = screen.getByRole('dialog', { name: 'Remove this transfer from the list?' })
  expect(dialog.textContent).toContain('1 of 2 entries failed.')
  expect(dialog.textContent).toContain('What is in the trash stays there, and you find it under “Trash”.')
  await user.click(within(dialog).getByRole('button', { name: 'Remove from the list' }))
  await screen.findByRole('heading', { name: 'No transfers' })
  expect(fake.trash.page({}, null).entries).toHaveLength(1)
})

test('an erase says how much is gone, and offers no way back', async () => {
  fake.trash.put('local', 'srv/cache', folder(files(4000, (n) => `${n}`, 10)), daysAgo(3))
  fake.trash.put('local', 'srv/notes.txt', file(5), daysAgo(3))
  const { id } = fake.transfers.eraseTrash({ ids: fake.trash.page({}, null).entries.map((entry) => entry.id) })
  await step(3)
  show()
  expect(rowOf('notes.txt and cache').getByRole('link').textContent).toMatch(/From the trashDeleting for good · 1 of 2 entries · 2,000 files and folders gone since it last started$/)
  // Nobody knows how much there is, so the bar has no number.
  expect(screen.getByRole('progressbar', { name: 'Progress' }).getAttribute('aria-valuenow')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Cancel' }))
  const question = screen.getByRole('dialog', { name: 'Cancel this transfer?' })
  expect(question.textContent).toContain('1 entry is gone for good. What the server is doing now may still be finished. Everything else stays in the trash')
  // The rest must not go later without a question.
  expect(question.textContent).not.toContain('pause')
  await user.click(within(question).getByRole('button', { name: 'Cancel the transfer' }))
  await screen.findByText('Cancelled')
  expect(screen.queryByRole('button', { name: 'Put back' })).toBeNull()
  await user.click(screen.getByRole('link', { name: 'notes.txt and cache' }))
  expect(await screen.findByText('Still in the trash', { selector: 'bdi' })).toBeTruthy()
  expect(window.location.search).toBe(`?id=${id}`)
})

test('what an erase could not delete is chosen again in the trash, and not tried again without a question', async () => {
  const flyer = fake.trash.put('c_7yq4d2xj5mce', 'flyers', folder({}), daysAgo(3)) // WebDAV, where folders stay
  const { id } = fake.transfers.eraseTrash({ ids: [flyer] })
  await step(2)
  show()
  expect(rowOf('flyers').queryByRole('button', { name: /^Retry/ })).toBeNull()
  await user.click(rowOf('flyers').getByRole('button', { name: 'Open the trash' }))
  await waitFor(() => expect(window.location.pathname + window.location.search).toBe('/trash?connection=c_7yq4d2xj5mce'))

  // One that has things of more connections leads to all of them.
  fake.trash.setProblem(flyer, null)
  const both = fake.transfers.eraseTrash({ ids: [flyer, fake.trash.put('local', 'srv/a.txt', file(5), daysAgo(3))] })
  act(() => navigate('transfers', { id: both.id }))
  await step(2)
  expect(screen.queryByRole('button', { name: /^Retry/ })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Open the trash' }))
  await waitFor(() => expect(window.location.pathname + window.location.search).toBe('/trash'))
  expect(fake.transfers.get(id).files.failed).toBe(1)
})

test('the way from an erase that has failed leads to the list that has the thing', async () => {
  const shop = 'c_w5t2hn6p3rzd'
  const connection = fake.connections.find(({ id }) => id === shop)
  if (connection) connection.type = 'drive' // where nothing can be deleted for good
  fake.trash.put(shop, 'flyer.pdf', file(5), daysAgo(3))
  const old = fake.trash.put(shop, 'poster.pdf', file(5), daysAgo(3), true)
  const erase = async (name: string) => {
    fake.transfers.eraseTrash({ ids: [old] })
    await step(2)
    act(() => navigate('transfers', {}))
    await user.click(rowOf(name).getByRole('button', { name: 'Open the trash' }))
    await waitFor(() => expect(window.location.pathname).toBe('/trash'))
    return window.location.search
  }
  show()
  expect(await erase('poster.pdf')).toBe(`?connection=${shop}&show=replaced`)
  fake.transfers.remove(fake.transfers.list()[0]?.id ?? '')

  // It stands behind the first page, and the other list can be short or long.
  for (const isOld of [true, false]) {
    for (let n = 0; n < 450; n++) fake.trash.put(shop, `${n}.pdf`, file(5), daysAgo(2), isOld)
    expect(await erase('poster.pdf')).toBe(`?connection=${shop}&show=replaced`)
    fake.transfers.remove(fake.transfers.list()[0]?.id ?? '')
  }

  // Somebody has taken it off the list, so it is in neither of them.
  for (const isOldFirst of [true, false]) {
    const trash = store.client.trash.bind(store.client)
    const slow = vi.spyOn(store.client, 'trash').mockImplementation(async (query, signal) => {
      if (query?.replaced !== isOldFirst) await new Promise((resolve) => setTimeout(resolve, 20))
      const page = await trash(query, signal)
      return { ...page, entries: page.entries.filter(({ id }) => id !== old) }
    })
    expect(await erase('poster.pdf')).toBe(`?connection=${shop}`)
    slow.mockRestore()
    fake.transfers.remove(fake.transfers.list()[0]?.id ?? '')
  }

  // Whatever is wrong with the engine, the trash says it.
  vi.spyOn(store.client, 'trash').mockRejectedValue(new Error('broken'))
  expect(await erase('poster.pdf')).toBe(`?connection=${shop}`)
})

test('of a list with the thing itself and one with the folder around it, the first one is meant, however late it answers', async () => {
  const shop = 'c_w5t2hn6p3rzd'
  const connection = fake.connections.find(({ id }) => id === shop)
  if (connection) connection.type = 'drive' // where nothing can be deleted for good
  const old = fake.trash.put(shop, 'poster.pdf', file(5), daysAgo(3), true)
  const [entry] = fake.trash.page({ replaced: true }, null).entries
  if (!entry) throw new Error('there is no old version')
  const page = (place: string, next: string | null = null) => ({ entries: [{ ...entry, place }], next, totals: null })
  const folderAround = entry.place.slice(0, entry.place.lastIndexOf('/'))
  const patience = new AbortController()
  vi.spyOn(AbortSignal, 'timeout').mockReturnValue(patience.signal)
  const answers = vi.spyOn(store.client, 'trash')
  const open = async () => {
    fake.transfers.eraseTrash({ ids: [old] })
    await step(2)
    act(() => navigate('transfers', {}))
    await user.click(rowOf('poster.pdf').getByRole('button', { name: 'Open the trash' }))
  }
  const leadsTo = async (address: string) => {
    await waitFor(() => expect(window.location.pathname + window.location.search).toBe(address))
    fake.transfers.remove(fake.transfers.list()[0]?.id ?? '')
  }
  show()

  answers.mockImplementation(async (query) => {
    if (!query?.replaced) return page(folderAround)
    await new Promise((resolve) => setTimeout(resolve, 20))
    return page(entry.place)
  })
  await open()
  await leadsTo(`/trash?connection=${shop}&show=replaced`)

  // The list of the old versions has no end in time. What is not in the first one can only be there.
  for (const [place, address] of [
    ['somewhere else', `/trash?connection=${shop}&show=replaced`],
    [folderAround, `/trash?connection=${shop}`],
  ] as const) {
    answers.mockImplementation(async (query, signal) => {
      if (!query?.replaced) return page(place)
      if (query.cursor === null) return page('another one', '1')
      return new Promise<never>((_, reject) => signal?.addEventListener('abort', () => reject(new DOMException('', 'TimeoutError'))))
    })
    answers.mockClear() // the calls of the round before say nothing about this one
    const patient = new AbortController()
    vi.spyOn(AbortSignal, 'timeout').mockReturnValue(patient.signal)
    await open()
    await waitFor(() => expect(answers.mock.lastCall?.[0]?.cursor).toBe('1'))
    act(() => patient.abort())
    await leadsTo(address)
  }
})

test.each([false, true])('the way to the trash does not pull anybody away who has gone on meanwhile (and has come back: %s)', async (comesBack) => {
  const flyer = fake.trash.put('c_7yq4d2xj5mce', 'flyers', folder({}), daysAgo(3))
  fake.transfers.eraseTrash({ ids: [flyer] })
  await step(2)
  let release = () => {}
  const slow = new Promise<void>((resolve) => {
    release = resolve
  })
  const trash = store.client.trash.bind(store.client)
  vi.spyOn(store.client, 'trash').mockImplementation(async (...args) => {
    await slow
    return trash(...args)
  })
  show()
  const button = () => rowOf('flyers').getByRole('button', { name: 'Open the trash' })
  await user.click(button())
  act(() => navigate('files', { left: 'local:srv' }))
  if (comesBack) act(() => navigate('transfers'))
  const { pathname } = window.location
  release()
  await waitFor(() => expect(button().getAttribute('aria-busy')).not.toBe('true'))
  expect(window.location.pathname).toBe(pathname)
})

test('an engine that never answers does not close the way to the trash', async () => {
  const flyer = fake.trash.put('c_7yq4d2xj5mce', 'flyers', folder({}), daysAgo(3))
  fake.transfers.eraseTrash({ ids: [flyer] })
  await step(2)
  const patience = new AbortController()
  vi.spyOn(AbortSignal, 'timeout').mockReturnValue(patience.signal)
  const never = (signal: AbortSignal | undefined) =>
    new Promise<never>((_, reject) => signal?.addEventListener('abort', () => reject(new DOMException('', 'TimeoutError'))))
  vi.spyOn(store.client, 'trash').mockImplementation((_, signal) => never(signal))
  vi.spyOn(store.client, 'transferItems').mockImplementation((_id, _query, signal) => never(signal))
  show()
  await user.click(rowOf('flyers').getByRole('button', { name: 'Open the trash' }))
  expect(window.location.pathname).toBe('/transfers')
  act(() => patience.abort())
  await waitFor(() => expect(window.location.pathname + window.location.search).toBe('/trash?connection=c_7yq4d2xj5mce'))
})

test('removing an erase from the list says that the trash knows the reasons too', async () => {
  fake.trash.put('c_7yq4d2xj5mce', 'flyers', folder({}), daysAgo(3))
  fake.transfers.eraseTrash({ ids: fake.trash.page({}, null).entries.map((entry) => entry.id) })
  await step(2)
  show()
  await user.click(screen.getByRole('button', { name: 'Remove from the list' }))
  const dialog = screen.getByRole('dialog', { name: 'Remove this transfer from the list?' })
  expect(dialog.textContent).toContain('1 of 1 entry failed. The page “Trash” has the reasons too.')
  expect(dialog.textContent).toContain('What is in the trash stays there')
})

test('a copy that has replaced files leads to the old versions, and offers no way back', async () => {
  fake.trash.put('local', 'media/usb/other.txt', file(1), daysAgo(3))
  const media = fake.connections[0]?.tree.children.get('media')
  const target = media?.kind === 'folder' ? media.children.get('usb') : undefined
  if (target?.kind !== 'folder') throw new Error('there is no target')
  target.children.set('Contracts', folder(files(5, (n) => `Contract ${2019 + n}-${String(n).padStart(3, '0')}.pdf`, 10)))
  const { id } = fake.transfers.create({ sources: [contracts], target: usb, on_conflict: 'replace' })
  await step(5)
  show()
  expect(rowOf('Contracts').getByRole('link').textContent).toContain('Copied · 38 files · 5 replaced')
  expect(screen.queryByRole('button', { name: 'Put back' })).toBeNull()
  await user.click(rowOf('Contracts').getByRole('button', { name: 'Old versions' }))
  expect(window.location.pathname + window.location.search).toBe('/trash?connection=local&show=replaced')

  act(() => navigate('transfers', { id }))
  expect(detail()).toContain('If a name exists alreadyReplace it; the old one goes to the trash')
  // Somebody can have put them back or deleted them since.
  expect(screen.getByRole('button', { name: 'Old versions' }).getAttribute('aria-description')).toBe(
    'The files that were replaced went to the trash. What is still there can be put back one by one, or deleted for good.',
  )
  // Removing it from the list deletes none of them.
  act(() => fake.transfers.editTransfer(id, { warnings: ['w'] }))
  await user.click(await screen.findByRole('button', { name: 'Remove from the list' }))
  expect(screen.getByRole('dialog').textContent).toContain('What is in the trash stays there')
})

test('as long as a copy runs, nobody can do anything with the old versions, and nothing offers it', async () => {
  const srv = find(fake.connections[0]?.tree ?? folder(), 'srv')
  const target = find(fake.connections[0]?.tree ?? folder(), 'media/usb')
  if (srv?.kind !== 'folder' || target?.kind !== 'folder') throw new Error('there are no folders')
  srv.children.set('a.txt', file(5)).set('film.iso', file(90_000_000_000))
  target.children.set('a.txt', file(4))
  const { id } = fake.transfers.create({ sources: ['srv/a.txt', 'srv/film.iso'].map(local), target: usb, on_conflict: 'replace' })
  await step(4)
  show()
  expect(rowOf('a.txt and film.iso').getByRole('link').textContent).toContain('1 replaced')
  expect(screen.queryByRole('button', { name: 'Old versions' })).toBeNull()
  await act(async () => void fake.transfers.control(id, 'cancel'))
  expect(await screen.findByRole('button', { name: 'Old versions' })).toBeTruthy()
})

test('a rename shows the old and the new name', async () => {
  fake.transfers.create({ operation: 'move', sources: [gone], target: local('home/user/Downloads'), name: 'driver.zip' })
  await step(2)
  show()
  expect(rowOf('driver-package.zip').getByRole('link').textContent).toContain('In This computer: home/user/Downloadsnew name driver.zip')
  await user.click(screen.getByRole('link', { name: 'driver-package.zip' }))
  expect(await screen.findByText('Renamed to "driver.zip"')).toBeTruthy()
  expect(detail()).toContain('If a name exists alreadyDo nothing')
})

test('a move to another connection says what has become of the originals, and tells them apart from their copies', async () => {
  const backup = { connection: 'c_k3v7m2q9ab4x', path: '' }
  const srv = find(fake.connections[0]?.tree ?? folder(), 'srv')
  if (srv?.kind !== 'folder') throw new Error('no folder')
  srv.children.set('site', folder({ 'a.html': file(1), 'b.html': file(2) }))
  srv.children.set('notes.txt', file(3))
  const { id } = fake.transfers.create({ operation: 'move', sources: [local('srv/site'), local('srv/notes.txt')], target: backup })
  await step(1)
  fake.transfers.edit(id, ({ source }) => (source.path.endsWith('b.html') ? { state: 'failed', error: payload('remote_denied', 'no') } : null))
  await step(2)
  show()
  const row = rowOf('site and notes.txt')
  expect(row.getByText('Moving the originals to the trash')).toBeTruthy()
  await user.click(row.getByRole('button', { name: 'Cancel' }))
  const question = screen.getByRole('dialog', { name: 'Cancel this transfer?' })
  expect(question.textContent).toContain('2 of 3 files are copied, and the copies stay. All originals stay where they are. What the server is doing now may still be finished.')
  await user.click(within(question).getByRole('button', { name: 'Keep the transfer' }))
  await step(5)
  expect(row.getByText('Not complete')).toBeTruthy()
  expect(row.getByText('2 failed')).toBeTruthy()
  expect(row.getByRole('link').textContent).toContain('1 original in the trash')
  expect(row.getByRole('button', { name: 'Put the originals back' })).toBeTruthy()

  // The file and the original of its folder are both in the list of what has failed.
  await user.click(row.getByRole('link'))
  const tab = screen.getByRole('tab', { name: /^Failed/ })
  expect(tab.textContent).toBe('Failed2')
  const original = await screen.findByRole('row', { name: /^site ?, ?Original/ })
  expect(original.textContent).toContain('1 of the 2 files in "srv/site" was not copied, "srv/site/b.html", so all of "srv/site" stays where it is.')
  expect((await screen.findByRole('row', { name: /^b\.html/ })).textContent).not.toContain('Original')
  await user.click(screen.getByRole('button', { name: 'Remove from the list' }))
  expect(screen.getByRole('dialog').textContent).toContain('1 of 3 files and 1 of 2 originals failed.')
  await user.keyboard('{Escape}')
  await user.click(screen.getByRole('button', { name: 'Retry the 2 that failed' }))
  await step(6)
  await waitFor(() => expect(detail()).toMatch(/Moved.*3 files.*2 originals in the trash/))
  // Only now nobody needs to look at it.
  await act(() => store.clearTransfers())
  expect(fake.transfers.list()).toEqual([])
})

test('an original in the trash that somebody has to look at leads there, and to no other try that does nothing', async () => {
  const srv = find(fake.connections[0]?.tree ?? folder(), 'srv')
  if (srv?.kind !== 'folder') throw new Error('no folder')
  srv.children.set('site', folder({ 'a.html': file(1) }))
  const target = { connection: 'c_k3v7m2q9ab4x', path: '' }
  const { id } = fake.transfers.create({ operation: 'move', sources: [local('srv/site')], target })
  while (fake.trash.placesOf(id).length === 0) fake.transfers.step(1)
  const there = find(fake.connections[0]?.tree ?? folder(), fake.trash.placesOf(id)[0] ?? '')
  if (there?.kind === 'folder') there.children.set('late.html', file(1))
  await step(5)
  show()
  expect(rowOf('site').getByRole('button', { name: 'Open the trash' })).toBeTruthy()
  act(() => navigate('transfers', { id }))
  expect(await screen.findByRole('row', { name: /^site ?, ?Original/ })).toBeTruthy()
  expect(screen.queryByRole('button', { name: /^Retry/ })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Open the trash' }))
  await waitFor(() => expect(window.location.pathname + window.location.search).toBe('/trash?connection=local'))
})

test('what can be tried again is found, however many others somebody has to look at first', async () => {
  const srv = find(fake.connections[0]?.tree ?? folder(), 'srv')
  if (srv?.kind !== 'folder') throw new Error('no folder')
  srv.children.set('site', folder({ 'a.html': file(1) }))
  const { id } = fake.transfers.create({ operation: 'move', sources: [local('srv/site')], target: { connection: 'c_k3v7m2q9ab4x', path: '' } })
  while (fake.trash.placesOf(id).length === 0) fake.transfers.step(1)
  const there = find(fake.connections[0]?.tree ?? folder(), fake.trash.placesOf(id)[0] ?? '')
  if (there?.kind === 'folder') there.children.set('late.html', file(1))
  await step(5)
  const read = store.client.transferItems.bind(store.client)
  vi.spyOn(store.client, 'transferItems').mockImplementation(async (transfer, query, signal) => {
    const page = await read(transfer, { state: 'failed' }, signal)
    if (!query?.cursor) return { ...page, next: '1' }
    return { items: page.items.map((item) => ({ ...item, error: { code: 'remote_error', message: 'bad luck', retryable: true } })), next: null }
  })
  show()
  expect(await rowOf('site').findByRole('button', { name: 'Retry the one that failed' })).toBeTruthy()
})

test('if the numbers do not say that another try can do nothing, the engine does', async () => {
  const srv = find(fake.connections[0]?.tree ?? folder(), 'srv')
  if (srv?.kind !== 'folder') throw new Error('no folder')
  srv.children.set('site', folder({ 'a.html': file(1) })).set('notes.txt', file(3))
  const { id } = fake.transfers.create({ operation: 'move', sources: [local('srv/notes.txt'), local('srv/site')], target: { connection: 'c_k3v7m2q9ab4x', path: '' } })
  while (fake.trash.placesOf(id).length < 2) fake.transfers.step(1)
  const there = find(fake.connections[0]?.tree ?? folder(), fake.trash.placesOf(id).find((place) => place.endsWith('/site')) ?? '')
  if (there?.kind === 'folder') there.children.set('late.html', file(1))
  await step(5)
  const notes = fake.trash.page({ transfer: id }, null).entries.find(({ kind }) => kind === 'file')
  fake.transfers.restoreTrash([notes?.id ?? ''])
  await step(3)
  show()
  await user.click(rowOf('notes.txt and site').getByRole('button', { name: 'Retry the one that failed' }))
  expect(await screen.findByText(/somebody has to look at what has failed first: "srv\/site" went to the trash, but/i)).toBeTruthy()
})

test.each(['at once', 'after a request without an answer'])('an original in the trash that nobody could look at can be tried again, %s', async (when) => {
  const backup = fake.connections.find(({ id }) => id === 'c_k3v7m2q9ab4x')
  if (!backup) throw new Error('no connection')
  const { id } = fake.transfers.create({ operation: 'move', sources: [contracts], target: { connection: backup.id, path: '' } })
  while (fake.trash.placesOf(id).length === 0) fake.transfers.step(1)
  fake.transfers.control(id, 'pause')
  backup.fails = ['remote_denied', 'permission denied']
  fake.transfers.step(1)
  delete backup.fails
  fake.transfers.control(id, 'resume')
  await step(1)
  const noAnswer = new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  if (when !== 'at once') vi.spyOn(store.client, 'transferItems').mockRejectedValueOnce(noAnswer)
  show()
  await user.click(await screen.findByRole('button', { name: 'Retry the one that failed' }))
  await step(3)
  await waitFor(() => expect(rowOf('Contracts').getByText('Moved')).toBeTruthy())
})

test('a move stays in the list as long as nobody knows where one of its originals is', async () => {
  const { id } = moveFolders(2)
  await step(8)
  show()
  expect(await screen.findByRole('button', { name: 'Remove finished ones' })).toBeTruthy()
  // Putting it back has had no answer.
  fake.trash.edit(({ path }) => ({ unclear: path === 'srv/m0' }))
  act(() => store.refresh())
  await waitFor(() => expect(screen.queryByRole('button', { name: 'Remove finished ones' })).toBeNull())
  await act(() => store.clearTransfers())
  expect(fake.transfers.list().map((each) => each.id)).toEqual([id])
})

/** Holds the answer to the next request for the way back, or for taking something off the list, until the result is called. */
function slowly(method: 'restoreTransfer' | 'removeTransfer') {
  let answer = () => {}
  const held = new Promise<void>((resolve) => (answer = resolve))
  const ask = store[method].bind(store) as (id: string) => Promise<unknown>
  vi.spyOn(store, method as 'removeTransfer').mockImplementationOnce((async (id: string) => {
    const result = await ask(id)
    await held
    return result
  }) as never)
  return () => act(async () => answer())
}

/** A move of folders to another connection, with one file in each of them. */
function moveFolders(count: number) {
  const srv = find(fake.connections[0]?.tree ?? folder(), 'srv')
  if (srv?.kind !== 'folder') throw new Error('no folder')
  const names = Array.from({ length: count }, (_, n) => `m${n}`)
  for (const name of names) srv.children.set(name, folder({ a: file(1) }))
  const { id } = fake.transfers.create({ operation: 'move', sources: names.map((name) => local(`srv/${name}`)), target: { connection: 'c_k3v7m2q9ab4x', path: '' } })
  return { id, there: () => names.filter((name) => srv.children.has(name)) }
}

test('whoever puts the originals back hears of one that is still on its way', async () => {
  const { id, there } = moveFolders(5)
  for (let n = 0; n < 20 && fake.transfers.get(id).originals?.done !== 4; n++) fake.transfers.step(1)
  fake.transfers.control(id, 'cancel')
  show()
  act(() => navigate('transfers', { id }))
  await user.click(await screen.findByRole('button', { name: 'Put the originals back' }))
  expect(await screen.findByText(/^Not everything can be put back yet\. It is not known yet whether "\/srv\/m4" got to the trash/)).toBeTruthy()
  await step(3)
  expect(window.location.search).toBe(`?id=${fake.transfers.list()[0]?.id}`)
  expect(there()).toEqual(['m0', 'm1', 'm2', 'm3'])
  // It stays until somebody closes it, also in the next test.
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
})

test.each<[string, 'restoreTransfer' | 'removeTransfer']>([
  ['Put the originals back', 'restoreTransfer'],
  ['Remove from the list', 'removeTransfer'],
])('the answer to "%s" does not pull anybody back who has gone on meanwhile', async (name, method) => {
  const { id } = moveFolders(1)
  await step(8)
  show()
  act(() => navigate('transfers', { id }))
  const answer = slowly(method)
  await user.click(await screen.findByRole('button', { name }))
  act(() => navigate('files', {}))
  await answer()
  expect(window.location.pathname).toBe('/files')
  // Whoever has waited is taken along.
  act(() => navigate('transfers', { id: fake.transfers.create({ sources: [small], target: usb }).id }))
  await step(9)
  await user.click(await screen.findByRole('button', { name: 'Remove from the list' }))
  await waitFor(() => expect(window.location.pathname + window.location.search).toBe('/transfers'))
})

test('if somebody has to look at an original after another try, there is no third one that does nothing', async () => {
  const backup = fake.connections.find(({ id }) => id === 'c_k3v7m2q9ab4x')
  const { id } = moveFolders(1)
  while (fake.trash.placesOf(id).length === 0) fake.transfers.step(1)
  fake.transfers.control(id, 'pause')
  if (backup) backup.fails = ['remote_denied', 'permission denied']
  fake.transfers.step(1)
  if (backup) delete backup.fails
  fake.transfers.control(id, 'resume')
  await step(1)
  show()
  const retry = await screen.findByRole('button', { name: 'Retry the one that failed' })
  const there = find(fake.connections[0]?.tree ?? folder(), fake.trash.placesOf(id)[0] ?? '')
  if (there?.kind === 'folder') there.children.set('late.html', file(1))
  await user.click(retry)
  await step(4)
  expect(fake.transfers.items(id, 'failed', null).items.map(({ error }) => error?.code)).toEqual(['changed'])
  expect(await screen.findByRole('button', { name: 'Open the trash' })).toBeTruthy()
  expect(screen.queryByRole('button', { name: /^Retry/ })).toBeNull()
})

test('when nothing goes back any more, there is no button to cancel, and an open question goes away', async () => {
  const media = fake.connections.find(({ id }) => id === 'c_w5t2hn6p3rzd')
  if (!media) throw new Error('no connection')
  media.tree.children.set('large', folder(Object.fromEntries(Array.from({ length: 25_000 }, (_, n) => [`${n}.jpg`, file(1)]))))
  const { id } = fake.transfers.create({ operation: 'move', sources: [{ connection: media.id, path: 'large' }], target: { connection: media.id, path: '' }, name: 'huge' })
  await step(2)
  show()
  const row = rowOf('large')
  await user.click(row.getByRole('button', { name: 'Cancel' }))
  expect(screen.getByRole('dialog', { name: 'Cancel this transfer?' })).toBeTruthy()
  await act(async () => {
    while (fake.transfers.get(id).objects?.phase !== 'removing') fake.transfers.step(1)
    await heard()
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(row.queryByRole('button', { name: 'Cancel' })).toBeNull()
  expect(row.getByRole('button', { name: 'Pause' })).toBeTruthy()
  expect(row.getByRole('link').textContent).toContain('Being finished')

  await user.click(row.getByRole('button', { name: 'Pause' }))
  await waitFor(() => expect(row.queryByText('Being finished')).toBeNull())
  expect(row.queryByRole('button', { name: 'Cancel' })).toBeNull()
  await user.click(row.getByRole('link'))
  expect(detail()).toContain('This cannot be cancelled any more, so resume it. When it has ended, you can give it its old name again.')

  // Somebody has cancelled it with a command.
  await act(async () => {
    fake.transfers.control(id, 'cancel')
    await heard()
  })
  expect(detail()).toMatch(/Cancelled.*Being finished.*Removing the originals/)
  await waitFor(() => expect(screen.getByRole('row', { name: /^large/ }).textContent).toContain('Being finished'))
  expect(screen.getByRole('tab', { name: 'Being finished' })).toBeTruthy()
  await step(20)
  await waitFor(() => expect(detail()).not.toContain('Being finished'))
  await waitFor(() => expect(screen.getByRole('row', { name: /^large/ }).textContent).toContain('Renamed to "huge"'))
})

test.each([
  ['c_h8d3k6v9n2qs', 'The bucket keeps what was deleted, and only hides it'],
  ['c_w5t2hn6p3rzd', 'Media archive: .filebridge-trash/'],
])('the details of something deleted in a bucket say where it is, and not where it was: %s', async (connection, place) => {
  fake.connections.find(({ id }) => id === connection)?.tree.children.set('note.txt', file(5))
  const { id } = fake.transfers.create({ operation: 'delete', sources: [{ connection, path: 'note.txt' }] })
  await step(3)
  act(() => navigate('transfers', { id }, { replace: true }))
  show()
  await user.click(await screen.findByRole('button', { name: 'Details' }))
  expect(screen.getByRole('dialog').textContent).toContain(`In the trash${place}`)
})

test('two large folders that a bucket hides at once cannot be stopped, and come back only when all of it is done', async () => {
  const website = fake.connections.find(({ id }) => id === 'c_h8d3k6v9n2qs')
  if (!website) throw new Error('no connection')
  const many = (count: number) => folder(Object.fromEntries(Array.from({ length: count }, (_, n) => [`${n}.jpg`, file(1)])))
  website.tree.children.set('one', many(30_000)).set('two', many(45_000))
  const { id } = fake.transfers.create({ operation: 'delete', sources: ['one', 'two'].map((path) => ({ connection: website.id, path })) })
  const until = (isSo: () => boolean) =>
    act(async () => {
      for (let n = 0; n < 60 && !isSo(); n++) fake.transfers.step(0.5)
      expect(isSo()).toBe(true)
      await heard()
    })
  const warnings = () => fake.transfers.get(id).warnings
  await step(1)
  show()
  const row = rowOf('one and two')
  // Of the larger one, nothing is hidden yet, and that can still be given up.
  await until(() => warnings().length === 1)
  expect(row.getByRole('button', { name: 'Cancel' })).toBeTruthy()
  await until(() => warnings().length === 2)
  expect(warnings()).toEqual(['"one" is on its way to the trash.', '"two" is on its way to the trash.'])
  expect(row.queryByRole('button', { name: 'Cancel' })).toBeNull()
  expect(row.getByRole('link').textContent).toContain('Being finished')
  expect(row.getByRole('link').textContent).not.toContain('warning')
  await user.click(row.getByRole('link'))
  expect(detail()).toContain('This cannot be cancelled any more. When it has ended, you can put it back.')
  expect(detail()).not.toContain('is on its way to the trash')

  await until(() => fake.transfers.get(id).files.done === 1)
  await act(async () => {
    fake.transfers.control(id, 'cancel')
    await heard()
  })
  expect(detail()).toMatch(/Cancelled.*Being finished/)
  // The engine is still at work on it, so its state is not yet that of the others.
  await user.click(screen.getByRole('tab', { name: 'Being finished' }))
  expect((await screen.findByRole('row', { name: /^two/ })).textContent).toContain('Being finished')
  expect(fake.transfers.get(id).in_trash).toBe(1)
  expect(screen.queryByRole('button', { name: 'Put back' })).toBeNull()
  expect(() => fake.transfers.restore(id)).toThrow('nothing of this deletion can be put back yet, because "two" is still on its way to the trash')
  await until(() => fake.transfers.get(id).files.done === 2)
  await user.click(await screen.findByRole('button', { name: 'Put back' }))
  await waitFor(() => expect(fake.transfers.list()).toHaveLength(2))
  expect(fake.transfers.list()[0]).toMatchObject({ operation: 'restore', sources: [{ path: 'two' }, { path: 'one' }] })
})

test('nobody can stop or repeat what programs do in a folder, but what they have deleted can come back', () => {
  const work = aTransfer({ operation: 'volume', files: counts(4, 2, 0, 1), in_trash: 2, volume: { id: 'v_1', name: 'NAS', sent: 0, deleted: 2, moved: 0, conflicts: 0 } })
  const names = () => screen.queryAllByRole('button').map((button) => button.textContent)
  const actionsOf = (transfer: Transfer) => <EngineProvider store={store}><Actions transfer={transfer} /></EngineProvider>
  const { rerender } = render(actionsOf({ ...work, state: 'active', finished_at: null, in_trash: 0 }))
  expect(names()).toEqual([])
  // One file can wait for its folder for days, and what was deleted in the same hour does not have to.
  const reason = { code: 'path_not_found', message: '"docs/disk" does not exist', retryable: true } as const
  rerender(actionsOf({ ...work, state: 'waiting', finished_at: null, reason }))
  expect(names()).toEqual(['Put back'])
  expect(screen.getByRole('button', { name: 'Put back' }).getAttribute('data-tip')).toBe('Everything that programs have deleted in this folder within the hour: 2 things')
  rerender(actionsOf({ ...work, state: 'waiting', finished_at: null, reason, files: { ...work.files, replaced: 2 } }))
  expect(names()).toEqual(['Old versions', 'Put back'])
  // The engine refuses another try, because it goes on by itself.
  rerender(actionsOf({ ...work, state: 'waiting', finished_at: null, in_trash: 0, reason: { code: 'remote_auth_failed', message: 'no', retryable: false } }))
  expect(names()).toEqual([])
  rerender(actionsOf(work))
  expect(names()).toEqual(['Put back', 'Remove from the list'])
})

test('the page of what programs do in a folder says nothing about a choice that nobody had', () => {
  const work = aTransfer({
    operation: 'volume',
    state: 'waiting',
    finished_at: null,
    sources: [],
    on_conflict: 'fail',
    reason: { code: 'path_not_found', message: '"docs/disk" does not exist', retryable: true },
    volume: { id: 'v_1', name: 'NAS', sent: 0, deleted: 2, moved: 0, conflicts: 0 },
  })
  const { rerender } = render(<EngineProvider store={store}><TransferDetail transfer={work} connections={[]} filter="all" /></EngineProvider>)
  expect(document.body.textContent).toContain('A folder is missing at the server')
  expect(screen.getByRole('link', { name: 'Show what was not sent' }).getAttribute('href')).toBe('/unsent')
  expect(screen.queryByText('If a name exists already')).toBeNull()
  rerender(<EngineProvider store={store}><TransferDetail transfer={aTransfer()} connections={[]} filter="all" /></EngineProvider>)
  expect(screen.getByText('If a name exists already')).toBeDefined()
})
