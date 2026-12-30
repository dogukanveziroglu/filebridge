import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import { FakeEngine } from '../../fake/engine'
import { memorySession } from '../../test/engine'
import { giveUp } from './giveUp'

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
/** What the page has sent to the drafts, without the looks at them. */
let sent: { route: string; body: unknown }[]

beforeEach(async () => {
  fake = new FakeEngine()
  sent = []
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => {
      if (init.method !== 'GET' && url.startsWith('/v1/drafts')) {
        const body: unknown = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
        sent.push({ route: `${init.method} ${url.replace(/d_\w+/, '*')}`, body })
      }
      return fake.fetch(url, init)
    },
    retryFirst: 5,
    retryMost: 20,
  })
  act(() => navigate('connections', {}))
  await store.signIn(fake.ticket())
})
afterEach(async () => {
  store.stop()
  // The messages outlive a page, and one of another test would prove nothing.
  for (const close of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(close)
})

const button = (name: string | RegExp) => screen.getByRole<HTMLButtonElement>('button', { name })
const heading = (name: string) => screen.findByRole('heading', { name })
const answers = () => sent.filter(({ route }) => route.endsWith('/answer')).map(({ body }) => (body as { answer: string }).answer)
const focused = () => document.activeElement?.textContent || document.activeElement?.closest('div')?.textContent

const open = () =>
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )

/** Fills in the form of a service, up to its first step. */
async function begin(type: string, label = 'My files') {
  act(() => navigate('connections', { add: type }))
  const page = open()
  await user.type(await screen.findByLabelText('Name (required)'), label)
  return page
}

const signInPage = () => screen.findByRole('link', { name: 'Open the sign-in page' })

/** The page looks at the draft at once, and not after a second. */
const look = () => act(() => void document.dispatchEvent(new Event('visibilitychange')))

function known(type: string) {
  const connection = fake.connections.find((each) => each.type === type)
  if (!connection) throw new Error(`the fake engine has no ${type}`)
  return connection
}

/** Does what a person does at the page of the service, and comes back. */
function browser(yes: boolean) {
  act(() => {
    fake.drafts.browser(yes)
    document.dispatchEvent(new Event('visibilitychange'))
  })
}

/** The same, with another window of filebridge that looks at it. */
async function endElsewhere() {
  const id = fake.drafts.ids.at(-1) ?? ''
  fake.drafts.browser(true)
  await store.client.draft(id)
}

async function saved(label: string) {
  const row = await screen.findByRole('listitem', { name: label })
  await within(row).findByText('Works')
  return fake.connections.find((each) => each.label === label)
}

test('a service with a sign-in: the page in the browser, and then it is saved and checked', async () => {
  await begin('dropbox')
  expect(screen.getByText(/^Next, you sign in to Dropbox in your browser\./)).toBeDefined()
  await user.click(button('Continue'))
  await heading('Sign in to Dropbox')
  const link = screen.getByRole('link', { name: 'Open the sign-in page' })
  expect(link.getAttribute('href')).toMatch(/^http:\/\/127\.0\.0\.1\/fake-sign-in\?service=dropbox&state=\w{32}$/)
  // The new tab can neither reach this page nor learn its address.
  expect(link.getAttribute('target')).toBe('_blank')
  expect(link.getAttribute('rel')).toBe('noopener noreferrer')
  expect(document.activeElement).toBe(link)
  const text = document.getElementById(link.getAttribute('aria-describedby') ?? '')?.textContent
  expect(text).toBe('The page of www.dropbox.com opens in a new tab. Come back here when it says that you can close it.')
  expect(screen.getByText('Waiting for your answer there…')).toBeDefined()
  expect(fake.connections.some(({ label }) => label === 'My files')).toBe(false)

  browser(true)
  expect(await saved('My files')).toMatchObject({ type: 'dropbox', options: { token: { set: true } } })
  expect(window.location.search).toBe('')
  expect(document.activeElement).toBe(screen.getByRole('listitem', { name: 'My files' }))
  expect(sent.map(({ route }) => route)).toEqual(['POST /v1/drafts'])
})

test('a browser on another computer: its last address is pasted', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  const link = await screen.findByRole('link', { name: 'Open the sign-in page' })
  await user.click(screen.getByText('The browser is on another computer than filebridge'))
  const field = screen.getByLabelText<HTMLInputElement>('Address')
  await user.click(button('Go on'))
  expect(screen.getByText('Paste the address here.')).toBeDefined()

  await user.type(field, link.getAttribute('href') ?? '')
  await user.click(button('Go on'))
  expect(screen.getByText(/^This is the address of the sign-in page\. Sign in there first/)).toBeDefined()
  expect(sent).toHaveLength(1)

  await user.clear(field)
  await user.type(field, 'http://localhost:53682/?code=x&state=other')
  await user.click(button('Go on'))
  expect(await screen.findByText('This is not the address of this sign-in; copy it again.')).toBeDefined()
  expect(document.activeElement).toBe(field)
  // It stays when the page looks at the draft again.
  const looks = vi.spyOn(store.client, 'draft')
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  await waitFor(() => expect(looks).toHaveBeenCalled())
  await act(() => looks.mock.results[0]?.value as Promise<unknown>)
  expect(field.getAttribute('aria-invalid')).toBe('true')

  await user.clear(field)
  await user.type(field, ` ${fake.drafts.lastAddress()}{Enter}`)
  await saved('My files')
  expect(sent.at(-1)).toEqual({ route: 'POST /v1/drafts/*/address', body: { step: 1, address: expect.stringMatching(/^http:/) } })
})

test('questions come one at a time, with words of our own and the note of the service', async () => {
  await begin('onedrive', 'Work')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  browser(true)
  await heading('Which files?')
  const group = screen.getByRole('radiogroup', { name: 'Which files?' })
  expect(group.getAttribute('aria-required')).toBe('true')
  expect(within(group).getAllByRole('radio')).toHaveLength(7)
  // Only what the engine takes is offered.
  expect(screen.queryByLabelText('Something else')).toBeNull()
  expect(document.activeElement).toBe(screen.getByLabelText('My OneDrive'))

  await user.click(screen.getByLabelText('Search for a SharePoint site'))
  await user.click(button('Continue'))
  const name = await screen.findByLabelText('Name of the site (required)')
  expect(document.activeElement).toBe(name)
  await user.keyboard('{Enter}')
  expect(screen.getByText('Fill this in.')).toBeDefined()
  await user.keyboard('abc{Enter}')
  expect((await screen.findByRole('alert')).textContent).toBe('Search for "abc" returned no results.')

  await user.click(screen.getByLabelText('Search for a SharePoint site'))
  await user.click(button('Continue'))
  await user.type(await screen.findByLabelText('Name of the site (required)'), 'market{Enter}')
  await user.click(await screen.findByLabelText(/^Marketing archive/))
  await user.click(button('Continue'))
  await heading('Which drive?')
  // Two with the same name show their ids.
  expect(screen.getAllByLabelText('Documents (business)').map((each) => document.getElementById(each.getAttribute('aria-describedby') ?? '')?.textContent)).toEqual([
    'b!fake-1',
    'b!fake-2',
  ])
  await user.click(screen.getByLabelText('Something else'))
  await user.type(screen.getByLabelText('Id of the drive (required)'), 'b!mine')
  await user.click(button('Continue'))
  expect(await saved('Work')).toMatchObject({ options: { drive_id: { value: 'b!mine' } } })
  expect(answers()).toEqual(['search', 'abc', 'search', 'market', 'contoso.example,2,b', 'b!mine'])
})

test('Google: a client id of one’s own is the normal way', async () => {
  await begin('drive')
  await user.click(button('Continue'))
  expect(screen.getByText('Enter a client id, or choose the shared one below.')).toBeDefined()
  expect(document.activeElement).toBe(screen.getByLabelText('Client ID'))
  expect(sent).toEqual([])
  expect(screen.getByRole('link', { name: 'how to make a client id' }).getAttribute('href')).toBe('https://rclone.org/drive/#making-your-own-client-id')
  await user.type(screen.getByLabelText('Client ID'), ' mine.example ')
  await user.type(screen.getByLabelText('Client secret'), 'hush')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  expect(sent[0]?.body).toMatchObject({ options: { client_id: 'mine.example', client_secret: 'hush' } })
  browser(true)
  await user.click(await screen.findByLabelText('A shared drive'))
  await user.click(button('Continue'))
  await user.click(await screen.findByLabelText('Projects 2026'))
  await user.click(button('Continue'))
  expect(await saved('My files')).toMatchObject({ options: { team_drive: { value: '0AFake2' } } })
})

test('Google: who has chosen the shared client id in the form is not asked again', async () => {
  await begin('drive')
  await user.type(screen.getByLabelText('Client ID'), 'half')
  await user.click(screen.getByRole('checkbox', { name: 'Use the shared one as long as it works' }))
  expect(screen.queryByLabelText('Client ID')).toBeNull()
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  expect(sent[0]?.body).toMatchObject({ options: {} })
  expect(answers()).toEqual(['true'])
})

test('Google: the key file of a service account needs no client id', async () => {
  await begin('drive')
  await user.type(screen.getByLabelText('Service account file'), '/keys/a.json')
  await user.click(button('Save and check'))
  await saved('My files')
  expect(answers()).toEqual([])
})

test('a wrong code is asked again, and a password is hidden while a code is not', async () => {
  await begin('seafile')
  await user.type(screen.getByLabelText('Address (required)'), 'https://files.example.com')
  await user.type(screen.getByLabelText('User name (required)'), 'me')
  await user.type(screen.getByLabelText('Password (required)'), 'pass')
  expect(button('Save and check')).toBeDefined()
  await user.click(screen.getByLabelText('Second factor (2FA)'))
  await user.click(button('Continue'))
  const code = await screen.findByLabelText<HTMLInputElement>('Code (required)')
  expect(code.type).toBe('text')
  expect(code.autocomplete).toBe('off')
  expect(document.getElementById(code.getAttribute('aria-describedby') ?? '')?.textContent).toBe('Your authenticator app shows it.')
  await user.keyboard('{Enter}')
  expect(answers()).toEqual([]) // rclone gets lost after an empty code
  await user.keyboard('111{Enter}')
  await heading('The sign-in did not work. Do you want to try again?')
  expect(screen.getByText(/Authentication failed: 400 Bad Request/)).toBeDefined()
  await user.click(button('Continue'))
  await user.type(await screen.findByLabelText('Code (required)'), '222{Enter}')
  await saved('My files')
  expect(answers()).toEqual(['111', 'true', '222'])
})

test('what a service says at the very end is shown', async () => {
  fake.drafts.scripts['drive'] = function* () {
    yield 'sign_in'
    return { note: 'No Shared Drives found in your account' }
  }
  await begin('drive')
  await user.click(screen.getByRole('checkbox', { name: 'Use the shared one as long as it works' }))
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  browser(true)
  await saved('My files')
  expect(screen.getByText('“My files” was saved, but Google Drive says: No Shared Drives found in your account.')).toBeDefined()
})

test('an answer from the form is given once, and not again and again', async () => {
  fake.drafts.scripts['drive'] = function* () {
    for (;;) yield { name: 'config_shared_client_id', title: 'Shared?', kind: 'yes_no' }
  }
  await begin('drive')
  await user.click(screen.getByRole('checkbox', { name: 'Use the shared one as long as it works' }))
  await user.click(button('Continue'))
  await heading('Do you want to use the shared client id of rclone?')
  expect(answers()).toEqual(['true'])
})

test('a question that nobody here knows shows the words of the service', async () => {
  fake.drafts.scripts['dropbox'] = function* () {
    yield { name: 'config_new', title: 'Name of the vault', help: 'As in the app.\nNot the id.', secret: true, required: false }
    return {}
  }
  await begin('dropbox')
  await user.click(button('Continue'))
  await heading('Name of the vault')
  expect(screen.getByText(/As in the app\.\s+Not the id\./)).toBeDefined()
  expect(screen.getByLabelText<HTMLInputElement>('Answer').type).toBe('password')
})

test('a service that says no: try again, or go back to what was entered', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  const before = screen.getByRole('link', { name: 'Open the sign-in page' }).getAttribute('href')
  browser(false)
  await heading('Dropbox did not let you in')
  expect(screen.getByText('The user said no.')).toBeDefined()
  expect(screen.getByText('Nothing was saved.')).toBeDefined()
  expect(document.activeElement).toBe(button('Try again'))
  await user.click(button('Try again'))
  const link = await screen.findByRole('link', { name: 'Open the sign-in page' })
  expect(link.getAttribute('href')).not.toBe(before)

  await user.click(button('Back to the settings'))
  expect((await screen.findByLabelText<HTMLInputElement>('Name (required)')).value).toBe('My files')
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  await user.click(button('Continue'))
  await user.click(await screen.findByRole('button', { name: 'Cancel' }))
  await screen.findByRole('listitem', { name: 'This computer' })
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  expect(fake.connections.some(({ label }) => label === 'My files')).toBe(false)
})

test('leaving the page gives the sign-in up, but a look at another screen does not', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  act(() => navigate('files'))
  const pane = await screen.findByRole('region', { name: 'Left pane' })
  act(() => pane.querySelector('button')?.focus())
  const before = document.activeElement
  act(() => navigate('connections'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  // It had the focus once, and does not take it away again.
  expect(document.activeElement).not.toBe(screen.getByRole('link', { name: 'Open the sign-in page' }))
  expect(before).not.toBe(document.body)
  expect(fake.drafts.ids).toHaveLength(1)
  // As the back button of the browser does it. Else a click in the other tab would still save the connection.
  act(() => navigate('connections', {}))
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
})

test('who cancels too late learns that the connection is there', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  await endElsewhere() // the page does not know it yet
  await user.click(button('Cancel'))
  expect(await screen.findByText(/^The sign-in was complete already, so it counts/)).toBeDefined()
  expect(await screen.findByRole('listitem', { name: 'My files' })).toBeDefined()
})

test('a service that is too busy has refused nobody', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  act(() => fake.drafts.busy())
  await heading('Dropbox cannot sign you in right now')
  expect(screen.getByText(/^The service has no time at the moment/)).toBeDefined()
  expect(document.activeElement).toBe(button('Try again'))
})

test('a question that has waited too long says so, and nothing about another window', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  browser(true)
  await heading('Which files?')
  act(() => fake.drafts.expire())
  await user.click(button('Continue'))
  await heading('There was no answer in time')
  expect(screen.getByText('Nobody has answered for 15 minutes.')).toBeDefined()
  expect(screen.queryByText('This step is over already')).toBeNull()
})

test('leaving while the engine is still busy gives the sign-in up too', async () => {
  await begin('dropbox')
  fake.delay = 40
  await user.click(button('Continue'))
  act(() => navigate('connections', {}))
  await waitFor(() => expect(sent.map(({ route }) => route)).toEqual(['POST /v1/drafts', 'DELETE /v1/drafts/*']))
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
})

test('the port of the way back can belong to another program', async () => {
  fake.drafts.portTaken = true
  await begin('dropbox')
  await user.click(button('Continue'))
  await heading('The sign-in cannot begin')
  // The form is still there, and no draft.
  expect(screen.getByLabelText<HTMLInputElement>('Name (required)').value).toBe('My files')
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  expect(screen.getByText(/^The port 53682 is in use by another program/)).toBeDefined()
  expect(screen.getByText('Nothing was saved, and what you have entered is still here.')).toBeDefined()
  fake.drafts.portTaken = false
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
})

test('nobody has answered for too long, and later the engine has forgotten it', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  act(() => fake.drafts.expire())
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  await heading('There was no answer in time')
  await user.click(button('Try again'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })

  fake.drafts.forget()
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  await heading('This sign-in is over')
  await user.click(button('Start again'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  expect(sent.filter(({ route }) => route === 'POST /v1/drafts').map(({ body }) => body)).toHaveLength(2)
  browser(true)
  await heading('Which files?')
})

test('whoever goes back to the settings while a new sign-in begins stays there', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  fake.drafts.forget()
  look()
  await heading('This sign-in is over')
  const create = store.client.createDraft.bind(store.client)
  let goOn = () => {}
  const made = new Promise<void>((resolve) => (goOn = resolve))
  vi.spyOn(store.client, 'createDraft').mockImplementationOnce(async (...what) => {
    const draft = await create(...what)
    await made
    return draft
  })
  await user.click(button('Start again'))
  await waitFor(() => expect(fake.drafts.ids).toHaveLength(1))
  await user.click(button('Back to the settings'))
  await screen.findByLabelText('Name (required)')
  goOn()
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  expect(screen.getByLabelText('Name (required)')).toBeDefined()
  expect(new URLSearchParams(window.location.search).get('draft')).toBeNull()
})

test('a step that another window has answered leads to the next one', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  browser(true)
  await user.click(await screen.findByLabelText('Search for a SharePoint site'))
  await store.client.answerDraft(fake.drafts.ids[0] ?? '', { step: 2, answer: 'url' })
  await user.click(button('Continue'))
  await heading('What is the address of the site?')
  expect(screen.getByRole('alert').textContent).toContain('This step is over already')
})

test('if only the answer is lost, the page finds out what became of it', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  browser(true)
  await heading('Which files?')
  const answerDraft = store.client.answerDraft.bind(store.client)
  vi.spyOn(store.client, 'answerDraft').mockImplementationOnce(async (...what) => {
    await answerDraft(...what)
    throw new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  })
  await user.click(button('Continue'))
  await heading('Which drive?')
  expect(screen.queryByRole('alert')).toBeNull()
})

test('while the service is asked, the question stays and cannot be answered twice', async () => {
  await begin('onedrive')
  fake.drafts.pause = 30
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  browser(true)
  await heading('Which files?')
  fake.drafts.pause = 1e6
  await user.click(button('Continue'))
  await waitFor(() => expect(button('Continue').getAttribute('aria-busy')).toBe('true'))
  await user.click(button('Continue'))
  expect(answers()).toEqual(['onedrive'])
  expect(screen.getByRole('heading', { name: 'Which files?' })).toBeDefined()
  await user.click(button('Cancel'))
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
})

test('a page that is not safe is no link, and an own server needs a yes', async () => {
  await begin('dropbox')
  const { page } = fake.drafts
  for (const url of ['http://evil.example/', 'javascript:alert(1)', 'nonsense']) {
    fake.drafts.page = url
    await user.click(button('Continue'))
    await heading('This sign-in page cannot be opened')
    expect(screen.queryByRole('link', { name: 'Open the sign-in page' })).toBeNull()
    await user.click(button('Back to the settings'))
    await screen.findByLabelText('Name (required)')
  }
  // Also if only the server for the token is another one: the page is the right one then.
  fake.drafts.page = page
  await user.click(button(/^Advanced settings/))
  await user.type(screen.getByLabelText('Token URL'), 'https://evil.example/token')
  await user.click(button('Continue'))
  await heading('This connection brings its own sign-in server')
  const notice = screen.getByRole('alert')
  expect(notice.textContent).toContain('The page of the sign-in is at www.dropbox.com.')
  expect(screen.queryByRole('link', { name: 'Open the sign-in page' })).toBeNull()
  expect(screen.queryByText('The browser is on another computer than filebridge')).toBeNull()
  // A second Enter from the form agrees to nothing.
  expect(document.activeElement).toBe(notice)
  await user.keyboard('{Enter}')
  expect(screen.queryByRole('link', { name: 'Open the sign-in page' })).toBeNull()
  await user.click(button('I know this server'))
  expect(document.activeElement).toBe(screen.getByRole('link', { name: 'Open the sign-in page' }))
})

test('every server that gets something of the sign-in is named', async () => {
  await begin('dropbox')
  await user.click(button(/^Advanced settings/))
  await user.type(screen.getByLabelText('Auth URL'), 'https://one.example/auth')
  await user.type(screen.getByLabelText('Token URL'), 'https://two.example/token')
  await user.click(button('Continue'))
  await heading('This connection brings its own sign-in server')
  expect(within(screen.getByRole('alert')).getAllByRole('listitem').map((each) => each.textContent)).toEqual(['one.example', 'two.example'])
  expect(button('I know these servers')).toBeDefined()
})

test('a sign-in that has ended is made again, and the connection stays the same', async () => {
  const work = fake.connections.find(({ type }) => type === 'onedrive')
  if (!work) throw new Error('the fake engine has no OneDrive')
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const row = await screen.findByRole('listitem', { name: work.label })
  await user.click(within(row).getByRole('button', { name: `Check ${work.label}` }))
  await user.click(await within(row).findByRole('button', { name: 'Sign in again' }))
  // There is no password that one could enter.
  await heading(`Sign in again: ${work.label}`)
  expect(screen.getByText('Use the same account as before.').parentElement?.textContent).toContain('filebridge cannot see which one it is')
  expect(sent).toEqual([]) // an address alone begins nothing
  const note = document.getElementById(button('Continue').getAttribute('aria-describedby') ?? '')
  expect(note?.textContent).toContain('Use the same account as before.')
  await user.click(button('Continue'))
  await heading('Sign in to Microsoft OneDrive')
  expect(screen.queryByRole('button', { name: 'Back to the settings' })).toBeNull()
  browser(false)
  await screen.findByText('The sign-in is as it was before.')
  await user.click(button('Try again'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  browser(true)
  expect((await saved(work.label))?.id).toBe(work.id)
  expect(sent[0]).toEqual({ route: 'POST /v1/drafts', body: { connection: work.id } })
  expect(focused()).toContain(work.label)
})

test('a service that has a password too offers both', async () => {
  const work = fake.connections.find(({ type }) => type === 'onedrive')
  if (!work) throw new Error('the fake engine has no OneDrive')
  work.type = 'pikpak'
  work.options = { user: { value: 'me' }, pass: { set: true }, token: { set: true } }
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const row = await screen.findByRole('listitem', { name: work.label })
  await user.click(within(row).getByRole('button', { name: `Check ${work.label}` }))
  expect(await within(row).findByRole('button', { name: 'Sign in again' })).toBeDefined()
  await user.click(within(row).getByRole('button', { name: 'Enter a new password' }))
  expect(await screen.findByRole('dialog', { name: `Change the sign-in of “${work.label}”` })).toBeDefined()
})

test('a sign-in of a connection that is not there any more', async () => {
  act(() => navigate('connections', { sign_in: 'c_gone' }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await heading('This connection does not exist any more')
  await user.click(button('All connections'))
  expect(await screen.findByRole('listitem', { name: 'This computer' })).toBeDefined()
})

test('who has come from Files goes back there after the sign-in, and the folder is read again', async () => {
  const work = known('onedrive')
  act(() => navigate('files', { left: `${work.id}:`, right: 'local:srv' }))
  open()
  const left = await screen.findByRole('region', { name: 'Left pane' })
  await user.click(await within(left).findByRole('button', { name: 'Sign in again' }))
  await heading(`Sign in again: ${work.label}`)
  const steps = window.history.length
  await user.click(button('Continue'))
  await signInPage()
  browser(true)
  await waitFor(() => expect(window.location.pathname + window.location.search).toBe(`/files?left=${encodeURIComponent(`${work.id}:`)}&right=local%3Asrv`))
  expect(await within(left).findByText('Offers')).toBeDefined()
  expect(screen.getByText(`You are signed in to “${work.label}”.`)).toBeDefined()
  // The back button never leads to the page of a sign-in that is over.
  expect(window.history.length).toBe(steps)
  act(() => navigate('connections'))
  expect(window.location.search).toBe('')
})

test('who cancels a sign-in from Files is back there, but not if they have gone on by themselves', async () => {
  const work = known('onedrive')
  act(() => navigate('connections', { sign_in: work.id, from: 'files' }))
  open()
  await user.click(await screen.findByRole('button', { name: 'Cancel' }))
  expect(window.location.pathname).toBe('/files')

  act(() => navigate('connections', { sign_in: work.id, from: 'files' }))
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await signInPage()
  let read = () => {}
  const wait = new Promise<void>((resolve) => (read = resolve))
  const connection = store.client.connection.bind(store.client)
  const slow = vi.spyOn(store.client, 'connection').mockImplementation((id) => wait.then(() => connection(id)))
  browser(true)
  await waitFor(() => expect(slow).toHaveBeenCalled())
  act(() => navigate('transfers', {}))
  await act(async () => read())
  await screen.findByText(`You are signed in to “${work.label}”.`)
  expect(window.location.pathname).toBe('/transfers')
})

test('a sign-in from Files that is over leads to the list, because the connection has to be checked', async () => {
  const work = known('onedrive')
  act(() => navigate('connections', { sign_in: work.id, draft: 'd_old', from: 'files' }))
  open()
  await heading('This sign-in is over')
  await user.click(button('All connections'))
  expect(window.location.pathname + window.location.search).toBe('/connections')
  await waitFor(() => expect(focused()).toContain(work.label))
})

test('what a service needs before its sign-in is asked for in the form', async () => {
  await begin('zoho')
  await user.click(button('Continue'))
  const region = screen.getByLabelText('Region (required)')
  expect(document.activeElement).toBe(region)
  expect(sent).toEqual([])
  await user.selectOptions(region, 'eu')
  await user.click(button('Continue'))
  await signInPage()
  expect(sent[0]?.body).toMatchObject({ options: { region: 'eu' } })
})

test('while the engine cannot be reached the page says so, and it goes on by itself', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  const lost = new EngineError({ code: 'remote_timeout', message: 'too busy', retryable: true })
  vi.spyOn(store.client, 'draft').mockRejectedValueOnce(lost)
  act(() => void document.dispatchEvent(new Event('visibilitychange')))
  expect(await screen.findByText('Too busy.')).toBeDefined()
  browser(true)
  await saved('My files')
})

test('after a minute there is a word about services that show an error themselves', async () => {
  await begin('dropbox')
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    const quick = userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) })
    await quick.click(button('Continue'))
    await screen.findByRole('link', { name: 'Open the sign-in page' })
    expect(screen.queryByText(/Does the page of the service show an error/)).toBeNull()
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(screen.getByText(/Does the page of the service show an error/).textContent).toBe(
      // Right for those who have entered one already, too.
      'Does the page of the service show an error? Then it probably refuses the client id. Go back to the settings to check the one that you have entered, or to enter one of your own.',
    )
  } finally {
    vi.useRealTimers()
  }
})

test('a page that is loaded again goes on with the sign-in, and so does the next question', async () => {
  const page = await begin('onedrive')
  await user.click(button('Continue'))
  await signInPage()
  expect(window.location.search).toBe(`?add=onedrive&draft=${fake.drafts.ids[0]}`)
  page.unmount()
  const next = open()
  await signInPage()
  browser(true)
  await heading('Which files?')
  next.unmount()
  open()
  await heading('Which files?')
  await user.click(button('Continue'))
  await heading('Which drive?')
  await user.click(button('Continue'))
  expect(await saved('My files')).toMatchObject({ options: { drive_type: { value: 'business' } } })
  expect(window.location.search).toBe('')
  expect(sent.map(({ route }) => route)).toEqual(['POST /v1/drafts', 'POST /v1/drafts/*/answer', 'POST /v1/drafts/*/answer'])
})

test('a page that is loaded again after the end shows the connection, and not an empty form', async () => {
  const page = await begin('dropbox')
  await user.click(button('Continue'))
  await signInPage()
  page.unmount()
  fake.drafts.browser(true)
  open()
  await saved('My files')
  expect(fake.connections.filter(({ label }) => label === 'My files')).toHaveLength(1)
})

test('the back button leads to what was entered, and gives the sign-in up', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await signInPage()
  const [draft = ''] = fake.drafts.ids
  act(() => navigate('connections', { add: 'dropbox' }, { replace: true })) // what the browser does with the address
  expect((await screen.findByLabelText<HTMLInputElement>('Name (required)')).value).toBe('My files')
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  // And the way forward leads to a draft that is over.
  act(() => navigate('connections', { add: 'dropbox', draft }, { replace: true }))
  await heading('This sign-in is over')
  expect(screen.getByRole('alert').textContent).toContain('It was given up, it took too long, it was ended in another window, or filebridge was started again.')
  await user.click(button('Start again'))
  await signInPage()
  expect(sent.filter(({ route }) => route === 'POST /v1/drafts').map(({ body }) => body)).toMatchObject([{ label: 'My files' }, { label: 'My files' }])
  // The address says which one is meant.
  act(() => navigate('connections', { add: 'dropbox', draft: 'd_other' }))
  await heading('This sign-in is over')
})

test('who comes back too late learns that the connection is there', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await signInPage()
  act(() => navigate('files'))
  await endElsewhere()
  fake.drafts.forget()
  act(() => navigate('connections'))
  await heading('This sign-in is over')
  const notice = screen.getByRole('alert')
  expect(notice.textContent).toContain('“My files” is saved.')
  // Files knows it too.
  await waitFor(() => expect(store.getState().connections.data?.some(({ label }) => label === 'My files')).toBe(true))
  expect(document.activeElement).toBe(notice)
  expect(screen.queryByRole('button', { name: 'Start again' })).toBeNull()
  await user.click(button('All connections'))
  expect(await screen.findByRole('listitem', { name: 'My files' })).toBeDefined()
})

test('nobody is told that nothing was saved if nobody knows it', async () => {
  // Another connection with this name was there before, and says nothing about this one.
  const { type } = known('onedrive')
  await begin(type, 'Work files')
  await user.click(button('Continue'))
  await signInPage()
  fake.drafts.forget()
  look()
  await heading('This sign-in is over')
  expect(screen.getByRole('alert').textContent).toContain('the connection can be in the list. Look there before you start again.')
  expect(screen.getByRole('main').textContent).not.toMatch(/Nothing was saved|is saved\./)
})

test('after a reload in the middle, the connection that did not work stays, and the user is told so', async () => {
  const page = await begin('dropbox')
  vi.spyOn(store.client, 'check').mockRejectedValueOnce(new EngineError({ code: 'remote_error', message: 'no such folder', retryable: false }))
  await user.click(button('Continue'))
  await signInPage()
  browser(true)
  await user.click(await screen.findByRole('button', { name: 'Change the settings' }))
  await heading('Saving replaces “My files”')
  await user.click(button('Continue'))
  await signInPage()
  page.unmount()
  open()
  await signInPage()
  browser(true)
  expect(await screen.findByText('The new connection was saved, and the old “My files” is still there. Delete it if you do not need it any more.')).toBeDefined()
  expect(fake.connections.filter(({ label }) => label === 'My files')).toHaveLength(2)
})

test('a sign-in that was seen elsewhere and is forgotten gives its connection the note of the old one, which stays', async () => {
  const check = vi.spyOn(store.client, 'check')
  check.mockRejectedValueOnce(new EngineError({ code: 'remote_error', message: 'no such folder', retryable: false }))
  await begin('dropbox')
  await user.click(button('Continue'))
  await signInPage()
  browser(true)
  await user.click(await screen.findByRole('button', { name: 'Change the settings' }))
  await heading('Saving replaces “My files”')
  const old = fake.connections.find(({ label }) => label === 'My files')
  if (!old) throw new Error('there is no connection to replace')
  Object.assign(old, { note: 'The door code', groups: ['Attic'] })
  await user.click(button('Continue'))
  await signInPage()
  act(() => navigate('transfers'))
  await endElsewhere()
  fake.drafts.forget()
  act(() => navigate('connections'))
  await heading('This sign-in is over')
  await screen.findByText('“My files” is saved. You find it in the list of your connections.')
  // It has the same name and has come since, and that is no proof, so nothing is deleted for it.
  await screen.findByText('The new connection was saved, and the old “My files” is still there. Delete it if you do not need it any more.')
  const both = fake.connections.filter(({ label }) => label === 'My files')
  const found = both.find(({ id }) => id !== old.id)
  expect(both).toHaveLength(2)
  expect(found).toMatchObject({ note: 'The door code', groups: ['Attic'] })
  // The page stays, and the new one is checked.
  expect(screen.getByRole('heading', { name: 'This sign-in is over' })).toBeDefined()
  expect(check.mock.calls.map(([id]) => id)).toEqual([old.id, found?.id])
  await user.click(button('All connections'))
  await waitFor(() => expect(screen.getAllByRole('listitem', { name: 'My files' })).toHaveLength(2))
})

test('a sign-in that is over when the page is loaded: only the settings can be entered again', async () => {
  act(() => navigate('connections', { add: 'dropbox', draft: 'd_old' }))
  open()
  await heading('This sign-in is over')
  // With the empty form of this page nothing could begin.
  expect(screen.queryByRole('button', { name: 'Start again' })).toBeNull()
  await user.click(button('Back to the settings'))
  await screen.findByLabelText('Name (required)')
  expect(window.location.search).toBe('?add=dropbox')
})

test('a new sign-in that ended while nobody looked is not called “as it was before”', async () => {
  const work = known('onedrive')
  act(() => navigate('connections', { sign_in: work.id }))
  open()
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await signInPage()
  act(() => navigate('files'))
  fake.drafts.browser(true)
  fake.drafts.forget()
  act(() => navigate('connections'))
  await heading('This sign-in is over')
  expect(screen.getByRole('alert').textContent).toContain('the connection can have the new sign-in. Check it before you start again.')
  expect(document.body.textContent).not.toContain('as it was before')
})

test('who cancels while the last answer is on its way learns that the connection is there', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await signInPage()
  browser(true)
  await heading('Which files?')
  await user.click(button('Continue'))
  await heading('Which drive?')
  const answerDraft = store.client.answerDraft.bind(store.client)
  let arrive = () => {}
  vi.spyOn(store.client, 'answerDraft').mockImplementationOnce(async (...what) => {
    const draft = await answerDraft(...what)
    await new Promise<void>((resolve) => (arrive = resolve))
    return draft
  })
  await user.click(button('Continue'))
  await waitFor(() => expect(fake.connections.some(({ label }) => label === 'My files')).toBe(true))
  await user.click(button('Cancel'))
  expect(await screen.findByRole('listitem', { name: 'My files' })).toBeDefined()
  arrive()
})

test('after a cancel the list is read again in any case', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await signInPage()
  const read = vi.spyOn(store.client, 'connections')
  await user.click(button('Cancel'))
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  await waitFor(() => expect(read).toHaveBeenCalled())
})

test('after a cancel the focus is where the way began', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await signInPage()
  await user.click(button('Cancel'))
  await waitFor(() => expect(document.activeElement).toBe(button('Add connection')))

  // Not on "Import", which was left without one before.
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(document.activeElement).toBe(button('Import')))
  await user.click(button('Add connection'))
  await screen.findByRole('heading', { name: 'New connection' })
  act(() => navigate('connections', {})) // the back button
  await screen.findByRole('listitem', { name: 'Work files' })
  expect(document.activeElement).not.toBe(button('Import'))
  await user.click(button('Sign in again to Work files'))
  await user.click(await screen.findByRole('button', { name: 'Cancel' }))
  const work = await screen.findByRole('listitem', { name: 'Work files' })
  await waitFor(() => expect(document.activeElement).toBe(work))
})

test('a new sign-in that is cancelled does not replace the old one', async () => {
  const work = known('onedrive')
  act(() => navigate('connections', { sign_in: work.id }))
  open()
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await signInPage()
  await user.click(button('Cancel'))
  await waitFor(() => expect(sent.at(-1)?.route).toBe('DELETE /v1/drafts/*'))
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  fake.drafts.browser(true) // too late, in the other tab
  expect(work.fails).toBeDefined()
})

test('a message about the engine goes away with its next answer', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await signInPage()
  await user.click(screen.getByText('The browser is on another computer than filebridge'))
  await user.type(screen.getByLabelText('Address'), fake.drafts.lastAddress())
  const lost = new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  vi.spyOn(store.client, 'draft').mockRejectedValue(lost)
  look()
  await screen.findByText('The engine cannot be reached')
  await user.click(button('Go on'))
  await heading('Which files?')
  expect(screen.queryByText('The engine cannot be reached')).toBeNull()
})

test('a slow service: who has chosen the shared client id in the form is not asked again', async () => {
  // Its first question comes with a look at the draft, and not with the answer to the form.
  const create = fake.drafts.create.bind(fake.drafts)
  fake.drafts.create = (body) => ({ ...create(body), state: 'working', question: null })
  await begin('drive')
  await user.click(screen.getByRole('checkbox', { name: 'Use the shared one as long as it works' }))
  await user.click(button('Continue'))
  await signInPage()
  expect(answers()).toEqual(['true'])
})

test('Google: a client id without its secret is noticed before the sign-in, but there are such ids', async () => {
  await begin('drive')
  expect(screen.getByText(/^When you sign in, Google warns that it has not checked the app\./)).toBeDefined()
  await user.type(screen.getByLabelText('Client ID'), 'mine.example')
  await user.click(button('Continue'))
  expect(screen.getByText(/^Google shows a secret with the client id/)).toBeDefined()
  expect(document.activeElement).toBe(screen.getByLabelText('Client secret'))
  expect(sent).toEqual([])
  await user.click(button('Continue'))
  await signInPage()
  expect(sent[0]?.body).toMatchObject({ options: { client_id: 'mine.example' } })
})

test('a new sign-in can bring another client id, and never the old secret with it', async () => {
  const work = known('onedrive')
  Object.assign(work.options, { client_id: { value: 'old-id' }, client_secret: { set: true } })
  act(() => navigate('connections', { sign_in: work.id }))
  open()
  await user.click(await screen.findByText('Sign in with another client id or secret'))
  const id = screen.getByLabelText<HTMLInputElement>('Client ID')
  expect(id.value).toBe('old-id')
  await user.clear(id)
  const secret = screen.getByLabelText('Client secret')
  const aboutSecret = () => document.getElementById(secret.getAttribute('aria-describedby') ?? '')?.textContent
  expect(aboutSecret()).toContain('Saved, not shown.')
  await user.type(id, 'new-id')
  expect(aboutSecret()).toContain('The saved one belongs to the old client id and is not used with this one.')
  await user.type(secret, 'hush{Enter}')
  await signInPage()
  const first = { route: 'POST /v1/drafts', body: { connection: work.id, options: { client_id: 'new-id', client_secret: 'hush' }, where: 'w_1' } }
  expect(sent).toEqual([first])
  // If it is over, it begins again with the same.
  fake.drafts.forget()
  look()
  await user.click(await screen.findByRole('button', { name: 'Start again' }))
  await signInPage()
  expect(sent.filter(({ route }) => route === first.route)).toEqual([first, first])
  browser(true)
  expect((await saved(work.label))?.options['client_id']).toEqual({ value: 'new-id' })
})

test('a new client id can come without a secret, and then the old one is gone', async () => {
  const work = known('onedrive')
  Object.assign(work.options, { client_id: { value: 'old-id' }, client_secret: { set: true } })
  act(() => navigate('connections', { sign_in: work.id }))
  open()
  await user.click(await screen.findByText('Sign in with another client id or secret'))
  const id = screen.getByLabelText<HTMLInputElement>('Client ID')
  await user.clear(id)
  await user.type(id, 'public-id{Enter}')
  await signInPage()
  expect(sent).toEqual([{ route: 'POST /v1/drafts', body: { connection: work.id, options: { client_id: 'public-id' }, where: 'w_1' } }])
  browser(true)
  const { options } = (await saved(work.label)) ?? {}
  expect(options).toMatchObject({ client_id: { value: 'public-id' }, token: { set: true } })
  expect(options).not.toHaveProperty('client_secret')
})

test('what is wrong with a new client id is shown also if its fields were closed', async () => {
  act(() => navigate('connections', { sign_in: known('onedrive').id }))
  open()
  const title = await screen.findByText('Sign in with another client id or secret')
  await user.click(title)
  await user.type(screen.getByLabelText('Client secret'), 'hush')
  const box = title.closest('details')
  for (const _ of ['at first', 'and once more']) {
    await user.click(title)
    expect(box?.open).toBe(false)
    await user.click(button('Continue'))
    expect(box?.open).toBe(true)
    expect(document.activeElement).toBe(screen.getByLabelText('Client ID'))
    expect(screen.getByText('Enter the client id that belongs to the secret.')).toBeDefined()
  }
  expect(sent).toEqual([])
})

test('a client id that has stopped working: the button asks for another one', async () => {
  const photos = known('drive')
  open()
  const row = await screen.findByRole('listitem', { name: photos.label })
  await user.click(within(row).getByRole('button', { name: `Check ${photos.label}` }))
  await within(row).findByText('The service does not accept the client id')
  // The same client id again would only be refused once more.
  expect(within(row).queryByText('Sign in again')).toBeNull()
  expect(within(row).getByText('The connection stays the same, and transfers that wait for it go on afterwards.')).toBeDefined()
  await user.click(within(row).getByRole('button', { name: 'Sign in with another client id' }))
  await heading(`Sign in again: ${photos.label}`)
  const id = await screen.findByLabelText<HTMLInputElement>('Client ID')
  expect(id.closest('details')?.open).toBe(true)
  expect(document.activeElement).toBe(id)
  // rclone says that one leaves it blank, and nothing would change then.
  await user.click(button('More about: Client ID'))
  expect(document.getElementById(id.getAttribute('aria-describedby') ?? '')?.textContent).not.toMatch(/blank/i)
  await user.click(button('Continue'))
  expect(screen.getByText('Enter another client id, or the new secret of this one.')).toBeDefined()
  expect(sent).toEqual([])
  await user.clear(id)
  await user.type(id, 'mine.example')
  await user.type(screen.getByLabelText('Client secret'), 'hush{Enter}')
  await signInPage()
  browser(true)
  expect((await saved(photos.label))?.options['client_id']).toEqual({ value: 'mine.example' })
})

test('if the service refuses the client id at the end of a new sign-in, the way leads to another one', async () => {
  const photos = known('drive')
  act(() => navigate('connections', { sign_in: photos.id }))
  open()
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await signInPage()
  browser(true)
  await heading('The service does not accept the client id')
  expect(screen.getByText('The sign-in is as it was before.')).toBeDefined()
  expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull()
  await user.click(button('Enter another client id'))
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText('Client ID')))
  expect(window.location.search).toBe(`?sign_in=${photos.id}&client=new`)
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
})

test('Google: a new client id without a secret is only a warning', async () => {
  const drive = known('onedrive')
  Object.assign(drive, { type: 'google photos', options: { token: { set: true } } })
  act(() => navigate('connections', { sign_in: drive.id }))
  open()
  await user.click(await screen.findByText('Sign in with another client id or secret'))
  await user.type(screen.getByLabelText('Client secret'), 'hush{Enter}')
  expect(document.activeElement).toBe(screen.getByLabelText('Client ID'))
  await user.clear(screen.getByLabelText('Client secret'))
  await user.type(screen.getByLabelText('Client ID'), 'mine{Enter}')
  expect(screen.getByText(/^Google shows a secret with the client id/)).toBeDefined()
  expect(sent).toEqual([])
  await user.click(button('Continue'))
  await signInPage()
  expect(sent[0]?.body).toEqual({ connection: drive.id, options: { client_id: 'mine' }, where: 'w_1' })
})

/** A connection that has a password and wants a code after a new one. */
function withSecondFactor() {
  const nas = known('onedrive')
  Object.assign(nas, { type: 'seafile', fails: ['remote_auth_failed', 'the password is wrong'] })
  nas.options = { url: { value: 'https://files.example.com' }, user: { value: 'me' }, pass: { set: true }, '2fa': { value: 'True' } }
  return nas
}

async function enterPassword(label: string, password: string) {
  await user.click(await screen.findByRole('button', { name: `Change the sign-in of ${label}` }))
  const dialog = await screen.findByRole('dialog', { name: `Change the sign-in of “${label}”` })
  await user.type(await within(dialog).findByLabelText('Password'), `${password}{Enter}`)
}

test('a new password that needs a code: the questions come, and the connection stays the same', async () => {
  const nas = withSecondFactor()
  open()
  await enterPassword(nas.label, ' new one ')
  await heading('What is the code of your second factor?')
  expect(screen.getByRole('heading', { name: `Sign in again: ${nas.label}` })).toBeDefined()
  expect(sent).toEqual([{ route: 'POST /v1/drafts', body: { connection: nas.id, options: { pass: ' new one ' }, where: 'w_1' } }])
  expect(document.body.innerHTML).not.toContain('new one')

  // If it is over, it begins again with the new password and not with the old one.
  fake.drafts.forget()
  await user.type(screen.getByLabelText('Code (required)'), '1{Enter}')
  await heading('This sign-in is over')
  await user.click(button('Start again'))
  await user.type(await screen.findByLabelText('Code (required)'), '1{Enter}')
  expect(sent.filter(({ route }) => route === 'POST /v1/drafts').at(-1)?.body).toEqual({ connection: nas.id, options: { pass: ' new one ' }, where: 'w_1' })
  await heading('The sign-in did not work. Do you want to try again?')
  await user.click(button('Continue'))
  await user.type(await screen.findByLabelText('Code (required)'), '2{Enter}')
  expect((await saved(nas.label))?.id).toBe(nas.id)
})

test('a page that does not know the new password any more does not begin with the old one', async () => {
  const nas = withSecondFactor()
  const page = open()
  await enterPassword(nas.label, 'new one')
  await heading('What is the code of your second factor?')
  page.unmount()
  open()
  await heading('What is the code of your second factor?')
  fake.drafts.forget()
  await user.type(screen.getByLabelText('Code (required)'), '1{Enter}')
  await user.click(await screen.findByRole('button', { name: 'Start again' }))
  await screen.findByText('Use the same account as before.')
  expect(sent.filter(({ route }) => route === 'POST /v1/drafts')).toHaveLength(1)
})

test('the new key of a service account needs no sign-in', async () => {
  const drive = known('onedrive')
  drive.type = 'drive'
  drive.options = { service_account_credentials: { set: true } }
  open()
  await user.click(await screen.findByRole('button', { name: `Change the sign-in of ${drive.label}` }))
  const dialog = await screen.findByRole('dialog')
  await user.type(await within(dialog).findByLabelText('Service account credentials'), 'new key{Enter}')
  expect((await saved(drive.label))?.id).toBe(drive.id)
  expect(sent).toEqual([{ route: 'POST /v1/drafts', body: { connection: drive.id, options: { service_account_credentials: 'new key' }, where: 'w_1' } }])
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(window.location.search).toBe('')
})

test('a key in a file is not changed here, and the dialog says where', async () => {
  const drive = known('onedrive')
  Object.assign(drive, { type: 'drive', options: { service_account_file: { value: '/keys/a.json' } } })
  open()
  await user.click(await screen.findByRole('button', { name: `Change the sign-in of ${drive.label}` }))
  expect(await screen.findByText(/If its key is in a file, put the new one there/)).toBeDefined()
})

test('what the service refuses at once stays in the dialog', async () => {
  const nas = withSecondFactor()
  const create = fake.drafts.create.bind(fake.drafts)
  const error = { code: 'remote_auth_failed', message: 'the password is wrong', retryable: false } as const
  fake.drafts.create = (body) => ({ ...create(body), state: 'failed', question: null, error })
  open()
  await enterPassword(nas.label, 'typo')
  expect(await within(screen.getByRole('dialog')).findByText('The password is wrong.')).toBeDefined()
  expect(within(screen.getByRole('dialog')).getByLabelText<HTMLInputElement>('Password').value).toBe('typo')
  // There can be only eight of them.
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
})

test('spaces belong to a password, and an answer that is not needed can be empty', async () => {
  fake.drafts.scripts['dropbox'] = function* () {
    yield { name: 'config_password', title: 'Password', secret: true }
    yield { name: 'config_new', title: 'Name of the vault', required: false }
    return {}
  }
  await begin('dropbox')
  await user.click(button('Continue'))
  await user.type(await screen.findByLabelText('Password (required)'), ' a b {Enter}')
  await screen.findByLabelText('Answer')
  await user.click(button('Continue'))
  await saved('My files')
  expect(answers()).toEqual([' a b ', ''])
})

const unreachable = () => new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })

/** Holds a request back until the test lets it go. */
function held(method: 'connection' | 'createDraft' | 'provider') {
  let go = () => {}
  const wait = new Promise<void>((resolve) => (go = resolve))
  const ask = store.client[method].bind(store.client) as (...what: unknown[]) => Promise<never>
  const spy = vi.spyOn(store.client, method).mockImplementationOnce(async (...what: unknown[]) => {
    await wait
    return ask(...what)
  })
  return { spy, go: () => act(async () => go()) }
}

/** A connection that signs in with its password, and wants no page in the browser for it. */
function withPassword() {
  const cloud = known('onedrive')
  Object.assign(cloud, { type: 'iclouddrive', fails: ['remote_auth_failed', 'the password is wrong'] })
  cloud.options = { apple_id: { value: 'me@example.com' }, password: { set: true }, trust_token: { set: true } }
  return cloud
}

test('a sign-in from Files that is cancelled does not count', async () => {
  const work = known('onedrive')
  act(() => navigate('files', { left: `${work.id}:`, right: 'local:srv' }))
  open()
  const left = await screen.findByRole('region', { name: 'Left pane' })
  await user.click(await within(left).findByRole('button', { name: 'Sign in again' }))
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await signInPage()
  await user.click(button('Cancel'))
  expect(window.location.pathname).toBe('/files')
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  fake.drafts.browser(true) // in the other tab
  expect(work.fails).toBeDefined()
})

test('a sign-in from Files that is cancelled while it still begins does not count, and does not come back', async () => {
  const work = known('onedrive')
  act(() => navigate('connections', { sign_in: work.id, from: 'files' }))
  open()
  const { spy, go } = held('createDraft')
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  expect(spy).toHaveBeenCalled()
  await user.click(button('Cancel'))
  expect(window.location.pathname).toBe('/files')
  // Whoever begins once more has another page, although its address is the same.
  act(() => navigate('connections', { sign_in: work.id, from: 'files' }))
  await screen.findByRole('button', { name: 'Continue' })
  await go()
  await waitFor(() => expect(sent.map(({ route }) => route)).toEqual(['POST /v1/drafts', 'DELETE /v1/drafts/*']))
  expect(fake.drafts.ids).toEqual([])
  expect(window.location.search).toBe(`?sign_in=${work.id}&from=files`)
})

test('the end of a sign-in takes nobody away from the page that they have gone to', async () => {
  const work = known('onedrive')
  act(() => navigate('connections', { sign_in: work.id }))
  open()
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await signInPage()
  const { spy, go } = held('connection')
  browser(true)
  await waitFor(() => expect(spy).toHaveBeenCalled())
  act(() => navigate('connections', { add: 'sftp' }))
  await user.type(await screen.findByLabelText('Name (required)'), 'typed')
  await go()
  await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === work.id)?.options['token']).toBeDefined())
  expect(window.location.search).toBe('?add=sftp')
  expect(screen.getByLabelText<HTMLInputElement>('Name (required)').value).toBe('typed')
})

test('the questions about a new password come only to somebody who still waits for them', async () => {
  const nas = withSecondFactor()
  open()
  const { spy, go } = held('createDraft')
  await enterPassword(nas.label, 'new one')
  await waitFor(() => expect(spy).toHaveBeenCalled())
  act(() => navigate('connections', { add: 'sftp' })) // the back button closes the dialog too
  await user.type(await screen.findByLabelText('Name (required)'), 'typed')
  await go()
  await waitFor(() => expect(sent.at(-1)?.route).toBe('DELETE /v1/drafts/*'))
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  expect(window.location.search).toBe('?add=sftp')
  expect(screen.getByLabelText<HTMLInputElement>('Name (required)').value).toBe('typed')
})

test('without the fields for another client id nothing begins with the old one', async () => {
  const photos = known('drive')
  vi.spyOn(store.client, 'provider').mockRejectedValueOnce(unreachable())
  act(() => navigate('connections', { sign_in: photos.id, client: 'new' }))
  open()
  await screen.findByText('The engine cannot be reached')
  await user.click(button('Continue'))
  const { spy, go } = held('provider')
  await user.click(button('Try again'))
  await screen.findByText('Reading the form…')
  expect(spy).toHaveBeenCalled()
  await user.click(button('Continue'))
  expect(sent).toEqual([])
  await go()
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText('Client ID')))
  await user.click(button('Continue'))
  expect(screen.getByText('Enter another client id, or the new secret of this one.')).toBeDefined()
  expect(sent).toEqual([])
})

/** With a clock that a test can move. */
async function withClock(work: (person: UserEvent, pass: (ms: number) => Promise<void>) => Promise<void>) {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  try {
    await work(
      userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) }),
      async (ms) => {
        await act(() => vi.advanceTimersByTimeAsync(ms))
      },
    )
  } finally {
    vi.useRealTimers()
  }
}

/** Has a sign-in to "Work files" open. */
async function signingIn(more = {}) {
  const work = known('onedrive')
  act(() => navigate('connections', { sign_in: work.id, ...more }))
  open()
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await signInPage()
  return work
}
const notHeard = () => screen.queryByText(/^The engine does not know yet that you have given up the sign-in/)

test('a cancellation that the engine does not hear is said again until it does', async () => {
  const work = await signingIn()
  await withClock(async (person, pass) => {
    const tries = vi.spyOn(store.client, 'deleteDraft').mockRejectedValue(unreachable())
    await person.click(button('Cancel'))
    await waitFor(() => expect(notHeard()).not.toBeNull())
    // Whatever the user looks at meanwhile.
    act(() => navigate('files'))
    await pass(60_000)
    const count = tries.mock.calls.length
    expect(count).toBeGreaterThan(5)
    expect(count).toBeLessThan(20)
    expect(notHeard()).not.toBeNull()
    tries.mockRestore()
    await pass(5_000)
    expect(await screen.findByText('The sign-in is given up. It does not count any more.')).toBeDefined()
    expect(notHeard()).toBeNull()
    expect(fake.drafts.ids).toEqual([])
    fake.drafts.browser(true) // in the other tab
    expect(work.fails).toBeDefined()
    await pass(60_000)
    expect(sent.filter(({ route }) => route.startsWith('DELETE'))).toHaveLength(1)
  })
})

test('the warning about cancellations stays until the engine has heard the last one', async () => {
  open()
  await withClock(async (_, pass) => {
    const deaf = new Set(['d_1', 'd_2'])
    vi.spyOn(store.client, 'deleteDraft').mockImplementation(async (id) => {
      if (deaf.has(id)) throw unreachable()
    })
    void giveUp(store, 'd_1')
    void giveUp(store, 'd_2')
    await waitFor(() => expect(notHeard()).not.toBeNull())
    deaf.delete('d_2')
    await pass(6_000)
    expect(screen.getByText('The sign-in is given up. It does not count any more.')).toBeDefined()
    expect(notHeard()).not.toBeNull()
    deaf.delete('d_1')
    await pass(6_000)
    expect(notHeard()).toBeNull()
  })
})

test('whoever goes forward to a sign-in that is given up, but not heard yet, cannot finish it', async () => {
  const work = await signingIn()
  const query = Object.fromEntries(new URLSearchParams(window.location.search))
  await withClock(async (person, pass) => {
    fake.offline = true
    await person.click(button('Cancel'))
    await waitFor(() => expect(notHeard()).not.toBeNull())
    act(() => navigate('connections', query))
    await screen.findByText('One moment…')
    act(() => navigate('connections', {})) // and gives it up once more
    act(() => navigate('connections', query))
    fake.offline = false
    await pass(6_000)
    await heading('This sign-in is over')
    expect(notHeard()).toBeNull()
    expect(screen.queryByText(/it is not certain whether it was complete/)).toBeNull()
    expect(work.fails).toBeDefined()
  })
})

test('an engine that hangs is not waited for, and the page says what it does not know', async () => {
  await signingIn()
  await withClock(async (person, pass) => {
    const remove = store.client.deleteDraft.bind(store.client)
    // It does what it is told, but its answer never comes.
    vi.spyOn(store.client, 'deleteDraft').mockImplementationOnce(async (id, signal) => {
      await remove(id)
      return new Promise((_, reject) => signal?.addEventListener('abort', () => reject(unreachable())))
    })
    vi.spyOn(AbortSignal, 'timeout').mockImplementationOnce((ms) => {
      const limit = new AbortController()
      setTimeout(() => limit.abort(), ms)
      return limit.signal
    })
    await person.click(button('Cancel'))
    await pass(1_000)
    expect(notHeard()).toBeNull()
    await pass(4_100)
    await waitFor(() => expect(notHeard()).not.toBeNull())
    await pass(1_000)
    expect(await screen.findByText(/it is not certain whether it was complete before\. Look at your connections/)).toBeDefined()
    expect(notHeard()).toBeNull()
  })
})

test('a sign-in that is complete before the engine hears of the cancellation counts, and the page says so', async () => {
  const work = await signingIn()
  await withClock(async (person, pass) => {
    vi.spyOn(store.client, 'deleteDraft').mockRejectedValueOnce(unreachable())
    await person.click(button('Cancel'))
    await waitFor(() => expect(notHeard()).not.toBeNull())
    await endElsewhere()
    await pass(1_000)
    expect(await screen.findByText(/^The sign-in was complete already, so it counts/)).toBeDefined()
    expect(notHeard()).toBeNull()
    expect(work.fails).toBeUndefined()
  })
})

test('after a new sign-in, a check from before says nothing any more', async () => {
  const work = known('onedrive')
  open()
  let fail = () => {}
  const refused = new EngineError({ code: 'remote_auth_failed', message: 'the sign-in has ended', retryable: false })
  vi.spyOn(store.client, 'check').mockImplementationOnce(() => new Promise<never>((_, reject) => (fail = () => reject(refused))))
  await user.click(await screen.findByRole('button', { name: `Check ${work.label}` }))
  await user.click(button(`Sign in again to ${work.label}`))
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await signInPage()
  browser(true)
  await saved(work.label)
  await act(async () => fail())
  const row = screen.getByRole('listitem', { name: work.label })
  expect(within(row).getByText('Works')).toBeDefined()
  expect(within(row).queryByText('Does not work')).toBeNull()
})

test('a new connection whose client id is refused: the way leads to the field for another one', async () => {
  await begin('dropbox')
  await user.click(button(/^Advanced settings/))
  await user.type(screen.getByLabelText('Client ID'), 'wrong')
  await user.click(button('Continue'))
  await signInPage()
  browser(true)
  await heading('The service does not accept the client id')
  expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull()
  expect(document.activeElement).toBe(button('Enter another client id'))
  await user.keyboard('{Enter}')
  // It is among the settings that are folded.
  const field = await screen.findByLabelText<HTMLInputElement>('Client ID')
  expect(document.activeElement).toBe(field)
  expect(field.value).toBe('wrong')
  expect(screen.getByText('The service did not accept the client id, or its secret.')).toBeDefined()
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
})

test('Google: if it does not take the shared client id any more, the way leads to one’s own', async () => {
  await begin('drive')
  await user.click(screen.getByRole('checkbox', { name: 'Use the shared one as long as it works' }))
  await user.click(button('Continue'))
  await signInPage()
  const error = { code: 'remote_auth_failed', message: 'invalid client', retryable: false, details: { field: 'client_id' } } as const
  const get = fake.drafts.get.bind(fake.drafts)
  vi.spyOn(fake.drafts, 'get').mockImplementation((id) => ({ ...get(id), state: 'failed', sign_in: null, error }))
  look()
  await user.click(await screen.findByRole('button', { name: 'Enter another client id' }))
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText('Client ID')))
})

test('an error about the pasted address goes away when the service has answered', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await signInPage()
  await user.click(screen.getByText('The browser is on another computer than filebridge'))
  await user.type(screen.getByLabelText('Address'), 'http://localhost:53682/?code=x&state=other{Enter}')
  await screen.findByText('This is not the address of this sign-in; copy it again.')
  browser(false)
  await heading('Dropbox did not let you in')
  expect(screen.queryByText(/This is not the address of this sign-in/)).toBeNull()
})

test('an address that has not arrived: the page does not say that the engine is away when it is back', async () => {
  await begin('dropbox')
  await user.click(button('Continue'))
  await signInPage()
  await user.click(screen.getByText('The browser is on another computer than filebridge'))
  await user.type(screen.getByLabelText('Address'), fake.drafts.lastAddress())
  vi.spyOn(store.client, 'pasteAddress').mockRejectedValueOnce(unreachable())
  const lost = vi.spyOn(store.client, 'draft').mockRejectedValue(unreachable())
  await user.click(button('Go on'))
  await screen.findByText('The engine cannot be reached')
  lost.mockRestore()
  look()
  await screen.findByText('The engine was away for a moment')
  expect(screen.queryByText('The engine cannot be reached')).toBeNull()
  await user.click(button('Go on'))
  await saved('My files')
})

test('an answer that has not arrived: the page does not say that the engine is away if it is there', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await signInPage()
  browser(true)
  await heading('Which files?')
  vi.spyOn(store.client, 'answerDraft').mockRejectedValueOnce(unreachable())
  await user.click(button('Continue'))
  await screen.findByText('The engine was away for a moment')
  expect(screen.queryByText('The engine cannot be reached')).toBeNull()
  await user.click(button('Continue'))
  await heading('Which drive?')
  expect(screen.queryByRole('alert')).toBeNull()
})

test('a slow service: a step that another window has answered is explained at the next one', async () => {
  await begin('onedrive')
  await user.click(button('Continue'))
  await signInPage()
  browser(true)
  await user.click(await screen.findByLabelText('Search for a SharePoint site'))
  await withClock(async (person, pass) => {
    fake.drafts.pause = 60_000
    await store.client.answerDraft(fake.drafts.ids[0] ?? '', { step: 2, answer: 'url' })
    await person.click(button('Continue'))
    await waitFor(() => expect(button('Continue').getAttribute('aria-busy')).toBe('true'))
    await pass(2_000)
    expect(screen.queryByText('This step is over already')).toBeNull() // it is not about this one
    expect(screen.getByRole('heading', { name: 'Which files?' })).toBeDefined()
    fake.drafts.pause = 0
    await pass(60_000)
    await heading('What is the address of the site?')
    expect(screen.getByRole('alert').textContent).toContain('This step is over already')
    // And only at that one.
    await person.type(screen.getByRole('textbox'), 'mysite{Enter}')
    await heading('Which drive?')
    expect(screen.queryByText('This step is over already')).toBeNull()
  })
})

test('a service that signs in with the saved password: the page says so, and leads to a new one', async () => {
  const cloud = withPassword()
  const error = { code: 'remote_auth_failed', message: 'the password is wrong', retryable: false } as const
  const create = fake.drafts.create.bind(fake.drafts)
  fake.drafts.create = (body) => {
    const draft = create(body)
    vi.spyOn(fake.drafts, 'get').mockReturnValue({ ...draft, state: 'failed', step: 0, question: null, error })
    return { ...draft, state: 'working', step: 0, question: null }
  }
  act(() => navigate('connections', { sign_in: cloud.id }))
  open()
  await screen.findByText('Use the same account as before.')
  expect(screen.getByRole('main').textContent).toContain('signs in with the user name and the password that it has saved')
  expect(screen.getByRole('main').textContent).not.toContain('the one that you choose')
  await user.click(button('Continue'))
  // The same password would only be refused again.
  await screen.findByRole('heading', { name: /^iCloud Drive.* did not let you in$/ })
  expect(button('Try again')).toBeDefined()
  expect(document.activeElement).toBe(button('Enter a new password'))
  await user.keyboard('{Enter}')
  const dialog = await screen.findByRole('dialog', { name: `Change the sign-in of “${cloud.label}”` })
  await waitFor(() => expect(fake.drafts.ids).toEqual([]))
  await user.click(within(dialog).getByRole('button', { name: 'Cancel' }))
  // Only once.
  act(() => navigate('connections', { add: '' }))
  act(() => navigate('connections', {}))
  await screen.findByRole('listitem', { name: cloud.label })
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a code that is refused is no reason for another password', async () => {
  const cloud = withPassword()
  act(() => navigate('connections', { sign_in: cloud.id }))
  open()
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  const answer = fake.drafts.answer.bind(fake.drafts)
  const error = { code: 'remote_auth_failed', message: 'the code is wrong', retryable: false } as const
  vi.spyOn(fake.drafts, 'answer').mockImplementation((...what) => ({ ...answer(...what), state: 'failed', step: 1, question: null, error }))
  await user.type(await screen.findByLabelText('Code (required)'), '1{Enter}')
  await screen.findByText('The code is wrong.')
  expect(document.activeElement).toBe(button('Try again'))
  expect(screen.queryByRole('button', { name: 'Enter a new password' })).toBeNull()
})

test('Jottacloud first asks how, and takes no client id of one’s own', async () => {
  await begin('jottacloud')
  expect(screen.getByText('Next, Jottacloud asks for what it needs to let you in. Nothing is saved before that.')).toBeDefined()
  await user.click(button(/^Advanced settings/))
  expect(screen.getByLabelText('Token URL')).toBeDefined()
  expect(screen.queryByLabelText('Client ID')).toBeNull()
})

test('Google Cloud Storage that works with the sign-in of this computer needs no other one', async () => {
  const cloud = known('onedrive')
  Object.assign(cloud, { type: 'google cloud storage', options: {} })
  delete cloud.fails
  open()
  const row = await screen.findByRole('listitem', { name: cloud.label })
  expect(within(row).getByText('Nobody has signed in to this connection yet.')).toBeDefined()
  await user.click(within(row).getByRole('button', { name: `Check ${cloud.label}` }))
  await within(row).findByText('Works')
  expect(within(row).queryByText('Nobody has signed in to this connection yet.')).toBeNull()
  expect(within(row).getByRole('button', { name: `Sign in to ${cloud.label}` })).toBeDefined()
})

test('a sign-in goes on while the user looks at another screen, and they learn when it is complete', async () => {
  const work = await signingIn({ from: 'files' })
  await withClock(async (person, pass) => {
    act(() => navigate('files'))
    const looks = vi.spyOn(store.client, 'draft')
    for (let n = 1; n < 4; n++) {
      await pass(1_000)
      await waitFor(() => expect(looks.mock.calls.length).toBeGreaterThan(n))
    }
    looks.mockRejectedValueOnce(unreachable()) // for a moment
    await pass(1_000)
    fake.drafts.browser(true)
    await pass(1_100)
    expect(await screen.findByText(`You are signed in to “${work.label}”.`)).toBeDefined()
    expect(window.location.pathname).toBe('/files')
    const count = looks.mock.calls.length
    await pass(10_000)
    expect(looks).toHaveBeenCalledTimes(count)
    act(() => navigate('connections'))
    await saved(work.label)
    // They have gone to this list by themselves, so it is not the end of the way from Files.
    expect(window.location.pathname + window.location.search).toBe('/connections')

    // Whoever begins once more has cancelled nothing.
    await person.click(button(`Sign in again to ${work.label}`))
    await person.click(await screen.findByRole('button', { name: 'Continue' }))
    await signInPage()
    act(() => navigate('files'))
    await pass(1_000)
    await endElsewhere()
    act(() => navigate('connections', { sign_in: work.id, from: 'files' }))
    expect(await screen.findByText(/^The sign-in was complete already, so it counts/)).toBeDefined()
  })
})
