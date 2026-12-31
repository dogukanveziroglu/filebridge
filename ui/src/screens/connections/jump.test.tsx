import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import { FakeEngine } from '../../fake/engine'
import { memorySession } from '../../test/engine'

// Servers behind another SSH server, from the form to the error of a server on the way.

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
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
      <App />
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
const connection = (label: string) => {
  const found = fake.connections.find((each) => each.label === label)
  if (!found) throw new Error(`the fake engine has no ${label}`)
  return found
}
const optionsOf = (select: HTMLElement) => within(select).getAllByRole('option').map((each) => each.textContent)

async function openForm(search: string) {
  await user.click(button('Add connection'))
  await screen.findByRole('heading', { name: 'Common' })
  await user.keyboard(`${search}{Enter}`)
  await screen.findByLabelText('Name (required)')
  return screen.getByLabelText('Reach it through')
}

const type = async (label: string, text: string, inside: HTMLElement = document.body) =>
  user.type(within(inside).getByLabelText(new RegExp(`^${label}( \\(required\\))?$`)), text)

test('a server behind another one: the choice, and one question after the other', async () => {
  connection('Office gateway').key = { address: 'gate.example.com:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:gate' }
  await show()
  const through = await openForm('ssh')
  // Next to the address of the server, and only servers that can lead to others.
  const names = [...document.querySelectorAll('form label')].map((each) => each.textContent)
  expect(names.slice(names.indexOf('Port'), names.indexOf('Port') + 3)).toEqual(['Port', 'Reach it through', 'Password'])
  expect(optionsOf(through)).toEqual([
    'Directly',
    'Backup server (backup@192.0.2.10:22)',
    'New web server (deploy@web.example.com)',
    'Old build server (ci@192.0.2.44)',
    'Office gateway (admin@gate.example.com)',
    'Database server (admin@db.internal.example)',
    'Lab gateway (lab@lab.internal.example)',
    'Measurements (lab@results.lab.example:2222)',
    'Old gateway (admin@old-gate.example.com)',
    'Customer files (files@files.old.example)',
    'Another server…',
  ])
  expect(screen.queryByRole('list', { name: 'The way to this server' })).toBeNull()
  await user.selectOptions(through, 'Lab gateway (lab@lab.internal.example)')
  const way = () => within(screen.getByRole('list', { name: 'The way to this server' })).getAllByRole('listitem').map((each) => each.textContent)
  expect(way()).toEqual(['This computer', 'gate.example.com', 'lab.internal.example', 'Your server'])
  await user.selectOptions(through, 'Office gateway (admin@gate.example.com)')
  await type('Name', 'Mail store')
  await type('Server', 'mail.internal.example')
  expect(way()).toEqual(['This computer', 'gate.example.com', 'mail.internal.example'])
  await user.click(button('Save and check'))

  const first = await screen.findByRole('dialog', { name: 'Is this gate.example.com:22?' })
  expect(first.textContent).toContain('No password has been sent yet.')
  expect(requests('POST /v1/drafts')).toEqual([
    { label: 'Mail store', type: 'sftp', root: '', options: { host: 'mail.internal.example', jump: 'c_j5v8w2n4t6yk' } },
  ])
  await user.click(button('Trust this key', first))
  const second = await screen.findByRole('dialog', { name: 'Is this mail.internal.example:22?' })
  // The password of the gateway has been sent by now, so nobody may say that none has.
  expect(second.textContent).toContain('filebridge has reached this server through “Office gateway” (gate.example.com:22) and has not seen it before.')
  expect(second.textContent).toContain('No password for it has been sent yet.')
  expect(second.textContent).not.toContain('No password has been sent yet')
  expect(document.activeElement).toBe(button('Do not connect', second))
  await user.click(button('Trust this key', second))
  const added = await row('Mail store')
  await within(added).findByText('Works')
  expect(added.textContent).toContain('through Office gateway')
})

test('a server in between that is not there yet is added in the same form', async () => {
  await show()
  const through = await openForm('ssh')
  await type('Name', 'Mail store')
  await type('Server', 'mail.internal.example')
  await user.selectOptions(through, 'Another server…')
  const box = await screen.findByRole('group', { name: 'Server in between' })
  const host = await within(box).findByLabelText('Server (required)')
  expect(document.activeElement).toBe(host)

  // Without it, the connection would go directly, and the password somewhere else.
  await user.click(button('Save and check'))
  expect(requests('POST /v1/drafts')).toEqual([])
  screen.getByText('Add the server in between first, or choose another way.')
  expect(document.activeElement).toBe(through)

  await user.click(button('Add this server', box))
  expect(document.activeElement).toBe(host)
  expect(requests('POST /v1/connections')).toEqual([])
  // Enter adds the server and does not save the form around it.
  await user.keyboard(' bastion.example.com ')
  await type('User name', 'ops', box)
  await type('Password', 'hunter2', box)
  await user.keyboard('{Enter}')
  await waitFor(() => expect(screen.queryByRole('group', { name: 'Server in between' })).toBeNull())
  expect(requests('POST /v1/connections')).toEqual([
    { label: 'bastion.example.com', type: 'ssh', root: '', options: { host: 'bastion.example.com', user: 'ops', pass: 'hunter2' } },
  ])
  expect(requests('POST /v1/drafts')).toEqual([])
  const added = connection('bastion.example.com')
  expect(screen.getByLabelText<HTMLSelectElement>('Reach it through').value).toBe(added.id)
  expect(document.activeElement).toBe(through)
  expect(screen.queryByText('Add the server in between first, or choose another way.')).toBeNull()
  // What was typed before is still there.
  expect(screen.getByLabelText<HTMLInputElement>('Server (required)').value).toBe('mail.internal.example')
  await user.click(button('Save and check'))
  await screen.findByRole('dialog', { name: 'Is this bastion.example.com:22?' })
  expect(requests('POST /v1/drafts')).toMatchObject([{ options: { jump: added.id } }])
})

test('the server in between can be behind another one too, and an error stays in its form', async () => {
  await show()
  await user.selectOptions(await openForm('ssh'), 'Another server…')
  const outer = await screen.findByRole('group', { name: 'Server in between' })
  await within(outer).findByLabelText('Server (required)')
  const inner = within(outer).getByLabelText('Reach it through')
  await user.selectOptions(inner, 'Another server…')
  const [, deeper] = await screen.findAllByRole('group', { name: 'Server in between' })
  if (!deeper) throw new Error('there is no second form')
  await type('Server', 'first.example.com', await waitFor(() => (within(deeper).getByLabelText('Server (required)'), deeper)))
  await user.keyboard('{Enter}')
  await waitFor(() => expect(screen.getAllByRole('group', { name: 'Server in between' })).toHaveLength(1))
  // Enter was for the inner form alone.
  expect(within(outer).queryByText('Fill this in.')).toBeNull()
  await user.click(within(outer).getByLabelText('Server (required)'))
  await user.keyboard('second.example.com')

  const create = vi.spyOn(store.client, 'createConnection')
  create.mockRejectedValueOnce(new EngineError({ code: 'option_invalid', message: 'port 0 is no port', retryable: false, details: { field: 'port' } }))
  await user.click(button('Add this server', outer))
  await within(outer).findByText('Port 0 is no port.')
  expect(document.activeElement).toBe(within(outer).getByLabelText('Port'))
  create.mockRejectedValueOnce(new EngineError({ code: 'store_save_failed', message: 'disk full', retryable: false }))
  await user.click(button('Add this server', outer))
  await within(outer).findByText('Nothing was saved, and what you have entered is still here.')
  await user.click(button('Add this server', outer))
  await waitFor(() => expect(screen.queryByRole('group', { name: 'Server in between' })).toBeNull())
  expect(connection('second.example.com').options['jump']?.value).toBe(connection('first.example.com').id)
  const way = within(screen.getByRole('list', { name: 'The way to this server' })).getAllByRole('listitem')
  expect(way.map((each) => each.textContent)).toEqual(['This computer', 'first.example.com', 'second.example.com', 'Your server'])
})

test('an answer that comes late changes nothing that the user has chosen or typed meanwhile', async () => {
  // Each answer waits until the test lets it go.
  const answers: (() => void)[] = []
  const create = store.client.createConnection.bind(store.client)
  vi.spyOn(store.client, 'createConnection').mockImplementation(async (each) => {
    const created = await create(each)
    await new Promise<void>((done) => answers.push(done))
    return created
  })
  const answer = async (host: string) => {
    await waitFor(() => expect(answers).toHaveLength(1))
    act(() => answers.shift()?.())
    // It is there for the next one, whatever becomes of this one.
    await waitFor(() => expect(optionsOf(through)).toContain(`${host} (${host})`))
  }
  const form = async (host: string) => {
    await user.selectOptions(through, 'Another server…')
    const box = await screen.findByRole('group', { name: 'Server in between' })
    await type('Server', host, await waitFor(() => (within(box).getByLabelText('Server (required)'), box)))
    await user.click(button('Add this server', box))
    return box
  }
  await show()
  const through = (await openForm('ssh')) as HTMLSelectElement

  await form('first.example.com')
  const office = connection('Office gateway').id
  await user.selectOptions(through, office)
  await user.click(screen.getByLabelText('User name'))
  await answer('first.example.com')
  expect(through.value).toBe(office)
  expect(document.activeElement).toBe(screen.getByLabelText('User name'))

  // Another new one is another choice too.
  await form('second.example.com')
  await user.selectOptions(through, '')
  await user.selectOptions(through, 'Another server…')
  const box = await screen.findByRole('group', { name: 'Server in between' })
  await waitFor(() => expect(document.activeElement).toBe(within(box).getByLabelText('Server (required)')))
  await user.keyboard('third.example.com')
  await answer('second.example.com')
  expect(within(box).getByLabelText<HTMLInputElement>('Server (required)').value).toBe('third.example.com')
  expect(document.activeElement).toBe(within(box).getByLabelText('Server (required)'))

  // This one is wanted, but a password that is typed by now must not end up in the list of servers.
  await user.keyboard('{Enter}')
  const password = screen.getAllByLabelText('Password').find((each) => !box.contains(each))
  if (!password) throw new Error('the form asks for no password')
  await user.click(password)
  await answer('third.example.com')
  await waitFor(() => expect(through.value).toBe(connection('third.example.com').id))
  expect(document.activeElement).toBe(password)
})

test('the fields for a server in between take the focus only from the list in which it was chosen', async () => {
  const provider = store.client.provider.bind(store.client)
  let answer = () => {}
  vi.spyOn(store.client, 'provider').mockImplementation(async (of, signal) => {
    const form = await provider(of, signal)
    if (of === 'ssh') await new Promise<void>((go) => (answer = go))
    return form
  })
  await show()
  const through = await openForm('ssh')
  await user.selectOptions(through, 'Another server…')
  const box = await screen.findByRole('group', { name: 'Server in between' })
  const name = screen.getByLabelText<HTMLInputElement>('Name (required)')
  await user.type(name, 'Mail')
  await act(async () => answer())
  const host = await within(box).findByLabelText<HTMLInputElement>('Server (required)')
  await user.keyboard(' store')
  expect([name.value, host.value]).toEqual(['Mail store', ''])

  // The same for the answer to what was entered: a password that is typed by now is not for the field that is wrong.
  await user.type(host, 'gate2.example.com')
  let refuse: (reason: EngineError) => void = () => {}
  vi.spyOn(store.client, 'createConnection').mockImplementationOnce(() => new Promise((_, no) => (refuse = no)))
  await user.click(button('Add this server', box))
  const password = screen.getAllByLabelText('Password').find((each) => !box.contains(each))
  if (!password) throw new Error('the form asks for no password')
  await user.click(password)
  await act(async () => refuse(new EngineError({ code: 'option_invalid', message: 'port 0 is no port', retryable: false, details: { field: 'port' } })))
  await within(box).findByText('Port 0 is no port.')
  expect(document.activeElement).toBe(password)
})

test('the fields for a server in between get the focus after "Try again" too', async () => {
  const provider = store.client.provider.bind(store.client)
  let fails = true
  vi.spyOn(store.client, 'provider').mockImplementation(async (of, signal) => {
    if (of === 'ssh' && fails) throw new EngineError({ code: 'internal', message: 'no answer', retryable: true })
    return provider(of, signal)
  })
  await show()
  await user.selectOptions(await openForm('ssh'), 'Another server…')
  const box = await screen.findByRole('group', { name: 'Server in between' })
  const again = await within(box).findByRole('button', { name: 'Try again' })
  fails = false
  again.focus()
  await user.keyboard('{Enter}')
  // The button is gone, so the title of the page has had the focus meanwhile.
  expect(document.activeElement).toBe(await within(box).findByLabelText('Server (required)'))
})

test('a setting that is refused late does not get the rest of a password', async () => {
  await show()
  await openForm('ssh')
  await type('Name', 'Mail store')
  await type('Server', 'mail.example.com')
  let refuse: (reason: EngineError) => void = () => {}
  vi.spyOn(store.client, 'createDraft').mockImplementation(() => new Promise((_, no) => (refuse = no)))
  const wrong = new EngineError({ code: 'option_invalid', message: 'port 0 is no port', retryable: false, details: { field: 'port' } })
  const [password, port] = [screen.getByLabelText<HTMLInputElement>('Password'), screen.getByLabelText<HTMLInputElement>('Port')]
  await user.click(button('Save and check'))
  await user.click(password)
  await user.keyboard('hun')
  await act(async () => refuse(wrong))
  await screen.findByText('Port 0 is no port.')
  await user.keyboard('ter2')
  expect([password.value, port.value]).toEqual(['hunter2', ''])

  // Whoever has waited is taken there, after Enter in a field too.
  await user.keyboard('{Enter}')
  await act(async () => refuse(wrong))
  await waitFor(() => expect(document.activeElement).toBe(port))
})

test('as long as the connections are not known, the form does not look as if there were none', async () => {
  await show()
  const known = store.getState()
  let state: typeof known = { ...known, connections: { data: null, error: null } }
  vi.spyOn(store, 'getState').mockImplementation(() => state)
  const refresh = vi.spyOn(store, 'refresh')
  const open = async () => {
    cleanup()
    render(
      <EngineProvider store={store}>
        <App />
      </EngineProvider>,
    )
    const form = (await screen.findByLabelText('Reach it through')).closest('form')
    if (!form) throw new Error('there is no form')
    return within(form)
  }
  act(() => navigate('connections', { add: 'sftp' }))
  ;(await open()).getByText('Reading the connections…')
  state = { ...known, connections: { data: null, error: new EngineError({ code: 'internal', message: 'no answer', retryable: true }) } }
  const failed = await open()
  failed.getByRole('heading', { name: 'The connections could not be read' })
  await user.click(failed.getByRole('button', { name: 'Try again' }))
  expect(refresh).toHaveBeenCalled()
  state = known
  const read = await open()
  read.getByRole('option', { name: 'Office gateway (admin@gate.example.com)' })
  expect(read.queryByText('Reading the connections…')).toBeNull()
})

test('a server in between whose answer was lost can be chosen, and nobody has to add it twice', async () => {
  const create = store.client.createConnection.bind(store.client)
  vi.spyOn(store.client, 'createConnection').mockImplementationOnce(async (each) => {
    await create(each)
    throw new EngineError({ code: 'engine_unreachable', message: 'the answer is missing', retryable: true })
  })
  await show()
  const through = await openForm('ssh')
  await user.selectOptions(through, 'Another server…')
  const box = await screen.findByRole('group', { name: 'Server in between' })
  await type('Server', 'gate2.example.com', await waitFor(() => (within(box).getByLabelText('Server (required)'), box)))
  await user.keyboard('{Enter}')
  await within(box).findByText('It is not certain whether the connection was saved. Look at the list before you try again.')
  await waitFor(() => expect(optionsOf(through)).toContain('gate2.example.com (gate2.example.com)'))
  await user.selectOptions(through, 'gate2.example.com (gate2.example.com)')
  expect(screen.queryByRole('group', { name: 'Server in between' })).toBeNull()
  expect(requests('POST /v1/connections')).toHaveLength(1)
})

test('a way that was deleted meanwhile is not shown as another one', async () => {
  await show()
  const through = (await openForm('ssh')) as HTMLSelectElement
  await type('Name', 'Inner')
  await type('Server', 'inner.example.com')
  await user.selectOptions(through, 'Backup server (backup@192.0.2.10:22)')
  fake.connections.splice(fake.connections.indexOf(connection('Backup server')), 1)
  act(() => store.refresh())
  await screen.findByText('This connection was deleted meanwhile. Choose another way.')
  expect(through.selectedOptions[0]?.textContent).toBe('A connection that is not in the list')
  expect(screen.queryByRole('list', { name: 'The way to this server' })).toBeNull()

  // So the direct way can be chosen, and only then it is one.
  await user.selectOptions(through, 'Directly')
  expect(screen.queryByText('This connection was deleted meanwhile. Choose another way.')).toBeNull()
  expect(optionsOf(through)).not.toContain('A connection that is not in the list')
  await user.click(button('Save and check'))
  await row('Inner')
  expect(requests('POST /v1/drafts')).toEqual([{ label: 'Inner', type: 'sftp', root: '', options: { host: 'inner.example.com' } }])
})

test('without the server in between, the way is direct again', async () => {
  await show()
  const through = await openForm('ssh')
  await user.selectOptions(through, 'Another server…')
  await user.click(await screen.findByRole('button', { name: 'Do without it' }))
  expect(screen.queryByRole('group', { name: 'Server in between' })).toBeNull()
  expect(screen.getByLabelText<HTMLSelectElement>('Reach it through').value).toBe('')
  expect(document.activeElement).toBe(through)
  expect(requests('POST /v1/connections')).toEqual([])
})

test('a server that only leads to others has no files, and the list says so', async () => {
  await show()
  const gate = await row('Office gateway')
  expect(gate.textContent).toContain('Only a way')
  expect(within(gate).queryByRole('button', { name: /^Open/ })).toBeNull()
  expect(gate.textContent).toContain('“Database server”, “Lab gateway” and “Measurements” are reached through it.')
  await user.click(button('Check Office gateway'))
  await within(gate).findByText('Works')

  const lab = await row('Measurements')
  expect(lab.textContent).toContain('through Office gateway, then Lab gateway')
  await user.click(within(lab).getByText('Settings'))
  // The name, and not the id.
  expect(within(lab).getByText('Reach it through').nextElementSibling?.textContent).toBe('Lab gateway')

  await user.click(button('Open Measurements in Files'))
  await user.click(screen.getAllByRole('button', { name: /^Connection:/ })[0] ?? document.body)
  const menu = await screen.findByRole('menu', { name: 'Connections' })
  expect(within(menu).queryByText('Office gateway')).toBeNull()
  within(menu).getByText('Lab gateway')
})

test('the answer about a server on the way counts for all that go through it, and for nobody else', async () => {
  connection('Office gateway').key = { address: 'gate.example.com:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:gate' }
  connection('Measurements').key = { address: 'localhost:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:one' }
  connection('Customer files').key = { address: 'localhost:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:two' }
  delete connection('Old gateway').fails
  await show()
  const [lab, results, files] = [await row('Lab gateway'), await row('Measurements'), await row('Customer files')]
  for (const name of ['Lab gateway', 'Measurements', 'Customer files']) await user.click(button(`Check ${name}`))
  await within(results).findByRole('heading', { name: 'filebridge does not know gate.example.com:22 yet' })
  await within(files).findByRole('heading', { name: 'filebridge does not know localhost:22 yet' })
  await user.click(await within(lab).findByRole('button', { name: 'Review the key' }))
  await user.click(button('Trust this key', await screen.findByRole('dialog')))
  await within(lab).findByText('Works')
  await within(results).findByRole('heading', { name: 'filebridge does not know localhost:22 yet' })

  // The same address behind another server is another one, and nobody has to look at it again.
  const checks = () => requests(`POST /v1/connections/${connection('Customer files').id}/check`).length
  expect(checks()).toBe(1)
  await user.click(button('Review the key', results))
  await user.click(button('Trust this key', await screen.findByRole('dialog', { name: 'Is this localhost:22?' })))
  await within(results).findByText('Works')
  expect(checks()).toBe(1)
  within(files).getByText('Server not approved')
})

test('a server in between that was typed wrongly can be corrected, also without the one behind it', async () => {
  await show()
  await user.selectOptions(await openForm('ssh'), 'Another server…')
  const box = await screen.findByRole('group', { name: 'Server in between' })
  await within(box).findByLabelText('Server (required)')
  await user.keyboard('gaet.example.com{Enter}')
  await waitFor(() => expect(screen.queryByRole('group', { name: 'Server in between' })).toBeNull())
  await user.click(button('Cancel'))
  const made = connection('gaet.example.com')
  delete made.key
  made.fails = ['remote_unreachable', 'no such host']
  const gate = await row('gaet.example.com')
  await user.click(button('Check gaet.example.com'))
  await user.click(await within(gate).findByRole('button', { name: 'Change the settings' }))
  await screen.findByRole('heading', { name: 'Saving replaces “gaet.example.com”' })
  // It is about to be deleted, so it cannot be on its own way.
  expect(optionsOf(screen.getByLabelText('Reach it through')).some((text) => text?.includes('gaet'))).toBe(false)
})

test('its own form asks for no folder', async () => {
  await show()
  await openForm('bastion')
  screen.getByRole('heading', { name: 'This server only leads to others' })
  expect(screen.queryByRole('textbox', { name: 'Folder' })).toBeNull()
  await type('Name', 'Gate')
  await type('Server', 'gate2.example.com')
  await user.click(button('Save and check'))
  await user.click(await screen.findByRole('button', { name: 'Trust this key' }))
  const gate = await row('Gate')
  await within(gate).findByText('Works')
  expect(gate.textContent).toContain('No other connection goes through it yet.')
})

test('a refused sign-in at the jump server leads to its password, and those behind it are checked again', async () => {
  await show()
  const files = await row('Customer files')
  await user.click(button('Check Customer files'))
  await within(files).findByRole('heading', { name: 'The jump server “Old gateway” refused the sign-in' })
  // Its own password is not the wrong one.
  expect(within(files).queryByRole('button', { name: 'Enter a new password' })).toBeNull()
  await user.click(button('Enter the password of “Old gateway”', files))
  const dialog = await screen.findByRole('dialog', { name: 'Change the sign-in of “Old gateway”' })
  await user.type(await within(dialog).findByLabelText('Password'), 'right{Enter}')
  await within(files).findByText('Works')
  await within(await row('Old gateway')).findByText('Works')
  expect(requests(`PATCH /v1/connections/${connection('Old gateway').id}`)).toEqual([{ options: { pass: 'right' }, where: 'w_1' }])
  expect(requests(`PATCH /v1/connections/${connection('Customer files').id}`)).toEqual([])
})

test('the passphrase that is missing for the key of a jump server can be entered, from its own row and from one behind it', async () => {
  const gate = connection('Office gateway')
  const lacksPassphrase = () => (gate.fails = ['remote_auth_failed', 'the key of this connection has a passphrase; enter it'])
  lacksPassphrase()
  await show()
  const own = await row('Office gateway')
  await user.click(button('Check Office gateway'))
  // It has no password, so there is no new one either.
  await user.click(await within(own).findByRole('button', { name: 'Change the sign-in' }))
  expect(within(own).queryByRole('button', { name: 'Enter a new password' })).toBeNull()
  within(own).getByText('The passphrase of its key can be entered there too.')
  const dialog = () => screen.findByRole('dialog', { name: 'Change the sign-in of “Office gateway”' })
  const passphrase = await within(await dialog()).findByLabelText('Passphrase of the private key')
  // Typed into the field for the password, it would go to the server.
  expect(document.activeElement).toBe(passphrase)
  await user.keyboard('open it{Enter}')
  await within(own).findByText('Works')

  lacksPassphrase()
  const behind = await row('Lab gateway')
  await user.click(button('Check Lab gateway'))
  await user.click(await within(behind).findByRole('button', { name: 'Change the sign-in of “Office gateway”' }))
  await user.type(await within(await dialog()).findByLabelText('Passphrase of the private key'), 'again{Enter}')
  await within(behind).findByText('Works')
  expect(requests(`PATCH /v1/connections/${gate.id}`)).toEqual([
    { options: { key_file_pass: 'open it' }, where: 'w_1' },
    { options: { key_file_pass: 'again' }, where: 'w_1' },
  ])
})

test('a password is no answer to a code that a jump server asks for, so everything leads to the sign-in', async () => {
  connection('Old gateway').asks = { text: 'Verification code:', echo: false, takes: ['123456'] }
  await show()
  const [gate, behind] = [await row('Old gateway'), await row('Customer files')]
  for (const [name, item] of [['Old gateway', gate], ['Customer files', behind]] as const) {
    await user.click(button(`Check ${name}`))
    await within(item).findByText('Waits for your sign-in')
    button('Sign in', item)
    expect(within(item).queryByRole('button', { name: /password|^Change the sign-in( of “Old gateway”)?$/ })).toBeNull()
  }
  const files = connection('Customer files').id
  await user.click(button('Open Customer files in Files'))
  await screen.findAllByText(/^“Old gateway” wants something at the sign-in that only you have/)
  expect(screen.queryByRole('button', { name: /password|Change the sign-in/ })).toBeNull()

  const { id } = await store.startTransfer({
    sources: [{ connection: 'local', path: 'home/user/Documents/Budget 2026.xlsx' }],
    target: { connection: files, path: '' },
  })
  act(() => fake.transfers.step(1))
  act(() => navigate('transfers', { id }))
  await screen.findByText(/^Sign in to the server and answer what it asks\. Then the transfer goes on by itself/)
  expect(screen.queryByRole('link', { name: /password|Change the sign-in|Open Connections/ })).toBeNull()
  await user.click(button('Sign in'))
  await user.type(within(await screen.findByRole('dialog', { name: 'Sign in to Old gateway' })).getByLabelText('Verification code:'), '123456{Enter}')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(fake.signIns.answers).toEqual(['123456'])
})

test('a server without SFTP does not look broken while others are reached through it', async () => {
  const text = 'the sign-in has worked, but this server gives no files over SFTP; if it only leads to other servers, that still works'
  connection('Lab gateway').fails = ['remote_error', text]
  connection('Backup server').fails = ['remote_error', text]
  connection('Old gateway').fails = ['remote_error', 'the server has closed the connection']
  await show()
  for (const name of ['Lab gateway', 'Measurements', 'Backup server', 'Old gateway']) await user.click(button(`Check ${name}`))
  const gate = await row('Lab gateway')
  await within(gate).findByRole('heading', { name: 'This server gives no files' })
  await within(await row('Measurements')).findByText('Works')
  within(gate).getByText('Gives no files')
  within(gate).getByText(`T${text.slice(1)}.`)
  within(gate).getByText('“Measurements” can still be reached through it.')
  expect(within(gate).queryByText('Does not work')).toBeNull()

  // Nobody is behind this one, so it is of no use as it is.
  const alone = await row('Backup server')
  await within(alone).findByText('Does not work')
  within(alone).getByText(`T${text.slice(1)}.`)
  // Any other error can also mean that the way is closed.
  const broken = await row('Old gateway')
  await within(broken).findByText('Does not work')
  within(broken).getByText('“Customer files” is reached through it.')
})

test('that a server without SFTP still leads to others is only said when one of them has shown it', async () => {
  const text = 'the sign-in has worked, but this server gives no files over SFTP'
  connection('Lab gateway').fails = ['remote_error', text]
  connection('Measurements').fails = ['remote_denied', 'the jump server "Lab gateway" does not allow to go on', { connection: connection('Lab gateway').id }]
  await show()
  const gate = await row('Lab gateway')
  const unknown = '“Measurements” goes through it, but no check shows yet that this still works.'
  await user.click(button('Check Lab gateway'))
  await within(gate).findByText('Gives no files')
  within(gate).getByText(unknown)
  await user.click(button('Check Measurements'))
  await within(await row('Measurements')).findByText('Does not work')
  within(gate).getByText(unknown)
  delete connection('Measurements').fails
  await user.click(button('Check Measurements'))
  await within(gate).findByText('“Measurements” can still be reached through it.')
  expect(within(gate).queryByText(unknown)).toBeNull()

  // It can lead to one server and not to another.
  const denied = 'the jump server "Lab gateway" does not allow connections to forbidden.example.com:22'
  const other = connection('Backup server')
  other.options['jump'] = { value: connection('Lab gateway').id }
  other.fails = ['remote_denied', denied, { connection: connection('Lab gateway').id }]
  act(() => store.refresh())
  await user.click(button('Check Backup server'))
  await within(await row('Backup server')).findByText('Does not work')
  await within(gate).findByText(
    '“Measurements” can still be reached through it. “Backup server” goes through it too, but no check shows yet that this still works.',
  )
})

test('a server behind has been reached if it has asked or refused something itself', async () => {
  connection('Lab gateway').fails = ['remote_error', 'the sign-in has worked, but this server gives no files over SFTP']
  const behind = connection('Measurements')
  await show()
  const gate = await row('Lab gateway')
  await user.click(button('Check Lab gateway'))
  /** Whether the row of the gateway says that it still leads there, after a check there has ended with this title. */
  const leads = async (title: string) => {
    await user.click(button('Check Measurements'))
    await within(await row('Measurements')).findByRole('heading', { name: title })
    if (within(gate).queryByText(reached)) return true
    within(gate).getByText(unknown)
    return false
  }
  const reached = '“Measurements” can still be reached through it.'
  const unknown = '“Measurements” goes through it, but no check shows yet that this still works.'

  behind.key = { address: 'results.lab.example:2222', key_type: 'ssh-ed25519', fingerprint: 'SHA256:results' }
  expect(await leads('filebridge does not know results.lab.example:2222 yet')).toBe(true)
  delete behind.key
  connection('Office gateway').fails = ['remote_auth_failed', 'unable to authenticate']
  expect(await leads('The jump server “Office gateway” refused the sign-in')).toBe(false)
  delete connection('Office gateway').fails

  behind.fails = ['remote_auth_failed', 'the server refused the sign-in: unable to authenticate']
  expect(await leads('The server refused the sign-in')).toBe(true)
  // With a key, the same code can also mean that its file is gone, and then nobody has asked the server.
  behind.options['key_file'] = { value: '~/.ssh/lab' }
  behind.fails = ['remote_auth_failed', 'the key file of this connection is not there or cannot be read; put it back']
  act(() => store.refresh())
  await within(await row('Measurements')).findByText('~/.ssh/lab')
  expect(await leads('The server refused the sign-in')).toBe(false)
})

test('with two servers of the same name, the dialog says which one gets the password', async () => {
  const [old, office] = [connection('Old gateway'), connection('Office gateway')]
  old.label = office.label = 'Gateway'
  office.fails = ['remote_auth_failed', 'unable to authenticate']
  await show()
  for (const [behind, server] of [['Customer files', 'admin@old-gate.example.com'], ['Database server', 'admin@gate.example.com']] as const) {
    await user.click(button(`Check ${behind}`))
    await user.click(await within(await row(behind)).findByRole('button', { name: /of “Gateway”$/ }))
    const dialog = await screen.findByRole('dialog', { name: 'Change the sign-in of “Gateway”' })
    expect(dialog.textContent).toContain(`This is about ${server}. `)
    await user.click(button('Cancel', dialog))
  }
})

/** The checks of a connection end only when the test lets them, with what the engine has found out at their beginning. */
function holdChecks(label: string) {
  const { id } = connection(label)
  const held: (() => void)[] = []
  const check = store.client.check.bind(store.client)
  vi.spyOn(store.client, 'check').mockImplementation(async (each) => {
    const result = await check(each).then((found) => () => found, (err: unknown) => () => { throw err })
    if (each === id) await new Promise<void>((go) => held.push(go))
    return result()
  })
  return {
    count: () => held.length,
    started: (count: number) => waitFor(() => expect(held).toHaveLength(count)),
    end: (n: number) => act(async () => held[n]?.()),
  }
}

test('a check that was on its way when the password of the jump server has changed is done again', async () => {
  const files = holdChecks('Customer files')
  await show()
  const [gate, behind] = [await row('Old gateway'), await row('Customer files')]
  await user.click(button('Check Old gateway'))
  await user.click(await within(gate).findByRole('button', { name: 'Enter a new password' }))
  const dialog = await screen.findByRole('dialog', { name: 'Change the sign-in of “Old gateway”' })
  await user.type(await within(dialog).findByLabelText('Password'), 'right')
  // It begins while the dialog is open, as those do that an import checks one after the other.
  act(() => button('Check Customer files').click())
  await files.started(1)
  await user.keyboard('{Enter}')
  await within(gate).findByText('Works')
  await files.end(0)
  await files.started(2)
  await files.end(1)
  await within(behind).findByText('Works')
  expect(files.count()).toBe(2)
})

test('a check that has met the old answer about a server is done again, and any other one is not', async () => {
  connection('Office gateway').key = { address: 'gate.example.com:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:gate' }
  const lab = holdChecks('Lab gateway')
  await show()
  const [gate, behind] = [await row('Office gateway'), await row('Lab gateway')]
  await user.click(button('Check Office gateway'))
  await user.click(button('Check Lab gateway'))
  await lab.started(1)
  await user.click(await within(gate).findByRole('button', { name: 'Review the key' }))
  await user.click(button('Trust this key', await screen.findByRole('dialog')))
  await within(gate).findByText('Works')
  await lab.end(0)
  await lab.started(2)
  await lab.end(1)
  await within(behind).findByText('Works')

  // This one had nothing to do with the server that is asked about.
  connection('Backup server').key = { address: 'other.example.com:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:other' }
  await user.click(button('Check Backup server'))
  await user.click(button('Check Lab gateway'))
  await lab.started(3)
  const other = await row('Backup server')
  await user.click(await within(other).findByRole('button', { name: 'Review the key' }))
  await user.click(button('Trust this key', await screen.findByRole('dialog')))
  await within(other).findByText('Works')
  await lab.end(2)
  await within(behind).findByText('Works')
  expect(lab.count()).toBe(3)
})

test('a pane and a transfer lead to the password of the jump server too', async () => {
  await show()
  const files = connection('Customer files').id
  await user.click(button('Open Customer files in Files'))
  await user.click(await screen.findByRole('button', { name: 'Enter the password of “Old gateway”' }))
  const dialog = await screen.findByRole('dialog', { name: 'Change the sign-in of “Old gateway”' })
  await user.click(button('Cancel', dialog))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(window.location.pathname + window.location.search).toBe('/connections')
  // The focus came from another screen, so it goes to the row that this was about.
  expect(document.activeElement).toBe(await row('Old gateway'))

  const { id } = await store.startTransfer({
    sources: [{ connection: 'local', path: 'home/user/Documents/Budget 2026.xlsx' }],
    target: { connection: files, path: '' },
  })
  act(() => fake.transfers.step(1))
  await user.click(screen.getByRole('link', { name: 'Transfers' }))
  await waitFor(() => expect(document.querySelector(`[data-transfer="${id}"]`)?.textContent).toContain('The jump server “Old gateway” refused the sign-in'))
  act(() => navigate('transfers', { id }))
  await screen.findByText(/^Correct its sign-in, for example if its password was changed or its key has a passphrase\./)
  await user.click(screen.getByRole('link', { name: 'Enter the password of “Old gateway”' }))
  await user.type(await within(await screen.findByRole('dialog')).findByLabelText('Password'), 'right{Enter}')
  await within(await row('Old gateway')).findByText('Works')
  expect(window.location.pathname + window.location.search).toBe('/connections')
})

test('a connection that others need cannot be deleted, and the question says who they are', async () => {
  await show()
  await askToDelete('Office gateway')
  const dialog = await screen.findByRole('dialog', { name: '“Office gateway” is still needed' })
  expect(dialog.textContent).toContain('“Database server”, “Lab gateway” and “Measurements” are reached through it. Delete them first.')
  expect(within(dialog).queryByRole('button', { name: /Delete/ })).toBeNull()
  await user.keyboard('{Enter}')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(requests('DELETE')).toEqual([])
  await askToDelete('Lab gateway')
  const inner = await screen.findByRole('dialog', { name: '“Lab gateway” is still needed' })
  expect(inner.textContent).toContain('“Measurements” is reached through it. Delete “Measurements” first.')
  await user.keyboard('{Escape}')
  // The last one of a chain can go.
  await askToDelete('Measurements')
  await user.click(button('Delete connection', await screen.findByRole('dialog')))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Measurements' })).toBeNull())
})

test('if the list is old, the engine says that others need the connection, and nothing deletes it anyway', async () => {
  await show()
  connection('Lab gateway').options['jump'] = { value: connection('Backup server').id }
  await askToDelete('Backup server')
  await user.click(button('Delete connection', await screen.findByRole('dialog', { name: 'Delete “Backup server”?' })))
  const dialog = await screen.findByRole('dialog', { name: '“Backup server” is still needed' })
  expect(within(dialog).queryByRole('button', { name: /anyway/ })).toBeNull()
  expect(fake.connections.some(({ label }) => label === 'Backup server')).toBe(true)
})

test('a server that does not work is not replaced while others go through it', async () => {
  await show()
  await openForm('bastion')
  await type('Name', 'Gate')
  await type('Server', 'gate2.example.com')
  await user.click(button('Save and check'))
  await user.click(await screen.findByRole('button', { name: 'Do not connect' }))
  const made = connection('Gate')
  delete made.key
  made.fails = ['remote_unreachable', 'no route to host']
  await user.click(button('Check Gate'))
  const gate = await row('Gate')
  await within(gate).findByRole('button', { name: 'Change the settings' })
  connection('Lab gateway').options['jump'] = { value: made.id }
  act(() => store.refresh())
  await within(gate).findByText(/“Lab gateway” and “Measurements” are reached through it\./)
  expect(within(gate).queryByRole('button', { name: 'Change the settings' })).toBeNull()
})

test('a changed key on the way says which server it is, also above a list that is there', async () => {
  await show()
  await user.click(button('Open Measurements in Files'))
  const pane = await screen.findByRole('region', { name: 'Right pane' })
  await within(pane).findByRole('row', { name: /^2026/ })
  const changed = { key_type: 'ssh-ed25519', fingerprint: 'SHA256:new', old_fingerprint: 'SHA256:old' }
  const title = async (name: string) => {
    await user.click(button('Reload', pane))
    return within(pane).findByRole('heading', { name })
  }
  connection('Office gateway').key = { address: 'gate.example.com:22', ...changed }
  expect(await title('The key of the jump server “Office gateway” has changed, and this list is old')).toBeTruthy()
  delete connection('Office gateway').key
  connection('Measurements').key = { address: 'results.lab.example:2222', ...changed }
  expect(await title('The key of this server has changed, and this list is old')).toBeTruthy()
})

test('the list looks at each connection only a few times, however many are behind one server', async () => {
  const some = connection('Backup server')
  const made = (label: string, jump?: string) => ({
    ...some,
    id: `c_${label}`,
    label,
    options: { host: { value: label }, ...(jump && { jump: { value: jump } }) },
  })
  const looksPerServer = async (count: number) => {
    fake.connections.splice(1, Infinity, ...Array.from({ length: count }, (_, n) => made(`server-${n}`, 'c_gate')), made('gate'))
    act(() => store.refresh())
    await waitFor(() => expect(store.getState().connections.data).toHaveLength(count + 2))
    let looks = 0
    for (const each of store.getState().connections.data ?? []) {
      const { options } = each
      Object.defineProperty(each, 'options', { get: () => (looks++, options) })
    }
    await show()
    expect((await row('gate')).textContent).toContain(`“server-0”, “server-1”, “server-2” and ${count - 3} more are reached through it.`)
    cleanup()
    return looks / count
  }
  const few = await looksPerServer(10)
  expect(await looksPerServer(60)).toBeLessThanOrEqual(few)
})

test('a changed key on the way says which server it is, and what has been sent', async () => {
  connection('Database server').key = {
    address: 'db.internal.example:22 via gate.example.com:22',
    key_type: 'ssh-ed25519',
    fingerprint: 'SHA256:new',
    old_fingerprint: 'SHA256:old',
  }
  connection('Lab gateway').key = { address: 'lab.internal.example:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:lab' }
  await show()
  const server = await row('Database server')
  await user.click(button('Check Database server'))
  await user.click(await within(server).findByRole('button', { name: 'Review the change' }))
  // The way is in the text, and not in the middle of the address.
  const dialog = await screen.findByRole('dialog', { name: 'Do not connect to db.internal.example:22 yet' })
  expect(dialog.textContent).toContain('which it has reached through “Office gateway” (gate.example.com:22). No password for it has been sent.')
  expect(dialog.textContent).not.toContain('nothing has been sent')
  await user.click(button('Do not connect', dialog))

  // The question is about a server on the way, so the row says that.
  await user.click(button('Check Measurements'))
  const behind = await row('Measurements')
  await within(behind).findByRole('heading', { name: 'filebridge does not know lab.internal.example:22 yet' })
  expect(behind.textContent).toContain('This server is on the way to the connection.')
  expect(server.textContent).not.toContain('on the way to the connection')
})
