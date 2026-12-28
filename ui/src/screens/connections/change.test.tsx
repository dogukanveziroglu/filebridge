import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { hold, signedIn } from '../../test/engine'
import { ConnectionsScreen } from '.'
import { usesText } from './ChangeQuestion'

// Changing where a connection leads: its server, user, folder and options.

let fake: FakeEngine
let store: EngineStore
let user: UserEvent

beforeEach(async () => {
  act(() => navigate('connections', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(async () => {
  for (const each of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(each)
  store.stop()
})

const named = (label: string) => {
  const found = fake.connections.find((each) => each.label === label)
  if (!found) throw new Error(`there is no ${label}`)
  return found
}
const button = (name: string | RegExp, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })
const field = (name: string) => screen.findByLabelText<HTMLInputElement>(new RegExp(`^${name}( \\(required\\))?$`))
const dialog = (name: string) => screen.findByRole('dialog', { name })
const place = () => window.location.pathname + decodeURIComponent(window.location.search)
const isAt = (name: string) => waitFor(() => expect(screen.getByRole('listitem', { name })).toBeTruthy())
async function fillIn(name: string, text: string) {
  await user.clear(await field(name))
  if (text) await user.type(await field(name), text)
}

/** Opens the page "Change" of a connection, with everything that it sends. With `whole`, the other screens are there too. */
async function change(label: string, whole = false) {
  render(
    <EngineProvider store={store}>
      {whole ? (
        <App />
      ) : (
        <>
          <ConnectionsScreen />
          <Toasts />
        </>
      )}
    </EngineProvider>,
  )
  const { id } = named(label)
  act(() => navigate('connections', { change: id }))
  await screen.findByRole('button', { name: /^More settings/ })
  await screen.findByRole('heading', { name: 'Server' })
  return { id, sent: vi.spyOn(store.client, 'changeConnection'), copied: vi.spyOn(store.client, 'copyConnection'), drafts: vi.spyOn(store.client, 'createDraft') }
}
/** A transfer that has not ended needs the connection. */
function use(label: string) {
  const { id, root } = named(label)
  fake.transfers.create({ sources: [{ connection: 'local', path: 'home/user/Documents' }], target: { connection: id, path: '' } })
  return { id, root }
}
/** Makes something else of a connection, and lets the list know it. */
async function make(label: string, options: object) {
  Object.assign(named(label), options)
  const wanted = JSON.stringify(named(label).options)
  act(() => store.refresh())
  await waitFor(() => expect(JSON.stringify(store.getState().connections.data?.find(({ id }) => id === named(label).id)?.options)).toBe(wanted))
}
/** With a key, because a click so early is not meant for the question. */
async function answer(question: string, name: string) {
  const open = await dialog(question)
  act(() => button(name, open).focus())
  await user.keyboard('{Enter}')
}
/** Opens the dialog for the sign-in, and enters another user name there. */
async function enterUser(id: string, name: string) {
  act(() => navigate('connections', { password: id }))
  await screen.findByRole('dialog', { name: /^Change the sign-in of/ })
  await fillIn('User name', name)
  await user.click(button('Save and check'))
}
const zoho = { type: 'zoho', options: { region: { value: 'com' }, token: { set: true } } }
const again = 'This is another server, or another way to it. Enter the password again, so that it does not go to a stranger.'

test('another server gets the password only if it is entered again, and then shows its key', async () => {
  await make('Print shop', { type: 'sftp', options: { host: { value: 'ftp.example.com' }, pass: { set: true } } })
  const { sent } = await change('Print shop')
  await fillIn('Server', 'new.example.com')
  await user.click(button('Save'))
  expect(await screen.findByText(again)).toBeTruthy()
  const password = await field('Password')
  expect(document.activeElement).toBe(password)
  expect(named('Print shop').options['host']).toEqual({ value: 'ftp.example.com' })
  // What was typed stays, so a typing mistake in the address costs no second password.
  await user.type(password, 'secret one')
  await fillIn('Server', 'newer.example.com')
  await user.click(button('Save'))
  await dialog('Is this newer.example.com:22?')
  expect(sent.mock.lastCall?.[1]).toEqual({ options: { host: 'newer.example.com', pass: 'secret one' }, where: 'w_1' })
  expect(named('Print shop').options).toMatchObject({ host: { value: 'newer.example.com' }, pass: { set: true } })
  expect(document.body.innerHTML).not.toContain('secret one')
})

test('what depends on a connection goes on only if the same files are there', async () => {
  const { id, root } = use('Backup server')
  const { sent } = await change('Backup server')
  await fillIn('Folder', '/volume1/backup')
  await fillIn('Name', 'New NAS')
  await user.click(button('Save'))
  const question = await dialog('Are the same files there?')
  expect(question.textContent).toContain('1 transfer belongs to this connection.If other files are there, these transfers will fail or go on at the wrong place.')
  expect(document.activeElement).toBe(button('Cancel', question))
  await user.click(button('Cancel', question))
  expect((await field('Folder')).value).toBe('/volume1/backup')
  expect(named('Backup server').root).toBe(root)
  await user.click(button('Save'))
  // The second half of a double click on “Save” is no answer.
  const early = new MouseEvent('click', { bubbles: true, detail: 1 })
  Object.defineProperty(early, 'timeStamp', { value: performance.now() + 100 })
  fireEvent(button('Yes, the same files', await dialog('Are the same files there?')), early)
  expect(named('Backup server').root).toBe(root)
  await answer('Are the same files there?', 'Yes, the same files')
  await isAt('New NAS')
  expect(sent.mock.lastCall).toEqual([id, { label: 'New NAS', root: '/volume1/backup', same_files: true }])
  expect(named('New NAS')).toMatchObject({ id, root: '/volume1/backup' })
})

test('other files: a second connection with everything that was typed, and the first stays as it is', async () => {
  use('Backup server')
  const before = structuredClone(named('Backup server').options)
  const { copied } = await change('Backup server')
  await fillIn('Server', 'other.example.com')
  await fillIn('Password', 'for the other one')
  await user.click(button('Save'))
  copied.mockRejectedValueOnce(new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true }))
  await answer('Are the same files there?', 'Save as a new connection')
  await screen.findByText('The second connection may be there all the same, so look at the list before you try again.')
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Save as a new connection')
  await isAt('Backup server 2')
  expect(copied.mock.lastCall?.[1]).toEqual({ label: 'Backup server 2', root: '/srv/backup', options: { host: 'other.example.com', pass: 'for the other one' }, where: 'w_1' })
  expect(named('Backup server').options).toEqual(before)
  expect(named('Backup server 2')).toMatchObject({ note: named('Backup server').note, options: { host: { value: 'other.example.com' } } })
})

test('nothing becomes public without a question, also not in a new connection', async () => {
  use('Website bucket')
  const { sent } = await change('Website bucket')
  await user.selectOptions(await field('ACL'), 'public-read')
  await fillIn('Folder', 'example-shop')
  await user.click(button('Save'))
  const question = await dialog('Let everybody read it?')
  expect(question.textContent).toContain('Everybody on the internet can then read what you upload here.')
  await user.click(button('Cancel', question))
  expect(named('Website bucket').options).not.toHaveProperty('acl')
  await user.click(button('Save'))
  await answer('Let everybody read it?', 'Yes, let everybody read it')
  // The next question does not take this answer back.
  await answer('Are the same files there?', 'Yes, the same files')
  await isAt('Website bucket')
  expect(sent.mock.lastCall?.[1]).toEqual({ root: 'example-shop', options: { acl: 'public-read' }, make_public: true, same_files: true, where: 'w_1' })
  expect(named('Website bucket').options['acl']).toEqual({ value: 'public-read' })

  act(() => navigate('connections', { add: 's3' }))
  await fillIn('Name', 'Downloads')
  await user.selectOptions(await field('Provider'), 'AWS')
  await user.selectOptions(await field('ACL'), 'public-read')
  await user.click(button('Save and check'))
  await dialog('Let everybody read it?')
  expect(fake.connections.some(({ label }) => label === 'Downloads')).toBe(false)
  await answer('Let everybody read it?', 'Yes, let everybody read it')
  await isAt('Downloads')
})

test('a service with a sign-in in the browser signs in for what is new, and the name is saved before', async () => {
  await make('Work files', { type: 'zoho', options: { region: { value: 'com' }, token: { set: true } } })
  use('Work files')
  const { id, drafts } = await change('Work files')
  await fillIn('Name', 'Office')
  await user.selectOptions(await field('Region'), 'eu')
  await fillIn('Folder', 'Offers')
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Yes, the same files')
  // One save cannot have both.
  expect(await screen.findByText(/^This needs a new sign-in, and the folder cannot change with it\./)).toBeTruthy()
  await fillIn('Folder', '')
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Yes, the same files')
  await screen.findByRole('heading', { name: 'Sign in again: Office' })
  expect(drafts.mock.lastCall?.[0]).toEqual({ connection: id, options: { region: 'eu' }, same_files: true, where: named('Office').where })
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  expect(named('Office').options['region']).toEqual({ value: 'com' })
  // If it is over, for example after a new start of the engine, it begins again with the same.
  fake.endSessions()
  await store.signIn(fake.ticket())
  await user.click(await screen.findByRole('button', { name: 'Start again' }))
  await waitFor(() => expect(fake.drafts.ids).toHaveLength(1))
  fake.drafts.browser(true)
  await isAt('Office')
  expect(named('Office').options['region']).toEqual({ value: 'eu' })
})

test('a new connection to such a service begins with its form filled in', async () => {
  await make('Work files', { type: 'zoho', note: 'Of the office', options: { region: { value: 'com' }, token: { set: true } } })
  use('Work files')
  await change('Work files')
  await user.selectOptions(await field('Region'), 'eu')
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Save as a new connection')
  await screen.findByRole('heading', { name: 'New connection: Zoho' })
  expect([(await field('Name')).value, (await field('Region')).value]).toEqual(['Work files 2', 'eu'])
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  fake.drafts.browser(true)
  await isAt('Work files 2')
  await waitFor(() => expect(named('Work files 2').note).toBe('Of the office'))
  expect(named('Work files').options['region']).toEqual({ value: 'com' })
})

test('the filled form says which secrets are missing, and keeps the words that were typed before and in it', async () => {
  const options = { client_id: { value: 'mine' }, client_secret: { set: true }, token: { set: true } }
  await make('Work files', { type: 'drive', root: '', note: 'Of the office', start: 'Plans', options })
  use('Work files')
  await change('Work files')
  await fillIn('Folder that is shown first', 'Offers')
  await fillIn('Folder', 'Projects')
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Save as a new connection')
  await isAt('Work files 2')
  expect(named('Work files 2')).toMatchObject({ root: 'Projects', start: 'Offers', note: 'Of the office' })

  act(() => navigate('connections', { change: named('Work files').id }))
  await user.click(await screen.findByRole('button', { name: /^More settings/ }))
  await fillIn('Client ID', 'other')
  await fillIn('Folder that is shown first', 'Offers')
  await fillIn('Folder', 'Projects')
  await user.click(button('Save'))
  await user.click(button('Save')) // the page has said that the secret is missing
  await answer('Are the same files there?', 'Save as a new connection')
  await screen.findByRole('heading', { name: 'New connection: Google Drive' })
  expect(await screen.findByText('Enter it again.')).toBeTruthy()
  await fillIn('Client secret', 'its own')
  await user.click(button(/^Advanced settings/))
  await fillIn('Description', 'Typed here')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  fake.drafts.browser(true)
  await user.click(await screen.findByLabelText('A shared drive'))
  await user.click(button('Continue'))
  await user.click(await screen.findByLabelText('Accounting'))
  // The first answer about the new one is lost, and what was typed as its note is not.
  vi.spyOn(store.client, 'connection').mockRejectedValueOnce(new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true }))
  await user.click(button('Continue'))
  await isAt('Work files 3')
  await waitFor(() => expect(named('Work files 3')).toMatchObject({ root: 'Projects', note: 'Typed here\nOf the office', start: 'Offers' }))
})

test('the filled form does not ask for a client id if the first connection has none of its own', async () => {
  await make('Work files', { type: 'drive', options: { token: { set: true }, scope: { value: 'drive' } } })
  use('Work files')
  const { copied } = await change('Work files')
  copied.mockRejectedValueOnce(new EngineError({ code: 'setup_required', message: 'it needs a sign-in', retryable: false }))
  await fillIn('Folder', 'Projects')
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Save as a new connection')
  await screen.findByRole('heading', { name: 'New connection: Google Drive' })
  await user.click(await screen.findByRole('button', { name: 'Continue' })) // the form is read after the heading is there
  expect(await screen.findByRole('link', { name: 'Open the sign-in page' })).toBeTruthy()
})

test('a password never goes to a server that another window has entered meanwhile', async () => {
  const { sent } = await change('Print shop')
  await fillIn('Password', 'for the old')
  // The list knows it before the last letters are typed.
  await make('Print shop', { where: 'w_9', options: { ...named('Print shop').options, host: { value: 'elsewhere.example.com' } } })
  await user.type(await field('Password'), ' one')
  await user.click(button('Save'))
  await screen.findByText('This connection leads to another server or user now. Look at it again.')
  expect(sent.mock.calls.map(([, sentThen]) => sentThen)).toEqual([{ options: { pass: 'for the old one' }, where: 'w_1' }])
  // The page has the new server, and nothing of the password. It says so, or the next "Save" would look as if it had saved it.
  await waitFor(async () => expect((await field('Server')).value).toBe('elsewhere.example.com'))
  const password = await field('Password')
  expect(password.value).toBe('')
  expect(screen.getByText(/^What you have typed here was for the old server or user, so it is gone and was not saved\./)).toBeTruthy()
  expect(document.activeElement).toBe(password)
  await user.type(await field('Password'), 'for the new one')
  await user.click(button('Save'))
  await isAt('Print shop')
  expect(sent.mock.lastCall?.[1]).toEqual({ options: { pass: 'for the new one' }, where: 'w_9' })
})

test('the dialog for a password goes on from where another program has led the connection', async () => {
  const { id, sent } = await change('Print shop')
  // No event says that, so the list still has the old one.
  Object.assign(named('Print shop'), { where: 'w_9', options: { ...named('Print shop').options, user: { value: 'bob' } } })
  act(() => navigate('connections', { password: id }))
  const open = await dialog('Change the sign-in of “Print shop”')
  expect((await within(open).findByLabelText<HTMLInputElement>('User name')).value).toBe('orders')
  await fillIn('Password', 'for orders')
  await user.click(button('Save and check'))
  await within(open).findByText('This connection leads to another server or user now. Look at it again.')
  await within(open).findByText(/^It is bob@ftp\.example\.com now\. What you have typed was for the server or the user of before, so it is gone\./)
  expect([(await field('User name')).value, (await field('Password')).value]).toEqual(['bob', ''])
  await fillIn('Password', 'for bob')
  await user.click(button('Save and check'))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(sent.mock.calls.map(([, { options, where }]) => [options, where])).toEqual([
    [{ pass: 'for orders' }, 'w_1'],
    [{ pass: 'for bob' }, 'w_9'],
  ])
})

test('a new sign-in goes on from where another program has led the connection, without the secret of before', async () => {
  await make('Work files', { options: { ...named('Work files').options, client_id: { value: 'old-id' }, client_secret: { set: true } } })
  const { id, drafts } = await change('Work files')
  named('Work files').where = 'w_9'
  named('Work files').options['token_url'] = { value: 'https://login.example.com/token' }
  act(() => navigate('connections', { sign_in: id }))
  await user.click(await screen.findByText('Sign in with another client id or secret'))
  await user.type(screen.getByLabelText('Client secret'), 'for the old one')
  await user.click(button('Continue'))
  await screen.findByText(/What you have typed was for the server or the user of before, so it is gone\./)
  expect(screen.getByLabelText<HTMLInputElement>('Client secret').value).toBe('')
  await user.type(screen.getByLabelText('Client secret'), 'for the new one')
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  expect(drafts.mock.calls.map(([{ options, where }]) => [options, where])).toEqual([
    [{ client_secret: 'for the old one' }, 'w_1'],
    [{ client_secret: 'for the new one' }, 'w_9'],
  ])
  // And once more, while nobody has answered for so long that the sign-in is over.
  fake.drafts.forget()
  named('Work files').where = 'w_10'
  named('Work files').options['token_url'] = { value: 'https://signin.example.com/token' }
  act(() => void document.dispatchEvent(new Event('visibilitychange'))) // the page looks at it at once
  await user.click(await screen.findByRole('button', { name: 'Start again' }))
  await screen.findByText(/What you have typed was for the server or the user of before, so it is gone\./)
  await user.click(button('Continue'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  expect(drafts.mock.lastCall?.[0]).toEqual({ connection: id })
})

test('another client id takes the old secret away, and the page says so before the sign-in', async () => {
  await make('Work files', { type: 'drive', options: { client_id: { value: 'mine' }, client_secret: { set: true }, token: { set: true } } })
  const { drafts } = await change('Work files')
  await user.click(button(/^More settings/))
  expect(screen.getByText('Saved, not shown.')).toBeTruthy()
  await fillIn('Client ID', 'other')
  expect(screen.queryByText('Saved, not shown.')).toBeNull()
  expect(screen.getByText('The saved one belongs to the old client id and is not used with this one.')).toBeTruthy()
  await user.click(button('Save'))
  expect(await screen.findByText(/^Google shows a secret with the client id/)).toBeTruthy()
  expect(document.activeElement).toBe(await field('Client secret'))
  expect(drafts).not.toHaveBeenCalled()
  await user.click(button('Save')) // there are ids without one
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  expect(drafts.mock.lastCall?.[0]).toMatchObject({ options: { client_id: 'other' } })
})

test('another service behind S3 can have no field for a secret that is saved, and the page says what to do', async () => {
  await make('Website bucket', { options: { ...named('Website bucket').options, sse_customer_key: { set: true } } })
  await change('Website bucket')
  await user.selectOptions(await field('Provider'), 'Other')
  await fillIn('Endpoint', 'https://s3.example.com')
  await user.click(button('Save'))
  expect(await screen.findByText(/^The new service does not know everything that is saved here as a secret: .+, so add a new connection for the new service\.$/)).toBeTruthy()
  expect(named('Website bucket').options['provider']).toEqual({ value: 'AWS' })
})

test('an address without its saved password is refused at its field', async () => {
  await make('Print shop', { type: 'webdav', options: { url: { value: 'https://me@dav.example.com/files', set: true } } })
  await change('Print shop')
  await fillIn('Address', 'https://me@dav.example.com/files/2026')
  await user.click(button('Save'))
  expect(await screen.findByText(/the saved one has a password in it, and the new one has none/)).toBeTruthy()
  expect(document.activeElement).toBe(await field('Address'))
})

test('after a new start of the engine, and after an answer that was lost, nobody is alarmed', async () => {
  const real = store.client.changeConnection.bind(store.client)
  const { sent } = await change('Print shop')
  await fillIn('Server', 'new.example.com')
  await fillIn('Password', 'secret one')
  named('Print shop').where = 'w_7' // as after a new start
  sent.mockImplementation(async (...what) => {
    const saved = await real(...what)
    if (sent.mock.calls.length > 2) return saved
    throw new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  })
  await user.click(button('Save'))
  await screen.findByText('It is not certain whether this was saved. You can save it once more.')
  expect(sent.mock.calls.map(([, { where }]) => where)).toEqual(['w_1', 'w_7'])
  expect(named('Print shop').options['host']).toEqual({ value: 'new.example.com' })
  await user.click(button('Save'))
  await isAt('Print shop')
  expect(screen.queryByText(/leads to another server/)).toBeNull()
})

test('a new user name in the dialog for the password asks for the same files too', async () => {
  use('Backup server')
  const { id, sent } = await change('Backup server')
  act(() => navigate('connections', { password: id }))
  await dialog('Change the sign-in of “Backup server”')
  await fillIn('User name', 'anna')
  await user.click(button('Save and check'))
  await answer('Are the same files there?', 'Yes, the same files')
  await isAt('Backup server')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(sent.mock.lastCall?.[1]).toEqual({ options: { user: 'anna' }, same_files: true, where: 'w_1' })
})

test('a value that is taken out goes, and the way to a server stays', async () => {
  const { sent } = await change('Measurements')
  expect(screen.getByText('It is reached through “Lab gateway”, and that stays so. For another way, add a new connection.')).toBeTruthy()
  expect(screen.queryByLabelText(/^Reach it through/)).toBeNull()
  await user.click(button(/^More settings/))
  await fillIn('Concurrency', '4')
  await user.click(button('Save'))
  await isAt('Measurements')
  expect(sent.mock.lastCall?.[1]).toMatchObject({ options: { concurrency: '4' } })
  act(() => navigate('connections', { change: named('Measurements').id }))
  await user.click(await screen.findByRole('button', { name: /^More settings 1 of/ }))
  await fillIn('Concurrency', '')
  await user.click(button('Save'))
  await isAt('Measurements')
  expect(sent.mock.lastCall?.[1]).toMatchObject({ options: { concurrency: '' } })
  expect(named('Measurements').options).not.toHaveProperty('concurrency')
})

test('a server that only leads to others is asked about these', async () => {
  const { sent } = await change('Office gateway')
  await fillIn('Server', 'gate2.example.com')
  await user.click(button('Save'))
  const question = await dialog('Does it lead to the same servers?')
  expect(question.textContent).toContain('3 connections that lead through it belong to this connection.')
  await answer('Does it lead to the same servers?', 'Yes, the same servers')
  await dialog('Is this gate2.example.com:22?')
  expect(sent.mock.lastCall?.[1]).toEqual({ options: { host: 'gate2.example.com' }, same_files: true, where: 'w_1' })
})

test('the question says what belongs to a connection, and what becomes of it', () => {
  const none = { transfers: 0, unfinished: 0, in_trash: 0, unsent: 0, links: 0 }
  expect(usesText({ uses: { ...none, transfers: 3, in_trash: 12_000 } })).toEqual({
    belongs: '3 transfers and 12,000 things in the trash belong to this connection.',
    wrong: 'If other files are there, these transfers will fail or go on at the wrong place and what is in the trash cannot be put back until you change this back.',
  })
  expect(usesText({ uses: none, volumes: ['v_1'] }).belongs).toBe('1 folder of this computer belongs to this connection.')
  // Some of them were deleted before they were sent.
  expect(usesText({ uses: { ...none, unsent: 1 } })).toEqual({
    belongs: '1 file that programs have saved and the server does not have belongs to this connection.',
    wrong: 'If other files are there, what the server does not have goes to the new place, also if somebody puts it back later.',
  })
})

test('a refusal that comes late does not take the focus from where somebody types', async () => {
  await make('Print shop', { type: 'sftp', options: { host: { value: 'ftp.example.com' }, pass: { set: true } } })
  await change('Print shop')
  await fillIn('Server', 'new.example.com')
  const go = hold(store.client, 'changeConnection')
  await user.click(button('Save'))
  await user.type(await field('Note'), 'the door code is ')
  await go()
  await screen.findByText(again)
  await user.keyboard('4711')
  expect([(await field('Password')).value, (await field('Note')).value]).toEqual(['', 'the door code is 4711'])
  // Whoever stays is still taken to the field.
  await user.click(button('Save'))
  await waitFor(() => expect(document.activeElement?.getAttribute('type')).toBe('password'))
})

test('after a question, a refusal leads to its field all the same', async () => {
  use('Backup server')
  const { sent } = await change('Backup server')
  await fillIn('Folder', '/volume1')
  button('Save').focus()
  await user.keyboard('{Enter}')
  await dialog('Are the same files there?')
  let refuse: (why: EngineError) => void = () => {}
  sent.mockImplementationOnce(() => new Promise((_, reject) => (refuse = reject)))
  await answer('Are the same files there?', 'Yes, the same files')
  button('Save').focus() // as a browser does when a dialog closes
  act(() => refuse(new EngineError({ code: 'bad_request', message: 'no such folder', retryable: false, details: { field: 'root' } })))
  await screen.findByText('No such folder.')
  expect(document.activeElement).toBe(await field('Folder'))
})

test('after a question, the form of a new connection leads to a refused field too, and not away from another one', async () => {
  await change('Backup server')
  act(() => navigate('connections', { add: 's3' }))
  await fillIn('Name', 'Downloads')
  await user.selectOptions(await field('Provider'), 'AWS')
  await user.selectOptions(await field('ACL'), 'public-read')
  const drafts = vi.spyOn(store.client, 'createDraft')
  const save = () => button(/^(Save and check|Saving…)$/)
  for (const next of [null, 'Name']) {
    save().focus()
    await user.keyboard('{Enter}')
    await dialog('Let everybody read it?')
    let refuse: (why: EngineError) => void = () => {}
    drafts.mockImplementationOnce(() => new Promise((_, reject) => (refuse = reject)))
    await answer('Let everybody read it?', 'Yes, let everybody read it')
    save().focus() // as a browser does when a dialog closes
    if (next) await user.click(await field(next))
    act(() => refuse(new EngineError({ code: 'bad_request', message: 'no such folder', retryable: false, details: { field: 'root' } })))
    await screen.findByText('No such folder.')
    expect(document.activeElement).toBe(await field(next ?? 'Folder'))
  }
})

test('a second connection gets its note and groups also if its sign-in was seen elsewhere and is forgotten', async () => {
  await make('Work files', { ...zoho, note: 'Of the office', groups: ['Work'] })
  use('Work files')
  const { sent } = await change('Work files', true)
  await user.selectOptions(await field('Region'), 'eu')
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Save as a new connection')
  await user.click(await screen.findByRole('button', { name: 'Continue' }))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  act(() => navigate('transfers'))
  fake.drafts.browser(true)
  await screen.findByText(/^You are signed in to “Work files 2”/)
  fake.drafts.forget()
  act(() => navigate('connections'))
  await screen.findByText('“Work files 2” is saved. You find it in the list of your connections.')
  await waitFor(() => expect(named('Work files 2')).toMatchObject({ note: 'Of the office', groups: ['Work'] }))
  // Another look at the page writes nothing twice.
  act(() => navigate('transfers'))
  act(() => navigate('connections'))
  await user.click(await screen.findByRole('button', { name: 'All connections' }))
  await isAt('Work files 2')
  expect(sent.mock.calls.filter(([, { note }]) => note !== undefined)).toHaveLength(1)
})

test('a service with questions opens the form of a second connection, but not for somebody who has gone on', async () => {
  const options = { url: { value: 'https://sea.example.com' }, user: { value: 'anna' }, pass: { set: true }, '2fa': { value: 'true' }, auth_token: { set: true } }
  await make('Work files', { type: 'seafile', options })
  const { id } = use('Work files')
  await change('Backup server')
  await enterUser(id, 'bob')
  const go = hold(store.client, 'copyConnection')
  await answer('Are the same files there?', 'Save as a new connection')
  act(() => navigate('transfers', {}))
  await go()
  // It waits where it belongs.
  expect(place()).toBe('/transfers')
  act(() => navigate('connections'))
  await screen.findByRole('heading', { name: 'New connection: seafile' })
  expect([(await field('Name')).value, (await field('User name')).value]).toEqual(['Work files 2', 'bob'])

  // Whoever has left the dialog for another page of this screen stays there.
  await enterUser(id, 'carl')
  const goAgain = hold(store.client, 'copyConnection')
  await answer('Are the same files there?', 'Save as a new connection')
  act(() => navigate('connections', { add: '' }))
  await goAgain()
  await screen.findByText('“Work files 2” was not saved: the service asks something first, and you have left the page.')
  expect(place()).toBe('/connections?add=')

  // The same for a change, and for a refusal.
  for (const [error, text] of [
    [null, /^Not everything that is new for “Work files” was saved: the service asks something first/],
    [new EngineError({ code: 'store_save_failed', message: 'disk full', retryable: false }), /^Not everything that is new for “Work files” was saved: The change was not saved\. Disk full\.$/],
  ] as const) {
    await enterUser(id, 'dora')
    const goOn = hold(store.client, 'changeConnection')
    await answer('Are the same files there?', 'Yes, the same files')
    act(() => navigate('connections', { add: '' }))
    if (error) vi.spyOn(store.client, 'createDraft').mockRejectedValueOnce(error)
    await goOn()
    await screen.findByText(text)
    expect(place()).toBe('/connections?add=')
  }
  await waitFor(() => expect(fake.drafts.ids).toEqual([])) // nobody waits for it
})

test('the end of a change takes nobody away from another page of the connections', async () => {
  const { id } = await change('Backup server')
  await enterUser(id, 'anna')
  await waitFor(() => expect(place()).toBe('/connections'))
  act(() => navigate('connections', { password: id }))
  await fillIn('User name', 'bob')
  const go = hold(store.client, 'changeConnection')
  await user.click(button('Save and check'))
  act(() => navigate('connections', { add: '' }))
  await go()
  expect(named('Backup server').options['user']).toEqual({ value: 'bob' })
  expect(place()).toBe('/connections?add=')
})

test('a connection that is saved late does not take the focus from the search', async () => {
  await change('Backup server')
  act(() => navigate('connections', { add: 'smb' }))
  await fillIn('Name', 'Scans')
  await fillIn('Server', 'nas.example.com')
  let go = () => {}
  const real = store.client.createDraft.bind(store.client)
  vi.spyOn(store.client, 'createDraft').mockImplementationOnce((body) => new Promise<void>((resolve) => (go = resolve)).then(() => real(body)))
  await user.click(button('Save and check'))
  act(() => navigate('connections', {}))
  const search = await screen.findByRole<HTMLInputElement>('searchbox')
  await user.type(search, 's')
  act(() => go())
  await isAt('Scans')
  await user.keyboard('cans')
  await waitFor(() => expect(within(screen.getByRole('listitem', { name: 'Scans' })).getByText('Works')).toBeTruthy())
  expect([document.activeElement, search.value]).toEqual([search, 'scans'])
})

test('a second connection is checked also if somebody has left the page before it was made', async () => {
  use('Backup server')
  await change('Backup server')
  const check = vi.spyOn(store.client, 'check')
  await fillIn('Folder', '/volume1')
  await user.click(button('Save'))
  const go = hold(store.client, 'copyConnection')
  await answer('Are the same files there?', 'Save as a new connection')
  act(() => navigate('connections', {}))
  await go()
  await isAt('Backup server 2')
  await waitFor(() => expect(check.mock.calls.map(([of]) => of)).toEqual([named('Backup server 2').id]))
})

test('whoever has left the page reads only what is known about the change', async () => {
  await change('Backup server')
  await fillIn('Name', 'New name')
  const go = hold(store.client, 'changeConnection', true)
  await user.click(button('Save'))
  act(() => navigate('connections', {}))
  await go()
  await screen.findByText(/^It is not certain whether the change of “Backup server” was saved: The engine cannot be reached\./)
  await isAt('New name')

  // The name is saved before the sign-in begins.
  await make('Work files', zoho)
  const { id } = named('Work files')
  act(() => navigate('connections', { change: id }))
  await fillIn('Name', 'Office')
  await user.selectOptions(await field('Region'), 'eu')
  vi.spyOn(store.client, 'createDraft').mockImplementationOnce(async () => {
    act(() => navigate('connections', {}))
    throw new EngineError({ code: 'remote_unreachable', message: 'no answer', retryable: true })
  })
  await user.click(button('Save'))
  await screen.findByText(/^Not everything that is new for “Work files” was saved: The server cannot be reached\./)
  await isAt('Office')

  use('Office')
  act(() => navigate('connections', { change: id }))
  await user.selectOptions(await field('Region'), 'eu')
  await user.click(button('Save'))
  vi.spyOn(store.client, 'copyConnection').mockImplementationOnce(async () => {
    act(() => navigate('connections', {}))
    throw new EngineError({ code: 'store_save_failed', message: 'disk full', retryable: false })
  })
  await answer('Are the same files there?', 'Save as a new connection')
  expect(await screen.findByText(/^There is no second connection like “Office”: The change was not saved\./)).toBeTruthy()
})

test('a sign-in that fails takes nothing back that was saved before it', async () => {
  await make('Work files', zoho)
  await change('Work files')
  await fillIn('Name', 'Office')
  await user.selectOptions(await field('Region'), 'eu')
  await user.click(button('Save'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  fake.drafts.browser(false)
  await screen.findByText('The sign-in is as it was before.')
  expect(screen.getByRole('heading', { name: 'Sign in again: Office' })).toBeTruthy()
})

test('a sign-in that is complete and not saved is not said to begin', async () => {
  await make('Work files', zoho)
  await change('Work files')
  await user.selectOptions(await field('Region'), 'eu')
  await user.click(button('Save'))
  await screen.findByRole('link', { name: 'Open the sign-in page' })
  const draft = store.client.draft.bind(store.client)
  const error = { code: 'in_use' as const, message: 'this connection has 1 transfer', retryable: false, details: { same_files: true } }
  vi.spyOn(store.client, 'draft').mockImplementation(async (id) => ({ ...(await draft(id)), state: 'failed', step: 2, sign_in: null, error }))
  expect(await screen.findByRole('heading', { name: 'It is still in use' })).toBeTruthy()
})

test('the dialog for the sign-in says that a second connection may be there after an answer that was lost', async () => {
  use('Backup server')
  const { id } = await change('Backup server')
  await enterUser(id, 'anna')
  const go = hold(store.client, 'copyConnection', true)
  await answer('Are the same files there?', 'Save as a new connection')
  await go()
  expect(await screen.findByText('The second connection may be there all the same, so look at the list before you try again.')).toBeTruthy()
  expect(named('Backup server 2').options['user']).toEqual({ value: 'anna' })
})

test('nobody hears of another server if only one of several secrets is new', async () => {
  const { id, sent } = await change('Backup server')
  sent.mockRejectedValueOnce(
    new EngineError({ code: 'secrets_required', message: 'these belong together. Enter all of them again: passphrase', retryable: false, details: { fields: ['passphrase'] } }),
  )
  await enterUser(id, 'anna')
  expect(await screen.findByRole('heading', { name: 'A password or another secret is needed again' })).toBeTruthy()
})

test('a second connection that is made late takes neither the focus nor the search from somebody who has gone on', async () => {
  const { id } = await change('Backup server')
  const check = vi.spyOn(store.client, 'check')
  use('Backup server')
  const ways = [
    async () => {
      await enterUser(id, 'anna')
      const go = hold(store.client, 'copyConnection')
      await answer('Are the same files there?', 'Save as a new connection')
      act(() => navigate('connections', {}))
      return go
    },
    async () => {
      act(() => navigate('connections', {}))
      await user.click(await screen.findByRole('button', { name: 'More for Backup server' }))
      await user.click(screen.getByRole('menuitem', { name: 'Duplicate…' }))
      const go = hold(store.client, 'copyConnection')
      await user.click(button('Duplicate', await dialog('Duplicate “Backup server”')))
      act(() => navigate('connections', { add: '' }))
      act(() => navigate('connections', {}))
      return go
    },
  ]
  for (const [n, leave] of ways.entries()) {
    const go = await leave()
    const search = await screen.findByRole<HTMLInputElement>('searchbox')
    await user.type(search, 'back')
    await go()
    await isAt(`Backup server ${n + 2}`)
    await user.keyboard('up')
    // It is checked all the same.
    await waitFor(() => expect(check.mock.calls.map(([of]) => of)).toContain(named(`Backup server ${n + 2}`).id))
    expect([document.activeElement, search.value]).toEqual([search, 'backup'])
    await user.clear(search)
  }
  // Whoever stays is led to it.
  await enterUser(id, 'bob')
  await answer('Are the same files there?', 'Save as a new connection')
  await isAt('Backup server 4')
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('listitem', { name: 'Backup server 4' })))
  expect(place()).toBe('/connections')
})

test('a second connection begins at the folder that the user has seen', async () => {
  const { id, root } = use('Backup server')
  await change('Backup server')
  await fillIn('User name', 'anna')
  named('Backup server').root = '/volume1' // no event says that
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Save as a new connection')
  await isAt('Backup server 2')
  expect(named('Backup server 2')).toMatchObject({ root, options: { user: { value: 'anna' } } })

  named('Backup server').root = root
  act(() => store.refresh())
  await enterUser(id, 'bob')
  named('Backup server').root = '/volume1'
  await answer('Are the same files there?', 'Save as a new connection')
  await isAt('Backup server 3')
  expect(named('Backup server 3')).toMatchObject({ root, options: { user: { value: 'bob' } } })

  // The list can be read again after somebody has begun to type, and the page shows what it says.
  act(() => navigate('connections', { change: id }))
  await fillIn('User name', 'carl')
  named('Backup server').root = '/volume2'
  act(() => store.refresh())
  await waitFor(async () => expect((await field('Folder')).value).toBe('/volume2'))
  await user.click(button('Save'))
  await answer('Are the same files there?', 'Save as a new connection')
  await isAt('Backup server 4')
  expect(named('Backup server 4')).toMatchObject({ root: '/volume2', options: { user: { value: 'carl' } } })
})

test('what is not saved is said also to somebody who has left the page and come back to its address', async () => {
  const full = new EngineError({ code: 'store_save_failed', message: 'disk full', retryable: false })
  const lost = new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  const { id } = await change('Backup server')
  use('Backup server')
  /** Sends it, leaves the page while the engine has not answered, and comes back. */
  const leave = async (name: 'copyConnection' | 'changeConnection' | 'createDraft', send: () => Promise<void>, error: EngineError, text: RegExp) => {
    let refuse: (why: EngineError) => void = () => {}
    vi.spyOn(store.client, name as 'copyConnection').mockImplementationOnce(() => new Promise((_, reject) => (refuse = reject)))
    await send()
    const query = Object.fromEntries(new URLSearchParams(window.location.search))
    act(() => navigate('connections', { import: '' }))
    act(() => navigate('connections', query))
    act(() => refuse(error))
    await screen.findByText(text)
    for (const each of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(each)
  }
  const none = /^There is no second connection like “Backup server”: The change was not saved\. Disk full\.$/
  const duplicate = async () => {
    await user.click(await screen.findByRole('button', { name: 'More for Backup server' }))
    await user.click(screen.getByRole('menuitem', { name: 'Duplicate…' }))
    await user.click(button('Duplicate', await dialog('Duplicate “Backup server”')))
  }
  act(() => navigate('connections', {}))
  await leave('copyConnection', duplicate, full, none)
  await leave('copyConnection', duplicate, lost, /^It is not certain whether a second connection like “Backup server” was saved: The engine cannot be reached\./)

  await enterUser(id, 'anna')
  await leave('copyConnection', () => answer('Are the same files there?', 'Save as a new connection'), full, none)

  act(() => navigate('connections', { change: id }))
  await fillIn('Note', 'New')
  await leave('changeConnection', () => user.click(button('Save')), full, /^Not everything that is new for “Backup server” was saved: The change was not saved\. Disk full\.$/)

  act(() => navigate('connections', { add: 'smb' }))
  const create = async () => {
    await fillIn('Name', 'Scans')
    await fillIn('Server', 'nas.example.com')
    await user.click(button('Save and check'))
  }
  await leave('createDraft', create, full, /^“Scans” was not saved: The change was not saved\. Disk full\.$/)
  await leave('createDraft', create, lost, /^It is not certain whether “Scans” was saved: The engine cannot be reached\./)
  expect(place()).toBe('/connections?add=smb')
})
