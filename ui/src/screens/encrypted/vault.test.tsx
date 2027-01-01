import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { looksLikeVault, vaultAt } from '../../engine/lens'
import { EngineStore } from '../../engine/store'
import type { Connection } from '../../engine/types'
import { FakeEngine } from '../../fake/engine'
import { addVault } from '../../fake/scenario'
import { memorySession } from '../../test/engine'

// Vaults of Cryptomator: found in a folder, opened, locked and unlocked, and what is off there.

const team = 'c_p8r5t1w6yz2k'
const backup = 'c_k3v7m2q9ab4x'
const passphrase = 'open sesame'

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
let sent: { route: string; body: unknown }[]

const requests = (route: string) => sent.filter((each) => each.route === route).map((each) => each.body)

beforeEach(async () => {
  localStorage.clear()
  fake = new FakeEngine()
  addVault(fake)
  sent = []
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => {
      sent.push({ route: `${init.method} ${url}`, body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined })
      return fake.fetch(url, init)
    },
    retryFirst: 5,
    retryMost: 20,
  })
  await store.signIn(fake.ticket())
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

const teamID = () => fake.connections.find(({ tree }) => tree.children.has('Private vault'))?.id ?? team

async function show(left: string, right = `${backup}:`) {
  act(() => navigate('files', { left, right }, { replace: true }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  return screen.findByRole('region', { name: 'Left pane' })
}

/** Adds the vault as somebody has done it before. */
async function added(remember = true): Promise<Connection> {
  const { recovery: _, ...made } = await store.createConnection({
    label: 'Private vault',
    type: 'cryptomator',
    root: '',
    options: { password: passphrase },
    remember,
    builds_on: [{ connection: teamID(), path: 'Private vault' }],
  })
  return made
}

test('a folder with a vault says so, and its passphrase opens it', async () => {
  const pane = await show(`${teamID()}:Private vault`)
  await within(pane).findByText(/This is a vault of Cryptomator/)
  await user.click(within(pane).getByRole('button', { name: 'Open it…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Open the vault “Private vault”' })
  await user.type(within(dialog).getByLabelText('Passphrase'), 'wrong')
  await user.click(within(dialog).getByRole('button', { name: 'Open' }))
  await within(dialog).findByText(/This is not the passphrase/)
  const field = within(dialog).getByLabelText('Passphrase')
  await user.clear(field)
  await user.type(field, passphrase)
  await user.click(within(dialog).getByRole('checkbox', { name: 'Remember the passphrase' }))
  await user.click(within(dialog).getByRole('button', { name: 'Open' }))
  await within(pane).findByText('Passport scan.pdf')
  expect(requests('POST /v1/connections').at(-1)).toMatchObject({ type: 'cryptomator', label: 'Private vault', remember: false, options: { password: passphrase } })
  await within(pane).findByText(/Files you save here are encrypted/)
  await user.click(within(pane).getByText('Passport scan.pdf'))
  for (const name of ['New folder', 'New file', 'Rename', 'Delete']) {
    expect(within(pane).getByRole('button', { name })).toHaveProperty('disabled', false)
  }
  expect(within(pane).getByRole('button', { name: /^Move to/ }).getAttribute('aria-disabled')).not.toBe('true')
  await user.click(within(pane).getByRole('button', { name: 'New file' }))
  await user.keyboard('note.txt{Enter}')
  await within(pane).findByText('note.txt')
  const raw = fake.connections.find(({ id }) => id === teamID())?.tree.children.get('Private vault')
  if (raw?.kind !== 'folder') throw new Error('the vault is missing')
  expect(raw.children.has('note.txt')).toBe(false)
  expect(raw.vault?.inside.children.has('note.txt')).toBe(true)
})

test('a vault on an object store allows copying out only', async () => {
  const server = fake.connections.find(({ id }) => id === teamID())
  if (!server) throw new Error('the server is missing')
  server.type = 's3'
  const { id, can } = await added()
  expect(can).not.toContain('vault_write')
  const pane = await show(`${id}:`)
  await user.click(await within(pane).findByText('Passport scan.pdf'))
  for (const name of ['New folder', 'New file', 'Rename', 'Delete']) {
    const button = within(pane).getByRole('button', { name })
    expect(button).toHaveProperty('disabled', true)
    expect(button.dataset['tip']).toMatch(/filebridge only reads there/)
  }
  expect(within(pane).getByRole('button', { name: /^Move to/ }).getAttribute('aria-disabled')).toBe('true')
  expect(within(pane).getByRole('button', { name: /^Copy to/ }).getAttribute('aria-disabled')).not.toBe('true')
  await user.keyboard('{Delete}{Control>}d{/Control}')
  expect(requests('POST /v1/transfers')).toEqual([])
  await expect(store.client.createFile(id, { path: 'no.txt' })).rejects.toMatchObject({ code: 'cannot_write' })
})

test('nobody hears twice of a vault who does not want to', async () => {
  const pane = await show(`${teamID()}:Private vault`)
  await user.click(await within(pane).findByRole('button', { name: 'Do not ask again' }))
  expect(within(pane).queryByText(/This is a vault of Cryptomator/)).toBeNull()
})

test('a copy can go into the open vault, but nothing can go into its folder at the server', async () => {
  const { id, can } = await added()
  expect(can).toContain('vault_write')
  const pane = await show(`${backup}:`, `${id}:`)
  await screen.findByText('Passport scan.pdf')
  await user.click(await within(pane).findByText('daily'))
  await user.click(within(pane).getByRole('button', { name: /^Copy to/ }))
  await waitFor(() => expect(requests('POST /v1/transfers')).toMatchObject([{ target: { connection: id, path: '' } }]))
  act(() => navigate('files', { left: `${teamID()}:Private vault`, right: `${backup}:` }, { replace: true }))
  await within(pane).findByText(/This folder belongs to a vault of Cryptomator/)
  expect(within(pane).getByRole('button', { name: 'New folder' })).toHaveProperty('disabled', true)
  await user.click(await within(pane).findByText('vault.cryptomator'))
  await user.keyboard('{Delete}')
  expect(requests('POST /v1/transfers')).toHaveLength(1)
  await expect(store.client.createFile(teamID(), { path: 'Private vault/no.txt' })).rejects.toMatchObject({ code: 'cannot_write' })
})

test('a vault is locked and unlocked', async () => {
  const { id } = await added(false)
  const pane = await show(`${id}:`)
  await within(pane).findByText('Passport scan.pdf')
  // The padlock beside the name of the vault, above its list.
  const padlock = () => within(pane).getByRole('button', { name: /Private vault/, expanded: false }).querySelector('path')?.getAttribute('d')
  const open = padlock()
  await user.click(within(pane).getByRole('button', { name: 'Lock' }))
  await screen.findByText('“Private vault” is locked.')
  // No name of it stays on the screen.
  await within(pane).findByRole('button', { name: 'Unlock “Private vault”…' })
  expect(within(pane).queryByText('Passport scan.pdf')).toBeNull()
  expect(new Set([open, padlock(), undefined]).size).toBe(3)
  await waitFor(() => expect(store.getState().connections.data?.find((each) => each.id === id)?.vault?.locked).toBe(true))
  act(() => navigate('connections'))
  const row = await screen.findByRole('listitem', { name: 'Private vault' })
  within(row).getByText('Locked')
  await user.click(within(row).getByRole('button', { name: 'Unlock…' }))
  const dialog = await screen.findByRole('dialog', { name: 'Unlock “Private vault”' })
  await user.type(within(dialog).getByLabelText('Passphrase'), passphrase)
  await user.click(within(dialog).getByRole('button', { name: 'Unlock' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(requests(`POST /v1/connections/${id}/unlock`)).toEqual([{ password: passphrase, remember: false }])
  await waitFor(() => expect(within(row).queryByText('Locked')).toBeNull())
})

async function interruptedVault() {
  const { id } = await added(false)
  const pending = fake.connections.find((each) => each.id === id)
  if (!pending?.vault) throw new Error('the vault is missing')
  pending.vault.pending = true
  await store.lock(id)
  return pending
}

test('removing an interrupted vault needs a second confirmation and cannot interrupt a write', async () => {
  const { id } = await interruptedVault()
  const teamServer = teamID()
  const parent = fake.connections.find((each) => each.id === teamServer)?.tree
  const raw = parent?.children.get('Private vault')
  if (raw?.kind !== 'folder') throw new Error('the folder is missing')
  const before = new Map(raw.children)
  act(() => navigate('connections'))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await user.click(await screen.findByRole('button', { name: 'More for Private vault' }))
  await user.click(screen.getByRole('menuitem', { name: 'Remove…' }))
  const question = await screen.findByRole('dialog', { name: 'Remove “Private vault”?' })
  expect(question.textContent).toContain('The unfinished vault files stay where they are, unchanged.')
  expect(question.textContent).toContain('filebridge can no longer finish creating this vault')
  expect(question.textContent).not.toContain('Cryptomator opens it as before')
  const confirm = (name: string) => within(question).findByRole('button', { name })
  const route = `DELETE /v1/connections/${id}`
  await user.click(await confirm('Yes, remove it'))
  await confirm('Remove anyway')
  expect(requests(route)).toHaveLength(1)
  expect(requests(`${route}?force=true`)).toHaveLength(0)
  expect(fake.connections.some((each) => each.id === id)).toBe(true)

  // Another window has started writing since the first question.
  fake.makingVaults.add(id)
  await user.click(await confirm('Remove anyway'))
  await within(question).findByText(/Wait until filebridge has finished creating this vault/)
  expect(within(question).queryByRole('button', { name: 'Remove anyway' })).toBeNull()
  expect(fake.connections.some((each) => each.id === id)).toBe(true)
  fake.makingVaults.delete(id)
  await user.click(await confirm('Yes, remove it'))
  await user.click(await confirm('Remove anyway'))
  await waitFor(() => expect(screen.queryByRole('listitem', { name: 'Private vault' })).toBeNull())
  expect(requests(route)).toHaveLength(2)
  expect(requests(`${route}?force=true`)).toHaveLength(2)
  expect(parent?.children.get('Private vault')).toBe(raw)
  expect(raw.children).toEqual(before)
})

test('finishing an interrupted vault needs its original passphrase and explicit permission to write', async () => {
  const pending = await interruptedVault()
  const { id } = pending
  await expect(store.client.unlock(id, { password: passphrase, remember: false })).rejects.toMatchObject({ code: 'locked' })
  sent = []
  act(() => navigate('connections'))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const row = await screen.findByRole('listitem', { name: 'Private vault' })
  within(row).getByText('Creation interrupted')
  await user.click(within(row).getByRole('button', { name: 'Finish creating…' }))
  const dialog = within(await screen.findByRole('dialog', { name: 'Finish creating “Private vault”' }))
  const field = dialog.getByLabelText('Passphrase')
  const finish = dialog.getByRole('button', { name: 'Finish' })
  await user.type(field, 'wrong{Enter}')
  expect(finish).toHaveProperty('disabled', true)
  expect(requests(`POST /v1/connections/${id}/unlock`)).toEqual([])
  await user.click(dialog.getByRole('checkbox', { name: 'Finish creating this vault' }))
  await user.click(finish)
  await dialog.findByText('This is not its passphrase')
  await user.clear(field)
  await user.click(dialog.getByRole('checkbox', { name: 'Remember the passphrase' }))
  await user.type(field, passphrase)
  await user.click(finish)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(requests(`POST /v1/connections/${id}/unlock`)).toEqual([
    { password: 'wrong', remember: false, finish_new: true },
    { password: passphrase, remember: true, finish_new: true },
  ])
  expect(pending.vault).toEqual({ locked: false, remembered: true })
})

test('what a search has found in a vault goes with its lock', async () => {
  const { id } = await added()
  const both = await store.createConnection({ label: 'Both', type: 'combine', root: '', options: {}, builds_on: [{ name: 'box', connection: id, path: '' }] })
  const right = `${both.id}:`
  const pane = await show(`${id}:`, right)
  const other = await screen.findByRole('region', { name: 'Right pane' })
  for (const each of [pane, other]) {
    await user.type(await within(each).findByRole('searchbox'), 'passport{Shift>}{Enter}{/Shift}')
    await within(each).findByText(/Passport scan\.pdf/)
  }
  await act(() => store.lock(id))
  await waitFor(() => expect(screen.queryByText(/Passport scan\.pdf/)).toBeNull())
  await act(() => store.unlock(id, { password: passphrase, remember: true }))
  await within(pane).findByText('Passport scan.pdf')
  expect(within(other).queryByText(/Passport scan\.pdf/)).toBeNull()
})

test('a job that waits for a locked vault leads to its passphrase', async () => {
  const { id } = await added()
  const job = fake.jobs.add({ name: 'Papers', a: { connection: id, path: '' }, b: { connection: 'local', path: 'srv' }, mode: 'copy', leave_out: [], with_system_files: false, keep_both: false, may_delete: null, schedule: null, keep: null })
  await store.lock(id)
  fake.jobs.compare(job.id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await act(async () => fake.jobs.step(1))
  await screen.findByText(/It goes on by itself as soon as this is solved/)
  await user.click(screen.getByRole('link', { name: 'All jobs' }))
  await screen.findByText(/^Waits until Private vault is unlocked since /)
  act(() => navigate('jobs', { id: job.id }))
  await user.click(await screen.findByRole('link', { name: 'Unlock “Private vault”…' }))
  expect(await screen.findByRole('dialog', { name: 'Unlock “Private vault”' })).toBeTruthy()
})

test('a locked vault leads from its folder to the passphrase', async () => {
  const { id } = await added()
  await store.lock(id)
  const pane = await show(`${id}:`)
  await user.click(await within(pane).findByRole('button', { name: 'Unlock “Private vault”…' }))
  expect(await screen.findByRole('dialog', { name: 'Unlock “Private vault”' })).toBeTruthy()
})

test('which places are in a vault', async () => {
  const { id } = await added()
  const all: readonly Connection[] = fake.connections
  const at = (connection: string, path: string) => vaultAt({ connection, path }, all)?.id
  expect([at(id, 'Contracts'), at(teamID(), 'Private vault'), at(teamID(), 'Private vault/d'), at(teamID(), 'Minutes'), at(backup, '')]).toEqual([id, id, id, undefined, undefined])
  expect([looksLikeVault(['d', 'vault.cryptomator']), looksLikeVault(['masterkey.cryptomator']), looksLikeVault(['d', 'vault'])]).toEqual([true, true, false])
})

test('an open copy that cannot be locked never offers a force action', async () => {
  const { id } = await added(false)
  const pane = await show(`${id}:`)
  await within(pane).findByText('Passport scan.pdf')
  const message = 'End the edit before locking this vault.'
  const lock = vi.spyOn(store.client, 'lock').mockRejectedValueOnce(
    new EngineError({ code: 'in_use', retryable: false, details: { field: 'anyway' }, message }),
  )
  await user.click(within(pane).getByRole('button', { name: 'Lock' }))
  await screen.findByText(/End the edit before locking this vault/)
  expect(screen.queryByRole('button', { name: 'Lock anyway' })).toBeNull()
  expect(lock).toHaveBeenCalledTimes(1)
})
