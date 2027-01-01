import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import { FakeEngine } from '../../fake/engine'
import { memorySession } from '../../test/engine'

// Servers that ask the user something at the sign-in, such as for a one-time code.

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
let sent: string[]
/** What the engine waits for before it begins a sign-in. */
let begins: Promise<void> | null

const requests = (route: string) => sent.filter((each) => each.startsWith(route)).length

beforeEach(async () => {
  fake = new FakeEngine()
  sent = []
  begins = null
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      sent.push(`${init.method} ${url}`)
      if (url.endsWith('/sign-in')) await begins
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
const connection = (label: string) => {
  const found = fake.connections.find((each) => each.label === label)
  if (!found) throw new Error(`the fake engine has no ${label}`)
  return found
}
const wants = (label: string, text = 'Verification code: ', echo = false, takes = ['123456']) => {
  connection(label).asks = { text, echo, takes }
}
const dialog = (label: string) => screen.findByRole('dialog', { name: `Sign in to ${label}` })

test('one code signs in, and everything that waits for that server goes on', async () => {
  wants('Backup server')
  const { id } = fake.volumes.create({ connection: connection('Backup server').id, read_only: true })
  void fake.volumes.mount(id)
  await show()
  const server = await row('Backup server')
  within(server).getByText('asks you at each sign-in')
  await user.click(button('Check Backup server'))
  await within(server).findByText('Waits for your sign-in')
  within(server).getByRole('heading', { name: 'The server wants an answer from you' })
  // Nothing is asked before the user wants it.
  expect(requests('POST /v1/connections/') - requests(`POST /v1/connections/${connection('Backup server').id}/check`)).toBe(0)

  await user.click(button('Sign in', server))
  const box = await dialog('Backup server')
  within(box).getByText('The server 192.0.2.10:22 wants an answer that only you have. It goes to that server and nowhere else, and filebridge does not save it.')
  const field = within(box).getByLabelText<HTMLInputElement>('Verification code:')
  expect(document.activeElement).toBe(field)
  expect([field.type, field.autocomplete]).toEqual(['password', 'one-time-code'])
  await user.paste('123456')
  await user.keyboard('{Enter}')
  await within(server).findByText('Works')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(fake.signIns.answers).toEqual(['123456'])
  expect(fake.volumes.list().find((each) => each.id === id)?.state).toBe('on')
})

test('a wrong code is sent once, and the next one only when the user wants to', async () => {
  wants('Backup server')
  await show()
  await user.click(button('Check Backup server'))
  await user.click(await within(await row('Backup server')).findByRole('button', { name: 'Sign in' }))
  await user.type(within(await dialog('Backup server')).getByLabelText('Verification code:'), '000000{Enter}')
  const text = await screen.findByText(/^“Backup server” has not let you in; the code can be wrong, too old or used already/)
  expect(text.getAttribute('role')).toBe('alert')
  expect(fake.signIns.answers).toEqual(['000000'])
  await user.click(button('Try again', await dialog('Backup server')))
  const field = await within(await dialog('Backup server')).findByLabelText<HTMLInputElement>('Verification code:')
  expect(field.value).toBe('')
  expect(document.activeElement).toBe(field)
  await user.keyboard('123456{Enter}')
  await within(await row('Backup server')).findByText('Works')
  expect(fake.signIns.answers).toEqual(['000000', '123456'])
})

test('the menu of Duo keeps its lines, and an empty answer is one too, but not by mistake', async () => {
  const menu = 'Duo two-factor login for ada\n\nEnter a passcode or select one of the following options:\n\n 1. Duo Push to XXX-XXX-1234\n 2. SMS passcodes\n\nPasscode or option (1-2): '
  wants('Backup server', menu, true, [''])
  await show()
  await user.click(button('Check Backup server'))
  await user.click(await within(await row('Backup server')).findByRole('button', { name: 'Sign in' }))
  const box = await dialog('Backup server')
  for (const line of ['Duo two-factor login for ada', '1. Duo Push to XXX-XXX-1234', '2. SMS passcodes']) within(box).getByText(line)
  expect(within(box).getByLabelText<HTMLInputElement>('Passcode or option (1-2):').type).toBe('text')
  await user.keyboard('{Enter}')
  await within(box).findByText('Nothing is entered yet. If the server wants an empty answer, send it once more.')
  expect(fake.signIns.answers).toEqual([])
  await user.keyboard('{Enter}')
  await within(await row('Backup server')).findByText('Works')
  expect(fake.signIns.answers).toEqual([''])
})

test('a server on the way asks for itself, and its words cannot pose as ours', async () => {
  wants('Old gateway', 'Token\u202e: ')
  await show()
  await user.click(button('Check Customer files'))
  const behind = await row('Customer files')
  within(behind).getByRole('heading', { name: 'The jump server “Old gateway” wants an answer from you' })
  await user.click(button('Sign in', behind))
  const box = await dialog('Old gateway')
  within(box).getByLabelText('Token\\u202e:')
  await user.click(button('Cancel', box))
  await waitFor(() => expect(requests('DELETE /v1/sign-ins/')).toBe(1))
  expect(fake.signIns.answers).toEqual([])
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a question that another window has answered goes away', async () => {
  wants('Backup server')
  await show()
  await user.click(button('Check Backup server'))
  const server = await row('Backup server')
  await user.click(await within(server).findByRole('button', { name: 'Sign in' }))
  const field = within(await dialog('Backup server')).getByLabelText('Verification code:')
  const other = fake.signIns.begin(connection('Backup server'))
  fake.signIns.answer(other.id, { step: other.step, answers: ['123456'] })
  await user.type(field, '654321{Enter}')
  await within(server).findByText('Works', undefined, { timeout: 5_000 })
  expect(fake.signIns.answers).toEqual(['123456'])
})

test('a sign-in that is given up before the server has asked does not go on', async () => {
  wants('Backup server')
  let begin = () => {}
  begins = new Promise((resolve) => (begin = resolve))
  await show()
  await user.click(button('Check Backup server'))
  await user.click(await within(await row('Backup server')).findByRole('button', { name: 'Sign in' }))
  await user.click(button('Cancel', await dialog('Backup server')))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(requests('DELETE /v1/sign-ins/')).toBe(0) // nobody knows yet which one it is
  begin()
  await waitFor(() => expect(requests('DELETE /v1/sign-ins/')).toBe(1))
})
