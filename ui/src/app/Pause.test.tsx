import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { EngineProvider } from '../engine/hooks'
import { EngineStore } from '../engine/store'
import { FakeEngine } from '../fake/engine'
import { memorySession } from '../test/engine'
import { PauseButton, PauseStrip, untilText } from './Pause'

let fake: FakeEngine
let store: EngineStore

beforeEach(async () => {
  fake = new FakeEngine()
  store = new EngineStore({ session: memorySession(), fetch: fake.fetch, retryFirst: 5, retryMost: 5 })
  render(
    <EngineProvider store={store}>
      <PauseStrip />
      <PauseButton />
    </EngineProvider>,
  )
  await act(() => store.start(fake.ticket()))
})
afterEach(() => store.stop())

async function pause(how: string) {
  const user = userEvent.setup()
  await user.click(await screen.findByRole('button', { name: 'Pause everything' }))
  await user.click(await screen.findByRole('menuitem', { name: how }))
  return user
}

test('everything is paused for an hour, and one click goes on', async () => {
  const user = await pause('Pause everything for an hour')
  const strip = within(screen.getByRole('status'))
  await strip.findByText(/^Everything is paused until .*Transfers and comparisons wait/)
  expect(Date.parse(fake.pause.until ?? '') - Date.now()).toBeGreaterThan(3_590_000)
  expect(screen.queryByRole('button', { name: 'Pause everything' })).toBeNull()
  await user.click(strip.getByRole('button', { name: 'Go on' }))
  await screen.findByRole('button', { name: 'Pause everything' })
  expect(fake.pause.paused).toBe(false)
  expect(strip.queryByText(/paused/)).toBeNull()
})

test('a pause of another page is said here too, and what goes on', async () => {
  act(() => void fake.setPause({ paused: true, since: '2026-12-31T10:00:00Z', until: null }))
  await screen.findByText(/^Everything is paused\. .* what programs save\.$/)
  const [server] = store.getState().connections.data?.filter(({ type }) => type === 'sftp') ?? []
  await act(() => fake.volumes.mount(fake.volumes.create({ connection: server?.id ?? '', read_only: true }).id))
  await screen.findByText(/^Everything is paused\. .* What programs open in your folders still comes from the server\.$/)
  await act(() => fake.volumes.mount(fake.volumes.create({ connection: server?.id ?? '', read_only: false }).id)) // somebody can be just deleting a wrong folder there
  await screen.findByText(/^Everything is paused\. .* still comes from the server, and what they rename or delete there happens at once\.$/)
  act(() => void fake.setPause({ paused: false, since: null, until: null }))
  expect(await screen.findByRole('button', { name: 'Pause everything' })).toBeTruthy()
})

test('the engine works out when the morning is', async () => {
  await pause('Pause everything until the morning (08:00)')
  expect(await screen.findByText(/^Everything is paused until .*08:00/)).toBeTruthy()
})

test('the room for files that wait gets low', async () => {
  expect(screen.queryByText(/room for files/)).toBeNull()
  act(() => fake.setRoom({ used: 8_400_000_000, most: 10_000_000_000, is_low: true }))
  expect(await screen.findByText('The room for files that wait to be sent is 84% full. When it is full, programs cannot save in your folders any more.')).toBeTruthy()
})

test('another day is named', () => {
  const now = new Date(2026, 11, 31, 22, 0)
  expect(untilText(new Date(2026, 11, 31, 23, 5).toISOString(), now)).toBe('until 23:05')
  expect(untilText(new Date(2027, 0, 1, 8, 0).toISOString(), now)).toMatch(/^until 2027-01-01.*08:00$/)
})
