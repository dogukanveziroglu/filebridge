import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { EngineProvider } from '../engine/hooks'
import { EngineStore } from '../engine/store'
import { FakeEngine } from '../fake/engine'
import { memorySession } from '../test/engine'
import { SettingsMenu } from './Settings'

let fake: FakeEngine
let store: EngineStore

beforeEach(async () => {
  fake = new FakeEngine()
  store = new EngineStore({ session: memorySession(), fetch: fake.fetch, retryFirst: 5, retryMost: 5 })
  render(
    <EngineProvider store={store}>
      <SettingsMenu />
    </EngineProvider>,
  )
  await act(() => store.start(fake.ticket()))
})
afterEach(() => store.stop())

async function open() {
  const user = userEvent.setup()
  await user.click(screen.getByRole('button', { name: 'Settings' }))
  await user.click(await screen.findByRole('menuitem', { name: 'Start at the sign-in…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Start at the sign-in' })
  const start = await within(dialog).findByRole<HTMLInputElement>('switch', { name: 'Start filebridge when I sign in' })
  return { user, dialog, start }
}

test('the start at the sign-in is switched on and off, and says what else has to be known', async () => {
  fake.atSignIn = { on: false, file: '', notes: ['Nobody is at a desktop of this computer now.'] }
  const { user, dialog, start } = await open()
  expect(start.checked).toBe(false)
  expect(within(dialog).queryByText(/Nobody is at a desktop/)).toBeNull()
  await user.click(start)
  expect(await within(dialog).findByText('Nobody is at a desktop of this computer now.')).toBeTruthy()
  expect(start.checked).toBe(true)
  expect(fake.atSignIn.on).toBe(true)
  await user.click(start)
  await within(dialog).findByRole('switch', { checked: false })
  expect(fake.atSignIn.on).toBe(false)
})

test('a program that was moved can be replaced by this one', async () => {
  const problem = 'The program that it starts is not there any more: /opt/filebridge. Switch it on again to start this one.'
  fake.atSignIn = { on: true, file: '/x', program: '/opt/filebridge', problem, can_repair: true, notes: [] }
  const { user, dialog } = await open()
  expect(within(dialog).getByText(problem)).toBeTruthy()
  await user.click(within(dialog).getByRole('button', { name: 'Switch it on again' }))
  await within(dialog).findByRole('switch', { checked: true })
  expect(within(dialog).queryByText(problem)).toBeNull()
  expect(within(dialog).queryByRole('button', { name: 'Switch it on again' })).toBeNull()
})

test('a file of somebody else stays, and the switch goes back', async () => {
  fake.atSignIn = { on: true, file: '/x', problem: 'Somebody has changed /x since filebridge has made it.', notes: [] }
  const { user, dialog, start } = await open()
  expect(within(dialog).queryByRole('button', { name: 'Switch it on again' })).toBeNull()
  await user.click(start)
  expect((await within(dialog).findByRole('alert')).textContent).toContain('Somebody has changed /x')
  expect(start.checked).toBe(true)
})
