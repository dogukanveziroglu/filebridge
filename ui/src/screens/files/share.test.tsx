import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { file } from '../../fake/tree'
import { formatMoment } from '../../lib/format'
import { signedIn } from '../../test/engine'

const website = 'c_h8d3k6v9n2qs'
const day = 86_400_000

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(() => {
  vi.useRealTimers()
  store.stop()
})

function show(left = `${website}:`) {
  act(() => navigate('files', { left, right: 'local:srv' }, { replace: true }))
  render(
    <EngineProvider store={store}>
      <FilesScreen />
    </EngineProvider>,
  )
}

const connection = () => fake.connections.find(({ id }) => id === website)
const row = async (name: string) => within(await screen.findByRole('region', { name: 'Left pane' })).findByRole('row', { name: new RegExp(`^${name}`) })
const openMenu = async (name: string) => user.pointer({ keys: '[MouseRight]', target: await row(name) })
const dialog = () => screen.getByRole('dialog')
const button = (name: string) => within(dialog()).getByRole('button', { name })
const make = () => within(dialog()).findByRole('button', { name: 'Make link' })
const works = (name: string) => within(dialog()).getByRole('radio', { name })

/** Opens the dialog for a file, as a user does. */
async function share(name: string) {
  await openMenu(name)
  await user.click(screen.getByRole('menuitem', { name: 'Share…' }))
}

/** Asks for the end that the dialog promises. It changes with every minute. */
async function promises(end: () => number) {
  await waitFor(() => {
    const around = [0, 1_000, -1_000].map((by) => formatMoment(new Date(end() + by).toISOString()))
    const text = dialog().textContent
    expect(around.some((each) => text.includes(`can open the file, without signing in, until ${each}.`))).toBe(true)
  })
}

test('a link is made only after the sentence that says who can open the file and until when', async () => {
  show()
  await share('press kit.zip')
  expect(within(dialog()).getByRole('heading', { name: 'Share "press kit.zip"' })).toBeTruthy()
  const yes = await make()
  // Whoever still holds the key from the menu shares nothing.
  expect(document.activeElement).toBe(works('1 day'))
  await user.keyboard('{Enter}')
  expect(fake.links.list(null, null)).toEqual([])
  expect(within(dialog()).getAllByRole('radio')).toHaveLength(3)
  await promises(() => Date.now() + day)
  expect(dialog().textContent).toContain('Nobody can take this link back before that.')
  expect(dialog().textContent).toContain('The service can charge you for each download.')
  // Who hears the button hears the sentence.
  expect(document.getElementById(yes.getAttribute('aria-describedby') ?? '')?.textContent).toContain('Everybody who has this link')
  await user.click(works('7 days'))
  await promises(() => Date.now() + 7 * day)

  await user.click(yes)
  const link = within(dialog()).getByRole<HTMLTextAreaElement>('textbox', { name: 'Link' })
  const [made] = fake.links.list(null, null)
  expect(made).toMatchObject({ connection: website, path: 'press kit.zip' })
  expect(Date.parse(made?.ends ?? '')).toBeLessThanOrEqual(Date.now() + 7 * day)
  expect(link.value).toContain('press%20kit.zip?')
  await promises(() => Date.parse(made?.ends ?? ''))
  expect(dialog().textContent).toContain('nobody can show it again')

  // The button is the same one, and has the focus.
  expect(document.activeElement).toBe(button('Copy link'))
  await user.keyboard('{Enter}')
  await within(dialog()).findByText('The link was copied.')
  expect(await navigator.clipboard.readText()).toBe(link.value)
  vi.spyOn(navigator.clipboard, 'writeText').mockRejectedValue(new Error('not allowed'))
  await user.click(button('Copy link'))
  await within(dialog()).findByText(/It is selected now, so copy it yourself/)
  expect([link.selectionStart, link.selectionEnd]).toEqual([0, link.value.length])
  expect(fake.links.list(null, null)).toHaveLength(1)
  await user.click(within(dialog()).getByText('Close'))
  expect(screen.queryByRole('dialog')).toBeNull()

  await share('press kit.zip')
  await make()
  expect(dialog().textContent).toMatch(/A link to this file works already, until .*Nobody can show its address again/)
  expect(dialog().textContent).not.toContain('made-up')
})

test('the menu has it only for a file, and only where a link is possible', async () => {
  show()
  const item = () => screen.queryByRole('menuitem', { name: 'Share…' })
  await openMenu('assets')
  expect(item()).toBeNull()
  await user.keyboard('{Escape}')
  await openMenu('index.html')
  expect(item()?.getAttribute('aria-disabled')).toBeNull()
  await user.keyboard('{Escape}')
  await user.keyboard('{Control>}a{/Control}')
  await openMenu('index.html')
  expect(item()?.getAttribute('aria-disabled')).toBe('true')
  await user.keyboard('{Escape}')
  act(() => navigate('files', { left: 'local:home/user/Documents', right: 'local:srv' }))
  await openMenu('empty.txt')
  expect(item()).toBeNull()
})

test('what the engine refuses is said, and nothing can be made', async () => {
  show()
  const open = connection()
  if (!open) throw new Error('no bucket')
  // The key was taken out of the connection a moment ago.
  open.can = []
  await share('press kit.zip')
  expect((await within(dialog()).findByRole('alert')).textContent).toContain('This connection has no access key')
  expect(within(dialog()).queryByRole('button', { name: 'Make link' })).toBeNull()
  expect(within(dialog()).queryByRole('radio')).toBeNull()
})

test('a link that the service does not open is an error, and after a lost answer nobody says that nothing was shared', async () => {
  show()
  await share('press kit.zip')
  fake.links.refuses = payload('remote_denied', 'the service does not open "press kit.zip" through a link, so nothing is shared: the server says "Access Denied" (AccessDenied)')
  await user.click(await make())
  expect((await within(dialog()).findByRole('alert')).textContent).toContain('so nothing is shared: the server says "Access Denied"')
  expect(within(dialog()).queryByRole('textbox')).toBeNull()
  fake.links.refuses = null

  vi.spyOn(store.client, 'makeLink').mockImplementationOnce(async (id, body, signal) => {
    vi.restoreAllMocks()
    await store.client.makeLink(id, body, signal)
    fake.offline = true
    return store.client.makeLink(id, body, signal)
  })
  await user.click(await make())
  expect(await within(dialog()).findByText(/Perhaps the link was made all the same/)).toBeTruthy()
  expect(dialog().textContent).not.toContain('nothing is shared')
  fake.offline = false
  await user.click(await make())
  expect(await within(dialog()).findByRole('textbox', { name: 'Link' })).toBeTruthy()
  expect(dialog().textContent).not.toContain('Perhaps')
})

test('whoever closes the dialog before the answer gets no link, and none is made', async () => {
  show()
  await share('press kit.zip')
  const yes = await make()
  const asked = vi.spyOn(store.client, 'makeLink')
  fake.delay = 60_000
  await user.click(yes)
  expect(yes.getAttribute('aria-busy')).toBe('true')
  await user.click(works('7 days'))
  expect(works('1 day')).toHaveProperty('checked', true)
  await user.click(button('Cancel'))
  expect(screen.queryByRole('dialog')).toBeNull()
  await expect(asked.mock.results[0]?.value).rejects.toHaveProperty('name', 'AbortError')
  expect(fake.links.list(null, null)).toEqual([])
})

test('the address stays when the pane goes to another folder', async () => {
  show()
  await share('press kit.zip')
  await user.click(await make())
  const { value } = await within(dialog()).findByRole<HTMLTextAreaElement>('textbox', { name: 'Link' })
  act(() => navigate('files', { left: `${website}:assets`, right: 'local:srv' }))
  await row('asset-0001')
  expect(within(dialog()).getByRole<HTMLTextAreaElement>('textbox', { name: 'Link' }).value).toBe(value)
})

test('a link into the own network, with a temporary key, says both', async () => {
  const bucket = connection()
  if (!bucket) throw new Error('no bucket')
  Object.assign(bucket.options, { endpoint: { value: 'http://nas:9000' }, session_token: { set: true } })
  show()
  await share('press kit.zip')
  await make()
  expect(dialog().textContent).toContain('The link ends with it, and nobody knows when that is.')
  expect(dialog().textContent).not.toContain('charge')
  await user.click(await make())
  await within(dialog()).findByRole('textbox', { name: 'Link' })
  expect(dialog().textContent).toContain('This link only works inside of your network.')
  expect(dialog().textContent).toContain('Everybody on the way can read the file.')
  // On this computer nothing is on any way.
  Object.assign(bucket.options, { endpoint: { value: 'http://localhost:9000' } })
  const made = fake.links.make(website, { path: 'press kit.zip', opens: 'anyone', ends: new Date(Date.now() + day).toISOString() })
  expect(made.warnings).toEqual(['This link only works on this computer.'])
})

test('with a key that ends soon, no choice is longer than its life', async () => {
  const linksAt = store.client.linksAt.bind(store.client)
  vi.spyOn(store.client, 'linksAt').mockImplementation(async (...what) => {
    const found = await linksAt(...what)
    return { ...found, offer: { ...found.offer, longest: 5 * 3_600 + 600 } }
  })
  show()
  await share('press kit.zip')
  await make()
  const names = within(dialog()).getAllByRole('radio').map((each) => each.nextElementSibling?.textContent)
  expect(names).toEqual(['1 hour', '5 h 10 min, for as long as the key of this connection works'])
  expect(works('5 h 10 min, for as long as the key of this connection works')).toHaveProperty('checked', true)
  await promises(() => Date.now() + 5 * 3_600_000 + 600_000)
  await user.click(works('1 hour'))
  await promises(() => Date.now() + 3_600_000)
  // The engine has the last word about the end.
  const early = Date.now() + 1_200_000
  const makeLink = store.client.makeLink.bind(store.client)
  vi.spyOn(store.client, 'makeLink').mockImplementation(async (...what) => ({ ...(await makeLink(...what)), ends: new Date(early).toISOString() }))
  await user.click(await make())
  await within(dialog()).findByRole('textbox', { name: 'Link' })
  await promises(() => early)
})

test('a link that ends while the dialog is open does not work already', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] })
  user = userEvent.setup()
  const link = (seconds: number) =>
    fake.links.make(website, { path: 'index.html', kind: 'file', opens: 'anyone', ends: new Date(Date.now() + seconds * 1000).toISOString() })
  link(60)
  link(3_600)
  show()
  fireEvent.contextMenu(await row('index.html'))
  await user.click(screen.getByRole('menuitem', { name: 'Share…' }))
  await make()
  expect(dialog().textContent).toContain('2 links to this file work already, the last one until')
  act(() => void vi.advanceTimersByTime(65_000))
  expect(dialog().textContent).toContain('A link to this file works already, until')
  act(() => void vi.advanceTimersByTime(3_600_000))
  expect(dialog().textContent).not.toContain('already')
})

test('the end goes on with the time, and a file with a name that means harm is shown as it is', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] })
  user = userEvent.setup()
  const name = 'şarkı \u202egpj.exe'
  const tree = connection()?.tree
  tree?.children.set(name, file(12))
  show()
  fireEvent.contextMenu(await row('şarkı'))
  await user.click(screen.getByRole('menuitem', { name: 'Share…' }))
  await make()
  expect(within(dialog()).getByRole('heading', { name: 'Share "şarkı \\u202egpj.exe"' })).toBeTruthy()
  const before = Date.now()
  act(() => void vi.advanceTimersByTime(3 * 3_600_000))
  await promises(() => before + 3 * 3_600_000 + day)
  await user.click(await make())
  const { value } = await within(dialog()).findByRole<HTMLTextAreaElement>('textbox', { name: 'Link' })
  expect(value).toContain('%C5%9Fark%C4%B1%20%E2%80%AEgpj.exe')
  expect(Date.parse(fake.links.list(null, null)[0]?.ends ?? '')).toBeGreaterThan(before + 3 * 3_600_000 + day - 10_000)
})
