import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { navigate } from '../../app/router'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import { FakeEngine } from '../../fake/engine'
import { memorySession } from '../../test/engine'
import { ConnectionsScreen } from '.'
import { fileNameOf } from './ExportDialog'

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
let sent: { route: string; body: unknown }[]

const requests = (route: string) => sent.filter((each) => each.route === route).map((each) => each.body)
const button = (name: string | RegExp, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })

beforeEach(async () => {
  fake = new FakeEngine()
  sent = []
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const body: unknown = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
      sent.push({ route: `${init.method} ${url}`, body })
      return fake.fetch(url, init)
    },
    retryFirst: 5,
    retryMost: 20,
  })
  act(() => navigate('connections', {}))
  await store.signIn(fake.ticket())
  render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
    </EngineProvider>,
  )
  await screen.findByRole('listitem', { name: 'This computer' })
})
afterEach(() => {
  store.stop()
  vi.restoreAllMocks()
})

async function openExport(name: string) {
  await user.click(button(`More for ${name}`))
  await user.click(await screen.findByRole('menuitem', { name: 'Export…' }))
  return screen.findByRole('dialog')
}

test('a connection is saved as a file without passwords', async () => {
  const saved: Blob[] = []
  vi.spyOn(URL, 'createObjectURL').mockImplementation((blob) => {
    saved.push(blob as Blob)
    return 'blob:x'
  })
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const dialog = await openExport('Backup server')
  expect(dialog.textContent).toContain('There is no password, no key and no sign-in in it')
  await user.click(within(dialog).getByRole('checkbox', { name: 'With user names' }))
  await user.click(button('Save file', dialog))
  await screen.findByText(/The browser saves “Backup server.json” with your downloads/)
  const id = fake.connections.find(({ label }) => label === 'Backup server')?.id
  expect(requests('POST /v1/exports')).toEqual([{ connections: [id], users: false, notes: false }])
  expect(clicked).toHaveBeenCalledOnce()
  const text = await saved[0]?.text()
  expect(JSON.parse(text ?? '')).toMatchObject({ filebridge: 'connections', version: 1, connections: [{ label: 'Backup server' }] })
  await user.click(button('Done'))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

test('all connections can go into one file, and the dialog says what is left out', async () => {
  vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:x')
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const others = fake.connections.filter(({ built_in: builtIn }) => !builtIn)
  const dialog = await openExport('Backup server')
  await user.click(within(dialog).getByRole('radio', { name: `All ${others.length}` }))
  await user.click(within(dialog).getByRole('checkbox', { name: 'With notes' }))
  await user.click(button('Save file', dialog))
  await screen.findByText(/filebridge connections.json/)
  expect(requests('POST /v1/exports')).toEqual([{ connections: others.map(({ id }) => id), users: true, notes: true }])
  // Nobody has looked through the notes.
  expect(screen.getByRole('dialog').textContent).toContain('except for what people have written into the notes')
  expect(screen.getByRole('dialog').textContent).toMatch(/Also left out:.*: the sign-in/)
})

test('an export that fails says so, and nothing is saved', async () => {
  const made = vi.spyOn(URL, 'createObjectURL')
  const dialog = await openExport('Backup server')
  fake.connections.splice(0)
  await user.click(button('Save file', dialog))
  await within(dialog).findByRole('alert')
  expect(made).not.toHaveBeenCalled()
})

test('a file has a name that every system takes', () => {
  expect(fileNameOf('NAS')).toBe('NAS.json')
  expect(fileNameOf('../a/b:c*\u202e')).toBe('-a-b-c--.json')
  expect(fileNameOf('')).toBe('filebridge connections.json')
})
