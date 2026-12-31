import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { EngineProvider } from '../engine/hooks'
import { EngineStore } from '../engine/store'
import { FakeEngine } from '../fake/engine'
import { addTransfers } from '../fake/scenario'
import { daysAgo, file } from '../fake/tree'
import { memorySession } from '../test/engine'
import { App } from './App'
import { navigate } from './router'
import { loadTheme } from './theme'

let fake: FakeEngine
let store: EngineStore

beforeEach(() => {
  window.history.replaceState(null, '', '/')
  act(() => void window.dispatchEvent(new PopStateEvent('popstate')))
  fake = new FakeEngine()
  store = new EngineStore({ session: memorySession(), fetch: fake.fetch, retryFirst: 5, retryMost: 5 })
})
afterEach(() => store.stop())

function show() {
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
}

async function open() {
  show()
  await act(() => store.start(fake.ticket()))
  await screen.findByText('0.1.0-fake')
}

const transferLink = () => within(screen.getByRole('contentinfo')).getByRole('link')

test('without a session it asks for a code, and a wrong one can be corrected', async () => {
  const user = userEvent.setup()
  show()
  await act(() => store.start(null))
  await screen.findByRole('heading', { name: 'Sign in to filebridge' })
  await user.keyboard('nonsense{Enter}')
  expect((await screen.findByRole('alert')).textContent).toContain('This is not a valid sign-in code.')
  await user.type(screen.getByLabelText('Code'), ` ${fake.ticket()} {Enter}`)
  await screen.findByText('0.1.0-fake')
  expect(screen.getByRole('link', { name: 'Files' }).getAttribute('aria-current')).toBe('page')
})

test('when the session ends, it says why and shows nothing else', async () => {
  await open()
  act(() => fake.endSessions())
  await screen.findByRole('heading', { name: 'Your session has ended' })
  expect(screen.queryByRole('navigation')).toBeNull()
  expect(screen.getByText(/what you had typed here and not saved is gone/)).toBeTruthy()
  // Another program on the port of the engine could have ended it, to ask for a code.
  expect(screen.queryByRole('textbox')).toBeNull()
})

test('when another program answers in place of the engine, it asks for no code', async () => {
  let taken = false
  const fetch: typeof fake.fetch = (url, init) => (taken ? Promise.resolve(new Response('{}')) : fake.fetch(url, init))
  store = new EngineStore({ session: memorySession(), fetch, retryFirst: 5, retryMost: 5 })
  await open()
  act(() => {
    fake.offline = true
    taken = true
  })
  expect((await screen.findByRole('alert')).textContent).toContain('Another program answers in place of the engine')
  expect(screen.queryByRole('navigation')).toBeNull()
  expect(screen.queryByRole('textbox')).toBeNull()
})

test('a try by hand shows that it runs, and says when it has failed', async () => {
  const user = userEvent.setup()
  await open()
  act(() => {
    fake.offline = true
  })
  const button = await screen.findByRole('button', { name: 'Try now' })
  fake.delay = 500 // longer than a busy computer needs to come back from the click
  await user.click(button)
  expect(button.getAttribute('aria-busy')).toBe('true')
  const failed = /^Still no answer from the engine at \d\d:\d\d:\d\d\.$/
  expect(await screen.findByText(failed, {}, { timeout: 5000 })).toBeTruthy()
  expect(button.getAttribute('aria-busy')).toBeNull()
})

test('without the engine a page covers the screens until it answers again', async () => {
  await open()
  act(() => {
    fake.offline = true
  })
  const cover = await screen.findByRole('dialog', { name: 'The engine cannot be reached' })
  act(() => void cover.dispatchEvent(new Event('close')))
  expect(cover.hasAttribute('open')).toBe(true)
  act(() => {
    fake.offline = false
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByRole('navigation', { name: 'Screens' })).toBeTruthy()
})

test('an engine that was never there is reported too', async () => {
  fake.offline = true
  show()
  await act(() => store.start(fake.ticket()))
  // The ticket could not be sent, so there is no session and the reason is on the page.
  expect((await screen.findByRole('alert')).textContent).toContain('The engine does not answer.')
})

test('a page that is loaded again while the engine is away waits for it', async () => {
  const session = memorySession()
  session.set(await store.client.signIn({ ticket: fake.ticket() }))
  store = new EngineStore({ session, fetch: fake.fetch, retryFirst: 5, retryMost: 5 })
  fake.offline = true
  show()
  await act(() => store.start(null))
  await screen.findByRole('dialog', { name: 'The engine cannot be reached' })
  act(() => {
    fake.offline = false
  })
  expect(await screen.findByText('0.1.0-fake')).toBeTruthy()
})

test('every screen remembers its address', async () => {
  const user = userEvent.setup()
  await open()
  act(() => navigate('files', { left: 'local:home/a.b?&ç' }))
  expect(window.location.pathname).toBe('/files')
  await user.click(screen.getByRole('link', { name: 'Connections' }))
  expect(window.location.pathname).toBe('/connections')
  expect(document.title).toBe('Connections – filebridge')
  expect(screen.getByRole('heading', { name: 'Connections' })).toBeTruthy()
  await user.click(screen.getByRole('link', { name: 'Files' }))
  expect(new URLSearchParams(window.location.search).get('left')).toBe('local:home/a.b?&ç')
})

test('a link in a screen gives the focus to the title of the one that it leads to, and the navigation keeps it', async () => {
  const user = userEvent.setup()
  await open()
  fake.trash.put('c_k3v7m2q9ab4x', 'photos/a.jpg', file(5), daysAgo(3))
  const connections = screen.getByRole('link', { name: 'Connections' })
  act(() => connections.focus())
  await user.keyboard('{Enter}')
  expect(document.activeElement).toBe(connections)
  await user.click(screen.getByRole('button', { name: 'More for Backup server' }))
  await user.click(screen.getByRole('menuitem', { name: 'Delete…' }))
  const link = await screen.findByRole('link', { name: 'empty the trash of this connection' })
  act(() => link.focus())
  await user.keyboard('{Enter}')
  expect(document.activeElement).toBe(await screen.findByRole('heading', { name: 'Trash' }))
})

test('the bar at the bottom sums up the transfers', async () => {
  await open()
  expect(transferLink().textContent).toBe('No transfers running')
  act(() => addTransfers(fake))
  await waitFor(() => expect(transferLink().textContent).toMatch(/3 running · 1 waiting · 1 paused.*3 need you · 8 failed/))
  expect(transferLink().getAttribute('href')).toBe('/transfers')
})

test('transfers that cannot be read are not reported as none', async () => {
  const fetch = vi.fn<typeof fake.fetch>((url, init) =>
    url === '/v1/transfers' ? Promise.resolve(new Response('{}', { status: 500 })) : fake.fetch(url, init),
  )
  store = new EngineStore({ session: memorySession(), fetch })
  await open()
  await waitFor(() => expect(transferLink().textContent).toBe('Transfers could not be read'))
})

test('warnings of the engine are shown until they are hidden, and stay in the list', async () => {
  const user = userEvent.setup()
  fake.info.warnings = ['The first one.', 'The second one.']
  fake.info.store = 'locked'
  await open()
  const strip = await screen.findByText('The connections are locked.')
  await user.click(screen.getByRole('button', { name: 'Hide' }))
  expect(strip.isConnected).toBe(false)
  await user.click(screen.getByRole('button', { name: '3 warnings' }))
  const dialog = screen.getByRole('dialog', { name: 'Warnings of the engine' })
  expect(within(dialog).getAllByRole('listitem').map((item) => item.textContent)).toEqual([
    'The connections are locked.',
    'The first one.',
    'The second one.',
  ])
  await user.click(within(dialog).getByRole('button', { name: 'Close' }))
  fake.info.warnings = ['The first one.', 'The second one.', 'A new one.']
  act(() => store.refresh())
  expect(await screen.findByText('A new one.')).toBeTruthy()
})

test('the colours follow the system until the user decides, and the choice is kept', async () => {
  const user = userEvent.setup()
  loadTheme()
  await open()
  expect(document.documentElement.dataset['theme']).toBeUndefined()
  await user.click(screen.getByRole('button', { name: 'Settings' }))
  await user.click(screen.getByRole('menuitemradio', { name: 'Dark colours' }))
  expect(document.documentElement.dataset['theme']).toBe('dark')
  delete document.documentElement.dataset['theme']
  loadTheme()
  expect(document.documentElement.dataset['theme']).toBe('dark')
  await user.click(screen.getByRole('button', { name: 'Settings' }))
  await user.click(screen.getByRole('menuitemradio', { name: 'Colours of the system' }))
  expect(document.documentElement.dataset['theme']).toBeUndefined()
})
