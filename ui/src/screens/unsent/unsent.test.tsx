import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { App } from '../../app/App'
import { showBlocking } from '../../app/blocked'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import type { Change } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { type FakeFolder, find, folder } from '../../fake/tree'
import { memorySession, signedIn } from '../../test/engine'
import { UnsentScreen } from '.'

const backup = 'c_k3v7m2q9ab4x' // “Backup server”, which has the folder “daily”

let fake: FakeEngine
let store: EngineStore
let user: UserEvent

beforeEach(async () => {
  act(() => navigate('files', {}))
  ;({ fake, store } = await signedIn({ news: 5 }))
  user = userEvent.setup()
})
afterEach(() => store.stop())

async function show(whole = false) {
  render(
    <EngineProvider store={store}>
      {whole ? (
        <App />
      ) : (
        <>
          <UnsentScreen />
          <Toasts />
        </>
      )}
    </EngineProvider>,
  )
  act(() => navigate('unsent'))
  await screen.findByRole('heading', { level: 1, name: 'Not sent yet' })
}

const saved = (path: string, more: Partial<Change> = {}) => fake.changes.add(backup, path, more)
const refused = payload('remote_denied', 'the server does not let you write there')
const row = (name: string) => screen.findByRole('listitem', { name })
const button = (name: string, inside: HTMLElement) => within(inside).getByRole<HTMLButtonElement>('button', { name })
const buttons = (inside: HTMLElement) => within(inside).getAllByRole('button').map((each) => each.textContent)
const dialog = (name: string | RegExp) => screen.findByRole('dialog', { name })
/** Opens the question before a connection goes, from the menu of its row. */
const askToDelete = async (name: string) => {
  await user.click(await screen.findByRole('button', { name: `More for ${name}` }))
  await user.click(screen.getByRole('menuitem', { name: 'Delete…' }))
}
const said = (text: string | RegExp) => screen.findByText(text)
const isGone = (name: string) => waitFor(() => expect(screen.queryByRole('listitem', { name })).toBeNull())
const inFolder = (path: string) => {
  const found = find(fake.connections.find(({ id }) => id === backup)?.tree as FakeFolder, path)
  return found?.kind === 'folder' ? [...found.children.keys()] : null
}
/** What the fake engine has, for a change of which it tells nobody. */
const heldBy = ({ changes }: FakeEngine) => changes as unknown as { held: Change[] }
/** From now on, requests go through `pass`, which can hold them up, or answer in the place of the engine. */
async function goThrough(pass: (route: string, go: () => Promise<Response>) => Promise<Response>) {
  store.stop()
  store = new EngineStore({ session: memorySession(), news: 5, fetch: (url, init) => pass(`${init.method} ${url}`, () => fake.fetch(url, init)) })
  await store.signIn(fake.ticket())
}
/** A request that waits at `isThere` until somebody calls `goOn`. */
function aGate() {
  let arrive = () => {}
  let open = () => {}
  const isThere = new Promise<void>((resolve) => (arrive = resolve))
  const isOpen = new Promise<void>((resolve) => (open = resolve))
  return {
    isThere,
    goOn: () => act(async () => open()),
    wait: () => {
      arrive()
      return isOpen
    },
  }
}
const answerWith = (error: ReturnType<typeof payload>) => new Response(JSON.stringify({ error }), { status: 400 })
const stateOf = (id: string) => fake.changes.get(id).state
const disk = () => fake.connections[0]?.tree as FakeFolder

test('the bar at the bottom counts what is not sent yet, and leads to the list', async () => {
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const bar = within(screen.getByRole('contentinfo'))
  const navigation = within(screen.getByRole('navigation', { name: 'Screens' }))
  expect(bar.queryByText(/not sent yet/)).toBeNull()
  expect(navigation.queryByRole('link', { name: 'Not sent' })).toBeNull()
  // The lock file of an office program is no work of anybody.
  act(() => void saved('daily/.~lock.a.odt#', { state: 'kept' }))
  await waitFor(() => expect(store.getState().changes.data).toHaveLength(1))
  expect(bar.queryByText(/not sent yet/)).toBeNull()
  expect(navigation.queryByRole('link', { name: 'Not sent' })).toBeNull()
  act(() => void saved('daily/a.odt'))
  const link = await bar.findByRole('link', { name: '1 file not sent yet' })
  act(() => {
    saved('daily/b.odt', { state: 'failed', reason: refused })
    saved('daily/c.odt', { state: 'deleted' })
  })
  await waitFor(() => expect(link.getAttribute('aria-label')).toBe('2 files not sent yet, 1 needs you'))
  expect(navigation.getByRole('link', { name: 'Not sent' })).toBeDefined()
  // As soon as everything is sent, both links go away, and whoever is there with the keys must not start from the top.
  const unsent = fake.changes.list().filter(({ state }) => state !== 'kept')
  for (const [linkNow, next] of [
    [() => bar.getByRole('link', { name: /not sent yet/ }), bar.getAllByRole('link')[0]],
    [() => navigation.getByRole('link', { name: 'Not sent' }), navigation.getByRole('link', { name: 'Files' })],
  ] as const) {
    const held = linkNow()
    act(() => held.focus())
    act(() => {
      for (const { id, version } of fake.changes.list()) if (stateOf(id) !== 'kept') fake.changes.giveUp(id, version)
    })
    await waitFor(() => expect(held.isConnected).toBe(false))
    await waitFor(() => expect(document.activeElement).toBe(next))
    act(() => {
      for (const { path, state } of unsent) saved(path, { state })
    })
    await navigation.findByRole('link', { name: 'Not sent' })
  }
  await user.click(await bar.findByRole('link', { name: /not sent yet/ }))
  expect(window.location.pathname).toBe('/unsent')
  expect(await screen.findAllByRole('listitem', { name: /odt$/ })).toHaveLength(3)
})

test('a save in a file that is open in a program has no line here, and the page does not say that the servers have everything', async () => {
  const change = saved('docs/report.docx', { edit: 'e_1', state: 'failed', reason: payload('changed', 'somebody else has changed it') })
  await show()
  expect(await said(/1 save in a file that is open in a program is not at the server yet/)).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Show it' }).getAttribute('href')).toBe('/files')
  expect(screen.queryByText('The servers have everything')).toBeNull()
  expect(screen.queryByRole('listitem')).toBeNull()
  act(() => fake.changes.giveUp(change.id, change.version))
  expect(await said('The servers have everything')).toBeTruthy()

  // Nobody could take this one, so it is only in its copy.
  act(() => void fake.edits.create({ connection: backup, path: 'daily/backup-001.tar.zst' }))
  act(() => fake.edits.step())
  const [edit] = fake.edits.list()
  act(() => void fake.edits.change(edit?.id ?? '', { state: 'waiting', reason: payload('no_room', 'the disk is full') }))
  expect(await said(/1 save in a file that is open in a program is not at the server yet/)).toBeTruthy()
  expect(screen.queryByText('The servers have everything')).toBeNull()
})

test('a list that cannot be read is not an empty one', async () => {
  store.stop()
  const damaged = '{"error":{"code":"internal","message":"the database is damaged","retryable":false}}'
  store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => (url === '/v1/changes' ? new Response(damaged, { status: 500 }) : fake.fetch(url, init)),
  })
  await store.signIn(fake.ticket())
  fake.volumes.create({ connection: backup, read_only: true })
  await show(true)
  await said('The list could not be read')
  expect(screen.queryByText('The servers have everything')).toBeNull()
  expect(within(screen.getByRole('contentinfo')).getByRole('link', { name: 'Unsent files could not be read' })).toBeDefined()
  // What goes with a folder or a connection cannot be named then, and the question says that.
  act(() => navigate('connections', {}))
  await user.click(button('Remove', await row('/home/user/filebridge/Backup server')))
  const box = await dialog('Remove the folder “Backup server”?')
  expect(box.textContent).toContain('are deleted with it. Their list could not be read.')
  await user.click(button('Cancel', box))
  await askToDelete('Backup server')
  expect((await dialog('Delete “Backup server”?')).textContent).toContain('are deleted with it. Their list could not be read.')
})

test('without the list of the open files, nobody says that the servers have everything', async () => {
  const gate = aGate()
  let isBroken = true
  await goThrough(async (route, go) => {
    if (route !== 'GET /v1/edits') return go()
    await gate.wait()
    return isBroken ? answerWith(payload('internal', 'the database is damaged')) : go()
  })
  await show()
  await said('Reading the list…')
  expect(screen.queryByText('The servers have everything')).toBeNull()
  await gate.goOn()
  await said('The list of the open files could not be read')
  expect(screen.queryByText('The servers have everything')).toBeNull()
  isBroken = false
  await user.click(screen.getByRole('button', { name: 'Try again' }))
  await said('The servers have everything')
  expect(screen.queryByRole('alert')).toBeNull()
  // What was read before can be old by now.
  isBroken = true
  act(() => store.refresh())
  await said('The list of the open files may be out of date')
  expect(screen.queryByText('The servers have everything')).toBeNull()
})

test('a folder with a copy that no edit has can have a save, and the page says where it is', async () => {
  fake.edits.strays = ['/home/ada/filebridge/Open files/e_lost']
  act(() => store.refresh())
  await show()
  await said(/1 folder has a copy of which nobody knows any more where it belongs. A save can be in there that no server has/)
  expect(screen.getByRole('link', { name: 'Show the folder' }).getAttribute('href')).toBe('/files')
  expect(screen.queryByText('The servers have everything')).toBeNull()
  // Somebody has tidied up in the file manager, and comes back.
  fake.edits.strays = []
  act(() => void window.dispatchEvent(new Event('focus')))
  await said('The servers have everything')
})

test('a list that is on its way is not one that could not be read, and nobody says yes before it is there', async () => {
  const gate = aGate()
  await goThrough(async (route, go) => {
    if (route === 'GET /v1/changes') await gate.wait()
    return go()
  })
  const { id: volume } = fake.volumes.create({ connection: backup, read_only: true })
  saved('daily/.~lock.b.odt#', { volume, state: 'kept', size: 80 })
  await show(true)
  act(() => navigate('connections', {}))
  const line = await row('/home/user/filebridge/Backup server')
  const questions = [
    ['Remove the folder “Backup server”?', 'Remove the folder', () => user.click(button('Remove', line))],
    ['Delete “Backup server”?', 'Delete connection', () => askToDelete('Backup server')],
  ] as const
  for (const [title, yes, open] of questions) {
    await open()
    const box = await dialog(title)
    expect(box.textContent).toContain('Reading which files are only on this computer…')
    expect(box.textContent).not.toContain('could not be read')
    await user.click(button(yes, box))
    expect(button(yes, box).getAttribute('aria-description')).toBe('filebridge is still reading which files are only on this computer.')
    await user.click(button('Cancel', box))
  }
  expect(fake.volumes.list()).toHaveLength(1)
  await user.click(button('Remove', line))
  const box = await dialog('Remove the folder “Backup server”?')
  await gate.goOn()
  await within(box).findByText('.~lock.b.odt# is only on this computer, because of its name, and is deleted with it.')
  expect(button('Remove the folder', box).getAttribute('aria-disabled')).toBeNull()
})

test('a list from before is no promise about what goes with a folder', async () => {
  let isBroken = false
  await goThrough(async (route, go) => (isBroken && route === 'GET /v1/changes' ? answerWith(payload('internal', 'the list is damaged')) : go()))
  const { id: volume } = fake.volumes.create({ connection: backup, read_only: true })
  await show(true)
  act(() => navigate('connections', {}))
  const question = async () => {
    await user.click(button('Remove', await row('/home/user/filebridge/Backup server')))
    return dialog('Remove the folder “Backup server”?')
  }
  let box = await question()
  expect(box.textContent).not.toContain('only on this computer')
  isBroken = true
  act(() => store.refresh())
  await waitFor(() => expect(box.textContent).toContain('are deleted with it. Their list could not be read.'))
  await user.click(button('Cancel', box))

  isBroken = false
  act(() => void saved('daily/.~lock.b.odt#', { volume, state: 'kept', size: 80 }))
  act(() => store.refresh())
  await waitFor(() => expect(store.getState().changes).toMatchObject({ data: [{}], error: null }))
  box = await question()
  await within(box).findByText('.~lock.b.odt# is only on this computer, because of its name, and is deleted with it.')
  isBroken = true
  act(() => store.refresh())
  await waitFor(() => expect(box.textContent).toContain('is deleted with it. There can be more of them by now: their list could not be read again.'))
})

test('each file says where it belongs and why it is not there', async () => {
  saved('daily/refused.odt', { state: 'failed', reason: refused })
  saved('daily/part.odt', { state: 'incomplete' })
  saved('daily/cut.odt', { state: 'interrupted', closed_at: null })
  saved('daily/closed.odt', { state: 'interrupted', closed_at: new Date(2026, 0, 2, 18, 4).toISOString() })
  saved('daily/open.log', { state: 'open', version: 0, is_written: true, closed_at: null, size: 1_200 })
  saved('daily/soon.odt', { state: 'queued', is_written: true })
  saved('gone.odt', { state: 'deleted' })
  saved('daily/.~lock.a.odt#', { state: 'kept' })
  await show()
  const list = (name: string) => within(screen.getByRole('list', { name })).getAllByRole('listitem').map((each) => each.getAttribute('aria-label'))
  await row('gone.odt')
  expect(list('These need you')).toEqual(['refused.odt', 'part.odt', 'cut.odt', 'closed.odt'])
  expect(list('These are sent by themselves')).toEqual(['open.log', 'soon.odt'])
  expect(list('Deleted before they were sent')).toEqual(['gone.odt'])

  const text = async (name: string) => (await row(name)).textContent
  expect(await text('refused.odt')).toContain('Backup server: daily48.2 kB')
  expect(await text('refused.odt')).toContain('Not sentThe server does not let you write there.')
  expect(await text('part.odt')).toContain('Not completeNot all of it could be written on this computer.')
  expect(await text('cut.odt')).toContain('Cut offfilebridge has ended while a program was writing it. A part can be missing.')
  expect(await text('closed.odt')).toContain('The program had closed it before, at 2026-01-02 18:04, and nothing was written after that.')
  expect(await text('open.log')).toContain('Being writtenIt is sent when the program has closed it.')
  expect(await text('soon.odt')).toContain('Waits to be sentA program goes on writing to it.')
  expect(buttons(await row('refused.odt'))).toEqual(['Try again', 'Another place…', 'Save a copy…', 'Give up…'])
  expect(buttons(await row('open.log'))).toEqual(['Send now', 'Save a copy…', 'Give up…'])
  expect(buttons(await row('soon.odt'))).toEqual(['Save a copy…', 'Give up…'])
  expect(buttons(await row('gone.odt'))).toEqual(['Put back', 'Another place…', 'Save a copy…', 'Give up…'])
})

test('what waits for a server says so, and goes away when it is sent', async () => {
  const { id } = saved('daily/a.odt')
  await show()
  const line = await row('a.odt')
  expect(line.textContent).toContain('Waits to be sent')
  const server = fake.connections.find((each) => each.id === backup)
  act(() => {
    if (server) server.fails = ['remote_unreachable', 'no route to host']
    fake.changes.step()
  })
  await within(line).findByText('Waiting: the server does not answer')
  act(() => {
    if (server) server.fails = ['remote_auth_failed', 'unable to authenticate']
    fake.changes.step()
  })
  await said('Waiting: the server refused the sign-in')
  expect(within(screen.getByRole('list', { name: 'These need you' })).getAllByRole('listitem')).toHaveLength(1)
  expect(within(await row('a.odt')).getByRole('link', { name: 'Go to the connections' }).getAttribute('href')).toBe(`/connections?at=${backup}`)
  act(() => {
    delete server?.fails
    fake.changes.step()
  })
  await said('Being sent')
  act(() => fake.changes.edit(id, { reason: payload('remote_error', 'the last try was cut off') }))
  await waitFor(() => expect(store.getState().changes.data?.[0]?.reason).not.toBeNull())
  expect(screen.queryByText(/the last try/i)).toBeNull()

  // A question stays open while its file gets into another list, and goes with the file.
  await user.click(button('Save a copy…', await row('a.odt')))
  const box = await dialog('Save a copy of “a.odt”')
  act(() => fake.changes.edit(id, { state: 'failed', reason: refused }))
  await screen.findByRole('list', { name: 'These need you' })
  expect(box.isConnected).toBe(true)
  act(() => fake.changes.edit(id, { state: 'sending', reason: null }))
  act(() => fake.changes.step())
  await isGone('a.odt')
  expect(box.isConnected).toBe(false)
  await said('“a.odt” is not in this list any more: it was sent, given up, or deleted by a program. Look into its folder if you are not sure.')
  expect(inFolder('daily')).toContain('a.odt')
  await screen.findByRole('heading', { name: 'The servers have everything' })
})

test('what was refused is tried again, one by one or all together', async () => {
  const one = saved('daily/a.odt', { state: 'failed', reason: refused })
  saved('daily/b.odt', { state: 'failed', reason: refused })
  saved('daily/c.odt', { state: 'failed', reason: refused })
  saved('daily/half.odt', { state: 'incomplete' })
  await show()
  await user.click(button('Try again', await row('a.odt')))
  await waitFor(() => expect(fake.changes.get(one.id)).toMatchObject({ state: 'settling', reason: null }))
  // It is in another list now, so the focus goes on to the next one.
  await waitFor(async () => expect(document.activeElement).toBe(await row('b.odt')))
  // What can be only a part has a question of its own.
  await user.click(screen.getByRole('button', { name: 'Try all again' }))
  await waitFor(() => expect(fake.changes.list().map(({ state }) => state)).toEqual(['settling', 'settling', 'settling', 'incomplete']))
  await waitFor(() => expect(screen.queryByRole('button', { name: 'Try all again' })).toBeNull())
  expect(fake.changes.list().at(-1)?.state).toBe('incomplete')
})

test('half a file does not take the place of a good one without a question', async () => {
  const { id } = saved('daily/half.odt', { state: 'interrupted', closed_at: null })
  await show()
  await user.click(button('Try again', await row('half.odt')))
  const box = await dialog('Send “half.odt” all the same?')
  expect(box.textContent).toContain('A part can be missing')
  expect(box.textContent).toContain('the old one goes to the trash')
  await user.click(button('Cancel', box))
  expect(fake.changes.get(id).state).toBe('interrupted')
  await user.click(button('Try again', await row('half.odt')))
  await user.click(button('Send it', await dialog('Send “half.odt” all the same?')))
  await waitFor(() => expect(fake.changes.get(id).state).toBe('settling'))
})

test('filebridge does not say that it has ended when it was only the program', async () => {
  const reason = payload('internal', 'the program that has written this was ended, or its folder was taken away, before it had closed the file')
  saved('daily/killed.odt', { state: 'interrupted', closed_at: null, reason })
  saved('daily/closed.odt', { state: 'interrupted', closed_at: new Date(2026, 0, 2, 18, 4).toISOString(), reason })
  await show()
  const why = 'The program that has written this was ended, or its folder was taken away, before it had closed the file.'
  expect((await row('killed.odt')).textContent).toContain(`Cut off${why} A part can be missing.`)
  expect((await row('closed.odt')).textContent).toContain(`Cut off${why} The program had closed it before, at 2026-01-02 18:04`)
  expect(screen.queryByText(/filebridge has ended/)).toBeNull()
  // The question has only the first text.
  await user.click(button('Try again', await row('killed.odt')))
  expect((await dialog('Send “killed.odt” all the same?')).textContent).toContain(`${why} A part can be missing.`)
})

test('what was deleted before it was sent does not stay for ever, and the list says so', async () => {
  saved('daily/a.odt')
  await show()
  await row('a.odt')
  expect(screen.queryByText(/seven days/)).toBeNull()
  act(() => void saved('daily/gone.odt', { state: 'deleted' }))
  await row('gone.odt')
  await said('They are only on this computer, and are deleted for good after seven days, or earlier if the room is needed.')
})

test('a file goes only for good after a question about exactly this version', async () => {
  const { id } = saved('daily/a.odt', { state: 'failed', reason: refused, size: 1_000 })
  await show()
  await user.click(button('Give up…', await row('a.odt')))
  let box = await dialog('Give up “a.odt”?')
  expect(box.textContent).toContain('1.00 kB. No server has it, and nobody can bring it back.')
  expect(box.textContent).toContain('What Backup server has at this place stays as it is.')
  expect(document.activeElement).toBe(button('Cancel', box))

  // A program saves it again while somebody reads the question.
  await new Promise((resolve) => setTimeout(resolve, 600)) // by now, a click would count
  const before = performance.now()
  act(() => fake.changes.edit(id, { version: 90, size: 2_000 }))
  await waitFor(async () => expect((await dialog('Give up “a.odt”?')).textContent).toContain('2.00 kB'))
  box = await dialog('Give up “a.odt”?')
  const early = new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 }) // meant for the question before
  Object.defineProperty(early, 'timeStamp', { value: before + 400 })
  fireEvent(button('Delete it for good', box), early)
  expect(button('Delete it for good', box).getAttribute('aria-busy')).toBeNull()
  await user.click(button('Delete it for good', box))
  await isGone('a.odt')
  expect(fake.changes.list()).toHaveLength(0)
  expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Not sent yet' }))
})

test('nobody is told that the server has no older version, because it can have one at another place', async () => {
  saved('daily/moved.odt', { state: 'failed', reason: refused, is_new: true })
  await show()
  await user.click(button('Give up…', await row('moved.odt')))
  expect((await dialog('Give up “moved.odt”?')).textContent).toContain('filebridge knows of no older version at this place on Backup server.')
})

test('a version that the page has not heard of is not deleted', async () => {
  const { id } = saved('daily/a.odt', { state: 'failed', reason: refused })
  await show()
  await user.click(button('Give up…', await row('a.odt')))
  const box = await dialog('Give up “a.odt”?')
  Object.assign(heldBy(fake).held[0] ?? {}, { version: 90 }) // the event is on its way
  await user.click(button('Delete it for good', box))
  await within(box).findByText(/was saved again since you have looked/)
  expect(fake.changes.get(id).version).toBe(90)
})

test('nobody gives up a file that a program is writing', async () => {
  saved('daily/open.log', { state: 'open', version: 0, is_written: true })
  await show()
  const give = button('Give up…', await row('open.log'))
  expect(give.getAttribute('aria-disabled')).toBe('true')
  expect(give.getAttribute('aria-description')).toBe('A program is writing to it. Close it there first.')
  await user.click(give)
  expect(screen.queryByRole('dialog')).toBeNull()
  // But the server can have what is written by now.
  await user.click(button('Send now', await row('open.log')))
  await within(await row('open.log')).findByText('Waits to be sent')
})

test('a copy is saved in a folder of this computer, and nothing there is replaced', async () => {
  saved('daily/Budget 2026.xlsx', { state: 'failed', reason: refused })
  await show()
  await user.click(button('Save a copy…', await row('Budget 2026.xlsx')))
  const box = await dialog('Save a copy of “Budget 2026.xlsx”')
  const field = within(box).getByRole<HTMLInputElement>('textbox', { name: 'Folder' })
  expect(field.value).toBe('/home/user')
  await user.click(await within(box).findByRole('button', { name: 'Documents' }))
  expect(field.value).toBe('/home/user/Documents')
  await user.type(field, '{Enter}') // nothing was typed, so there is nothing to open first
  await said('Saved as /home/user/Documents/Budget 2026 (3).xlsx.')
  expect(find(disk(), 'home/user/Documents/Budget 2026 (3).xlsx')?.kind).toBe('file')
  expect(screen.queryByRole('dialog')).toBeNull()
  await row('Budget 2026.xlsx')

  // A folder that is not there is named at its field.
  await user.click(button('Save a copy…', await row('Budget 2026.xlsx')))
  const again = await dialog('Save a copy of “Budget 2026.xlsx”')
  await user.clear(within(again).getByRole('textbox', { name: 'Folder' }))
  await user.type(within(again).getByRole('textbox', { name: 'Folder' }), '/home/nobody{Enter}')
  await user.click(button('Save the copy', again))
  await within(again).findByText('There is no folder "/home/nobody".')
  expect(document.activeElement).toBe(within(again).getByRole('textbox', { name: 'Folder' }))
})

test('a file whose place is taken goes to another one', async () => {
  const { id } = saved('daily/a.odt', { state: 'interrupted' })
  saved('daily/a.odt')
  await show()
  const [line] = await screen.findAllByRole('listitem', { name: 'a.odt' })
  await user.click(button('Try again', line as HTMLElement))
  const question = await dialog('Send “a.odt” all the same?')
  await user.click(button('Send it', question))
  await within(question).findByText('Another file that was not sent yet is at "daily/a.odt".')
  await user.click(button('Cancel', question))

  await user.click(button('Another place…', line as HTMLElement))
  const box = await dialog('Send “a.odt” to another place')
  expect(within(box).getByRole<HTMLInputElement>('textbox', { name: 'Folder' }).value).toBe('daily')
  const name = within(box).getByRole('textbox', { name: 'Name' })
  await user.clear(name)
  await user.type(name, 'x/y')
  await user.click(button('Send it there', box))
  await within(box).findByText('A name must not be empty, and must not contain a slash.')
  await user.clear(name)
  await user.type(name, 'b.odt')
  await user.click(button('Go to the folder above', box))
  await user.click(await within(box).findByRole('button', { name: 'photos' }))
  await user.click(button('Send it there', box))
  await waitFor(() => expect(fake.changes.get(id)).toMatchObject({ path: 'photos/b.odt', state: 'settling' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

test('another place is not the one that the file had, because there it would replace the good one', async () => {
  const { id } = saved('daily/half.odt', { state: 'interrupted', closed_at: null })
  await show()
  await user.click(button('Another place…', await row('half.odt')))
  const box = await dialog('Send “half.odt” to another place')
  await user.click(button('Send it there', box))
  await within(box).findByText('This is the place that it had. Choose another folder or another name.')
  expect(stateOf(id)).toBe('interrupted')
})

test('a file that was sent before somebody could give it up is not called deleted', async () => {
  const gate = aGate()
  await goThrough(async (route, go) => {
    if (!route.startsWith('DELETE /v1/changes')) return go()
    act(() => {
      fake.changes.step()
      fake.changes.step()
    })
    const answer = await go()
    await gate.wait()
    return answer
  })
  saved('daily/sent first.odt')
  await show()
  await user.click(button('Give up…', await row('sent first.odt')))
  await user.click(button('Delete it for good', await dialog('Give up “sent first.odt”?')))
  await gate.isThere
  await isGone('sent first.odt')
  expect(screen.queryByRole('dialog')).toBeNull()
  await gate.goOn()
  await said(/^“sent first\.odt” is not in this list any more/)
  expect(inFolder('daily')).toContain('sent first.odt')
})

test('at the end of the session, nobody is told that a file has gone that is still here', async () => {
  const { id } = saved('daily/v.odt', { state: 'failed', reason: refused })
  await show(true)
  await user.click(button('Give up…', await row('v.odt')))
  const box = await dialog('Give up “v.odt”?')
  fake.endSessions()
  await user.click(button('Delete it for good', box))
  await screen.findByRole('heading', { name: 'Your session has ended' })
  expect(stateOf(id)).toBe('failed')
  expect(screen.queryByText(/^“v\.odt” is not/)).toBeNull()
})

test('who has given up a file hears nothing of it, and who only reads the question does', async () => {
  const gate = aGate()
  await goThrough(async (route, go) => {
    const answer = await go()
    if (route.startsWith('DELETE /v1/changes')) await gate.wait()
    return answer
  })
  saved('daily/given up.odt', { state: 'failed', reason: refused })
  saved('daily/only read.odt')
  await show()
  await user.click(button('Give up…', await row('given up.odt')))
  await user.click(button('Delete it for good', await dialog('Give up “given up.odt”?')))
  await gate.isThere
  await isGone('given up.odt') // the event was faster than the answer
  await user.click(button('Give up…', await row('only read.odt')))
  await dialog('Give up “only read.odt”?')
  await gate.goOn()
  expect(screen.queryByRole('dialog', { name: 'Give up “only read.odt”?' })).not.toBeNull()
  act(() => {
    fake.changes.step()
    fake.changes.step()
  })
  await said(/^“only read\.odt” is not in this list any more/)
  expect(screen.queryByText(/^“given up\.odt” is not/)).toBeNull()
})

test('the late end of one question leaves the next one alone', async () => {
  const gate = aGate()
  await goThrough(async (route, go) => {
    const answer = await go()
    if (route.endsWith('/save')) await gate.wait()
    return answer
  })
  saved('daily/large.odt', { state: 'failed', reason: refused })
  saved('daily/other.odt', { state: 'failed', reason: refused })
  await show()
  await user.click(button('Save a copy…', await row('large.odt')))
  const box = await dialog('Save a copy of “large.odt”')
  await user.click(button('Save the copy', box))
  await gate.isThere
  await user.click(button('Cancel', box))
  await user.click(button('Another place…', await row('other.odt')))
  const other = await dialog('Send “other.odt” to another place')
  await gate.goOn()
  await said(/^Saved as .*large\.odt/)
  expect(other.isConnected).toBe(true)
})

test('a place that is taken asks for another one, but not over another question', async () => {
  let gate = aGate()
  await goThrough(async (route, go) => {
    if (route.endsWith('/retry')) await gate.wait()
    return go()
  })
  saved('daily/back.odt', { state: 'deleted' })
  saved('daily/back.odt')
  saved('daily/b.odt', { state: 'failed', reason: refused })
  await show()
  const [line] = (await screen.findAllByRole('listitem', { name: 'back.odt' })).filter((each) => each.textContent?.includes('Put back'))
  await user.click(button('Put back', line as HTMLElement))
  await gate.isThere
  await user.click(button('Another place…', await row('b.odt')))
  const open = await dialog('Send “b.odt” to another place')
  await gate.goOn()
  await said(/Another file that was not sent yet is at "daily\/back\.odt"/)
  expect(open.isConnected).toBe(true)
  await user.click(button('Cancel', open))

  gate = aGate()
  await user.click(button('Put back', line as HTMLElement))
  await gate.isThere
  await gate.goOn()
  await dialog('Send “back.odt” to another place')
})

test('a place that is taken asks for another one only where the user still is', async () => {
  const gate = aGate()
  await goThrough(async (route, go) => {
    if (route.endsWith('/retry')) await gate.wait()
    return go()
  })
  saved('daily/back.odt', { state: 'deleted' })
  saved('daily/back.odt')
  await show(true)
  await user.click(await screen.findByRole('button', { name: 'Put back' }))
  await gate.isThere
  act(() => navigate('files', {}))
  await gate.goOn()
  await said(/Another file that was not sent yet is at "daily\/back\.odt"/)
  act(() => navigate('unsent'))
  await screen.findByRole('heading', { level: 1, name: 'Not sent yet' })
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a question whose yes would put back what a program has deleted meanwhile goes away', async () => {
  const noFolder = payload('path_not_found', 'nothing is there of what was in this folder before')
  const cases = [
    ['a.odt', { state: 'queued', reason: noFolder }, 'Send it all the same…', 'Is this still the right folder for “a.odt”?'],
    ['b.odt', { state: 'failed', reason: refused }, 'Another place…', 'Send “b.odt” to another place'],
    ['c.odt', { state: 'interrupted' }, 'Try again', 'Send “c.odt” all the same?'],
  ] as const
  await show()
  for (const [name, how, action, title] of cases) {
    const { id } = saved(`daily/${name}`, how)
    await user.click(button(action, await row(name)))
    const box = await dialog(title)
    act(() => fake.changes.edit(id, { state: 'deleted' }))
    await said(`A program has deleted “${name}” meanwhile, so it is not sent. It is still on this computer, and you can put it back from this list.`)
    expect(box.isConnected).toBe(false)
    expect(stateOf(id)).toBe('deleted')
  }

  // Whoever asks afterwards wants it back, and a copy of it harms nobody.
  await user.click(button('Another place…', await row('b.odt')))
  const place = await dialog('Send “b.odt” to another place')
  await user.type(within(place).getByRole('textbox', { name: 'Name' }), '.new')
  await user.click(button('Send it there', place))
  await waitFor(() => expect(fake.changes.list().find(({ path }) => path === 'daily/b.odt.new')?.state).toBe('settling'))
  const { id } = saved('daily/d.odt', { state: 'failed', reason: refused })
  await user.click(button('Save a copy…', await row('d.odt')))
  const copy = await dialog('Save a copy of “d.odt”')
  act(() => fake.changes.edit(id, { state: 'deleted' }))
  await waitFor(() => expect(store.getState().changes.data?.find((each) => each.id === id)?.state).toBe('deleted'))
  expect(copy.isConnected).toBe(true)
})

test('that a file has gone is said once, and not with each visit', async () => {
  saved('daily/once.odt')
  await show(true)
  await user.click(button('Save a copy…', await row('once.odt')))
  await dialog('Save a copy of “once.odt”')
  act(() => {
    fake.changes.step()
    fake.changes.step()
  })
  const text = /^“once\.odt” is not in this list any more/
  const message = (await said(text)).parentElement as HTMLElement
  await user.click(button('Close this message', message))
  expect(screen.queryByText(text)).toBeNull()
  act(() => navigate('files', {}))
  await waitFor(() => expect(screen.queryByRole('heading', { level: 1, name: 'Not sent yet' })).toBeNull())
  act(() => navigate('unsent'))
  await screen.findByRole('heading', { level: 1, name: 'Not sent yet' })
  expect(screen.queryByText(text)).toBeNull()
})

test('trying all again leaves out what was deleted meanwhile, and goes on after a refusal', async () => {
  const [first, deleted, last] = ['a', 'b', 'c'].map((name) => saved(`daily/${name}.odt`, { state: 'failed', reason: refused })) as [Change, Change, Change]
  const gate = aGate()
  await goThrough(async (route, go) => {
    if (!route.endsWith(`${first.id}/retry`)) return go()
    await gate.wait()
    return answerWith(payload('bad_request', 'the connection to which this belongs was deleted'))
  })
  await show()
  await row('c.odt')
  await user.click(screen.getByRole('button', { name: 'Try all again' }))
  await gate.isThere
  act(() => fake.changes.edit(deleted.id, { state: 'deleted' }))
  await screen.findByRole('list', { name: 'Deleted before they were sent' })
  await gate.goOn()
  await said(/The connection to which this belongs was deleted/)
  await waitFor(() => expect(stateOf(last.id)).toBe('settling'))
  expect(stateOf(deleted.id)).toBe('deleted')
})

test('trying all again stops at the first one without an answer', async () => {
  const asked: string[] = []
  await goThrough((route, go) => {
    if (!route.endsWith('/retry')) return go()
    asked.push(route)
    return Promise.reject(new TypeError('Failed to fetch'))
  })
  for (const name of ['a', 'b', 'c']) saved(`daily/${name}.odt`, { state: 'failed', reason: refused })
  await show()
  await row('c.odt')
  const all = screen.getByRole('button', { name: 'Try all again' })
  await user.click(all)
  await waitFor(() => expect(asked).not.toHaveLength(0))
  await waitFor(() => expect(all.getAttribute('aria-busy')).toBeNull())
  expect(asked).toHaveLength(1)
})

test('without the list of connections, a copy cannot be saved, and the button says why', async () => {
  let isLocked = true
  await goThrough((route, go) =>
    isLocked && route === 'GET /v1/connections' ? Promise.resolve(answerWith(payload('store_locked', 'the connections are locked'))) : go(),
  )
  saved('daily/a.odt', { state: 'failed', reason: refused })
  await show()
  const save = button('Save a copy…', await row('a.odt'))
  expect(save.getAttribute('aria-description')).toBe('The connections could not be read, and with them the folders of this computer.')
  await user.click(save)
  isLocked = false
  act(() => store.refresh())
  await waitFor(() => expect(save.getAttribute('aria-disabled')).toBeNull())
  expect(screen.queryByRole('dialog')).toBeNull()
  await user.click(save)
  await dialog('Save a copy of “a.odt”')
})

test('a list with something missing does not say that a folder is empty, and nobody says yes before there is one', async () => {
  let gate = aGate()
  let entries: object[] = []
  let complete = false
  await goThrough(async (route, go) => {
    if (!route.includes('/files?path=disk')) return go()
    await gate.wait()
    return Response.json({ entries, complete, warnings: [], next: null })
  })
  const { id } = saved('disk/a.odt', { state: 'queued', reason: payload('path_not_found', 'nothing is there of what was in this folder before') })
  await show()
  const look = async () => {
    await user.click(button('Send it all the same…', await row('a.odt')))
    const box = await dialog(/right folder for “a.odt”/)
    await gate.isThere
    return box
  }
  let box = await look()
  await user.click(button('Send it there', box))
  expect(button('Send it there', box).getAttribute('aria-description')).toBe('filebridge is still looking into the folder.')
  expect(stateOf(id)).toBe('queued')
  await gate.goOn()
  await within(box).findByText('The server did not say everything that is in this folder, so it can look empty and not be.')
  await user.click(button('Cancel', box))

  const entry = (name: string) => ({ name, path: `disk/${name}`, kind: 'folder', size: null, mtime: null })
  for (const [isWhole, text] of [[false, 'At least 1 entry is in this folder now: films.'], [true, '1 entry is in this folder now: films.']] as const) {
    entries = [entry('films'), entry('.filebridge-trash')]
    complete = isWhole
    gate = aGate()
    box = await look()
    await gate.goOn()
    await within(box).findByText(text)
    await user.click(button('Cancel', box))
  }

  // What does not open in an encrypted folder is no sign that it is the right one, and nobody can read its name.
  const foreign = (name: string) => ({ ...entry(name), kind: 'foreign' })
  for (const [all, text] of [
    [[foreign('0a1b2c3d4e'), foreign('5f6g7h8i9j')], 'Nothing that is in this folder now opens with its password.2 entries in it are not encrypted with the password of this folder.'],
    [[foreign('0a1b2c3d4e'), entry('films')], '1 entry is in this folder now: films.1 entry in it is not encrypted with the password of this folder.'],
  ] as const) {
    entries = [...all]
    gate = aGate()
    box = await look()
    await gate.goOn()
    await within(box).findByText(/not encrypted with the password/)
    expect(box.textContent).toContain(text)
    expect(box.textContent).not.toContain('0a1b2c3d4e')
    await user.click(button('Cancel', box))
  }
})

test('a folder that looks like another one gets a file only after somebody has seen it', async () => {
  const server = fake.connections.find(({ id }) => id === backup)
  server?.tree.children.set('disk', folder({}))
  fake.changes.strange.add(`${backup}:disk`)
  const { id } = saved('disk/a.odt')
  fake.changes.step()
  fake.changes.step()
  await show()
  const line = await row('a.odt')
  await within(line).findByText('Its folder is missing')
  expect(within(screen.getByRole('list', { name: 'These need you' })).getByRole('listitem')).toBe(line)
  // With each new try of the engine, it would jump from one list to the other and back.
  act(() => fake.changes.edit(id, { state: 'sending' }))
  await waitFor(() => expect(store.getState().changes.data?.[0]?.state).toBe('sending'))
  expect(line.isConnected).toBe(true)
  expect(line.textContent).toContain('Its folder is missing')
  act(() => fake.changes.edit(id, { state: 'queued' }))
  await user.click(button('Send it all the same…', line))
  const box = await dialog('Is this still the right folder for “a.odt”?')
  await within(box).findByText('There is nothing in this folder now.')
  await user.click(button('Send it there', box))
  await waitFor(() => expect(fake.changes.get(id).state).toBe('settling'))
  act(() => {
    fake.changes.step()
    fake.changes.step()
  })
  await isGone('a.odt')
  expect(inFolder('disk')).toEqual(['a.odt'])

  // If there is no folder at all, a yes would change nothing. As soon as it is back, it can be seen without another question.
  saved('nowhere/b.odt')
  act(() => {
    fake.changes.step()
    fake.changes.step()
  })
  await user.click(await within(await row('b.odt')).findByRole('button', { name: 'Send it all the same…' }))
  const missing = await dialog(/right folder for “b.odt”/)
  await within(missing).findByText(/^There is no such folder at the moment\./)
  expect(button('Send it there', missing).getAttribute('aria-disabled')).toBe('true')
  await user.click(button('Send it there', missing))
  expect(fake.changes.list()[0]?.state).toBe('queued')
  server?.tree.children.set('nowhere', folder({ x: folder({}) }, { warnings: ['1 entry is left out', '2 names cannot be shown'] }))
  await user.click(button('Look again', missing))
  await within(missing).findByText('At least 1 entry is in this folder now: x.')
  expect(missing.textContent).toContain('1 entry is left out.1 more warning2 names cannot be shown.')
  await user.click(button('Send it there', missing))
  await waitFor(() => expect(fake.changes.list()[0]?.state).toBe('settling'))
})

test('a file that waits for a transfer leads to it', async () => {
  saved('daily/a.odt', { state: 'queued', reason: payload('in_use', 'another transfer works with "daily"', { transfer: 't_9' }) })
  await show()
  const line = await row('a.odt')
  expect(within(screen.getByRole('list', { name: 'These are sent by themselves' })).getByRole('listitem')).toBe(line)
  expect(line.textContent).toContain('Another transfer works with "daily".')
  expect(within(line).getByRole('link', { name: 'Show the transfer' }).getAttribute('href')).toBe('/transfers?id=t_9')
})

test('a file that waits for a part of a run leads to the jobs, because no list of transfers has that', async () => {
  const local = { connection: 'local', path: '' }
  const job = fake.jobs.add({ name: 'Backup', a: { ...local, path: 'one' }, b: { ...local, path: 'other' }, mode: 'copy', leave_out: [], with_system_files: false, keep_both: false, may_delete: null, schedule: null, keep: null })
  fake.jobs.compare(job.id)
  saved('daily/a.odt', { state: 'queued', reason: payload('in_use', 'another transfer works with "daily"', { transfer: 't_9' }) })
  await show()
  const line = await row('a.odt')
  await waitFor(() => expect(within(line).getByRole('link', { name: 'Show the jobs' }).getAttribute('href')).toBe('/jobs'))
})

test('an error after which the engine tries again needs nobody', async () => {
  saved('daily/a.odt', { state: 'queued', reason: payload('remote_error', 'the server has closed the connection') })
  await show()
  const line = await row('a.odt')
  expect(within(screen.getByRole('list', { name: 'These are sent by themselves' })).getByRole('listitem')).toBe(line)
  expect(line.textContent).toContain('Waiting: the connection reported an errorThe server has closed the connection.')
})

test('a click that comes when the file is sent already is no error', async () => {
  saved('daily/a.odt', { state: 'failed', reason: refused })
  await show()
  const again = button('Try again', await row('a.odt'))
  heldBy(fake).held = [] // the event is on its way
  await user.click(again)
  await isGone('a.odt')
  expect(screen.queryByText(/no longer exists/)).toBeNull()
})

test('of many files, the page shows the first ones, and the others for whoever asks', async () => {
  for (let n = 0; n < 250; n++) saved(`daily/${n}.jpg`)
  await show()
  await waitFor(() => expect(document.body.textContent).toContain('And 150 more. '))
  const rows = () => within(screen.getByRole('list', { name: 'These are sent by themselves' })).getAllByRole('listitem')
  expect(rows()).toHaveLength(100)
  await user.click(screen.getByRole('button', { name: 'Show 100 more' }))
  expect(rows()).toHaveLength(200)
  expect(document.activeElement).toBe(rows()[100])
  await user.click(screen.getByRole('button', { name: 'Show them too' }))
  expect(rows()).toHaveLength(250)
  expect(document.activeElement).toBe(rows()[200])
  expect(document.body.textContent).not.toContain(' more. ')
})

test('a folder or a connection stays as long as a file for it was not sent', async () => {
  const { id: volume } = fake.volumes.create({ connection: backup, read_only: true })
  const { id } = saved('daily/a.odt', { volume, state: 'failed', reason: refused })
  saved('daily/.~lock.b.odt#', { volume, state: 'kept', size: 80 })
  saved('daily/.~lock.c.odt#', { volume, state: 'kept', size: 0 })
  fake.changes.add('c_z3m5x7c2h6fq', '~$other.docx', { state: 'kept', size: 80 })
  await show(true)
  act(() => navigate('connections', {}))
  const folderLine = await row('/home/user/filebridge/Backup server')
  await user.click(button('Remove', folderLine))
  let box = await dialog('“Backup server” is still needed')
  expect(box.textContent).toContain('1 file that programs have saved there was not sent yet. Look at it first.')
  await user.keyboard('{Enter}')
  await askToDelete('Backup server')
  box = await dialog('“Backup server” is still needed')
  expect(box.textContent).toContain('1 file that programs have saved for it was not sent yet.')
  await user.click(within(box).getByRole('link', { name: 'Look at it' }))
  expect(window.location.pathname).toBe('/unsent')

  // What is only on this computer goes with the folder, so it has a name in the question.
  act(() => {
    fake.changes.giveUp(id, fake.changes.get(id).version)
    navigate('connections', {})
  })
  await isGone('a.odt')
  await askToDelete('Backup server')
  box = await dialog('Delete “Backup server”?')
  expect(box.textContent).toContain('.~lock.b.odt# is only on this computer, because of its name, and is deleted with it.')
  await user.click(button('Cancel', box))
  await user.click(button('Remove', folderLine))
  box = await dialog('Remove the folder “Backup server”?')
  expect(box.textContent).toContain('.~lock.b.odt# is only on this computer, because of its name, and is deleted with it.')
  await user.click(button('Remove the folder', box))
  await waitFor(() => expect(fake.changes.list().map(({ path }) => path)).toEqual(['~$other.docx']))
})

test('whatever is refused because of an unsent file leads to the list', () => {
  const refusal = new EngineError({ code: 'in_use', message: 'not sent yet', retryable: false, details: { changes: ['w_1'] } })
  act(() => showBlocking(refusal).action?.onSelect())
  expect(window.location.pathname).toBe('/unsent')
})

test('whatever is refused because of a run of a job leads to the jobs, because no list of transfers has its parts', () => {
  const refusal = new EngineError({ code: 'in_use', message: 'a part of the run r_1', retryable: false, details: { run: 'r_1' } })
  act(() => showBlocking(refusal).action?.onSelect())
  expect(window.location.pathname).toBe('/jobs')
})

test('names of files cannot pretend to be others', async () => {
  saved('daily/invoice\u202efdp.exe', { state: 'failed', reason: payload('remote_error', 'no \u202e') })
  await show()
  const line = await row('invoice\\u202efdp.exe')
  expect(line.textContent).not.toContain('\u202e')
  await user.click(button('Give up…', line))
  await dialog('Give up “invoice\\u202efdp.exe”?')
})

/** Leads the server to another one with other files. */
async function lead(tree: FakeFolder) {
  const server = fake.connections.find(({ id }) => id === backup)
  if (!server) throw new Error('no server')
  server.tree = tree
  await act(() => store.changeConnection(backup, { options: { user: 'anna' }, same_files: true }))
}

test('a question about a folder is about the one of the server to which the connection leads now', async () => {
  saved('daily/a.odt', { state: 'queued', reason: payload('path_not_found', 'nothing is there of what was in this folder before') })
  await show()
  await user.click(button('Send it all the same…', await row('a.odt')))
  await said(/in this folder now: backup-/)
  await lead(folder({ daily: folder({}) }))
  await said('There is nothing in this folder now.')
  expect(screen.queryByText(/backup-/)).toBeNull()
})

test('another place is chosen at the server to which the connection leads now', async () => {
  saved('daily/a.odt', { state: 'failed', reason: refused })
  await show()
  await user.click(button('Another place…', await row('a.odt')))
  await user.click(await screen.findByRole('button', { name: 'Go to the folder above' }))
  await screen.findByRole('button', { name: /^photos/ })
  await lead(folder({ other: folder({}) }))
  await screen.findByRole('button', { name: /^other/ })
  expect(screen.queryByRole('button', { name: /^photos/ })).toBeNull()
})

test('the way to the connection of a file shows that one, whatever was searched there before', async () => {
  saved('daily/a.odt', { state: 'queued', reason: payload('remote_auth_failed', 'the server refused the sign-in') })
  await show(true)
  act(() => navigate('connections'))
  await user.type(await screen.findByRole('searchbox'), 'print')
  await isGone('Backup server')
  act(() => navigate('unsent'))
  await user.click(await screen.findByRole('link', { name: 'Go to the connections' }))
  const line = await row('Backup server')
  await waitFor(() => expect(line.contains(document.activeElement)).toBe(true))
  expect(window.location.search).toBe('') // or the row would get the focus once more
  expect(screen.getByRole<HTMLInputElement>('searchbox').value).toBe('')
})
