import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { StatusBar } from '../../app/StatusBar'
import { SettingsMenu } from '../../app/Settings'
import { Toasts } from '../../components/Toast'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Edit, Entry } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, file, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'

const backup = 'c_k3v7m2q9ab4x'
const entry = (size: number, mtime: string): Entry => ({ name: 'report.docx', path: 'docs/report.docx', kind: 'file', size, mtime })

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
  const { tree } = fake.connections.find(({ id }) => id === backup) as { tree: FakeFolder }
  tree.children.set('docs', folder({ 'report.docx': file(48_220), 'film.mkv': file(2_300_000_000), 'setup.exe': file(5), notes: folder({}) }))
  act(() => navigate('files', { left: `${backup}:docs`, right: 'local:srv' }, { replace: true }))
  render(
    <EngineProvider store={store}>
      <FilesScreen />
      <SettingsMenu />
      <StatusBar warnings={{ all: [], fresh: [], dismiss: () => {} } as never} />
      <Toasts />
    </EngineProvider>,
  )
})
afterEach(() => store.stop())

const row = async (name: string) => within(await screen.findByRole('region', { name: 'Left pane' })).findByRole('row', { name: new RegExp(`^${name}`) })
const line = (name = 'report.docx') => screen.findByRole('group', { name: `Open file ${name}` })
const edits = () => fake.edits.list()
const only = (): Edit => {
  const [edit] = edits()
  if (!edit) throw new Error('nothing is open')
  return edit
}
async function begin(key = '{F4}', name = 'report.docx') {
  await user.click(await row(name))
  await user.keyboard(key)
  await waitFor(() => expect(edits()).toHaveLength(1))
  act(() => fake.edits.step())
  return line(name)
}

test('a file is edited with a key, and its line says what has become of each save', async () => {
  const shown = await begin()
  expect(only()).toMatchObject({ connection: backup, path: 'docs/report.docx', read_only: false })
  expect(fake.edits.opened).toEqual(['docs/report.docx'])
  await waitFor(() => expect(shown.textContent).toContain('is open. Each save goes to the server'))
  expect(screen.getByText('1 file is open')).toBeTruthy()

  act(() => fake.edits.save(only().id))
  await waitFor(() => expect(shown.textContent).toMatch(/saved at .*, and on its way to the server/))
  expect(screen.getByText('1 save is not at the server')).toBeTruthy()
  // What a screen reader says must not sound as if the server had it.
  expect(screen.getByText(/^report\.docx: saved at .*, and on its way to the server$/).closest('[role="status"]')).toBeTruthy()
  act(() => void fake.edits.change(only().id, { state: 'waiting', reason: { code: 'remote_unreachable', message: 'no answer', retryable: true } }))
  await waitFor(() => expect(shown.textContent).toContain('not at the server yet: the server does not answer'))
  act(() => void fake.edits.change(only().id, { state: 'sending', reason: null }))
  act(() => fake.edits.step())
  await waitFor(() => expect(shown.textContent).toMatch(/The version of .* is at the server/))

  await user.click(within(shown).getByRole('button', { name: 'Open' }))
  expect(fake.edits.opened).toHaveLength(2)
  await user.click(within(shown).getByRole('button', { name: 'Stop editing report.docx' }))
  await waitFor(() => expect(screen.queryByRole('group', { name: 'Open file report.docx' })).toBeNull())
  expect(screen.getByText(/its copy on this computer is deleted/)).toBeTruthy()
})

test('if somebody else has changed it, both versions are named, and the answer is about the one that was seen', async () => {
  const shown = await begin()
  const theirs = entry(1000, '2026-12-26T18:04:00Z')
  act(() => void fake.edits.change(only().id, { question: 'changed', theirs, mine: entry(2000, '2026-12-26T18:06:00Z') }))
  await within(shown).findByText(/was changed at the server while you edited it.*1\.00 kB.*2\.00 kB/)
  expect(within(shown).queryByRole('button', { name: 'Open' })).toBeNull()
  expect(within(shown).getAllByRole('button').map(({ textContent }) => textContent)).toEqual(['Keep both', 'Use mine', 'Use theirs', 'Keep it only here…'])
  expect(screen.getByText('1 save is not at the server')).toBeTruthy()

  await user.click(within(shown).getByRole('button', { name: 'Use mine' }))
  await waitFor(() => expect(only().question).toBe(''))
  act(() => void fake.edits.change(only().id, { question: 'changed', theirs, mine: null }))
  await user.click(await within(shown).findByRole('button', { name: 'Keep both' }))
  expect(await screen.findByRole('group', { name: 'Open file report (conflict 2026-12-26 18.04).docx' })).toBeTruthy()
})

test.each([
  ['gone', ['Put mine there', 'Keep it only here…'], /is not at its place any more/],
  ['empty', ['Send the empty file', 'Get the last version back'], /is empty since the last save/],
  ['missing', ['Open it again', 'Stop editing'], /on this computer is gone/],
  ['refused', ['Try again', 'Keep both', 'Keep it only here…'], /was not sent\. Permission denied\./],
  ['read_only', ['Send it', 'Keep it only here…'], /was only for reading\. It is not at the server/],
] as const)('the question "%s" has its own words', async (question, buttons, text) => {
  const shown = await begin()
  act(() => void fake.edits.change(only().id, { question, reason: { code: 'remote_denied', message: 'permission denied', retryable: false } }))
  await within(shown).findByText(text)
  expect(within(shown).getAllByRole('button').map(({ textContent }) => textContent)).toEqual(buttons)
})

test('the question about an empty file does not say that the server has a save which still waits', async () => {
  const shown = await begin()
  act(() => void fake.edits.change(only().id, { question: 'empty', saved_at: '2026-12-26T18:04:00.5Z', sent_at: '2026-12-26T18:04:00Z' }))
  expect(await within(shown).findByText(/The version before that is not at the server yet/)).toBeTruthy()
  act(() => void fake.edits.change(only().id, { sent_at: '2026-12-26T18:04:01Z' }))
  expect(await within(shown).findByText(/The server has the version before that/)).toBeTruthy()
})

test('a save that is not at the server is never thrown away: its copy is kept in a folder, or it goes on', async () => {
  const shown = await begin()
  act(() => void fake.edits.change(only().id, { state: 'waiting', saved_at: '2026-12-26T18:04:00Z', reason: { code: 'remote_unreachable', message: '', retryable: true } }))
  await user.click(within(shown).getByRole('button', { name: 'Stop editing report.docx' }))
  const dialog = await screen.findByRole('dialog', { name: 'Keep “report.docx” only on this computer' })
  expect(dialog.textContent).toContain('The last save is not at the server')
  await user.click(within(dialog).getByRole('button', { name: 'Go on editing' }))
  expect(edits()).toHaveLength(1)
  await user.click(within(shown).getByRole('button', { name: 'Stop editing report.docx' }))
  await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Keep it only here' }))
  await waitFor(() => expect(edits()).toHaveLength(0))
  expect(screen.getByText(/is only on this computer now: .*report\.docx/)).toBeTruthy()
})

test('nobody reads that a save goes to the server by itself if it waits for an answer', async () => {
  const shown = await begin()
  const otherwise = 'Otherwise it goes there as soon as it can'
  act(() => void fake.edits.change(only().id, { state: 'waiting', reason: { code: 'remote_unreachable', message: '', retryable: true } }))
  await user.click(within(shown).getByRole('button', { name: 'Stop editing report.docx' }))
  expect((await screen.findByRole('dialog')).textContent).toContain(otherwise)
  act(() => void fake.edits.change(only().id, { question: 'refused', choices: ['keep'], reason: { code: 'not_found', message: 'Its connection was deleted.', retryable: false } }))
  await waitFor(() => expect(screen.getByRole('dialog').textContent).not.toContain(otherwise))
})

test('a copy that nobody can delete yet is not called deleted', async () => {
  const shown = await begin()
  const { file: copy } = only()
  fake.edits.isHeld = true
  await user.click(within(shown).getByRole('button', { name: 'Stop editing report.docx' }))
  const said = (await screen.findByText(/could not be deleted yet/)).textContent
  expect(said).toContain(copy)
  expect(said).not.toContain('is deleted')
})

test('the menu of a file has both ways, and that of a folder none', async () => {
  await user.pointer({ keys: '[MouseRight]', target: await row('report.docx') })
  await user.click(await screen.findByRole('menuitem', { name: /^Open to read/ }))
  await waitFor(() => expect(only()).toMatchObject({ read_only: true }))
  await user.pointer({ keys: '[MouseRight]', target: await row('notes') })
  await screen.findByRole('menu')
  expect(screen.queryByRole('menuitem', { name: /^Edit/ })).toBeNull()
  expect(screen.queryByRole('menuitem', { name: /^Open to read/ })).toBeNull()
})

test('a large file is fetched only after a question, a program never, and without a desktop nothing', async () => {
  await user.click(await row('film.mkv'))
  await user.keyboard('{F4}')
  const dialog = await screen.findByRole('dialog', { name: /Open “film\.mkv” with 2\.30 GB/ })
  expect(dialog.textContent).toContain('each save sends all of it again')
  await user.click(within(dialog).getByRole('button', { name: 'Cancel' }))
  expect(edits()).toHaveLength(0)
  await user.click(await row('setup.exe'))
  await user.keyboard('{F4}')
  await screen.findByText(/“setup\.exe” is a program/)
  fake.edits.hasDesktop = false
  await user.click(await row('report.docx'))
  await user.keyboard('{F4}')
  await screen.findByText(/it cannot open a program/)
  expect(edits()).toHaveLength(0)
})

test('a double click does what was chosen, and the engine keeps that', async () => {
  await user.click(screen.getByRole('button', { name: 'Settings' }))
  await user.click(await screen.findByRole('menuitemradio', { name: /opens it in its program to edit/ }))
  await waitFor(() => expect(fake.lastShown.double_click).toBe('edit'))
  await user.dblClick(await row('report.docx'))
  await waitFor(() => expect(only()).toMatchObject({ path: 'docs/report.docx', read_only: false }))
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a page that is loaded again shows what is open, and why no program was started', async () => {
  act(() => void fake.edits.create({ connection: backup, path: 'docs/report.docx' }))
  act(() => fake.edits.step())
  act(() => void fake.edits.change(only().id, { reason: { code: 'cannot_open', message: 'no program is there for this kind of file', retryable: false }, is_encrypted: true }))
  await line()
  expect(await screen.findByText('No program is there for this kind of file.')).toBeTruthy()
  expect(screen.getByText(/A copy that can be read is on this computer until you stop editing/)).toBeTruthy()
})

test('what is still here from files that are not open any more has its path, and can be shown but not deleted', async () => {
  const beside = '/home/ada/filebridge/Open files/e_0/report.docx.bak'
  const stray = '/home/ada/filebridge/Open files/e_lost'
  expect(screen.queryByText(/still on this computer/)).toBeNull()
  fake.edits.left = [beside]
  fake.edits.strays = [stray]
  act(() => store.refresh())
  const left = await screen.findByRole('list', { name: /1 file is still on this computer from files that are not open any more/ })
  expect(left.textContent).toContain(beside)
  const lost = screen.getByRole('list', { name: /1 folder has a copy of which nobody knows any more where it belongs/ })
  expect(within(lost).getAllByRole('button').map(({ textContent }) => textContent)).toEqual(['Show in folder'])
  await user.click(within(lost).getByRole('button', { name: 'Show in folder' }))
  await user.click(within(left).getByRole('button', { name: 'Show in folder' }))
  expect(fake.edits.shown).toEqual([stray, beside])

  // Somebody has tidied up in the file manager, and comes back.
  fake.edits.left = []
  await user.click(within(left).getByRole('button', { name: 'Show in folder' }))
  expect(await screen.findByText(/this file is not there any more/i)).toBeTruthy()
  await waitFor(() => expect(left.isConnected).toBe(false))
  fake.edits.strays = []
  act(() => void window.dispatchEvent(new Event('focus')))
  await waitFor(() => expect(lost.isConnected).toBe(false))
})

test('a copy that could not be deleted at the end is there too, and without a desktop it has only its path', async () => {
  await begin()
  fake.edits.hasDesktop = false
  fake.edits.isHeld = true
  const copy = only().file
  await user.click(screen.getByRole('button', { name: 'Stop editing report.docx' }))
  const left = await screen.findByRole('list', { name: /1 file is still on this computer/ })
  expect(left.textContent).toBe(copy)
  expect(within(left).queryByRole('button')).toBeNull()
})
