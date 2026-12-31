import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { EngineProvider } from '../engine/hooks'
import { EngineStore } from '../engine/store'
import { FakeEngine } from '../fake/engine'
import { memorySession } from '../test/engine'
import { SettingsMenu } from './Settings'
import { SpeedNote } from './Speed'

let fake: FakeEngine
let store: EngineStore

beforeEach(async () => {
  fake = new FakeEngine()
  store = new EngineStore({ session: memorySession(), fetch: fake.fetch, retryFirst: 5, retryMost: 5 })
  render(
    <EngineProvider store={store}>
      <SettingsMenu />
      <SpeedNote />
    </EngineProvider>,
  )
  await act(() => store.start(fake.ticket()))
})
afterEach(() => store.stop())

async function open() {
  const user = userEvent.setup()
  await user.click(screen.getByRole('button', { name: 'Settings' }))
  await user.click(await screen.findByRole('menuitem', { name: 'Limit the speed…' }))
  const dialog = within(await screen.findByRole('dialog', { name: 'Limit the speed' }))
  return { user, dialog }
}

test('a limit is set, is off for an hour with one click, and comes back', async () => {
  expect(screen.queryByRole('region', { name: 'Speed' })).toBeNull() // nobody has set one
  const { user, dialog } = await open()
  await user.selectOptions(await dialog.findByRole('combobox', { name: 'Up, to servers' }), '2 MB/s')
  await user.click(dialog.getByRole('button', { name: 'Save' }))
  const note = within(await screen.findByRole('region', { name: 'Speed' }))
  expect(note.getByRole('status').textContent).toBe('Speed: at most 2 MB/s up, no limit down.')
  expect(screen.queryByRole('dialog')).toBeNull()

  await user.click(note.getByRole('button', { name: 'No limit for an hour' }))
  await note.findByText(/^All limits for the speed are off until /)
  expect(Date.parse(fake.speed.until ?? '') - Date.now()).toBeGreaterThan(3_590_000)
  expect(fake.speed.up).toBe(2_000_000)
  await user.click(note.getByRole('button', { name: 'Limit the speed again' }))
  await note.findByText('Speed: at most 2 MB/s up, no limit down.')
  await user.click(note.getByRole('button', { name: 'No limit' }))
  await note.findByText('All limits for the speed are off.')
})

test('hours of the day get limits of their own', async () => {
  fake.speed = { ...fake.speed, up: 1_000_000 }
  await act(() => store.setSpeed({ up: 1_000_000, down: 0, times: [] }))
  const { user, dialog } = await open()
  await user.click(await dialog.findByRole('button', { name: 'Add hours' }))
  const hours = within(dialog.getByRole('group', { name: 'Hours 1' }))
  await user.selectOptions(hours.getByRole('combobox', { name: 'Days' }), 'Monday to Friday')
  await user.selectOptions(hours.getByRole('combobox', { name: 'Down, from servers' }), 'Other…')
  await user.click(dialog.getByRole('button', { name: 'Save' }))
  await hours.findByText('Write a number, such as 1.5.')
  await user.type(hours.getByRole('textbox', { name: /^Down, from servers, in MB\/s/ }), '1.5')
  await user.click(dialog.getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(fake.speed.times).toEqual([{ days: ['mon', 'tue', 'wed', 'thu', 'fri'], from: '08:00', to: '23:00', up: 2_000_000, down: 1_500_000 }]))
  expect(fake.speed.up).toBe(1_000_000)
})

test('a change by somebody else is shown', async () => {
  await act(() => store.client.setSpeed({ up: 0, down: 500_000, times: [] }))
  expect(await screen.findByText('Speed: no limit up, at most 500 kB/s down.')).toBeTruthy()
})
