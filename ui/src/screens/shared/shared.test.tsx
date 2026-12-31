import { act, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { SharedScreen } from '.'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { formatTime } from '../../lib/format'
import { signedIn } from '../../test/engine'

const [media, website] = ['c_w5t2hn6p3rzd', 'c_h8d3k6v9n2qs']
const hour = 3_600_000

let fake: FakeEngine
let store: EngineStore

beforeEach(async () => {
  ;({ fake, store } = await signedIn())
})
afterEach(() => {
  vi.restoreAllMocks()
  store.stop()
})

const show = () =>
  render(
    <EngineProvider store={store}>
      <SharedScreen />
    </EngineProvider>,
  )
const share = (connection: string, path: string, works = hour) =>
  fake.links.make(connection, { path, kind: 'file', opens: 'anyone', ends: new Date(Date.now() + works).toISOString() })
const rows = () => screen.getAllByRole('row').slice(1).map((each) => each.textContent)
/** The user comes back to the page from another tab. */
const comeBack = () => act(() => void document.dispatchEvent(new Event('visibilitychange')))

test('it lists the links of all connections with their end, but no address, and nothing to take one back', async () => {
  const first = share(website, 'assets/asset-0001.webp')
  const second = share(media, 'catalogue.sqlite', 5 * hour)
  show()
  await screen.findByRole('grid', { name: 'Shared' })
  expect(rows()).toEqual([
    expect.stringContaining(`catalogue.sqliteMedia archive${formatTime(second.ends)}`),
    expect.stringContaining(`asset-0001.webpWebsite bucket: assets${formatTime(first.ends)}`),
  ])
  expect(screen.getByText('2 links')).toBeTruthy()
  expect(screen.getByText(/If you rename or delete the file, the link stays, and opens whatever file gets the name next/)).toBeTruthy()
  expect(document.body.textContent).not.toContain('made-up')
  expect(screen.queryByRole('button', { name: /take back/i })).toBeNull()
})

test('a link that another window has made appears, and one that has ended goes', async () => {
  show()
  expect(await screen.findByText('No link works at the moment')).toBeTruthy()
  share(website, 'index.html')
  comeBack()
  await waitFor(() => expect(rows()).toHaveLength(1))
  vi.spyOn(Date, 'now').mockReturnValue(Date.now() + 2 * hour)
  comeBack()
  expect(await screen.findByText('No link works at the moment')).toBeTruthy()
})

test('a link of a connection that another program has just added has the name of that', async () => {
  show()
  expect(await screen.findByText('No link works at the moment')).toBeTruthy()
  const bucket = fake.connections.find(({ id }) => id === website)
  if (!bucket) throw new Error('no bucket')
  fake.connections.push({ ...bucket, id: 'c_new', label: 'New bucket' })
  share('c_new', 'index.html')
  comeBack()
  await waitFor(() => expect(rows()).toEqual([expect.stringContaining('index.htmlNew bucket')]))
})

test('it reads the list again by itself, but not while nobody sees it, and says after an error that it may be old', async () => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  const later = () => act(() => vi.advanceTimersByTimeAsync(5_000))
  try {
    show()
    await later()
    share(website, 'index.html')
    await later()
    expect(rows()).toHaveLength(1)
    const broken = vi.spyOn(store.client, 'links').mockRejectedValue(new Error('broken'))
    await later()
    expect(within(screen.getByRole('alert')).getByRole('heading').textContent).toBe('This list could not be read again and may be old')
    expect(rows()).toHaveLength(1)
    broken.mockRestore()
    await later()
    expect(screen.queryByRole('alert')).toBeNull()

    const state = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    await later()
    const asked = vi.spyOn(store.client, 'links')
    await later()
    expect(asked).not.toHaveBeenCalled()
    state.mockReturnValue('visible')
    comeBack()
    expect(asked).toHaveBeenCalledOnce()
  } finally {
    vi.useRealTimers()
  }
})

test('what could not be read is no empty list', async () => {
  vi.spyOn(store.client, 'links').mockRejectedValue(new Error('broken'))
  show()
  expect((await screen.findByRole('alert')).textContent).toContain('The links could not be read')
  expect(screen.queryByText('No link works at the moment')).toBeNull()
  vi.restoreAllMocks()
  act(() => screen.getByRole('button', { name: 'Try again' }).click())
  expect(await screen.findByText('No link works at the moment')).toBeTruthy()
})
