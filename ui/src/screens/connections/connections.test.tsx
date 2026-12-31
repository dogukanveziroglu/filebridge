import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import type { Certificate } from '../../engine/types'
import { FakeEngine } from '../../fake/engine'
import { daysAgo, file } from '../../fake/tree'
import { formatMoment } from '../../lib/format'
import { memorySession } from '../../test/engine'
import { ConnectionsScreen } from '.'

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
/** What the page has asked for, as "METHOD /path" and the body. */
let sent: { route: string; body: unknown }[]

const requests = (route: string) => sent.filter((each) => each.route.startsWith(route)).map((each) => each.body)

beforeEach(async () => {
  fake = new FakeEngine()
  sent = []
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => {
      const body: unknown = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
      sent.push({ route: `${init.method} ${url}`, body })
      return fake.fetch(url, init)
    },
    retryFirst: 5,
    retryMost: 20,
  })
  act(() => navigate('connections', {}))
  await store.signIn(fake.ticket())
})
afterEach(() => store.stop())

async function show() {
  render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
      <Toasts />
    </EngineProvider>,
  )
  await row('This computer')
}

const row = (name: string) => screen.findByRole('listitem', { name })
const button = (name: string | RegExp, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })
/** Opens the question before a connection goes, from the menu of its row. */
const askToDelete = async (name: string) => {
  await user.click(button(`More for ${name}`))
  await user.click(screen.getByRole('menuitem', { name: 'Delete…' }))
}

async function fillIn(label: string, text: string) {
  const field = screen.getByLabelText(new RegExp(`^${label}( \\(required\\))?$`))
  await user.clear(field)
  await user.type(field, text)
}

/** Opens the form of a provider through the search, as a user does. */
async function openForm(search: string) {
  await user.click(button('Add connection'))
  await screen.findByRole('heading', { name: 'Common' })
  await user.keyboard(`${search}{Enter}`)
  return screen.findByLabelText('Name (required)')
}

test('before a connection is deleted, it says that its links go on working, and until when', async () => {
  const website = 'c_h8d3k6v9n2qs'
  const link = (path: string, ends: string) => fake.links.make(website, { path, kind: 'file', opens: 'anyone', ends })
  const [early, late] = [1, 5].map((days) => new Date(Date.now() + days * 86_400_000).toISOString())
  link('press kit.zip', late ?? '')
  await show()
  const ask = async (name: string) => {
    await askToDelete(name)
    return screen.findByRole('dialog')
  }
  const until = formatMoment(late ?? '')
  expect(await within(await ask('Website bucket')).findByText(/^1 link to a file there/)).toHaveProperty(
    'textContent',
    `1 link to a file there goes on working until ${until}, and everybody who has it can open the file. It goes off the list “Shared”.`,
  )
  await user.click(button('Cancel'))
  link('index.html', early ?? '')
  const dialog = await ask('Website bucket')
  expect((await within(dialog).findByText(/^2 links to files there go on working/)).textContent).toContain(`the last one until ${until}`)
  await user.click(button('Delete connection'))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(fake.links.list(null, null)).toEqual([])

  vi.spyOn(store.client, 'links').mockRejectedValue(new EngineError({ code: 'internal', message: 'broken', retryable: false }))
  expect(await within(await ask('Media archive')).findByText(/^It is not known at the moment whether links/)).toBeTruthy()
})

test('before a connection is deleted, it says as long as nobody knows of its links and of what is in the trash', async () => {
  vi.spyOn(store.client, 'links').mockReturnValue(new Promise(() => {}))
  vi.spyOn(store.client, 'trash').mockReturnValue(new Promise(() => {}))
  await show()
  await askToDelete('Website bucket')
  const dialog = within(await screen.findByRole('dialog'))
  expect(await dialog.findByText('Looking for links to its files, which would go on working…')).toBeTruthy()
  expect(await dialog.findByText('Looking for what is still in its trash…')).toBeTruthy()
})

async function addServer() {
  await openForm('ssh')
  await fillIn('Name', 'Mail server')
  await fillIn('Server', 'mail.example.com')
  await fillIn('User name', 'admin')
  await fillIn('Password', 'hunter2 ')
  await user.click(button('Save and check'))
}

test('the list says what each connection is, where it leads, and that nobody has checked it', async () => {
  await show()
  const server = await row('Backup server')
  expect(server.textContent).toContain('SFTP')
  expect(server.textContent).toContain('backup@192.0.2.10:22')
  expect(server.textContent).toContain('/srv/backup')
  expect(server.textContent).toContain('Not checked yet')
  expect(screen.queryByText('No servers yet')).toBeNull()
  expect(within(await row('This computer')).queryByRole('button', { name: /^More/ })).toBeNull()
})

test('a list that cannot be read is not an empty one', async () => {
  const failed = new EngineError({ code: 'store_locked', message: 'the store is locked', retryable: false })
  const connections = vi.spyOn(store.client, 'connections').mockRejectedValue(failed)
  store.stop()
  await store.signIn(fake.ticket())
  render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
    </EngineProvider>,
  )
  await screen.findByRole('heading', { name: 'The connections could not be read' })
  expect(screen.queryByText('No servers yet')).toBeNull()
  connections.mockResolvedValue([])
  await user.click(button('Try again'))
  await screen.findByRole('heading', { name: 'No servers yet' })
})

test('a check tells works, incomplete and broken apart', async () => {
  await show()
  const good = await row('Media archive')
  await user.click(button('Check Media archive'))
  await within(good).findByText('Works')

  const partly = await row('Print shop')
  await user.click(button('Check Print shop'))
  await within(partly).findByText('Works, but not all is shown')
  expect(partly.textContent).toContain('An FTP server can leave entries out without saying so.')

  const broken = await row('Office NAS')
  await user.click(button('Check Office NAS'))
  await within(broken).findByText('Does not work')
  expect(within(broken).getByRole('alert').textContent).toContain('no route to host')
  delete fake.connections.find((each) => each.label === 'Office NAS')?.fails
  await user.click(button('Try again', broken))
  await within(broken).findByText('Works')
  // It was there before, so nobody offers to replace it.
  expect(within(broken).queryByRole('button', { name: 'Change the settings' })).toBeNull()
})

test('the check of an object store says how it keeps what is deleted, and what it does not protect', async () => {
  const named = (label: string) => {
    const found = fake.connections.find((each) => each.label === label)
    if (!found) throw new Error('no such connection')
    return found
  }
  await show()
  const check = async (label: string) => {
    await user.click(button(`Check ${label}`))
    return screen.findByText(/^(What is deleted|The bucket itself|filebridge can neither)/)
  }
  expect((await check('Website bucket')).textContent).toBe('The bucket itself keeps what is deleted for 30 days.')
  expect(screen.queryByText('This server does not protect files that somebody writes meanwhile')).toBeNull()
  named('Website bucket').versions = { days: null }
  named('Website bucket').conditions = false
  await user.click(button('Check Website bucket'))
  await screen.findByText(/^The bucket itself keeps what is deleted\. Its rules may delete that for good, and nobody could read them/)
  expect(await screen.findByText('This server does not protect files that somebody writes meanwhile')).toBeTruthy()
  expect(screen.getByText(/do not write to the old or the new place of that with another program\.$/)).toBeTruthy()
})

test('a check that works shows its warnings too, because they say what somebody can do', async () => {
  const warning = 'this connection has the option sse_customer_key on, and with that filebridge cannot move or delete anything; make a connection without it'
  await show()
  const server = await row('Website bucket')
  const check = vi.spyOn(store.client, 'check')
  check.mockResolvedValueOnce({ complete: true, warnings: [warning], trash: 'none', days: null, conditions: null, encryption: '' })
  await user.click(button('Check Website bucket'))
  await within(server).findByText('Works')
  const notice = within(server).getByRole('alert')
  expect(notice.textContent).toBe(`What you should know about this connection${warning}`)
  check.mockResolvedValueOnce({ complete: true, warnings: [], trash: 'versions', days: 30, conditions: null, encryption: '' })
  await user.click(button('Check Website bucket'))
  await within(server).findByText('The bucket itself keeps what is deleted for 30 days.')
  expect(within(server).queryByRole('alert')).toBeNull()
})

test('a connection opens in Files', async () => {
  await show()
  await user.click(button('Open Backup server in Files'))
  expect(window.location.pathname).toBe('/files')
  const address = () => new URLSearchParams(window.location.search)
  expect(address().get('right')).toBe('c_k3v7m2q9ab4x:')
  await user.click(button('Open This computer in Files'))
  expect(address().get('left')).toBe('local:home/user')
})

test('deleting needs a confirmation, and Enter alone is not one', async () => {
  await show()
  await askToDelete('Backup server')
  const dialog = await screen.findByRole('dialog', { name: 'Delete “Backup server”?' })
  expect(dialog.textContent).toContain('forgets the connection, its password and your note about it.')
  await user.keyboard('{Enter}')
  expect(requests('DELETE')).toEqual([])

  await askToDelete('Backup server')
  await user.click(button('Delete connection', await screen.findByRole('dialog')))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Backup server' })).toBeNull())
  expect(dialog.isConnected).toBe(false)
  expect(fake.connections.some((each) => each.label === 'Backup server')).toBe(false)
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Connections' })))
})

test('deleting warns about transfers that still need the connection', async () => {
  await show()
  await store.startTransfer({
    sources: [{ connection: 'local', path: 'home/user/Documents' }],
    target: { connection: 'c_w5t2hn6p3rzd', path: '' },
  })
  await askToDelete('Media archive')
  const dialog = await screen.findByRole('dialog')
  expect(dialog.textContent).toContain('1 unfinished transfer still needs it, so it cannot be deleted yet.')
  await user.click(button('Delete connection'))
  expect((await screen.findByRole('alert')).textContent).toContain('It is still in use')
  expect(fake.connections.some((each) => each.label === 'Media archive')).toBe(true)
  await user.click(button('Cancel'))
  await askToDelete('Team documents')
  expect((await screen.findByRole('dialog')).textContent).not.toContain('transfer')
})

test('deleting says what becomes of the trash, and asks once more', async () => {
  await show()
  await store.startTransfer({ operation: 'delete', sources: ['daily', 'photos'].map((path) => ({ connection: 'c_k3v7m2q9ab4x', path })) })
  act(() => {
    fake.transfers.step(1)
    fake.transfers.step(1)
  })
  await waitFor(() => expect(store.getState().transfers.data?.[0]?.state).toBe('finished'))
  await askToDelete('Backup server')
  const dialog = await screen.findByRole('dialog')
  await waitFor(() => expect(dialog.textContent).toContain('2 entries that you have deleted or moved away there are still in the trash. They stay on the server'))
  expect(dialog.textContent).toContain('filebridge can neither put them back any more nor delete them for good')
  expect(within(dialog).getByRole('link', { name: 'empty the trash of this connection' }).getAttribute('href')).toBe('/trash?connection=c_k3v7m2q9ab4x')
  // A server without names that begin with a dot has another folder, and the text is good for both.
  expect(dialog.textContent).toContain('in folders with “filebridge-trash” in their name')
  await user.click(button('Delete connection', dialog))
  expect((await screen.findByRole('alert')).textContent).toContain('still in the trash: 2')
  expect(fake.connections.some((each) => each.label === 'Backup server')).toBe(true)
  await user.click(button('Delete anyway', dialog))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Backup server' })).toBeNull())
  // Nothing was deleted at the others, so there is nothing to say.
  await askToDelete('Team documents')
  expect((await screen.findByRole('dialog')).textContent).not.toContain('trash')
})

test('while a page hands files over, no button deletes their connection anyway', async () => {
  await show()
  fake.drops.create({ target: { connection: 'c_k3v7m2q9ab4x', path: '' }, files: 1, bytes: 1 })
  await askToDelete('Backup server')
  const dialog = await screen.findByRole('dialog')
  await user.click(button('Delete connection', dialog))
  expect((await screen.findByRole('alert')).textContent).toContain('A page is still handing files over')
  expect(screen.queryByRole('button', { name: 'Delete anyway' })).toBeNull()
  expect(fake.connections.some((each) => each.label === 'Backup server')).toBe(true)
})

test('from the question before a connection goes, one can empty its trash first', async () => {
  await show()
  fake.trash.put('c_k3v7m2q9ab4x', 'photos/a.jpg', file(5), daysAgo(3))
  await askToDelete('Backup server')
  const dialog = await screen.findByRole('dialog')
  expect((await within(dialog).findByText(/^1 entry that you have deleted or moved away there is still in the trash\. It stays/)).textContent).toContain('neither put it back')
  await user.click(within(dialog).getByRole('link', { name: 'empty the trash of this connection' }))
  expect(window.location.pathname + window.location.search).toBe('/trash?connection=c_k3v7m2q9ab4x')
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('the question before a connection goes names its old versions too, and leads to both lists', async () => {
  await show()
  const [server, days] = ['c_k3v7m2q9ab4x', daysAgo(3)]
  for (const name of ['a.jpg', 'b.jpg']) fake.trash.put(server, `photos/${name}`, file(5), days, true)
  await askToDelete('Backup server')
  const dialog = await screen.findByRole('dialog')
  await within(dialog).findByText(/^2 entries that you have replaced there are still in the trash\./)
  // Emptying the other list would leave them where they are.
  expect(within(dialog).getAllByRole('link').map((link) => link.textContent)).toEqual(['delete its old versions'])
  await user.click(button('Cancel', dialog))

  fake.trash.put(server, 'photos/c.jpg', file(5), days)
  await askToDelete('Backup server')
  const next = await screen.findByRole('dialog')
  await waitFor(() => expect(next.textContent).toContain('3 entries that you have deleted, moved away or replaced there are still in the trash.'))
  expect(next.textContent).toContain('If you do not need them, empty the trash of this connection and delete its old versions first.')
  await user.click(within(next).getByRole('link', { name: 'delete its old versions' }))
  expect(window.location.pathname + window.location.search).toBe(`/trash?connection=${server}&show=replaced`)
})

test('what a transfer works with can be deleted or replaced, and the question does not decide which', async () => {
  await show()
  const server = 'c_k3v7m2q9ab4x'
  const old = fake.trash.put(server, 'photos/a.jpg', file(5), daysAgo(3), true)
  fake.transfers.control(fake.transfers.restoreTrash([old]).id, 'pause')
  await askToDelete('Backup server')
  const dialog = await screen.findByRole('dialog')
  await within(dialog).findByText(/^1 entry that you have deleted, moved away or replaced there is still in the trash\. It stays/)
  expect(within(dialog).getAllByRole('link').map((link) => link.textContent)).toEqual(['empty the trash of this connection', 'delete its old versions'])
  await user.click(button('Cancel', dialog))

  // The same holds if nobody knows what is there.
  vi.spyOn(store.client, 'trash').mockRejectedValue(new Error('broken'))
  await askToDelete('Backup server')
  const next = await screen.findByRole('dialog')
  await within(next).findByText(/^If something that you have deleted, moved away or replaced there is still in the trash, it stays/)
  expect(within(next).getAllByRole('link')).toHaveLength(2)
})

test('where nothing can be deleted for good, the question does not send anybody to the trash for that', async () => {
  const media = fake.connections.find(({ label }) => label === 'Media archive')
  if (media) media.type = 'drive'
  store.refresh()
  await waitFor(() => expect(store.getState().connections.data?.some(({ type }) => type === 'drive')).toBe(true))
  await show()
  fake.trash.put('c_w5t2hn6p3rzd', 'masters/flyer.pdf', file(5), daysAgo(3))
  await askToDelete('Media archive')
  const dialog = await screen.findByRole('dialog')
  await within(dialog).findByText(/cannot delete things for good on this kind of server yet\. If you do not need it, delete these folders with another program\./)
  expect(within(dialog).queryByRole('link')).toBeNull()
})

test('if the answer is lost, the list says whether the connection is gone', async () => {
  await show()
  const deleteConnection = store.client.deleteConnection.bind(store.client)
  vi.spyOn(store.client, 'deleteConnection').mockImplementationOnce(async (...which) => {
    await deleteConnection(...which)
    throw new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  })
  await askToDelete('Media archive')
  await user.click(button('Delete connection'))
  await screen.findByText(/^It may have happened all the same/)
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Media archive', hidden: true })).toBeNull())
})

test('a connection that somebody else has deleted simply goes away', async () => {
  await show()
  fake.connections.splice(1, 1)
  await askToDelete('Backup server')
  await user.click(button('Delete connection'))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Backup server' })).toBeNull())
  expect(screen.queryByRole('dialog')).toBeNull()

  fake.connections.splice(1, 1)
  await user.click(button('Check Media archive'))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Media archive' })).toBeNull())
})

test('a new SSH server: form, check, approval of the key, check again', async () => {
  await show()
  await openForm('ssh')
  await user.click(button('Save and check'))
  expect(requests('POST /v1/drafts')).toEqual([])
  expect(document.activeElement).toBe(screen.getByLabelText('Name (required)'))
  expect(screen.getAllByText('Fill this in.')).toHaveLength(1)
  await user.click(button('Cancel'))

  await addServer()
  const dialog = await screen.findByRole('dialog', { name: 'Is this mail.example.com:22?' })
  expect(requests('POST /v1/drafts')).toEqual([
    {
      label: 'Mail server',
      type: 'sftp',
      root: '',
      options: { host: 'mail.example.com', user: 'admin', pass: 'hunter2 ' },
    },
  ])
  expect(dialog.querySelector('figure code')?.textContent).toBe('SHA256:Zk4XwR8sNfUe1LdTq6BvYp3HjC0mGaO7iS5rKxEt2Wn')
  expect(dialog.querySelectorAll('figure code span')).toHaveLength(12)
  expect(document.activeElement?.textContent).toBe('Do not connect')

  await user.click(button('Trust this key', dialog))
  const added = await row('Mail server')
  await within(added).findByText('Works')
  expect(requests('POST /v1/trust/')).toEqual([{ decision: 'accept' }])
  expect(screen.queryByRole('dialog')).toBeNull()
  // The password is nowhere on the page any more.
  await user.click(within(added).getByText('Settings'))
  expect(within(added).getByText('Saved, not shown')).toBeDefined()
  expect(document.body.innerHTML).not.toContain('hunter2')
})

test('without an answer the key is not trusted, and the question can be asked later', async () => {
  await show()
  await addServer()
  await user.click(button('Do not connect', await screen.findByRole('dialog')))
  const added = await row('Mail server')
  within(added).getByText('Server not approved')
  expect(requests('POST /v1/trust/')).toEqual([])
  expect(within(added).queryByRole('button', { name: 'Change the settings' })).toBeNull()
  await user.click(button('Review the key', added))
  await screen.findByRole('dialog', { name: 'Is this mail.example.com:22?' })
})

test('a changed key raises an alarm and is only replaced after the word is typed', async () => {
  await show()
  const server = await row('Old build server')
  await user.click(button('Check Old build server'))
  await within(server).findByText('Server key has changed')
  // A check alone does not put the question in the way.
  expect(screen.queryByRole('dialog')).toBeNull()
  await user.click(button('Review the change', server))

  const dialog = await screen.findByRole('dialog', { name: 'Do not connect to 192.0.2.44:22 yet' })
  expect(within(dialog).getByRole('alert').textContent).toContain('Somebody may be between you and the server')
  expect(within(dialog).queryByRole('button', { name: /Trust/ })).toBeNull()
  expect([...dialog.querySelectorAll('figure code')].map((code) => code.textContent)).toEqual([
    'SHA256:m1CfS6yHqB9wUeZ3nLoGjX5tPkA8vRdI0bV7xN2sTrQ',
    'SHA256:Vb3KpY7dQxN0aWzR5uJtE8cHmF2sLgO6iT4rXv9kDnA',
  ])
  expect(document.activeElement?.textContent).toBe('Do not connect')
  const replace = button('Replace the key', dialog)
  expect(replace.disabled).toBe(true)
  await user.type(within(dialog).getByRole('textbox'), 'yes{Enter}')
  expect(replace.disabled).toBe(true)
  expect(requests('POST /v1/trust/')).toEqual([])

  await user.clear(within(dialog).getByRole('textbox'))
  await user.type(within(dialog).getByRole('textbox'), 'replace')
  await user.click(replace)
  await within(server).findByText('Works')
  expect(requests('POST /v1/trust/')).toEqual([{ decision: 'replace' }])
})

test('a question that is too old leads to a new one and not to a trusted key', async () => {
  await show()
  const server = await row('New web server')
  await user.click(button('Check New web server'))
  await user.click(await within(server).findByRole('button', { name: 'Review the key' }))
  const failed = new EngineError({ code: 'not_found', message: 'unknown', retryable: false })
  const trust = vi.spyOn(store.client, 'trust').mockRejectedValueOnce(failed)
  await user.click(button('Trust this key'))
  expect((await within(screen.getByRole('dialog')).findByRole('alert')).textContent).toContain('too old')
  expect(screen.queryByRole('button', { name: 'Trust this key' })).toBeNull()
  await user.click(button('Ask the server again'))
  await user.click(await screen.findByRole('button', { name: 'Trust this key' }))
  await within(server).findByText('Works')
  expect(trust).toHaveBeenCalledTimes(2)
})

/** The words are those of the engine, see internal/certificate. */
const certificate = (fingerprint: string): Certificate => ({
  address: 'cloud.example.com:443',
  fingerprint,
  names: ['nas.local', '192.0.2.7'],
  signed_by: 'the NAS of somebody',
  self_signed: true,
  valid_from: daysAgo(100),
  valid_until: daysAgo(-265),
  why: ['It is for another address: for “nas.local” and “192.0.2.7”, and not for cloud.example.com.', 'The server has signed it itself.'],
  question: { title: 'Is this your server cloud.example.com:443?', text: ['Nothing was sent to whoever shows it.'], advice: ['Compare it.'], yes: 'Trust this certificate' },
})
const [firstPrint, secondPrint] = ['AA', 'BB'].map((byte) => Array.from({ length: 32 }, () => byte).join(':')) as [string, string]

/** Lets a connection show a certificate that nobody has accepted. */
function showCertificate(label: string, fingerprint: string, old?: string) {
  const connection = fake.connections.find((each) => each.label === label)
  if (!connection) throw new Error(label)
  connection.key = { address: 'cloud.example.com:443', key_type: '', fingerprint, certificate: certificate(fingerprint), ...(old && { old_fingerprint: old }) }
}

test('a certificate that this computer does not trust: the question of the engine, the yes, and taking it back', async () => {
  showCertificate('Team documents', firstPrint)
  await show()
  const server = await row('Team documents')
  await user.click(button('Check Team documents'))
  await within(server).findByText('Certificate not approved')
  within(server).getByText('Is this your server cloud.example.com:443?') // the words of the engine, as in the dialog
  within(server).getByText('Nothing was sent to whoever shows it.')
  await user.click(button('Review the certificate', server))

  const dialog = await screen.findByRole('dialog', { name: 'Is this your server cloud.example.com:443?' })
  for (const text of ['Nothing was sent to whoever shows it.', 'The server has signed it itself.', 'nas.local, 192.0.2.7', 'Compare it.']) within(dialog).getByText(text)
  expect(dialog.querySelector('figure code')?.textContent).toBe(firstPrint)
  // Whoever shows the certificate writes the names in it. With many of them, everything below is out of sight.
  const order = dialog.textContent
  for (const text of [firstPrint, 'Compare it.']) expect(order.indexOf(text)).toBeLessThan(order.indexOf('nas.local, 192.0.2.7'))
  // Nobody gives a yes by pressing Enter.
  expect(document.activeElement?.textContent).toBe('Do not connect')
  await user.keyboard('{Enter}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(requests('POST /v1/trust/')).toEqual([])

  await user.click(button('Review the certificate', server))
  await user.click(button('Trust this certificate', await screen.findByRole('dialog')))
  await within(server).findByText(/^Works/)
  expect(requests('POST /v1/trust/')).toEqual([{ decision: 'accept' }])
  await user.click(within(server).getByText('Settings'))
  await within(server).findByText('Certificate that you have accepted')
  within(server).getByText(firstPrint)
  await user.click(button('Take it back', server))
  await waitFor(() => expect(within(server).queryByText('Certificate that you have accepted')).toBeNull())
  expect(requests('DELETE /v1/connections/')).toHaveLength(1)
})

test('a server that this computer has trusted before: the engine wants the word, and nothing looks like the usual question', async () => {
  showCertificate('Team documents', firstPrint)
  const shown = fake.connections.find((each) => each.label === 'Team documents')?.key?.certificate
  if (!shown?.question) throw new Error('no question')
  Object.assign(shown, { more_names: 3 })
  Object.assign(shown.question, { title: 'This computer does not trust cloud.example.com:443 any more', word: 'replace' })
  await show()
  const server = await row('Team documents')
  await user.click(button('Check Team documents'))
  await within(server).findByText('Certificate not trusted any more')
  within(server).getByText('This computer does not trust cloud.example.com:443 any more')
  await user.click(button('Review the certificate', server))
  const dialog = await screen.findByRole('dialog', { name: 'This computer does not trust cloud.example.com:443 any more' })
  within(dialog).getByText('nas.local, 192.0.2.7 and 3 more')
  expect(dialog.querySelectorAll('figure code')).toHaveLength(1)
  expect(within(dialog).queryByText('The old one is forgotten then.')).toBeNull()
  const yes = button('Trust this certificate', dialog)
  expect(yes.disabled).toBe(true)
  const field = within(dialog).getByRole('textbox', { name: 'To trust this certificate from now on, type "replace"' })
  await user.type(field, 'yes{Enter}')
  expect(requests('POST /v1/trust/')).toEqual([])
  await user.clear(field)
  await user.type(field, 'replace{Enter}')
  await within(server).findByText(/^Works/)
  expect(requests('POST /v1/trust/')).toEqual([{ decision: 'replace' }])
})

test('certificates for two addresses are taken back together, and the page says which', async () => {
  const { why: _, question: __, ...accepted } = certificate(firstPrint)
  const connection = fake.connections.find((each) => each.label === 'Team documents')
  if (!connection) throw new Error('no connection')
  connection.certificates = [accepted, { ...accepted, address: 'files.example.com:443', fingerprint: secondPrint }]
  await show()
  const server = await row('Team documents')
  await user.click(within(server).getByText('Settings'))
  await within(server).findByText('Certificates that you have accepted')
  for (const print of [firstPrint, secondPrint]) within(server).getByText(print)
  within(server).getByText('You can only take all of them back at once: those for cloud.example.com:443, files.example.com:443.')
  await user.click(button('Take all 2 back', server))
  await screen.findByText(/has forgotten all 2 certificates of “Team documents”: cloud\.example\.com:443, files\.example\.com:443\./)
  await waitFor(() => expect(within(server).queryByText('Certificates that you have accepted')).toBeNull())
  expect(requests('DELETE /v1/connections/')).toHaveLength(1)
})

test('taking a certificate back: a lost answer is no proof that it still counts', async () => {
  const { why: _, question: __, ...accepted } = certificate(firstPrint)
  const connection = fake.connections.find((each) => each.label === 'Team documents')
  if (!connection) throw new Error('no connection')
  connection.certificates = [accepted]
  await show()
  const server = await row('Team documents')
  await user.click(within(server).getByText('Settings'))
  within(server).getByText(/It says that “the NAS of somebody” has signed it/) // and nobody has looked whether that is so
  const distrust = vi.spyOn(store.client, 'distrust')
  distrust.mockRejectedValueOnce(new EngineError({ code: 'store_save_failed', message: 'the disk is full', retryable: false }))
  await user.click(button('Take it back', server))
  await screen.findByText(/The certificate still counts\.$/)

  distrust.mockImplementationOnce(async () => {
    connection.certificates = []
    throw new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
  })
  await user.click(button('Take it back', server))
  await screen.findByText(/It may be taken back all the same/)
  await waitFor(() => expect(within(server).queryByText('Certificate that you have accepted')).toBeNull()) // the page has looked again
})

test('taking a certificate back asks for nothing else, so nothing else can fail', async () => {
  const { why: _, question: __, ...accepted } = certificate(firstPrint)
  const connection = fake.connections.find((each) => each.label === 'Team documents')
  if (!connection) throw new Error('no connection')
  connection.certificates = [accepted]
  await show()
  const server = await row('Team documents')
  await user.click(within(server).getByText('Settings'))
  vi.spyOn(store.client, 'connection').mockRejectedValue(new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true }))
  await user.click(button('Take it back', server))
  await screen.findByText(/filebridge has forgotten the certificate of “Team documents”/)
  await waitFor(() => expect(within(server).queryByText('Certificate that you have accepted')).toBeNull())
})

test('another certificate than before is only accepted after the word is typed', async () => {
  showCertificate('Team documents', secondPrint, firstPrint)
  await show()
  const server = await row('Team documents')
  await user.click(button('Check Team documents'))
  await within(server).findByText('Certificate has changed')
  await user.click(button('Review the certificate', server))
  const dialog = await screen.findByRole('dialog')
  expect([...dialog.querySelectorAll('figure code')].map((code) => code.textContent)).toEqual([firstPrint, secondPrint])
  const yes = button('Trust this certificate', dialog)
  expect(yes.disabled).toBe(true)
  await user.type(within(dialog).getByRole('textbox'), 'yes{Enter}')
  expect(requests('POST /v1/trust/')).toEqual([])
  await user.clear(within(dialog).getByRole('textbox'))
  await user.type(within(dialog).getByRole('textbox'), 'replace')
  await user.click(yes)
  await within(server).findByText(/^Works/)
  expect(requests('POST /v1/trust/')).toEqual([{ decision: 'replace' }])
})

test('an error at a folded setting opens the settings and marks the field', async () => {
  await show()
  await openForm('ssh')
  await fillIn('Name', 'A')
  await fillIn('Server', 'a.example.com')
  const failed = new EngineError({
    code: 'option_invalid',
    message: 'the value of chunk_size is not valid: bad suffix',
    retryable: false,
    details: { field: 'chunk_size' },
  })
  vi.spyOn(store.client, 'createDraft').mockRejectedValueOnce(failed)
  expect(screen.queryByLabelText('Chunk size')).toBeNull()
  await user.click(button('Save and check'))
  const field = await screen.findByLabelText('Chunk size')
  expect(document.activeElement).toBe(field)
  expect(field.getAttribute('aria-invalid')).toBe('true')
  expect(screen.getByText('The value of chunk_size is not valid: bad suffix.')).toBeDefined()
  await user.type(field, '1')
  expect(field.getAttribute('aria-invalid')).toBeNull()
})

test('advanced settings can be filtered, and Enter there does not save', async () => {
  await show()
  await openForm('ssh')
  await fillIn('Name', 'A')
  await fillIn('Server', 'a.example.com')
  await user.click(button(/^Advanced settings/))
  await user.type(screen.getByLabelText('Filter'), 'insecure cipher{Enter}')
  expect(requests('POST /v1/drafts')).toEqual([])
  expect(screen.queryByLabelText('Chunk size')).toBeNull()
  expect(screen.getByText('It makes the connection less secure.')).toBeDefined()
  await user.clear(screen.getByLabelText('Filter'))
  await user.type(screen.getByLabelText('Chunk size'), '64Ki')
  expect(button(/^Advanced settings/).textContent).toMatch(/1 of \d+ changed/)
})

test('an unencrypted FTP connection is refused at its switch', async () => {
  await show()
  await openForm('ftp')
  await fillIn('Name', 'Old host')
  await fillIn('Server', 'ftp.example.com')
  const explicit = screen.getByRole<HTMLInputElement>('checkbox', { name: 'TLS on the normal port (explicit)' })
  expect(explicit.checked).toBe(true)
  await user.click(explicit)
  const failed = new EngineError({
    code: 'option_denied',
    message: 'this connection is not encrypted; only servers on this computer may be used without encryption',
    retryable: false,
    details: { field: 'explicit_tls' },
  })
  const create = vi.spyOn(store.client, 'createDraft').mockRejectedValueOnce(failed)
  await user.click(button('Save and check'))
  await waitFor(() => expect(document.activeElement).toBe(explicit))
  expect(create).toHaveBeenCalledWith(expect.objectContaining({ options: { host: 'ftp.example.com' } }))
  const note = document.getElementById(explicit.getAttribute('aria-describedby') ?? '')
  expect(note?.textContent).toContain('This connection is not encrypted')
})

test('a provider on top of another connection says so before anything is typed', async () => {
  await show()
  await user.click(button('Add connection'))
  await screen.findByRole('heading', { name: 'Common' })
  await user.keyboard('archive{Enter}')
  await screen.findByRole('heading', { name: /needs another connection/ })
  expect(screen.queryByRole('button', { name: 'Save and check' })).toBeNull()
})

test('S3 shows the fields of the chosen service, and a value of one’s own is possible', async () => {
  await show()
  await openForm('minio')
  expect(screen.queryByLabelText('Region')).toBeNull()
  await user.selectOptions(screen.getByLabelText('Provider (required)'), 'AWS')
  await user.selectOptions(screen.getByLabelText('Region'), 'Another value…')
  const own = screen.getByLabelText('Region: another value')
  expect(document.activeElement).toBe(own)
  await user.type(own, 'mars-1')
  await user.clear(own)
  await user.type(own, 'eu-central-1')
  await fillIn('Name', 'Bucket')
  await user.click(button('Save and check'))
  await row('Bucket')
  expect(requests('POST /v1/drafts')[0]).toMatchObject({ options: { provider: 'AWS', region: 'eu-central-1' } })
})

test('a private key keeps its line breaks when it is pasted', async () => {
  await show()
  await openForm('ssh')
  await fillIn('Name', 'A')
  await fillIn('Server', 'a.example.com')
  await user.click(screen.getByLabelText('Private key'))
  await user.paste('-----BEGIN OPENSSH PRIVATE KEY-----\nb3Bl\r\nbnNz\n-----END OPENSSH PRIVATE KEY-----\n')
  await user.click(button('Save and check'))
  await screen.findByRole('dialog')
  expect(requests('POST /v1/drafts')[0]).toMatchObject({
    options: { key_pem: String.raw`-----BEGIN OPENSSH PRIVATE KEY-----\nb3Bl\nbnNz\n-----END OPENSSH PRIVATE KEY-----` },
  })
})

test('a new connection that does not work can be entered again, without its password', async () => {
  await show()
  await openForm('smb')
  await fillIn('Name', 'Scans')
  await fillIn('Server', 'nas.example.com')
  await fillIn('Password', 'wrong')
  const check = vi.spyOn(store.client, 'check')
  check.mockRejectedValueOnce(new EngineError({ code: 'remote_auth_failed', message: 'wrong password', retryable: false }))
  await user.click(button('Save and check'))
  const broken = await row('Scans')
  const first = fake.connections.at(-1)?.id
  await user.click(await within(broken).findByRole('button', { name: 'Change the settings' }))

  await screen.findByRole('heading', { name: 'Saving replaces “Scans”' })
  expect(screen.getByLabelText<HTMLInputElement>('Server (required)').value).toBe('nas.example.com')
  const password = screen.getByLabelText<HTMLInputElement>('Password')
  expect(password.value).toBe('')
  expect(document.getElementById(password.getAttribute('aria-describedby') ?? '')?.textContent).toContain('Enter it again.')
  expect(document.body.innerHTML).not.toContain('wrong')

  // The old one stays until the new one is there.
  const create = vi.spyOn(store.client, 'createDraft')
  create.mockRejectedValueOnce(new EngineError({ code: 'store_save_failed', message: 'disk full', retryable: false }))
  await user.type(password, 'right')
  await user.click(button('Save and check'))
  await screen.findByRole('heading', { name: 'The change was not saved' })
  expect(fake.connections.at(-1)?.id).toBe(first)
  expect(requests('DELETE')).toEqual([])

  await user.click(button('Save and check'))
  await within(await row('Scans')).findByText('Works')
  expect(fake.connections.filter((each) => each.label === 'Scans')).toHaveLength(1)
  expect(fake.connections.at(-1)?.id).not.toBe(first)
})

test('what somebody has written about a connection that has never worked goes along to the one in its place', async () => {
  const change = async () => {
    await user.click(await within(await row('Scans')).findByRole('button', { name: 'Change the settings' }))
    await screen.findByRole('heading', { name: 'Saving replaces “Scans”' })
    await fillIn('Password', 'x')
  }
  const now = () => fake.connections.filter(({ label }) => label === 'Scans').map(({ note, groups, start, download_to }) => ({ note, groups, start, download_to }))
  const check = vi.spyOn(store.client, 'check')
  check.mockRejectedValue(new EngineError({ code: 'remote_auth_failed', message: 'wrong password', retryable: false }))
  await show()
  await openForm('smb')
  await fillIn('Name', 'Scans')
  await fillIn('Server', 'nas.example.com')
  await fillIn('Password', 'x')
  await user.click(button('Save and check'))
  await change()
  // Another window can write something, so what the list says is old.
  const written = { note: 'The door code\nis 4711', groups: ['Attic'], start: 'public', download_to: '/home/user' }
  Object.assign(fake.connections.at(-1) ?? {}, written)
  await user.click(button('Save and check'))
  await waitFor(() => expect(requests('DELETE')).toHaveLength(1))
  expect(now()).toEqual([written])

  // Below another folder there is another first folder, and a description is no reason to forget the note.
  await change()
  await fillIn('Folder', '/other')
  await user.click(button(/^Advanced settings/))
  await fillIn('Description', 'New')
  // The first answer about the new one is lost.
  vi.spyOn(store.client, 'connection').mockRejectedValueOnce(new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true }))
  await user.click(button('Save and check'))
  await waitFor(() => expect(requests('DELETE')).toHaveLength(2))
  expect(now()).toEqual([{ ...written, note: `New\n${written.note}`, start: '' }])

  // The old one is the only one that still has it, so it stays.
  await change()
  vi.spyOn(store.client, 'changeConnection').mockRejectedValueOnce(new EngineError({ code: 'store_save_failed', message: 'disk full', retryable: false }))
  await user.click(button('Save and check'))
  expect(await screen.findByText(/The new connection was saved, but the old “Scans” is still there\./)).toBeTruthy()
  expect(requests('DELETE')).toHaveLength(2)
  expect(now()).toHaveLength(2)
})

test('an imported connection that has never worked can be corrected like one that was typed in', async () => {
  await show()
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: /^rclone/ }))
  await user.type(await screen.findByLabelText('Password of the rclone configuration'), 'open{Enter}')
  await user.type(await screen.findByLabelText('Password of old web host'), 'hunter2')
  await user.click(button(/^Import \d+ connections$/))
  await screen.findByRole('group', { name: 'Imported connections' })
  const broken = await row('old web host')
  const before = fake.connections.find((each) => each.label === 'old web host')
  // Nobody has seen yet that it does not work.
  expect(within(broken).queryByRole('button', { name: 'Change the settings' })).toBeNull()
  const refused = new EngineError({ code: 'remote_auth_failed', message: 'wrong password', retryable: false })
  vi.spyOn(store.client, 'check').mockRejectedValueOnce(refused)
  await user.click(button('Check old web host', broken))
  // The password alone can be new, too.
  await within(broken).findByRole('button', { name: 'Enter a new password' })
  await user.click(button('Change the settings', broken))
  await screen.findByRole('heading', { name: 'Saving replaces “old web host”' })
  await fillIn('Server', 'new.example.com')
  await fillIn('Password', 'right')
  await user.click(button('Save and check'))
  await within(await row('old web host')).findByText('Works')
  const after = fake.connections.filter((each) => each.label === 'old web host')
  expect(after).toHaveLength(1)
  expect(after[0]?.id).not.toBe(before?.id)
  expect(after[0]?.options['host']).toEqual({ value: 'new.example.com' })
})

test('a way that ends without a new connection leads back to where it began', async () => {
  await show()
  await user.click(button('Add connection'))
  await user.click(await screen.findByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(document.activeElement).toBe(button('Add connection')))
  await openForm('smb')
  await fillIn('Name', 'Scans')
  await fillIn('Server', 'nas.example.com')
  const check = vi.spyOn(store.client, 'check')
  check.mockRejectedValueOnce(new EngineError({ code: 'remote_error', message: 'no such share', retryable: false }))
  await user.click(button('Save and check'))
  await user.click(await screen.findByRole('button', { name: 'Change the settings' }))
  await user.click(await screen.findByRole('button', { name: 'Cancel' }))
  const scans = await row('Scans')
  await waitFor(() => expect(document.activeElement).toBe(scans))
})

test('a password that was changed at the server is entered again, and the connection stays the same', async () => {
  await show()
  const nas = fake.connections.find((each) => each.label === 'Office NAS')
  if (!nas) throw new Error('the fake engine has no NAS')
  nas.fails = ['remote_auth_failed', 'the password is wrong']
  const broken = await row('Office NAS')
  await user.click(button('Check Office NAS'))
  await user.click(await within(broken).findByRole('button', { name: 'Enter a new password' }))

  const dialog = await screen.findByRole('dialog', { name: 'Change the sign-in of “Office NAS”' })
  const password = await within(dialog).findByLabelText<HTMLInputElement>('Password')
  expect(password.value).toBe('')
  expect(document.getElementById(password.getAttribute('aria-describedby') ?? '')?.textContent).toContain('Saved, not shown.')
  expect(document.activeElement).toBe(password)
  // Where the connection leads cannot be changed here, or the password would go to another server.
  expect(within(dialog).queryByLabelText(/^Server/)).toBeNull()
  expect(button('Save and check', dialog).disabled).toBe(true)

  const change = vi.spyOn(store.client, 'changeConnection')
  change.mockRejectedValueOnce(new EngineError({ code: 'store_save_failed', message: 'disk full', retryable: false }))
  await user.type(password, 'new one{Enter}')
  await within(dialog).findByText('The change was not saved')
  expect(password.value).toBe('new one')
  await user.click(button('Save and check', dialog))
  await within(broken).findByText('Works')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(requests('PATCH /v1/connections/')).toEqual([{ options: { pass: 'new one' }, where: 'w_1' }])
  expect(requests('DELETE')).toEqual([])
  expect(document.body.innerHTML).not.toContain('new one')
})

test('the dialog for a new password does not take the focus from whoever has gone on already', async () => {
  await show()
  const provider = store.client.provider.bind(store.client)
  let read = () => {}
  const wait = new Promise<void>((resolve) => (read = resolve))
  vi.spyOn(store.client, 'provider').mockImplementation((type, signal) => wait.then(() => provider(type, signal)))
  await user.click(button('Change the sign-in of Backup server'))
  const dialog = await screen.findByRole('dialog', { name: 'Change the sign-in of “Backup server”' })
  // Not on “Cancel”: Enter after a password that was typed too early would close the dialog without a word.
  expect(dialog.contains(document.activeElement)).toBe(true)
  expect(document.activeElement?.tagName).toBe('P')
  act(() => button('Cancel', dialog).focus())
  await act(async () => read())
  const password = await within(dialog).findByLabelText<HTMLInputElement>('Password')
  expect(document.activeElement).toBe(button('Cancel', dialog))
  // What rclone says about an empty password is not true for one that is saved.
  expect(document.getElementById(password.getAttribute('aria-describedby') ?? '')?.textContent).toBe('Saved, not shown. Your password on the server.')
})

test('a key that needs no passphrase any more: the dialog says how the old one goes', async () => {
  const backup = fake.connections.find(({ label }) => label === 'Backup server')
  if (!backup) throw new Error('the fake engine has no backup server')
  const hintWith = async (options: typeof backup.options) => {
    backup.options = options
    await act(async () => store.refresh())
    await waitFor(() => expect(store.getState().connections.data?.find(({ id }) => id === backup.id)?.options).toEqual(options))
    await user.click(button('Change the sign-in of Backup server'))
    const dialog = await screen.findByRole('dialog')
    const field = await within(dialog).findByLabelText('Passphrase of the private key')
    const hint = document.getElementById(field.getAttribute('aria-describedby') ?? '')?.textContent
    await user.click(button('Cancel', dialog))
    return hint
  }
  await show()
  const host = { value: 'backup.example.com' }
  // An empty field changes nothing.
  expect(await hintWith({ host, key_file: { value: '/keys/id' }, key_file_pass: { set: true } })).toContain('If the key file needs none any more, enter any text here')
  // A new key in the options takes the old passphrase away by itself.
  expect(await hintWith({ host, key_pem: { set: true }, key_file_pass: { set: true } })).not.toContain('enter any text here')
})

test('an address alone does not have a connection deleted', async () => {
  act(() => navigate('connections', { add: 'sftp', replace: 'c_k3v7m2q9ab4x' }))
  render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
    </EngineProvider>,
  )
  await screen.findByLabelText('Name (required)')
  await waitFor(() => expect(store.getState().connections.data).not.toBeNull())
  expect(screen.queryByText(/Saving replaces/)).toBeNull()
  await fillIn('Name', 'A')
  await fillIn('Server', 'a.example.com')
  await user.click(button('Save and check'))
  await row('A')
  expect(requests('DELETE')).toEqual([])
})

test('saving does not pull the user back from another screen', async () => {
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await row('This computer')
  await openForm('smb')
  await fillIn('Name', 'Scans')
  await fillIn('Server', 'nas.example.com')
  fake.delay = 60
  await user.click(button('Save and check'))
  await user.click(screen.getByRole('link', { name: 'Files' }))
  await waitFor(() => expect(fake.connections.at(-1)?.label).toBe('Scans'))
  // It is checked at once, also behind the back of the user.
  await waitFor(() => expect(sent.some(({ route }) => route.endsWith('/check'))).toBe(true))
  await act(() => new Promise((resolve) => setTimeout(resolve, 150)))
  expect(window.location.pathname).toBe('/files')
  await user.click(screen.getByRole('link', { name: 'Connections' }))
  await within(await row('Scans')).findByText('Works')
  expect(window.location.search).toBe('')
})
