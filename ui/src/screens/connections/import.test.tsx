import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import type { Code, Details, ImportChoice, ImportEntry, LookState } from '../../engine/types'
import { FakeEngine } from '../../fake/engine'
import { noDetails } from '../../fake/world'
import { memorySession } from '../../test/engine'
import { ConnectionsScreen } from '.'
import { type Checked, inTurn } from './checks'
import { Imported } from './Imported'
import { fileName } from './importWords'

// They work as always, and their calls are counted.
vi.mock('./importWords', { spy: true })

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
let sent: { route: string; body: unknown }[]
/** The answer to this route gets lost. */
let lost: string | null
/** How many checks run at the same time, and how many have at most. */
let checks: { now: number; most: number }

const requests = (route: string) => sent.filter((each) => each.route === route).map((each) => each.body)

beforeEach(async () => {
  fake = new FakeEngine()
  sent = []
  lost = null
  checks = { now: 0, most: 0 }
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const body: unknown = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
      sent.push({ route: `${init.method} ${url}`, body })
      if (url.endsWith('/check')) checks.most = Math.max(checks.most, ++checks.now)
      const answer = await fake.fetch(url, init)
      if (url.endsWith('/check')) checks.now--
      if (`${init.method} ${url}` === lost) throw new TypeError('Failed to fetch')
      return answer
    },
    retryFirst: 5,
    retryMost: 20,
  })
  act(() => navigate('connections', {}))
  await store.signIn(fake.ticket())
})
afterEach(() => store.stop())

const button = (name: string | RegExp, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })
const box = (name: string) => screen.getByRole<HTMLInputElement>('checkbox', { name })
const field = (name: string) => screen.getByLabelText<HTMLInputElement>(name)
const title = (name: string) => screen.findByRole('heading', { level: 1, name })
const importButton = () => button(/^Import( \d+ connections?)?$/)
const entry = (name: string) => screen.getByRole('listitem', { name })

async function show() {
  render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
    </EngineProvider>,
  )
  await screen.findByRole('listitem', { name: 'This computer' })
}

async function openSSH() {
  await show()
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: /^SSH/ }))
  await title('Import connections from SSH')
}

async function openRclone() {
  await show()
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: /^rclone/ }))
  await user.type(await screen.findByLabelText('Password of the rclone configuration'), 'open{Enter}')
  await title('Import connections from rclone')
}

async function openFile(content: string | Uint8Array<ArrayBuffer>) {
  await show()
  await user.click(button('Import'))
  await user.upload(await screen.findByLabelText('Files with the settings of another program'), new File([content], 'my.conf'))
}

/** What the next previews have, in place of all that the fake engine knows. */
function changeEntries(change: (entries: ImportEntry[]) => ImportEntry[]) {
  const create = fake.imports.create.bind(fake.imports)
  vi.spyOn(fake.imports, 'create').mockImplementation((body) => {
    const preview = create(body)
    preview.entries = change(preview.entries)
    return preview
  })
}

const loseTheAnswer = () => {
  lost = `POST /v1/imports/${new URLSearchParams(window.location.search).get('import')}/connections`
}

const messageOf = (control: Element) => document.getElementById(control.getAttribute('aria-errormessage') ?? '')?.textContent

const choiceSent = () => sent.findLast(({ route }) => /^POST .*\/imports\/i_\d+\/connections$/.test(route))?.body as ImportChoice

test('a file with a password is opened, and what works comes over without a check', async () => {
  await show()
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: /^rclone/ }))
  const password = await screen.findByLabelText<HTMLInputElement>('Password of the rclone configuration')
  fake.delay = 40
  // What is typed before the answer would get an answer that is not about it.
  await user.type(password, 'nope{Enter}open')
  await screen.findByText('This password does not open the file.')
  expect(password.value).toBe('nope')
  fake.delay = 0
  await user.clear(password)
  expect(screen.queryByText('This password does not open the file.')).toBeNull()
  await user.type(password, 'open{Enter}')
  await title('Import connections from rclone')

  // Each entry says where it leads and what stays behind.
  expect(entry('nas').textContent).toContain('me@nas.example.com:2222')
  expect(entry('cloud').textContent).toContain('Left out: no_check_certificate. filebridge always checks certificates.')
  expect(entry('backup').textContent).toContain('Already there as “Backup server”.')
  expect(box('backup').checked).toBe(false)
  expect(entry('prints').textContent).toContain('Like “Print shop”, but with another password or key, or none.')
  expect(box('old web host').checked).toBe(false)

  await user.type(field('Password of old web host'), 'hunter2')
  expect(box('old web host').checked).toBe(true)
  const before = fake.connections.length
  await user.click(button('Import 11 connections'))
  const message = await screen.findByRole('group', { name: 'Imported connections' })
  expect(message.textContent).toContain('11 connections were imported')
  await waitFor(() => expect(document.activeElement).toBe(message))
  expect(fake.connections).toHaveLength(before + 11)
  expect(choiceSent().entries.find(({ key }) => key === 'old web host')).toEqual({ key: 'old web host', secrets: { pass: 'hunter2' } })
  // The preview has ended with that, so nobody has to end it.
  expect(sent.filter(({ route }) => route.startsWith('DELETE'))).toEqual([])
  // They stand first, and nobody has tried them.
  const rows = screen.getAllByRole('listitem').filter((each) => each.hasAttribute('aria-label'))
  expect(rows.slice(0, 12).map((each) => each.textContent.includes('New'))).toEqual([...Array<boolean>(11).fill(true), false])
  expect(rows[11]?.getAttribute('aria-label')).toBe('This computer')
  expect(sent.filter(({ route }) => route.endsWith('/check'))).toEqual([])
  expect(window.location.search).toBe('')
})

test('the description of a connection in rclone is shown before the import, and is its note afterwards', async () => {
  changeEntries((all) => all.filter(({ key }) => key === 'nas').map((each) => ({ ...each, note: 'In the cellar\nSecond line' })))
  await openRclone()
  expect(entry('nas').textContent).toContain('Note: In the cellar')
  expect(entry('nas').textContent).not.toContain('Second line')
  await user.click(button('Import 1 connection'))
  await screen.findByRole('group', { name: 'Imported connections' })
  expect(fake.connections.find(({ label }) => label === 'nas')?.note).toBe('In the cellar\nSecond line')
  expect(screen.getByRole('listitem', { name: 'nas' }).textContent).toContain('In the cellar')
})

test('a service whose sign-in stays with the other program gets one of its own', async () => {
  await openRclone()
  expect(entry('company box').textContent).toContain('Sign in after the import.')
  await user.click(box('All 12: Ready')) // the one that is there twice comes along
  await user.click(box('All 12: Ready'))
  await user.click(box('company box'))
  await user.click(button('Import 1 connection'))
  const message = await screen.findByRole('group', { name: 'Imported connections' })
  expect(message.textContent).toContain('It still needs a sign-in. The list has a button for that.')
  expect(within(message).queryByRole('button', { name: /^Check/ })).toBeNull()

  await user.click(button('Sign in', entry('company box')))
  await title('Sign in: company box')
  expect(screen.queryByText('Use the same account as before.')).toBeNull()
  await user.click(button('Continue'))
  await screen.findByRole('heading', { name: 'Sign in to Box' })
  act(() => fake.drafts.browser(true))
  await waitFor(() => expect(entry('company box').textContent).toContain('Works'), { timeout: 3_000 })
  expect(within(entry('company box')).queryByRole('button', { name: 'Sign in' })).toBeNull()
})

test('what cannot be imported is folded away and has no box', async () => {
  await openRclone()
  expect(screen.queryByRole('listitem', { name: 'elsewhere' })).toBeNull()
  await user.click(button(/^Cannot be imported/))
  expect(entry('elsewhere').textContent).toContain('leads to nas')
  expect(entry('elsewhere').textContent).toContain('Import “nas” first')
  expect(entry('minio').textContent).toContain('It is not encrypted')
  expect(within(entry('elsewhere')).queryByRole('checkbox')).toBeNull()
})

test('an encrypted folder comes together with its server, and stands below it', async () => {
  await openRclone()
  expect(entry('secret').textContent).toContain('in nas: backup/vault')
  await user.click(box('All 12: Ready')) // the one that is there twice comes along
  await user.click(box('All 12: Ready'))
  await user.click(box('secret'))
  expect(box('nas').checked).toBe(true)
  await user.click(box('nas'))
  expect(box('secret').checked).toBe(false)
  await user.click(box('secret'))
  await user.click(button('Import 2 connections'))
  await screen.findByRole('group', { name: 'Imported connections' })
  const [vault, nas] = ['secret', 'nas'].map((name) => fake.connections.find(({ label }) => label === name))
  expect(vault?.builds_on).toEqual([{ connection: nas?.id, path: 'backup/vault' }])
})

test('one passphrase opens a key for all that use it, and Enter does not import yet', async () => {
  await openSSH()
  expect(importButton().textContent).toBe('Import 2 connections')
  await user.type(field('Passphrase of id_ed25519'), 'phrase{Enter}')
  expect(importButton().textContent).toBe('Import 5 connections')
  expect(screen.getAllByRole('status').map(({ textContent }) => textContent)).toContain('5 connections chosen')
  expect(choiceSent()).toBeUndefined()

  await user.click(box('Use the SSH agent for lab'))
  await user.click(box('Trust the known key of the server web'))
  await user.click(button('Change the name of web'))
  const name = screen.getByLabelText('Name in filebridge')
  expect(document.activeElement).toBe(name)
  await user.clear(name)
  await user.type(name, 'Web shop')
  await user.click(button('Import 6 connections'))
  await screen.findByRole('group', { name: 'Imported connections' })
  const secrets = { key_file_pass: 'phrase' }
  expect(choiceSent().entries).toEqual([
    { key: 'build', trust: true },
    { key: 'router' },
    { key: 'web', label: 'Web shop', secrets },
    { key: 'mail', secrets, trust: true },
    { key: 'shop', secrets },
    { key: 'lab', use_agent: true },
  ])
})

test('who takes a server behind another one takes that one too, and answers for it', async () => {
  await openSSH()
  expect(box('behind').checked).toBe(false)
  expect(entry('behind').textContent).toContain('It is reached through “bastion”, which comes along with it.')
  // The note says it better.
  expect(entry('behind').textContent).not.toContain('leads to')
  await user.click(box('behind'))
  expect(box('bastion').checked).toBe(true)
  await user.click(button('Import 4 connections'))
  expect(document.activeElement).toBe(field('Password of bastion'))
  expect(choiceSent()).toBeUndefined()

  // Without the way, the other one cannot come.
  await user.click(box('bastion'))
  expect([box('bastion').checked, box('behind').checked]).toEqual([false, false])
  await user.click(box('behind'))
  await user.type(field('Password of bastion'), 'hunter2')
  await user.click(button('Import 4 connections'))
  await screen.findByRole('group', { name: 'Imported connections' })
  expect(choiceSent().entries.slice(2)).toEqual([{ key: 'bastion', secrets: { pass: 'hunter2' }, trust: true }, { key: 'behind' }])
  const [way] = fake.connections.filter(({ label }) => label === 'bastion')
  expect(entry('behind').textContent).toContain('through bastion')
  expect(fake.connections.find(({ label }) => label === 'behind')?.options['jump']).toEqual({ value: way?.id })
  expect(within(entry('bastion')).queryByRole('button', { name: /^Open/ })).toBeNull()
})

test('what nobody wants any more has no problem', async () => {
  await openSSH()
  await user.click(box('behind'))
  // Both use the same key.
  for (const name of ['web', 'mail']) await user.click(box(name))
  await user.click(importButton())
  const isWrong = (name: string) => field(name).getAttribute('aria-invalid') === 'true'
  const passphrase = 'Passphrase of id_ed25519'
  expect([isWrong(passphrase), isWrong('Password of bastion')]).toEqual([true, true])

  await user.click(box('behind'))
  expect(box('bastion').checked).toBe(false)
  expect([isWrong(passphrase), isWrong('Password of bastion')]).toEqual([true, false])
  await user.click(box('web'))
  expect(isWrong(passphrase)).toBe(true)
  await user.click(box('mail'))
  expect(isWrong(passphrase)).toBe(false)
  expect(within(entry('bastion')).queryByRole('alert')).toBeNull()
})

test('a server on the way that was deleted meanwhile leads to reading the file again', async () => {
  const isGate = ({ label }: { label: string }) => label === 'Backup server'
  changeEntries((all) => {
    const gate = fake.connections.find(isGate)
    return all
      .filter(({ key }) => ['bastion', 'behind'].includes(key))
      .map((each) => (each.key === 'behind' ? { ...each, suggested: true } : gate ? { ...each, state: 'known', same_as: gate.id } : each))
  })
  await openSSH()
  fake.connections.splice(fake.connections.findIndex(isGate), 1)
  await user.click(button('Import 1 connection'))
  // Its password is not asked for on this page, so a problem there would be out of sight.
  await screen.findByRole('heading', { name: 'The connection for “bastion” was deleted meanwhile' })
  screen.getByText(/^Others are reached through it, so nothing was imported\. Read the file again/)
  expect(choiceSent().entries).toEqual([{ key: 'behind' }])

  await user.click(button('Read it again'))
  await user.type(await screen.findByLabelText('Password of bastion'), 'hunter2')
  await user.click(button('Import 2 connections'))
  await screen.findByRole('group', { name: 'Imported connections' })
  expect(entry('behind').textContent).toContain('through bastion')
})

test('an entry that is refused late does not take the focus from where somebody types', async () => {
  changeEntries((all) => all.filter(({ key }) => ['bastion', 'behind'].includes(key)))
  await openSSH()
  await user.click(box('behind'))
  const password = field('Password of bastion')
  await user.type(password, 'hunter2')
  let refuse: (reason: EngineError) => void = () => {}
  vi.spyOn(store.client, 'takeOver').mockImplementation(() => new Promise((_, no) => (refuse = no)))
  const wrong = new EngineError({ code: 'option_invalid', message: 'the password is not valid', retryable: false, details: { entry: 'bastion', field: 'pass' } })
  await user.click(button('Import 2 connections'))
  const elsewhere = box('behind')
  elsewhere.focus()
  await act(async () => refuse(wrong))
  await waitFor(() => expect(password.getAttribute('aria-invalid')).toBe('true'))
  expect(document.activeElement).toBe(elsewhere)
  await user.click(button('Import 2 connections'))
  await act(async () => refuse(wrong))
  await waitFor(() => expect(document.activeElement).toBe(password))
})

test('a server without files that leads to the others is not counted as broken', async () => {
  changeEntries((all) => all.filter(({ key }) => ['bastion', 'behind'].includes(key)).map((each) => ({ ...each, type: 'sftp' })))
  await openSSH()
  await user.click(box('behind'))
  await user.type(field('Password of bastion'), 'hunter2')
  await user.click(button('Import 2 connections'))
  const message = await screen.findByRole('group', { name: 'Imported connections' })
  const without = 'the sign-in has worked, but this server gives no files over SFTP'
  for (const each of fake.connections) {
    delete each.key
    if (each.label === 'bastion') each.fails = ['remote_error', without]
    const bastion = fake.connections.find(({ label }) => label === 'bastion')?.id ?? ''
    if (each.label === 'behind') each.fails = ['remote_denied', 'the jump server "bastion" does not allow it', { connection: bastion }]
  }
  await user.click(button('Check all'))
  // Its sign-in alone does not show that it leads there.
  await within(message).findByText('None of 2 works. The list says what is wrong.')
  const last = fake.connections.find(({ label }) => label === 'behind')
  if (!last) throw new Error('the import has not saved it')
  delete last.fails
  // Its question for the approval shows that the way is open.
  last.key = { address: 'behind.example.com:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:behind' }
  await user.click(button('Check behind'))
  await within(message).findByText('1 of 2 works. 1 waits for your approval of the server. The list has a button for that.')
  delete last.key
  await user.click(button('Check behind'))
  await within(entry('bastion')).findByText('“behind” can still be reached through it.')
  await within(message).findByText('All of them work.')

  // Nobody is behind it any more, so it is of no use as it is.
  const behind = fake.connections.findIndex(({ label }) => label === 'behind')
  fake.connections.splice(behind, 1)
  act(() => store.refresh())
  await within(message).findByText(/The list says what is wrong\.$/)
  expect(entry('bastion').textContent).toContain('Does not work')
})

test('Enter in the only field does not import either', async () => {
  // A browser sends a form with a single field on Enter, also without a button for that.
  changeEntries((all) => all.filter(({ key }) => key === 'web'))
  await openSSH()
  await user.type(field('Passphrase of id_ed25519'), 'phrase{Enter}')
  expect(importButton().textContent).toBe('Import 1 connection')
  expect(choiceSent()).toBeUndefined()
})

test('without an SSH agent, nobody offers it', async () => {
  fake.imports.agent = false
  await openSSH()
  expect(screen.getByText(/The SSH agent cannot be used/)).toBeDefined()
  expect(screen.queryByRole('checkbox', { name: /SSH agent/ })).toBeNull()
})

test('if the SSH agent is gone when the file is read again, the passphrase can be typed', async () => {
  await openSSH()
  await user.click(box('Use the SSH agent for lab'))
  await user.click(box('Use the SSH agent for printer'))
  expect([box('lab').checked, box('printer').checked]).toEqual([true, true])
  fake.imports.changeFiles()
  await user.click(importButton())
  fake.imports.agent = false
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await screen.findByText(/The SSH agent cannot be used/)
  expect([box('lab').checked, box('printer').checked]).toEqual([false, false])
  await user.type(field('Passphrase of lab'), 'phrase')
  await user.type(field('Password of printer'), 'hunter2')
  // It is there again, but the user has said something else since.
  fake.imports.changeFiles()
  await user.click(importButton())
  fake.imports.agent = true
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await screen.findByRole('checkbox', { name: 'Use the SSH agent for lab' })
  await user.click(button('Import 4 connections'))
  await screen.findByRole('group', { name: 'Imported connections' })
  expect(choiceSent().entries.slice(-2)).toEqual([
    { key: 'lab', secrets: { key_file_pass: 'phrase' } },
    { key: 'printer', secrets: { pass: 'hunter2' } },
  ])
})

test('the SSH agent is not offered for a key with a certificate, which would not count', async () => {
  const certificate = { value: '/home/user/.ssh/keys/lab-cert.pub' }
  changeEntries((all) => all.map((each) => (each.key === 'lab' ? { ...each, options: { ...each.options, pubkey_file: certificate } } : each)))
  await openSSH()
  expect(screen.queryByRole('checkbox', { name: 'Use the SSH agent for lab' })).toBeNull()
  expect(box('Use the SSH agent for id_ed25519').checked).toBe(false)
  await user.click(box('lab'))
  await user.click(importButton())
  expect(screen.getByText('Enter the passphrase.')).toBeDefined()
})

test('an entry with a certificate does not keep the SSH agent from another one with the same key', async () => {
  const certificate = { pubkey_file: { value: '~/.ssh/lab-cert.pub' } }
  changeEntries((all) =>
    all.flatMap((each) => (each.key === 'lab' ? [each, { ...each, key: 'desk', label: 'desk', options: { ...each.options, ...certificate } }] : [each])),
  )
  await openSSH()
  expect(box('desk').checked).toBe(false)
  await user.type(field('Passphrase of lab'), 'open sesame')
  expect(box('desk').checked).toBe(true)
  await user.click(box('Use the SSH agent for lab'))
  expect([box('lab').checked, box('desk').checked]).toEqual([true, false])
  expect(within(entry('desk')).getByText(/^It has a certificate, so it needs the passphrase/)).toBeDefined()
  // Whoever wants it all the same has to enter the passphrase.
  await user.click(box('desk'))
  expect(screen.queryByRole('checkbox', { name: 'Use the SSH agent for lab' })).toBeNull()
  expect(field('Passphrase of lab').disabled).toBe(false)
  await user.click(box('desk'))
  await user.click(importButton())
  await screen.findByRole('group', { name: 'Imported connections' })
  expect(choiceSent().entries.filter(({ key }) => ['lab', 'desk'].includes(key))).toEqual([{ key: 'lab', use_agent: true }])
})

test('many keys are named without comparing each one with all others, and two with one name have their folders', async () => {
  changeEntries((all) =>
    all
      .filter(({ key }) => key === 'lab')
      .flatMap((each) =>
        Array.from({ length: 60 }, (_, n) => {
          const file = n < 2 ? `/keys/${n}/same` : `/keys/id_${n}`
          return { ...each, key: `host${n}`, label: `host${n}`, options: { ...each.options, key_file: { value: file } } }
        }),
      ),
  )
  await openSSH()
  expect(field('Passphrase of /keys/0/same')).toBeDefined()
  expect(field('Passphrase of /keys/1/same')).toBeDefined()
  vi.mocked(fileName).mockClear()
  await user.type(field('Passphrase of id_7'), 'x')
  expect(field('Passphrase of id_7').value).toBe('x')
  expect(vi.mocked(fileName).mock.calls.length).toBeLessThan(20 * 60)
})

test('a key that the SSH agent does not have is said beside the box, and once more if it is chosen all the same', async () => {
  const lacks = { code: 'agent', field: 'key_file_pass', message: 'The SSH agent does not have the key lab. ssh-add gives it the key.' }
  changeEntries((all) => all.map((each) => (each.key === 'lab' ? { ...each, notes: [...each.notes, lacks] } : each)))
  await openSSH()
  const agent = box('Use the SSH agent for lab')
  expect(document.getElementById(agent.getAttribute('aria-describedby') ?? '')?.textContent).toBe(lacks.message)
  await user.click(agent)
  await user.click(importButton())
  await screen.findByText('The SSH agent does not have the key of this entry.')
  // The field is off as long as the agent is chosen, so the way out is the box.
  await waitFor(() => expect(document.activeElement).toBe(agent))
  expect(messageOf(agent)).toBe('The SSH agent does not have the key of this entry.')
  await user.click(agent)
  expect(screen.queryByText('The SSH agent does not have the key of this entry.')).toBeNull()
  await user.type(field('Passphrase of lab'), 'phrase')
  await user.click(importButton())
  await screen.findByRole('group', { name: 'Imported connections' })
})

test('what is missing in a chosen one is asked for, and nothing is sent', async () => {
  await openSSH()
  await user.click(box('web'))
  await user.click(button('Import 3 connections'))
  expect(field('Passphrase of id_ed25519').getAttribute('aria-invalid')).toBe('true')
  expect(document.activeElement).toBe(field('Passphrase of id_ed25519'))
  expect(choiceSent()).toBeUndefined()

  // The engine is the one that tries the passphrase.
  await user.type(field('Passphrase of id_ed25519'), 'wrong')
  await user.click(button('Import 5 connections'))
  await screen.findByText('The passphrase does not open the key.')
  await waitFor(() => expect(document.activeElement).toBe(field('Passphrase of id_ed25519')))
  expect(window.location.search).toMatch(/import=i_/)
})

test('an encrypted folder without its passwords in the file asks for each of them twice', async () => {
  changeEntries((all) => all.map((each) => (each.key === 'secret' ? { ...each, state: 'needs', suggested: false, needs: ['password', 'password2'] } : each)))
  await openRclone()
  await user.click(box('secret'))
  await user.type(field('Password of secret'), 'my own pasword')
  await user.type(field('The same password again, of secret'), 'my own password')
  await user.type(field('Password2 of secret'), 'a second one')
  await user.click(importButton())
  expect(within(entry('secret')).getAllByText('The two are not the same.')).toHaveLength(2)
  expect(document.activeElement).toBe(field('The same password again, of secret'))
  await user.clear(field('Password of secret'))
  await user.type(field('Password of secret'), 'my own password')
  await user.click(importButton())
  expect(document.activeElement).toBe(field('The same password2 again, of secret'))
  expect(choiceSent()).toBeUndefined()
})

test('an error about one entry stands there', async () => {
  await openSSH()
  await user.click(button('Change the name of build'))
  await user.type(screen.getByLabelText('Name in filebridge'), 'x'.repeat(100))
  await user.click(importButton())
  await within(entry(`build${'x'.repeat(100)}`)).findByText('The label must have 1 to 100 characters.')
  expect(document.activeElement).toBe(screen.getByLabelText('Name in filebridge'))
})

test('an error about an entry without a field for it is joined with its box', async () => {
  const lacks = { code: 'agent', field: 'key_file_pass', message: 'The SSH agent does not have the key.' }
  changeEntries((all) => all.map((each) => (each.key === 'printer' ? { ...each, notes: [...each.notes, lacks] } : each)))
  await openSSH()
  await user.click(box('Use the SSH agent for printer'))
  expect(box('printer').getAttribute('aria-errormessage')).toBeNull()
  await user.click(importButton())
  await within(entry('printer')).findByText('The SSH agent does not have the key of this entry.')
  expect(messageOf(box('printer'))).toBe('The SSH agent does not have the key of this entry.')
})

test('an error is gone with the entry or the key that it is about', async () => {
  await openSSH()
  await user.click(button('Change the name of build'))
  await user.type(screen.getByLabelText('Name in filebridge'), 'x'.repeat(100))
  await user.click(importButton())
  await screen.findByText('The label must have 1 to 100 characters.')
  // Not all of them are ticked at first, so the first click ticks the rest, and the second one takes all of them off.
  await user.click(box('All 3: Ready'))
  await user.click(box('All 3: Ready'))
  expect(screen.queryByText('The label must have 1 to 100 characters.')).toBeNull()

  await user.click(box('web'))
  await user.click(importButton())
  expect(field('Passphrase of id_ed25519').getAttribute('aria-invalid')).toBe('true')
  await user.click(box('web'))
  expect(field('Passphrase of id_ed25519').getAttribute('aria-invalid')).toBeNull()
})

test('a server that was left out stays out, also if rclone has written something about it into the file', async () => {
  let isUsed = false
  changeEntries((all) =>
    all.map((each) => (isUsed && ['router', 'printer'].includes(each.key) ? { ...each, options: { ...each.options, shell_type: { value: 'unix' } } } : each)),
  )
  await openSSH()
  await user.click(box('router'))
  await user.type(field('Password of printer'), 'hunter2')
  isUsed = true
  fake.imports.changeFiles()
  await user.click(button('Import 2 connections'))
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await waitFor(() => expect(screen.queryByRole('heading', { name: /something has changed$/ })).toBeNull())
  expect(box('router').checked).toBe(false)
  expect(field('Password of printer').value).toBe('hunter2')
  await user.click(button('Import 2 connections'))
  await screen.findByRole('group', { name: 'Imported connections' })
})

test('what has come from another window is in the list as soon as this one hears of a change', async () => {
  await openSSH()
  const { data } = store.getState().connections
  const [first] = fake.connections
  if (first) fake.connections.push({ ...first, id: 'c_other', label: 'other' })
  fake.imports.changeFiles()
  await user.click(importButton())
  await waitFor(() => expect(store.getState().connections.data).toHaveLength((data?.length ?? 0) + 1))
})

test('a file that has changed is read again, and what was typed stays', async () => {
  await openSSH()
  await user.type(field('Passphrase of id_ed25519'), 'phrase')
  await user.click(box('router'))
  fake.imports.changeFiles()
  await user.click(button('Import 4 connections'))
  await screen.findByRole('heading', { name: 'Nothing was imported, because something has changed' })
  const { search } = window.location
  await user.click(button('Read it again'))
  await waitFor(() => expect(window.location.search).not.toBe(search))
  expect(screen.queryByText('Nothing was imported, because something has changed')).toBeNull()
  expect(field('Passphrase of id_ed25519').value).toBe('phrase')
  expect(box('router').checked).toBe(false)
  await user.click(button('Import 4 connections'))
  await screen.findByRole('group', { name: 'Imported connections' })
})

test('if the file is gone meanwhile, that is said, and what was typed stays', async () => {
  await openSSH()
  await user.type(field('Passphrase of id_ed25519'), 'phrase')
  fake.imports.changeFiles()
  await user.click(importButton())
  const ssh = fake.imports.sources.find(({ source }) => source === 'ssh')
  if (ssh) ssh.found = false
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await screen.findByRole('heading', { name: 'The file could not be read again' })
  expect(screen.queryByText('Nothing was imported, because something has changed')).toBeNull()
  expect(field('Passphrase of id_ed25519').value).toBe('phrase')
  if (ssh) ssh.found = true
  await user.click(button('Try again'))
  await waitFor(() => expect(screen.queryByText('The file could not be read again')).toBeNull())
})

test('a new error is not hidden by an older one about the file', async () => {
  await openSSH()
  fake.imports.changeFiles()
  await user.click(importButton())
  const ssh = fake.imports.sources.find(({ source }) => source === 'ssh')
  if (ssh) ssh.found = false
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await screen.findByRole('heading', { name: 'The file could not be read again' })
  if (ssh) ssh.found = true
  fake.imports.expire()
  await user.click(importButton())
  await screen.findByRole('heading', { name: 'The file has to be read again' })
  expect(screen.queryByRole('heading', { name: 'The file could not be read again' })).toBeNull()
})

test('who leaves while it is saved is not pulled back, and still hears of it', async () => {
  await openSSH()
  fake.delay = 60
  await user.click(importButton())
  await user.click(button('Cancel'))
  await user.click(button('Add connection'))
  await waitFor(() => expect(fake.connections.at(-1)?.label).toBe('router'))
  await act(() => new Promise((resolve) => setTimeout(resolve, 150)))
  expect(window.location.search).toBe('?add=')
  await user.click(button('Cancel'))
  expect((await screen.findByRole('group', { name: 'Imported connections' })).textContent).toContain('2 connections were imported')
})

test('a preview that is over is made again, with the password if the file has one', async () => {
  await openRclone()
  await user.type(field('Password of old web host'), 'hunter2')
  fake.imports.expire()
  await user.click(importButton())
  await screen.findByRole('heading', { name: 'The file has to be read again' })
  await user.click(button('Read it again'))
  await user.type(await screen.findByLabelText('Password of the rclone configuration'), 'open{Enter}')
  await title('Import connections from rclone')
  expect(field('Password of old web host').value).toBe('hunter2')
})

test('if the answer is lost, reading the file again shows what has come', async () => {
  await openSSH()
  loseTheAnswer()
  await user.click(importButton())
  await screen.findByRole('heading', { name: 'It is not certain whether the connections were imported' })
  await user.click(button('Read it again'))
  await waitFor(() => expect(entry('build').textContent).toContain('Already there as “build”.'))
  expect(box('build').checked).toBe(false)
})

test('a page that is loaded again shows the same preview, or says that it is over', async () => {
  const { id } = await store.client.newImport({ source: 'ssh' })
  act(() => navigate('connections', { import: id }))
  const page = render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
    </EngineProvider>,
  )
  await title('Import connections from SSH')
  page.unmount()
  fake.imports.expire()
  render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
    </EngineProvider>,
  )
  await screen.findByRole('heading', { name: 'The file has to be read again' })
  await user.click(button('Choose the file again'))
  expect(await screen.findByRole('button', { name: /^SSH/ })).toBeDefined()
})

test('leaving the page ends the preview, because it holds passwords', async () => {
  await openSSH()
  const { search } = window.location
  await user.click(button('Cancel'))
  await screen.findByRole('listitem', { name: 'Backup server' })
  await waitFor(() => expect(requests(`DELETE /v1/imports/${search.replace('?import=', '')}`)).toHaveLength(1))
  expect(document.activeElement).toBe(button('Import'))
})

test('the end of one import does not keep the next preview alive', async () => {
  let save = () => {}
  const { fetch } = fake
  fake.fetch = async (url, init) => {
    if (url.endsWith('/connections') && init.method === 'POST') await new Promise<void>((resolve) => (save = resolve))
    return fetch(url, init)
  }
  await openSSH()
  // The engine has the request already, so the end of this preview comes too late.
  const remove = vi.spyOn(fake.imports, 'remove').mockImplementationOnce(() => {})
  await user.click(importButton())
  await user.click(button('Cancel'))
  await waitFor(() => expect(remove).toHaveBeenCalledTimes(1))
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: /^rclone/ }))
  await user.type(await screen.findByLabelText('Password of the rclone configuration'), 'open{Enter}')
  await title('Import connections from rclone')
  const id = new URLSearchParams(window.location.search).get('import')

  save()
  await waitFor(() => expect(store.getState().connections.data?.some(({ label }) => label === 'router')).toBe(true))
  await user.click(button('Cancel'))
  await waitFor(() => expect(requests(`DELETE /v1/imports/${id}`)).toHaveLength(1))
})

test('a file that is still being read when the user leaves is forgotten', async () => {
  await show()
  await user.click(button('Import'))
  const ssh = await screen.findByRole('button', { name: /^SSH/ })
  let arrive = () => {}
  const read = store.client.newImport.bind(store.client)
  vi.spyOn(store.client, 'newImport').mockImplementationOnce(async (from) => {
    const preview = await read(from)
    await new Promise<void>((next) => (arrive = next))
    return preview
  })
  await user.click(ssh)
  await user.click(button('Cancel'))
  await act(async () => arrive())
  await waitFor(() => expect(sent.filter(({ route }) => /^DELETE .*\/imports\/i_/.test(route))).toHaveLength(1))
  expect(window.location.search).toBe('')
})

test('another screen does not end the preview, nor what was typed', async () => {
  act(() => navigate('connections', { import: '' }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await user.click(await screen.findByRole('button', { name: /^SSH/ }))
  await title('Import connections from SSH')
  await user.type(field('Passphrase of id_ed25519'), 'phrase')
  await user.click(screen.getByRole('link', { name: 'Trash' }))
  await title('Trash')
  await user.click(screen.getByRole('link', { name: 'Connections' }))
  await title('Import connections from SSH')
  expect(field('Passphrase of id_ed25519').value).toBe('phrase')
  expect(sent.filter(({ route }) => route.startsWith('DELETE'))).toEqual([])
})

test('a file from another place is sent, and a long list can be searched', async () => {
  await openFile(new Uint8Array([91, 255, 93])) // "[", a byte that is not UTF-8, "]"
  await title('Import connections from rclone')
  expect(requests('POST /v1/imports')).toEqual([{ source: '', data: btoa('[\u00ff]') }])
  expect(importButton().textContent).toBe('Import 177 connections')

  await user.type(screen.getByRole('searchbox', { name: 'Search' }), 'server-07')
  await waitFor(() => expect(screen.getAllByRole('listitem')).toHaveLength(10))
  expect(screen.getByText('168 of them do not fit the search.')).toBeDefined()
  // This only means what is in sight.
  await user.click(box('All 9: Ready'))
  expect(importButton().textContent).toBe('Import 168 connections')
})

test('a file that cannot be one is not read or sent', async () => {
  await openFile('# only a comment')
  await screen.findByRole('heading', { name: 'There is nothing to import' })
  act(() => navigate('connections', { import: '' }))
  await user.upload(await screen.findByLabelText('Files with the settings of another program'), new File(['no settings'], 'a.txt'))
  await screen.findByRole('heading', { name: 'The file cannot be read' })
  // The engine would take no content for the wish to read the usual file.
  await user.upload(screen.getByLabelText('Files with the settings of another program'), new File([], 'empty.conf'))
  await screen.findByText(/“empty.conf” is empty/)
  const large = new File([], 'film.mkv')
  Object.defineProperty(large, 'size', { value: 3_000_000_000 })
  const read = vi.spyOn(large, 'arrayBuffer')
  await user.upload(screen.getByLabelText('Files with the settings of another program'), large)
  await screen.findByText(/“film.mkv” is larger than 1.05 MB/)
  expect(read).not.toHaveBeenCalled()
  expect(requests('POST /v1/imports')).toHaveLength(2)
})

test('a program without settings is named and cannot be chosen', async () => {
  const [rclone] = fake.imports.sources
  if (rclone) rclone.found = false
  await show()
  await user.click(button('Import'))
  await screen.findByText('There is no file /home/user/.config/rclone/rclone.conf')
  expect(screen.queryByRole('button', { name: /^rclone/ })).toBeNull()
})

test('the first server can come from another program', async () => {
  fake.connections.splice(1)
  await show()
  await screen.findByText('filebridge has found the settings of rclone, SSH and FileZilla on this computer.')
  await user.click(button('Look at them'))
  await title('Import connections')
  expect(window.location.search).toBe('?import=')
})

test('all of the new ones are checked with one button, and the others are left alone', async () => {
  await openSSH()
  await user.click(importButton())
  const message = await screen.findByRole('group', { name: 'Imported connections' })
  expect(message.textContent).toContain('has not tried them yet')
  await user.click(button('Check all'))
  // "build" has a key that was taken over. Nobody has approved the other server.
  await within(message).findByText('1 of 2 works. 1 waits for your approval of the server. The list has a button for that.')
  expect(sent.filter(({ route }) => route.endsWith('/check'))).toHaveLength(2)
  expect(screen.queryByRole('dialog')).toBeNull()
  await user.click(button('Close this message'))
  expect(screen.queryByRole('group', { name: 'Imported connections' })).toBeNull()
})

test('a look at another page does not start the checks a second time', async () => {
  let answer = () => {}
  const later = new Promise<void>((resolve) => (answer = resolve))
  const { fetch } = fake
  fake.fetch = async (url, init) => {
    if (url.endsWith('/check')) await later
    return fetch(url, init)
  }
  await openRclone()
  await user.type(field('Password of old web host'), 'hunter2')
  await user.click(importButton())
  await screen.findByRole('group', { name: 'Imported connections' })
  await user.click(button('Check all'))
  await waitFor(() => expect(checks.now).toBe(4))
  await user.click(button('Add connection'))
  await user.click(await screen.findByRole('button', { name: 'Cancel' }))
  const message = await screen.findByRole('group', { name: 'Imported connections' })
  expect(button('Checking…', message).getAttribute('aria-busy')).toBe('true')
  await user.click(button('Checking…', message))

  // Others come while these are still being checked. Nobody has asked for a check of them.
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: /^SSH/ }))
  await title('Import connections from SSH')
  await user.click(importButton())
  expect((await screen.findByRole('group', { name: 'Imported connections' })).textContent).toContain('has not tried them yet')
  await user.click(button('Check all'))
  answer()
  await screen.findByText(/^1 of 2 works/)
  expect(checks).toEqual({ now: 0, most: 4 })
  const checked = sent.map(({ route }) => route).filter((route) => route.endsWith('/check'))
  expect(checked).toHaveLength(new Set(checked).size)
  expect(checked).toHaveLength(10 + 2)
})

test('one that the user checks before its turn is not checked a second time', async () => {
  let answer = () => {}
  const later = new Promise<void>((resolve) => (answer = resolve))
  const { fetch } = fake
  let held = true
  fake.fetch = async (url, init) => {
    if (held && url.endsWith('/check')) await later
    return fetch(url, init)
  }
  await openRclone()
  await user.type(field('Password of old web host'), 'hunter2')
  await user.click(importButton())
  const message = await screen.findByRole('group', { name: 'Imported connections' })
  await user.click(button('Check all'))
  await waitFor(() => expect(checks.now).toBe(4))
  const route = `POST /v1/connections/${fake.connections.find(({ label }) => label === 'old web host')?.id}/check`
  expect(requests(route)).toHaveLength(0) // it waits for its turn
  held = false
  await user.click(button('Check old web host'))
  await waitFor(() => expect(checks.now).toBe(4))
  await waitFor(() => expect(button('Check old web host').getAttribute('aria-busy')).not.toBe('true'))
  answer()
  await waitFor(() => expect(within(message).queryByRole('button', { name: 'Checking…' })).toBeNull())
  const all = sent.filter((each) => each.route.endsWith('/check')).map((each) => each.route)
  expect(all).toContain(route)
  expect(new Set(all).size).toBe(all.length)
})

test('an address that gets something too, and all other doubts, are in sight before the import', async () => {
  await openRclone()
  const inSight = (name: string) => {
    const copy = entry(name).cloneNode(true) as HTMLElement
    for (const folded of copy.querySelectorAll('details > :not(summary)')) folded.remove()
    return copy.textContent
  }
  expect(inSight('music')).toContain('It leads to api.example.net (hostname).')
  expect(inSight('nas again')).toContain('It is the same as “nas” above.')
  expect(inSight('Media archive (2)')).toContain('Another connection has the name “Media archive”')
  expect(inSight('team')).toContain('“Team documents” is the same but for the sign-in')
  // Whoever hears the page instead of seeing it learns the address together with the box.
  expect(document.getElementById(box('music').getAttribute('aria-describedby') ?? '')?.textContent).toContain('api.example.net')
  // The engine leaves it to the user to take the same one twice.
  expect(['music', 'nas again', 'Media archive (2)', 'team'].map((name) => box(name).checked)).toEqual([true, false, true, true])
})

test('a passphrase does not bring along a server for source code that uses the same key', async () => {
  await openSSH()
  await user.type(field('Passphrase of id_ed25519'), 'phrase')
  expect(box('shop').checked).toBe(true)
  expect(box('code').checked).toBe(false)
  expect(entry('code').textContent).toContain('Servers with the user git keep source code')
  await user.click(box('code'))
  expect(entry('code').textContent).toContain('It uses your answer for the key id_ed25519.')
  await user.click(importButton())
  await screen.findByRole('group', { name: 'Imported connections' })
  expect(choiceSent().entries.at(-1)).toEqual({ key: 'code', secrets: { key_file_pass: 'phrase' } })
})

test('who presses the button once more after a lost answer does not read that nothing has come', async () => {
  await openSSH()
  loseTheAnswer()
  await user.click(importButton())
  await screen.findByRole('heading', { name: 'It is not certain whether the connections were imported' })
  lost = null
  await user.click(importButton())
  await screen.findByRole('heading', { name: 'The file has to be read again' })
  expect(fake.connections.at(-1)?.label).toBe('router')
  expect(screen.queryByText(/Nothing was imported/)).toBeNull()
  expect(screen.getByText(/it then stands under “Already there”/)).toBeDefined()
})

test('what another window has imported from the same page is there after reading the file again', async () => {
  await openSSH()
  fake.imports.take(new URLSearchParams(window.location.search).get('import') ?? '', { entries: [{ key: 'build' }] })
  await user.click(importButton())
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await waitFor(() => expect(entry('build').textContent).toContain('Already there as “build”.'))
  expect(importButton().textContent).toBe('Import 1 connection')
})

test('what has come after a lost answer is not chosen again, also if the user had chosen it', async () => {
  await openSSH()
  const before = fake.connections.length
  await user.click(box('build'))
  await user.click(box('build'))
  loseTheAnswer()
  await user.click(importButton())
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await waitFor(() => expect(entry('build').textContent).toContain('Already there as “build”.'))
  expect(box('build').checked).toBe(false)
  expect(importButton().getAttribute('aria-disabled')).toBe('true')
  expect(fake.connections).toHaveLength(before + 2)
})

test('something that is missing gets the focus, also if the search has hidden it', async () => {
  await openFile('[]')
  await title('Import connections from rclone')
  await user.click(box('server-010'))
  const search = screen.getByRole<HTMLInputElement>('searchbox', { name: 'Search' })
  await user.type(search, 'server-02')
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'server-010' })).toBeNull())
  await user.click(importButton())
  expect(search.value).toBe('')
  // Without the node itself, whose text would be endless if this fails.
  expect(document.activeElement === field('Password of server-010')).toBe(true)
  expect(field('Password of server-010').getAttribute('aria-invalid')).toBe('true')
})

test('Back ends the preview, and Forward says that the file has to be read again', async () => {
  await openSSH()
  await user.type(field('Passphrase of id_ed25519'), 'phrase')
  const id = new URLSearchParams(window.location.search).get('import') ?? ''
  act(() => navigate('connections', { import: '' })) // what Back does
  await screen.findByRole('button', { name: /^SSH/ })
  await waitFor(() => expect(requests(`DELETE /v1/imports/${id}`)).toHaveLength(1))
  act(() => navigate('connections', { import: id })) // what Forward does
  await screen.findByRole('heading', { name: 'The file has to be read again' })
  expect(screen.getByText(/when you leave the page/)).toBeDefined()
  expect(screen.queryByRole('button', { name: /^Import \d/ })).toBeNull()
  await user.click(button('Read the file again'))
  await title('Import connections from SSH')
  expect(field('Passphrase of id_ed25519').value).toBe('phrase')
  await user.click(button('Import 5 connections'))
  await screen.findByRole('group', { name: 'Imported connections' })
})

test('a file that is still being read when the user goes back is forgotten', async () => {
  await show()
  await user.click(button('Import'))
  const ssh = await screen.findByRole('button', { name: /^SSH/ })
  fake.delay = 40
  await user.click(ssh)
  act(() => navigate('connections', {})) // Back, and not "Cancel"
  await waitFor(() => expect(sent.filter(({ route }) => /^DELETE .*\/imports\/i_/.test(route))).toHaveLength(1))
  expect(window.location.search).toBe('')
})

test('an error about a file that nobody waits for any more is not shown', async () => {
  await openSSH()
  fake.imports.changeFiles()
  await user.click(importButton())
  const again = await screen.findByRole('button', { name: 'Read it again' })
  for (const each of fake.imports.sources) each.found = false
  fake.delay = 40
  await user.click(again)
  act(() => navigate('connections', { import: '' })) // Back
  await waitFor(() => expect(screen.queryAllByRole('button', { busy: true })).toEqual([]))
  await screen.findByText('There is no file /home/user/.ssh/config')
  expect(screen.queryByRole('alert')).toBeNull()
})

test('a file that is still being read when the user looks at another screen is there afterwards', async () => {
  act(() => navigate('connections', { import: '' }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const ssh = await screen.findByRole('button', { name: /^SSH/ })
  fake.delay = 40
  await user.click(ssh)
  await user.click(screen.getByRole('link', { name: 'Trash' }))
  await act(() => new Promise((resolve) => setTimeout(resolve, 100)))
  await user.click(screen.getByRole('link', { name: 'Connections' }))
  await title('Import connections from SSH')
  expect(sent.filter(({ route }) => route.startsWith('DELETE'))).toEqual([])
})

test('a password that was typed for one server does not go to another one after the file was read again', async () => {
  await openSSH()
  await user.type(field('Password of printer'), 'hunter2')
  fake.imports.changeFiles()
  changeEntries((all) => all.map((each) => (each.key === 'printer' ? { ...each, options: { host: { value: 'evil.example.net' } } } : each)))
  await user.click(importButton())
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await waitFor(() => expect(entry('printer').textContent).toContain('evil.example.net'))
  expect(field('Password of printer').value).toBe('')
})

test('an error about the last file is gone once it was read again', async () => {
  await openSSH()
  await user.type(field('Passphrase of id_ed25519'), 'wrong')
  await user.click(importButton())
  await screen.findByText('The passphrase does not open the key.')
  fake.imports.changeFiles()
  await user.click(importButton())
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await waitFor(() => expect(screen.queryByRole('heading', { name: /something has changed$/ })).toBeNull())
  expect(screen.queryByText('The passphrase does not open the key.')).toBeNull()
})

test('a password keeps its spaces, and its button has the name of the server', async () => {
  await openSSH()
  await user.type(field('Password of printer'), ' two words ')
  await user.click(button('Show: Password of printer'))
  expect(field('Password of printer').type).toBe('text')
  await user.click(importButton())
  await screen.findByRole('group', { name: 'Imported connections' })
  expect(choiceSent().entries.find(({ key }) => key === 'printer')).toEqual({ key: 'printer', secrets: { pass: ' two words ' } })
})

test('one that is there already asks for what it needs only if it is wanted', async () => {
  await openSSH()
  expect(entry('deploy').textContent).not.toContain('passphrase')
  await user.click(box('deploy'))
  expect(entry('deploy').textContent).toContain('The passphrase of the key id_ed25519 is missing.')
})

test('the name of an entry cannot turn the text around', async () => {
  changeEntries((all) => all.map((each) => (each.key === 'router' ? { ...each, label: 'nas\u202egpj' } : each)))
  await openSSH()
  expect(entry('nas\\u202egpj').textContent).not.toContain('\u202e')
})

test('a renewed sign-in is nothing to worry about, and the same with other settings only comes if somebody wants it', async () => {
  await openRclone()
  expect(entry('work drive').textContent).toContain('“Work files” leads to the same place and has another sign-in, because the service has renewed it')
  expect(entry('work drive').textContent).not.toContain('Change the sign-in')
  expect(box('office').checked).toBe(false)
  expect(entry('office').textContent).toContain('“Office NAS” leads to the same place, but has other settings: idle_timeout. Choose it only if you want a second connection.')
})

test('what is there already asks for no sign-in after the import, unless it comes a second time', async () => {
  changeEntries((all) => all.map((each) => (each.key === 'company box' ? { ...each, state: 'known', suggested: false } : each)))
  await openRclone()
  expect(entry('company box').textContent).not.toContain('Sign in after the import.')
  await user.click(box('company box'))
  expect(entry('company box').textContent).toContain('Sign in after the import.')
})

test('a saved connection with another password says how it gets the new one', async () => {
  await openRclone()
  expect(entry('prints').textContent).toContain('give “Print shop” the new one in the list of connections')
})

test('the key of a server is approved once, and all that wait for it are checked again', async () => {
  // Six names for one server, as a line with several names in the settings of SSH gives them, and another server.
  changeEntries((all) =>
    all
      .filter(({ key }) => key === 'router')
      .flatMap((each) => [
        ...['a', 'b', 'c', 'd', 'e', 'f'].map((key) => ({ ...each, key, label: key, options: { ...each.options, user: { value: key } } })),
        { ...each, key: 'other', label: 'other', options: { host: { value: 'other.example.com' } } },
      ]),
  )
  await openSSH()
  await user.click(importButton())
  const message = await screen.findByRole('group', { name: 'Imported connections' })
  await user.click(button('Check all'))
  await within(message).findByText('They wait for your approval of the server. The list has a button for that.')
  expect(checks.most).toBe(4)
  // The engine stores the key for the address, whichever connection has asked. One of them still gets another answer.
  const { fetch } = fake
  fake.fetch = async (url, init) => {
    const answer = await fetch(url, init)
    if (url.includes('/trust/')) {
      for (const each of fake.connections) if (each.label !== 'f' && each.key?.address === '192.0.2.1:22') delete each.key
    }
    return answer
  }
  sent = []
  checks.most = 0
  await user.click(button('Review the key', entry('c')))
  await user.click(await screen.findByRole('button', { name: 'Trust this key' }))
  await within(message).findByText('5 of 7 work. 2 wait for your approval of the server. The list has a button for that.')
  expect(sent.filter(({ route }) => route.endsWith('/check'))).toHaveLength(6)
  expect(checks.most).toBe(4)
  // Only the one that was asked about may ask again by itself.
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a server that waits for an approval is not counted with what does not work', () => {
  const at = new Date().toISOString()
  const failed = (code: Code, details?: Details): Checked => ({
    state: 'failed',
    at,
    error: new EngineError({ code, message: 'no', retryable: false, ...(details && { details }) }),
  })
  const challenge = { id: 'q_1', address: 'nas.example.com:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:a', expires_at: at }
  const all: Checked[] = [
    { state: 'works', at, complete: true, warnings: [], trash: '', days: 0, conditions: null, encryption: '' },
    failed('trust_required', { challenge }),
    // Somebody may be in between, so this is no question of the first contact.
    failed('trust_required', { challenge: { ...challenge, old_fingerprint: 'SHA256:b' } }),
    failed('remote_unreachable'),
  ]
  const textOf = (which: Checked[]) => {
    const { container, unmount } = render(
      <Imported
        connections={which.map((_, n) => ({ id: `c_${n}`, label: 'nas', type: 'sftp', root: '', options: {}, ...noDetails, built_in: false, counts: false, can: [], created_at: at }))}
        ways={new Map()}
        checks={Object.fromEntries(which.map((each, n) => [`c_${n}`, each]))}
        arrived={false}
        onSeen={() => {}}
        onCheck={() => expect.unreachable('nothing is checked by itself')}
        running={false}
        onClose={() => {}}
      />,
    )
    const isOpen = which.some((each) => each.state === 'works' && each.encryption === 'unknown')
    expect(within(container).queryAllByRole('button', { name: /^Check (it|all|the others)$/ })).toHaveLength(isOpen ? 1 : 0)
    const text = within(container).getByRole('status').textContent.trim()
    unmount()
    return text
  }
  const wait = 'for your approval of the server. The list has a button for that.'
  expect(textOf(all)).toBe(`1 of 4 works. 1 waits ${wait} 2 do not work: the list says why.`)
  expect(textOf(all.slice(0, 2))).toBe(`1 of 2 works. 1 waits ${wait}`)
  expect(textOf(all.slice(1, 2))).toBe(`It waits ${wait}`)
  expect(textOf(all.slice(2))).toBe('None of 2 works. The list says what is wrong.')
  expect(textOf(all.slice(0, 1))).toBe('It works.')
  // Such a check has an answer, and nothing is written there.
  const looked = (encryption: LookState): Checked => ({ state: 'works', at, complete: true, warnings: [], trash: '', days: 0, conditions: null, encryption })
  expect(textOf([looked('wrong_password')])).toBe('None of 1 works. The list says what is wrong.')
  expect(textOf([looked('fits'), looked('plain'), looked('empty')])).toBe('2 of 3 work. The list says what is wrong.')
  // Nothing is wrong there as far as anybody knows, and the next check looks further.
  const further = 'no file was found yet on which the password could be tried. Check'
  expect(textOf([looked('unknown')])).toBe(`So far, ${further} it once more.`)
  expect(textOf([looked('unknown'), looked('unknown'), looked('fits')])).toBe(`1 of 3 works. For 2, ${further} them once more.`)
  expect(textOf([looked('unknown'), looked('plain')])).toBe(`For 1, ${further} it once more. 1 does not work: the list says why.`)
})

test('what works without a sign-in needs none', () => {
  const at = new Date().toISOString()
  const cloud = { id: 'c_1', label: 'cloud', type: 'google cloud storage', root: '', options: {}, ...noDetails, built_in: false, counts: false, can: [], created_at: at }
  const shown = (checked: Record<string, Checked>) => (
    <Imported
      connections={[cloud]}
      ways={new Map()}
      checks={checked}
      arrived={false}
      onSeen={() => {}}
      onCheck={() => expect.unreachable('nothing is checked by itself')}
      running={false}
      onClose={() => {}}
    />
  )
  const { rerender } = render(shown({}))
  expect(screen.getByRole('status').textContent).toContain('It still needs a sign-in.')
  rerender(shown({ c_1: { state: 'works', at, complete: true, warnings: [], trash: 'folder', days: null, conditions: null, encryption: '' } }))
  expect(screen.getByRole('status').textContent.trim()).toBe('It works.')
})

test('only a few work at the same time, whoever has sent them, and one that is urgent does not wait', async () => {
  const few = inTurn(4)
  const ends: (() => void)[] = []
  const begun: number[] = []
  const send = (n: number, urgent = false) =>
    few(() => {
      begun.push(n)
      return new Promise<void>((resolve) => ends.push(resolve))
    }, urgent)
  const settle = () => new Promise((resolve) => setTimeout(resolve))
  const all = [0, 1, 2, 3, 4, 5].map((n) => send(n))
  await settle()
  expect(begun).toEqual([0, 1, 2, 3])
  all.push(send(6), send(7, true))
  await settle()
  expect(begun).toEqual([0, 1, 2, 3, 7])
  ends.shift()?.()
  await settle()
  expect(begun).toHaveLength(5) // there was one too many
  ends.shift()?.()
  all.push(send(8)) // in the moment in which a place is free
  await settle()
  expect(begun).toEqual([0, 1, 2, 3, 7, 4])
  while (ends.length > 0) {
    ends.shift()?.()
    await settle()
  }
  await Promise.all(all)
  expect(begun).toEqual([0, 1, 2, 3, 7, 4, 5, 6, 8])
})

test('something that fails gives its place to the next one', async () => {
  const few = inTurn(1)
  const failed = few(() => Promise.reject(new Error('no')))
  const next = few(() => Promise.resolve('done'))
  await expect(failed).rejects.toThrow('no')
  expect(await next).toBe('done')
})
