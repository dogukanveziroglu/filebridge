import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { JobsScreen } from '.'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Job, NewJob } from '../../engine/types'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { type FakeFolder, type FakeNode, file, files, find, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'

const backup = 'c_k3v7m2q9ab4x'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('jobs', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

const show = () =>
  render(
    <EngineProvider store={store}>
      <JobsScreen />
      <Toasts />
    </EngineProvider>,
  )

const tree = (id: string) => fake.connections.find((each) => each.id === id)?.tree as FakeFolder

/** Two folders with these files. In `Documents` is the original. */
function sides(a: Record<string, FakeNode>, b: Record<string, FakeNode>): { a: FakeFolder; b: FakeFolder } {
  const both = { a: folder(a), b: folder(b) }
  tree('local').children.set('Documents', both.a)
  tree(backup).children.set('NAS', both.b)
  return both
}

const asked = (more: Partial<NewJob> = {}): NewJob => ({
  name: 'Papers',
  a: { connection: 'local', path: 'Documents' },
  b: { connection: backup, path: 'NAS' },
  mode: 'mirror',
  leave_out: [],
  with_system_files: false,
  keep_both: false,
  may_delete: null,
  schedule: null,
  keep: null,
  ...more,
})

const nas = 'NAS \\(Backup server\\)'
const named = (text: string) => new RegExp(`^${text.replaceAll('NAS', nas)}$`)
const button = (text: string) => screen.findByRole('button', { name: named(text) })
const line = (text: string) => screen.findByRole('button', { name: new RegExp(`^${text.replaceAll('NAS', nas)}`), expanded: false })
const row = (name: string) => screen.findByRole('row', { name: new RegExp(`^${name}`) })
const work = (seconds = 60) => act(async () => fake.jobs.step(seconds))

/** Makes a job, compares, and opens its page at the plan. */
async function plan(more: Partial<NewJob> = {}): Promise<Job> {
  const job = fake.jobs.add(asked(more))
  fake.jobs.finish(fake.jobs.compare(job.id).id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await screen.findByRole('region', { name: 'The two sides' })
  return job
}

/** Does everything that a plan says, so that the job has a memory. */
function runs(job: Job) {
  const run = fake.jobs.finish(fake.jobs.compare(job.id).id)
  if (run.state === 'ready') fake.jobs.startNow(run.id)
  fake.jobs.finish(run.id)
}

test('the empty page says how to begin', async () => {
  show()
  expect(await screen.findByText('To back up a folder, or to keep two folders the same, open both in Files and press “Compare…”. The comparison can then be saved as a job.')).toBeTruthy()
})

test('a plan says what will happen, and its button has the numbers of what is still ticked', async () => {
  const both = sides({ 'a.txt': file(10, 1), 'b.txt': file(20, 1), deep: folder({ 'c.txt': file(5, 1) }) }, { 'b.txt': file(21, 9), 'x.txt': file(1, 9), old: folder({ 'y.txt': file(2, 9), 'z.txt': file(3, 9) }) })
  await plan()
  expect(screen.getByText(/^2 files?, the newest from|^3 files, the newest from/)).toBeTruthy()
  const begin = await button('Copy 2 files to NAS, replace 1 there and delete 3 there')
  await user.click(await line('3 files are only in NAS: delete them there'))
  // The folder goes with all that is in it. If one file stays, the folder stays too, and the other one goes by itself.
  await user.click(within(await row('y.txt')).getByRole('checkbox'))
  await button('Copy 2 files to NAS, replace 1 there and delete 2 there')
  await waitFor(() => expect(screen.queryByRole('row', { name: /^old old, folder/ })).toBeNull())
  expect((await row('y.txt')).textContent).toContain('Left in NAS')
  await user.click(screen.getByRole('checkbox', { name: /^All: 2 new files/ }))
  await button('Replace 1 file in NAS and delete 2 there')
  await user.click(screen.getByRole('checkbox', { name: /^All: 2 new files/ }))
  expect(begin.isConnected).toBe(true)
  await user.click(await button('Copy 2 files to NAS, replace 1 there and delete 2 there'))
  for (let n = 0; n < 6; n++) await work()
  await screen.findByRole('heading', { name: 'Done' })
  expect([...both.b.children.keys()].filter((name) => !name.startsWith('.')).toSorted()).toEqual(['a.txt', 'b.txt', 'deep', 'old'])
  expect(find(both.b, 'old/y.txt')).toBeTruthy()
  expect(find(both.b, 'old/z.txt')).toBeNull()
})

test('what a bucket hides comes back although somebody has begun to delete it for good', async () => {
  const both = sides({ 'a.txt': file(10, 1) }, { 'x.txt': file(1, 9) })
  await plan()
  await user.click(await button('Copy 1 file to NAS and delete 1 there'))
  for (let n = 0; n < 5; n++) await work()
  fake.trash.edit(() => ({ incomplete: true, way: 'versions' }))
  await user.click(await screen.findByRole('button', { name: named('Put back the 1 deleted file in NAS') }))
  await screen.findByText('1 thing is on the way back.')
  await act(async () => {
    for (let n = 0; n < 20; n++) fake.transfers.step(1)
  })
  expect(find(both.b, 'x.txt')).toBeTruthy()
})

test('what a run has deleted comes back with one button', async () => {
  const both = sides({ 'a.txt': file(10, 1) }, { 'x.txt': file(1, 9), 'y.txt': file(1, 9) })
  await plan()
  await user.click(await button('Copy 1 file to NAS and delete 2 there'))
  for (let n = 0; n < 5; n++) await work()
  await user.click(await screen.findByRole('button', { name: named('Put back the 2 deleted files in NAS') }))
  await screen.findByText('2 things are on the way back.')
  await act(async () => {
    for (let n = 0; n < 20; n++) fake.transfers.step(1)
  })
  expect(find(both.b, 'x.txt')).toBeTruthy()
  await waitFor(() => expect(screen.queryByRole('button', { name: /^Put back/ })).toBeNull())
})

test('while the place of a file is free and its new version is not there, a paused run and one that has ended say so', async () => {
  sides({ 'a.txt': file(10, 1), 'b.txt': file(20, 1) }, { 'a.txt': file(11, 9) })
  await plan({ mode: 'copy' })
  await user.click(await button('Copy 1 file to NAS and replace 1 there'))
  const run = fake.jobs.runs.at(-1)
  const old = run?.rows.find(({ shown }) => shown.path === 'a.txt')
  if (!run || !old) throw new Error('no run')
  // So it is in an object store, where the old file has to go first.
  old.shown.trash = fake.trash.put(backup, 'NAS/a.txt', file(11, 9), new Date().toISOString(), false, run.shown.id)
  await act(() => store.controlRun(run.shown.id, 'pause'))
  await screen.findByText(named('a.txt is missing in NAS at the moment: the old one is in its trash, and the new one was not copied. It is copied when this goes on.'))
  await act(() => store.controlRun(run.shown.id, 'cancel'))
  await screen.findByText(named('a.txt is missing in NAS at the moment: the old one is in its trash, and the new one was not copied. The next run copies it.'))
  // One button for it is enough, and nobody has deleted it.
  await waitFor(() => expect(screen.getAllByRole('button', { name: /^Put back/ }).map(({ textContent }) => textContent)).toEqual(['Put back']))
})

test('nothing is deleted by a comparison that only copies, and the plan says so', async () => {
  sides({ 'a.txt': file(10, 9) }, { 'a.txt': file(11, 1), 'x.txt': file(1, 9) })
  await plan({ mode: 'copy' })
  await line('1 file is only in NAS: it stays')
  await line('1 file is newer in NAS: it stays')
  expect(screen.queryByRole('checkbox', { name: /only in/ })).toBeNull()
  expect(screen.getByText('Nothing would be changed with these choices.')).toBeTruthy()
  await user.click(screen.getByRole('checkbox', { name: /newer in/ }))
  await button('Replace 1 file in NAS')
  await line('1 file is newer in NAS: replace it with the older one')
  // Without the tick, nobody has decided yet: the next comparison asks again.
  await user.click(screen.getByRole('checkbox', { name: /newer in/ }))
  await line('1 file is newer in NAS: it stays')
  expect(fake.jobs.runs.at(-1)?.rows.find(({ shown }) => shown.group === 'older')?.shown.choice).toBe('nothing')
})

test('a folder that nobody has read is no file, and the page says that it has more', async () => {
  sides({ 'a.txt': file(10, 9) }, { 'x.txt': file(1, 9), old: folder(files(30, (n) => `f ${n}.txt`, 100)), older: folder(files(30, (n) => `f ${n}.txt`, 100)) })
  await plan({ mode: 'copy' })
  await line('1 file and 2 folders are only in NAS: they stay')
  expect(screen.getByText(/^1 file, the newest from .+, not counting what is in 2 folders that only it has$/)).toBeTruthy()
})

test('what cannot be compared by its content is not read, and nobody promises a number', async () => {
  sides({ 'a.txt': file(10, 1), 'b.txt': file(20, 1) }, { 'a.txt': file(11, 9), 'b.txt': file(21, 9) })
  await plan()
  await line('2 changed files: replace them in NAS')
  await user.click(screen.getByRole('button', { name: /^More about: 2 changed files/ }))
  await user.click(screen.getByRole('menuitem', { name: 'Compare the content of those with the same size' }))
  await screen.findByText('There is nothing to read: each of these files has another size at the two sides, or was read already.')
  expect(await button('Replace 2 files in NAS')).toBeTruthy()
})

test('a comparison that is paused while it reads does not speak of steps', async () => {
  sides({ 'a.txt': file(10, 9), deep: folder({ 'c.txt': file(5, 1) }) }, {})
  const job = fake.jobs.add(asked())
  const run = fake.jobs.compare(job.id)
  await store.controlRun(run.id, 'pause')
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await screen.findByText('Paused while the two folders were read. It goes on where it was.')
  expect(screen.queryByText(/steps? done/)).toBeNull()
  expect(screen.queryByRole('heading', { name: 'What is done so far' })).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Go on' }))
  for (let n = 0; n < 3; n++) await work()
  await button('Copy 2 files to NAS')
})

test('an empty original asks a second time, and nothing begins without an answer', async () => {
  const many = files(30, (n) => `f ${n}.txt`, 100)
  const both = sides({ ...many }, { ...many })
  const job = fake.jobs.add(asked())
  runs(job)
  both.a.children.clear()
  fake.jobs.finish(fake.jobs.compare(job.id).id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await screen.findByText('None of the 30 files of the last run is in Documents.')
  const begin = await button('Delete 30 files in NAS')
  expect(begin.getAttribute('aria-disabled')).toBe('true')
  expect(begin.getAttribute('data-tip')).toBe('Answer the question above first')
  expect(screen.getAllByRole('button', { name: 'Compare again' }).length).toBeGreaterThan(1)
  expect(screen.getByRole('link', { name: 'Look at the folder' }).getAttribute('href')).toContain('Documents')
  // It is about the whole run, so nobody can put it off. That these are very many files is no other question.
  const question = screen.getByRole('group', { name: 'What shall happen?' })
  expect(within(question).queryByRole('radio', { name: 'Keep them for now' })).toBeNull()
  await user.click(within(question).getByRole('radio', { name: named('Delete these 30 files in NAS') }))
  await waitFor(async () => expect((await button('Delete 30 files in NAS')).getAttribute('aria-disabled')).toBeNull())
  await user.click(await button('Delete 30 files in NAS'))
  for (let n = 0; n < 5; n++) await work()
  await screen.findByRole('heading', { name: 'Done' })
  expect(both.b.children.size).toBe(1) // the trash
})

test('a comparison that only copies says that the original is empty, on its page and in the list', async () => {
  const both = sides({ 'a.txt': file(10, 1) }, { 'a.txt': file(10, 1) })
  const job = fake.jobs.add(asked({ mode: 'copy' }))
  runs(job)
  both.a.children.clear()
  fake.jobs.finish(fake.jobs.compare(job.id).id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await screen.findByRole('heading', { name: 'Nothing was copied: the original is empty' })
  expect(screen.getByText(named('There is no file in Documents, so NAS got nothing. If there should be some, look whether the disk of Documents is there.'))).toBeTruthy()
  expect(screen.queryByText(/shows once more what needs you/)).toBeNull()
  act(() => navigate('jobs', {}))
  expect(await screen.findByText('The original is empty, so nothing was copied')).toBeTruthy()
})

test('what looks like too much can wait, and then only the rest is done', async () => {
  const many = files(30, (n) => `f ${n}.txt`, 100)
  const both = sides({ 'new.txt': file(1, 1) }, { ...many })
  const job = await plan()
  await screen.findByText('30 of 30 files in NAS (Backup server) would go to its trash.')
  await screen.findByText('The first ones: f 1.txt, f 10.txt, f 11.txt, …')
  await user.click(await screen.findByRole('radio', { name: 'Keep them for now' }))
  await user.click(await button('Copy 1 file to NAS'))
  for (let n = 0; n < 5; n++) await work()
  await screen.findByRole('heading', { name: '30 files or folders need you' })
  expect(both.b.children.size).toBe(31)
  // The next one still asks, although new files alone would make the share smaller.
  await user.click(screen.getByRole('button', { name: 'Compare again' }))
  for (let n = 0; n < 3; n++) await work()
  await screen.findByText('30 of 31 files in NAS (Backup server) would go to its trash.')
  // The third answer is for these files, and it does not come up again.
  expect(screen.getAllByRole('radio').map((each) => each.closest('label')?.textContent)).not.toContain('Leave them in NAS (Backup server)')
  await user.click(await button('Leave them in NAS'))
  await waitFor(() => expect(screen.queryByText(/would go to its trash/)).toBeNull())
  await screen.findByText('Nothing would be changed with these choices.')
  expect(job.name).toBe('Papers')
  // It is only written down at the end, so there is a way to it, although nothing is left to do.
  await user.click(await button('End without changes'))
  for (let n = 0; n < 3; n++) await work()
  await screen.findByRole('heading', { name: 'Done: nothing had to be changed' })
  await user.click(screen.getByRole('button', { name: 'Compare again' }))
  for (let n = 0; n < 3; n++) await work()
  await screen.findByRole('heading', { name: 'Done: nothing had to be changed' })
  // And no run without a person takes away what somebody has left.
  fake.jobs.finish(fake.jobs.compare(job.id, true).id)
  expect(both.b.children.size).toBe(31)
})

test('what somebody calls the same is not asked about again, although there is nothing to do', async () => {
  const twins = () => ({ ...file(5_000, 1), mtime: null })
  sides({ 'a.txt': twins(), 'b.txt': twins() }, { 'a.txt': file(5_000, 3), 'b.txt': file(5_000, 3) })
  await plan({ mode: 'mirror' })
  await line('2 files have the same size, and nobody can tell whether they are the same')
  await user.click(screen.getByRole('button', { name: /^More about: 2 files have/ }))
  await user.click(screen.getByRole('menuitem', { name: 'They are all the same' }))
  await user.click(await button('End without changes'))
  for (let n = 0; n < 3; n++) await work()
  await user.click(screen.getByRole('button', { name: 'Compare again' }))
  for (let n = 0; n < 3; n++) await work()
  expect(await screen.findByRole('heading', { name: 'Done: nothing had to be changed' })).toBeTruthy()
})

test('a plan that only makes or deletes folders is begun with a button that says so, also before anybody has counted them', async () => {
  const both = sides({ 'a.txt': file(10, 1), new: folder({}) }, { 'a.txt': file(10, 1), old: folder({}) })
  const read = vi.spyOn(store.client, 'runEntries').mockRejectedValue(new EngineError({ ...payload('remote_unreachable', 'no answer') }))
  await plan()
  const begin = await button('Make or delete 2 folders in NAS')
  read.mockRestore()
  await user.click(begin)
  for (let n = 0; n < 4; n++) await work()
  await screen.findByRole('heading', { name: 'Done' })
  expect([...both.b.children.keys()].filter((name) => !name.startsWith('.')).toSorted()).toEqual(['a.txt', 'new'])
})

test('a file whose new version has failed after its place was made free is missing, and the report says so', async () => {
  sides({ 'a.txt': file(10, 1), 'b.txt': file(20, 1) }, { 'a.txt': file(11, 9), 'b.txt': file(21, 9) })
  await plan({ mode: 'copy' })
  await user.click(await button('Replace 2 files in NAS'))
  const run = fake.jobs.runs.at(-1)
  if (!run) throw new Error('no run')
  for (const { shown } of run.rows) {
    // Somebody has made the second one again, so nothing is missing there.
    const code = shown.path === 'a.txt' ? 'remote_error' : 'changed'
    const trash = fake.trash.put(backup, `NAS/${shown.path}`, file(11, 9), new Date().toISOString(), false, run.shown.id)
    Object.assign(shown, { state: 'failed', error: payload(code, 'the server said no'), trash })
  }
  run.shown.steps.failed = 2
  for (let n = 0; n < 2; n++) await work()
  await screen.findByRole('heading', { name: '2 files or folders need you' })
  expect(await screen.findByText(named('a.txt is missing in NAS at the moment: the old one is in its trash, and the new one was not copied. The next run copies it.'))).toBeTruthy()
})

test('a folder that nobody could read to its end is named, although nothing is different', async () => {
  const both = sides({ 'a.txt': file(10, 1) }, { 'a.txt': file(10, 1) })
  both.a.trouble = { warnings: ['some names cannot be shown'] }
  const job = fake.jobs.add(asked())
  fake.jobs.finish(fake.jobs.compare(job.id).id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await screen.findByRole('heading', { name: '1 file or folder needs you' })
  await screen.findByText(/^“\/”: its list in Documents is not complete/)
  act(() => navigate('jobs', {}))
  expect(await screen.findByText(/^Nothing was changed on /)).toBeTruthy()
})

test('what waits for a brake can keep others waiting, so the button promises no more than that', async () => {
  sides({ fold: folder(files(4, (n) => `x ${n}`, 100)), new: file(1, 1) }, { ...files(30, (n) => `f ${n}.txt`, 100), fold: file(3, 9) })
  await plan()
  await user.click(await screen.findByRole('radio', { name: 'Keep them for now' }))
  expect(await button('Copy up to 5 files to NAS')).toBeTruthy()
})

test('an emptied folder has a number that somebody has counted, and one answer for all such folders', async () => {
  const [one, other] = [files(12, (n) => `a ${n}.jpg`, 100), files(11, (n) => `b ${n}.jpg`, 100)]
  const rest = files(200, (n) => `r ${n}.jpg`, 100)
  const both = sides({ ...rest, one: folder({ ...one }), other: folder({ ...other }) }, { ...rest, one: folder({ ...one }), other: folder({ ...other }) })
  const job = fake.jobs.add(asked())
  runs(job)
  for (const name of ['one', 'other']) (both.a.children.get(name) as FakeFolder).children.clear()
  both.a.children.delete('r 1.jpg')
  fake.jobs.finish(fake.jobs.compare(job.id).id)
  const read = store.client.runEntries.bind(store.client)
  let lost = 0
  vi.spyOn(store.client, 'runEntries').mockImplementation((id, query, signal) =>
    query?.folder === 'one' && lost++ === 0 ? Promise.reject(new EngineError({ code: 'engine_unreachable', message: 'no answer', retryable: true })) : read(id, query, signal),
  )
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await screen.findByText('“one” in Documents had 12 files at the last run, and none of them is there now. Is a disk missing?')
  await screen.findByText('“other” in Documents had 11 files at the last run, and none of them is there now. Is a disk missing?')
  await screen.findByRole('radio', { name: named('Delete these 23 files in NAS') }, { timeout: 5000 }) // the first answer was lost
  await user.click(screen.getByRole('radio', { name: 'Keep them for now' }))
  expect((await button('Delete 1 file in NAS')).getAttribute('aria-disabled')).toBeNull()
})

test('files that nobody can tell apart can be read, and the plan waits for that', async () => {
  const twins = () => ({ ...file(5_000, 1), mtime: null })
  sides({ 'a.txt': twins(), 'b.txt': twins() }, { 'a.txt': file(5_000, 3), 'b.txt': file(5_000, 3) })
  fake.jobs.isSameContent = (path) => path === 'a.txt'
  await plan({ mode: 'mirror' })
  await line('2 files have the same size, and nobody can tell whether they are the same')
  await user.click(screen.getByRole('button', { name: /^More about: 2 files have/ }))
  await user.click(screen.getByRole('menuitem', { name: 'Compare the content (20.0 kB)' }))
  expect(await screen.findByText('Nothing would be changed with these choices.')).toBeTruthy()
  for (let n = 0; n < 3; n++) await work()
  await screen.findByText('1 file is the same.')
  await button('Replace 1 file in NAS')
})

test('a run that waits for a password says so, on its page, in the list and in the navigation', async () => {
  sides({ 'a.txt': file(10, 1) }, {})
  const job = fake.jobs.add(asked())
  const server = fake.connections.find(({ id }) => id === backup)
  if (!server) throw new Error('no server')
  server.fails = ['remote_auth_failed', 'the server refused the password']
  fake.jobs.compare(job.id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await work(1)
  await screen.findByRole('heading', { name: 'The server refused the sign-in' })
  expect(screen.getByText('The server refused the password.')).toBeTruthy()
  expect(screen.getByRole('link', { name: 'Change the sign-in of “Backup server”' })).toBeTruthy()
  await screen.findByRole('link', { name: 'Jobs (1)' })
  await user.click(screen.getByRole('link', { name: 'All jobs' }))
  expect(await screen.findByText(/^Waits for the password of Backup server since /)).toBeTruthy()
  delete server.fails
  await work()
  await work()
  await screen.findByRole('link', { name: 'Jobs' })
  expect(await screen.findByText(/^The plan is ready and waits for you/)).toBeTruthy()
})

test('a run at a server that wants a code waits until somebody has signed in, and its page has the button for that', async () => {
  sides({ 'a.txt': file(10, 1) }, {})
  const job = fake.jobs.add(asked())
  const server = fake.connections.find(({ id }) => id === backup)
  if (!server) throw new Error('no server')
  server.asks = { text: 'Verification code:', echo: false, takes: ['123456'] }
  fake.jobs.compare(job.id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await work(1)
  await screen.findByRole('heading', { name: 'The server wants an answer from you' })
  expect(screen.getByText(/^“Backup server” wants something at the sign-in/)).toBeTruthy()
  await screen.findByRole('link', { name: 'Jobs (1)' })
  await user.click(screen.getByRole('link', { name: 'All jobs' }))
  expect(await screen.findByText(/^Waits until you have signed in to Backup server since /)).toBeTruthy()
  act(() => navigate('jobs', { id: job.id }))
  await user.click(await screen.findByRole('button', { name: 'Sign in' }))
  await user.type(await screen.findByLabelText('Verification code:'), '123456{Enter}')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await work()
  await work()
  await screen.findByRole('link', { name: 'Jobs' })
  await button('Copy 1 file to NAS')
})

test('a run pauses and goes on, and a question comes before it ends in the middle', async () => {
  sides(files(20, (n) => `f ${n}.txt`, 100), {})
  fake.jobs.pace = { folders: 40, things: 3, bytes: 1_000_000 }
  await plan()
  await user.click(await button('Copy 20 files to NAS'))
  await work()
  await screen.findByText(/^3 of 20 steps done/)
  await user.click(screen.getByRole('button', { name: 'Pause' }))
  await user.click(await screen.findByRole('button', { name: 'Go on' }))
  await work()
  await screen.findByText(/^6 of 20 steps done/)
  await user.click(screen.getByRole('button', { name: 'End it' }))
  const dialog = screen.getByRole('dialog', { name: 'End it in the middle?' })
  expect(dialog.textContent).toContain('6 of 20 steps done, and they stay done.')
  await user.click(within(dialog).getByRole('button', { name: 'End it now' }))
  await screen.findByRole('heading', { name: 'Cancelled in the middle' })
  expect(screen.getByText('The plan was: 20 files copied to NAS (Backup server). 6 steps were done.')).toBeTruthy()
  await user.click(screen.getByRole('tab', { name: 'Not changed' }))
  expect((await row('f 9.txt')).textContent).toContain('Not done')
})

test('a file that has changed since the plan stays, and the report says why', async () => {
  const both = sides({ 'a.txt': file(10, 1) }, { 'a.txt': file(11, 9) })
  await plan()
  const begin = await button('Replace 1 file in NAS')
  both.b.children.set('a.txt', file(999, 0))
  await user.click(begin)
  for (let n = 0; n < 4; n++) await work()
  await screen.findByRole('heading', { name: '1 file or folder needs you' })
  expect((await row('a.txt')).textContent).toContain('“a.txt” was changed in NAS (Backup server) after the comparison, so it was not replaced')
  expect(both.b.children.get('a.txt')).toMatchObject({ size: 999 })
})

test('a comparison becomes a job with a name, and keeps what it knows', async () => {
  sides({ 'a.txt': file(10, 1), 'b.tmp': file(1, 1) }, { 'a.txt': file(10, 1) })
  await plan({ name: '', leave_out: ['*.tmp'], mode: 'copy' })
  await user.click(screen.getByRole('button', { name: 'Save as a job…' }))
  const dialog = screen.getByRole('dialog', { name: 'Save as a job' })
  expect(within(dialog).getByText('has left out 1')).toBeTruthy()
  await within(dialog).findByText('Rights, owners and links are not copied.')
  await user.click(within(dialog).getByRole('button', { name: 'Save' }))
  expect(within(dialog).getByText('A job needs a name.')).toBeTruthy()
  await user.type(within(dialog).getByRole('textbox', { name: /^Name/ }), 'Papers')
  await user.click(within(dialog).getByRole('button', { name: 'Save' }))
  await screen.findByRole('heading', { name: 'Papers' })
  expect(fake.jobs.jobs).toHaveLength(1)
  expect(screen.queryByRole('button', { name: 'Swap the two' })).toBeNull()
})

test('new rules for a job make a new plan, because the old one would not be true any more', async () => {
  sides({ 'a.txt': file(10, 1) }, { 'x.txt': file(1, 1) })
  const job = await plan({ mode: 'copy' })
  await user.click(screen.getByRole('button', { name: 'Change…' }))
  const dialog = screen.getByRole('dialog', { name: 'Change “Papers”' })
  await user.click(within(dialog).getByRole('radio', { name: /becomes like/ }))
  await user.type(within(dialog).getByRole('textbox', { name: /^What is left out/ }), 'a//b')
  await user.click(within(dialog).getByRole('button', { name: 'Save and compare again' }))
  expect(await within(dialog).findByText(/there is no name between two slashes/)).toBeTruthy()
  await user.clear(within(dialog).getByRole('textbox', { name: /^What is left out/ }))
  await user.type(within(dialog).getByRole('textbox', { name: /^What is left out/ }), 'x.*')
  await user.click(within(dialog).getByRole('button', { name: 'Save and compare again' }))
  await work()
  await work()
  await button('Copy 1 file to NAS')
  expect(fake.jobs.list().find(({ id }) => id === job.id)).toMatchObject({ mode: 'mirror', leave_out: ['x.*'] })
  expect(screen.queryByText(/files? (is|are) only in/)).toBeNull()
})

test('a plan says what it does itself, also if another program has given the job another mode since', async () => {
  sides({ 'a.txt': file(10, 1) }, { 'x.txt': file(1, 1) })
  const job = await plan({ mode: 'mirror' })
  await act(async () => {
    await store.client.changeJob(job.id, { mode: 'copy' })
    store.refresh()
  })
  await waitFor(() => expect(fake.jobs.list()[0]?.mode).toBe('copy'))
  await button('Copy 1 file to NAS and delete 1 there')
  expect(screen.getByText(/becomes like/)).toBeTruthy()
  expect(screen.queryByText(/Nothing is deleted there/)).toBeNull()
})

test('rules that were saved are not called unsaved if the comparison after that does not begin', async () => {
  sides({ 'a.txt': file(10, 1) }, {})
  await plan({ mode: 'copy' })
  await user.click(screen.getByRole('button', { name: 'Change…' }))
  const dialog = screen.getByRole('dialog', { name: 'Change “Papers”' })
  await user.click(within(dialog).getByRole('radio', { name: /becomes like/ }))
  fake.connections.find(({ id }) => id === backup)?.tree.children.delete('NAS')
  vi.spyOn(store.client, 'compare').mockRejectedValueOnce(new EngineError({ ...payload('remote_unreachable', 'the server is away') }))
  await user.click(within(dialog).getByRole('button', { name: 'Save and compare again' }))
  await screen.findByText('The server cannot be reached. The server is away.')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(fake.jobs.jobs[0]?.mode).toBe('mirror')
})

test('a limit is a number from 1 on', async () => {
  sides({ 'a.txt': file(10, 1) }, {})
  await plan()
  await user.click(screen.getByRole('button', { name: 'Change…' }))
  const dialog = screen.getByRole('dialog')
  const limit = within(dialog).getByRole('textbox', { name: /^Stop if more than/, hidden: true })
  await user.type(limit, '0')
  expect(within(dialog).getByText('Type a number of files, from 1 on, or leave it empty.')).toBeTruthy()
  await user.clear(limit)
  await user.type(limit, '50')
  await user.click(within(dialog).getByRole('button', { name: 'Save and compare again' }))
  await waitFor(() => expect(fake.jobs.jobs[0]?.may_delete).toBe(50))
  // Where nothing is deleted, nobody sees the field, so it cannot be in the way.
  for (let n = 0; n < 3; n++) await work()
  await user.click(await screen.findByRole('button', { name: 'Change…' }))
  const again = screen.getByRole('dialog')
  await user.type(within(again).getByRole('textbox', { name: /^Stop if more than/, hidden: true }), 'x')
  await user.click(within(again).getByRole('radio', { name: /gets what is new/ }))
  await user.click(within(again).getByRole('button', { name: /^Save/ }))
  await waitFor(() => expect(fake.jobs.jobs[0]).toMatchObject({ mode: 'copy', may_delete: null }))
})

test('the two sides can be swapped, and files come back from the target without deleting anything', async () => {
  sides({ 'a.txt': file(10, 1) }, { 'x.txt': file(1, 1) })
  await plan({ name: '', may_delete: 5000 })
  await user.click(screen.getByRole('button', { name: 'Swap the two' }))
  await work()
  await work()
  await screen.findByRole('button', { name: 'Copy 1 file to Documents and delete 1 there' })
  expect(fake.jobs.jobs.map(({ b, may_delete: limit }) => [b.connection, limit])).toContainEqual(['local', null]) // it was said about NAS
  await user.click(screen.getByRole('button', { name: 'More' }))
  await user.click(screen.getByRole('menuitem', { name: 'Get files back from Documents…' }))
  await work()
  await work()
  await button('Copy 1 file to NAS')
  expect(fake.jobs.jobs.at(0)).toMatchObject({ mode: 'copy', a: { connection: 'local' } })
})

test('a job is removed only after a question that says what stays', async () => {
  sides({}, {})
  fake.jobs.add(asked())
  store.refresh()
  show()
  await user.click(await screen.findByRole('button', { name: 'More about Papers' }))
  await user.click(screen.getByRole('menuitem', { name: 'Remove this job…' }))
  const dialog = screen.getByRole('dialog', { name: 'Remove “Papers”?' })
  expect(dialog.textContent).toContain('No file is deleted or changed.')
  await user.click(within(dialog).getByRole('button', { name: 'Remove the job' }))
  await screen.findByText('No jobs')
  expect(fake.jobs.jobs).toEqual([])
})

test('of a plan with a million rows only the pages in sight are read', async () => {
  const run = fake.jobs.addMany(1_000_000, asked({ mode: 'copy' }))
  const entries = vi.spyOn(store.client, 'runEntries')
  act(() => navigate('jobs', { id: run.shown.job }))
  show()
  await button('Copy 1,000,000 files to NAS')
  expect(entries).not.toHaveBeenCalled()
  await user.click(await line('1,000,000 new files: copy them to NAS'))
  await row('file 000.raw')
  const list = screen.getByRole('grid')
  expect(within(list).getAllByRole('row').length).toBeLessThan(60)
  const before = entries.mock.calls.length
  expect(before).toBeLessThan(4)
  list.focus()
  await user.keyboard('{End}')
  await waitFor(() => expect(entries.mock.calls.length).toBeGreaterThan(before))
  expect(entries.mock.calls.length).toBeLessThan(8)
  await user.keyboard('{Home}')
  await user.click(within(await row('file 000.raw')).getByRole('checkbox'))
  await button('Copy 999,999 files to NAS')
  expect(screen.getByRole('button', { name: named('1,000,000 new files: copy 999,999 of them to NAS 240 GB') })).toBeTruthy()
})

test('the keys alone choose rows: the space bar takes the ticks of all that are selected', async () => {
  sides({ 'a.txt': file(10, 1), 'b.txt': file(10, 1), 'c.txt': file(10, 1) }, {})
  await plan()
  ;(await line('3 new files: copy them to NAS')).focus()
  await user.keyboard('{Enter}')
  await row('a.txt')
  screen.getByRole('grid').focus()
  await user.keyboard('{Home}{Shift>}{ArrowDown}{/Shift} ')
  await button('Copy 1 file to NAS')
  await waitFor(() => expect(within(screen.getByRole('grid')).getAllByRole<HTMLInputElement>('checkbox').map(({ checked }) => checked)).toEqual([false, false, true]))
  await user.keyboard(' ')
  await button('Copy 3 files to NAS')
  await user.keyboard('{Enter}')
  expect(screen.getByRole('dialog', { name: 'b.txt' }).textContent).toContain('Not there')
})

test('a name is left out for good, and can be taken in again', async () => {
  sides({ 'a.txt': file(10, 1), 'b[1]*.txt': file(10, 1) }, {})
  await plan()
  await user.click(await line('2 new files: copy them to NAS'))
  await user.click(within(await row('b')).getByRole('button', { name: /^More about b/ }))
  await user.click(screen.getByRole('menuitem', { name: 'Never copy this' }))
  await button('Copy 1 file to NAS')
  expect(fake.jobs.jobs[0]?.leave_out).toEqual([String.raw`/b[1]\*.txt`])
  await waitFor(async () => expect((await row('b')).textContent).toContain('Left out from now on'))
  await user.click(within(await row('b')).getByRole('button', { name: /^More about b/ }))
  await user.click(screen.getByRole('menuitem', { name: 'Take it in again' }))
  await button('Copy 2 files to NAS')
  expect(fake.jobs.jobs[0]?.leave_out).toEqual([])
})

test('a plan that somebody else has changed is not begun, and the new one is shown', async () => {
  sides({ 'a.txt': file(10, 1), 'b.txt': file(10, 1) }, {})
  await plan()
  const begin = await button('Copy 2 files to NAS')
  vi.spyOn(store.client, 'startRun').mockImplementationOnce(async (id, answer) => {
    const run = fake.jobs.runs.at(-1)
    if (run) run.choices++
    return store.client.startRun(id, answer)
  })
  await user.click(begin)
  await screen.findByRole('heading', { name: 'The work has not begun' })
  expect(fake.jobs.runs.at(-1)?.stage).toBe('ready')
})

test('when there is not enough room, the way out names the side', async () => {
  sides({ 'a.txt': file(40_000_000_000, 1) }, {})
  fake.jobs.room.set(backup, 12_000_000_000)
  await plan()
  await screen.findByText('40.0 GB are to be copied, and NAS (Backup server) has 12.0 GB left.')
  expect(screen.queryByRole('radio', { name: 'Keep them for now' })).toBeNull()
  await user.click(await screen.findByRole('radio', { name: named('Copy to NAS until it is full') }))
  await waitFor(async () => expect((await button('Copy 1 file to NAS')).getAttribute('aria-disabled')).toBeNull())
})

test('another disk at the place of the original has to be the right one first', async () => {
  sides({ 'a.txt': file(10, 1) }, {})
  const job = fake.jobs.add(asked())
  fake.jobs.elsewhere.set(job.id, [{ side: 'a', folder: '' }])
  fake.jobs.finish(fake.jobs.compare(job.id).id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await screen.findByText(/^Documents is on another disk than at the last run\. If that disk/)
  await user.click(screen.getByRole('radio', { name: 'This is the right disk' }))
  await user.click(await button('Copy 1 file to NAS'))
  await waitFor(() => expect(fake.jobs.runs.at(-1)?.stage).toBe('working'))
})

test('a server that says no more than its error ends the run, and the page says why', async () => {
  sides({ 'a.txt': file(10, 1) }, {})
  const job = fake.jobs.add(asked())
  tree('local').children.delete('Documents')
  fake.jobs.finish(fake.jobs.compare(job.id).id)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await screen.findByRole('heading', { name: 'Stopped' })
  // Nobody has counted anything, and that is not the same as no files.
  expect(screen.queryByText(/0 files/)).toBeNull()
  expect(screen.getAllByText('Not all of it was read')).toHaveLength(2)
  expect(screen.queryByRole('tab')).toBeNull()
  expect(screen.getByText('There is no "Documents".')).toBeTruthy()
  act(() => navigate('jobs', {}))
  expect(await screen.findByText('Stopped: There is no "Documents".')).toBeTruthy()
  expect(payload('path_not_found', '').code).toBe('path_not_found')
})

test('older runs are there with what they have done, and nobody can begin anything in them', async () => {
  const both = sides({ 'a.txt': file(10, 1) }, { 'x.txt': file(1, 9) })
  const job = fake.jobs.add(asked())
  runs(job)
  both.a.children.set('b.txt', file(3, 1))
  runs(job)
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await user.click(await screen.findByRole('button', { name: 'More' }))
  await user.click(screen.getByRole('menuitem', { name: 'All runs…' }))
  const list = await within(screen.getByRole('dialog', { name: 'Runs of Papers' })).findAllByRole('listitem')
  expect(list.map((each) => each.querySelector('span')?.textContent.replace(/ on .*/, ''))).toEqual(['1 file copied to NAS (Backup server)', '1 file copied to NAS (Backup server) and 1 deleted there'])
  expect(screen.queryByText(/are not kept/)).toBeNull()
  await user.click(within(list[1] as HTMLElement).getByRole('link'))
  await screen.findByText(/^This is an older run/)
  await screen.findByText('1 file copied to NAS (Backup server) and 1 deleted there.')
  expect(screen.queryByRole('button', { name: 'Pause' })).toBeNull()
  await user.click(screen.getByRole('link', { name: 'Show the newest one' }))
  await screen.findByText('1 file copied to NAS (Backup server).')
})

test('the list of runs says that older ones are not kept, if that is so', async () => {
  sides({ 'a.txt': file(10, 1) }, {})
  const job = fake.jobs.add(asked())
  runs(job)
  fake.jobs.olderGone = true
  store.refresh()
  act(() => navigate('jobs', { id: job.id }))
  show()
  await user.click(await screen.findByRole('button', { name: 'More' }))
  await user.click(screen.getByRole('menuitem', { name: 'All runs…' }))
  expect(await screen.findByText('Older runs are not kept, but for those with something in the trash.')).toBeTruthy()
})

test('in a comparison that only copies, somebody can let a folder make room, and the plan does not say any more that nothing is deleted', async () => {
  sides({ notes: file(10, 1) }, { notes: folder({ 'old.txt': file(1, 9) }) })
  await plan({ mode: 'copy' })
  expect(screen.getByText('NAS (Backup server) gets what is new and changed. Nothing is deleted there.')).toBeTruthy()
  await user.click(await screen.findByRole('checkbox', { name: /^All: 1 name is a file at one side/ }))
  await line('“notes” is a file in Documents and a folder in NAS: the folder goes to the trash of NAS')
  expect(screen.queryByText(/Nothing is deleted there/)).toBeNull()
  expect((await screen.findByRole('button', { name: /^Replace 1 thing in NAS/ })).textContent).toContain('by a file or folder of the same name')
})

/** All screens with the connections in front. */
async function connections() {
  act(() => navigate('connections', {}))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await screen.findByRole('listitem', { name: 'Backup server' })
}
const askToDelete = async () => {
  await user.click(await screen.findByRole('button', { name: 'More for Backup server' }))
  await user.click(screen.getByRole('menuitem', { name: 'Delete…' }))
}

test('a connection with a saved job is still needed, and the way leads to the job', async () => {
  sides({}, {})
  const job = fake.jobs.add(asked())
  store.refresh()
  await connections()
  await askToDelete()
  const dialog = await screen.findByRole('dialog', { name: '“Backup server” is still needed' })
  expect(dialog.textContent).toContain('The job Papers compares a folder of it. Remove it first.')
  await user.click(within(dialog).getByRole('link', { name: 'Remove it' }))
  await screen.findByRole('heading', { name: 'Papers' })
  expect(window.location.search).toBe(`?id=${job.id}`)
})

test('a comparison that nobody has saved is only in the way while its run is open', async () => {
  sides({ 'a.txt': file(1, 1) }, {})
  const job = fake.jobs.add(asked({ name: '' }))
  const run = fake.jobs.finish(fake.jobs.compare(job.id).id)
  store.refresh()
  await connections()
  await askToDelete()
  const dialog = await screen.findByRole('dialog', { name: '“Backup server” is still needed' })
  expect(dialog.textContent).toContain('A comparison with a folder of it has not ended yet.')
  await user.keyboard('{Escape}')
  await act(async () => {
    await store.controlRun(run.id, 'cancel')
  })
  await askToDelete()
  expect(await screen.findByRole('dialog', { name: 'Delete “Backup server”?' })).toBeTruthy()
})

test('a connection that leads elsewhere names the comparisons that would be wrong then', async () => {
  sides({}, {})
  fake.jobs.add(asked())
  fake.jobs.add(asked({ name: '', b: { connection: backup, path: 'photos' } }))
  const { client } = store
  const answer = await client.changeConnection(backup, { root: '/elsewhere' }).catch((err: unknown) => err)
  expect(answer).toMatchObject({ code: 'in_use', details: { uses: { jobs: 2 }, jobs: fake.jobs.jobs.map(({ id }) => id) } })
})

test('the trash is read again when a run has put something there, because no transfer tells of it', async () => {
  sides({}, { 'x.txt': file(1, 9), 'y.txt': file(1, 9) })
  const job = fake.jobs.add(asked())
  const { id } = fake.jobs.finish(fake.jobs.compare(job.id).id)
  store.refresh()
  act(() => navigate('trash', { connection: backup }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await screen.findByRole('grid', { name: 'Trash' })
  await waitFor(() => expect(store.getState().jobs.data?.[0]?.last_run?.id).toBe(id))
  act(() => void fake.jobs.startNow(id))
  for (let n = 0; n < 4; n++) await work()
  expect(await row('x\\.txt')).toBeTruthy()
})

test('only a person can say that a server never comes back, and then nobody knows what has become of the last things', async () => {
  const both = sides(files(4, (n) => `f ${n}.txt`, 100), files(3, (n) => `x ${n}.txt`, 100))
  fake.jobs.pace = { folders: 40, things: 3, bytes: 1_000_000 }
  await plan()
  await user.click(await button('Copy 4 files to NAS and delete 3 there'))
  await work()
  await work()
  await screen.findByText(/^4 of 7 steps done/)
  const server = fake.connections.find(({ id }) => id === backup)
  if (!server) throw new Error('no server')
  fake.jobs.pace = { ...fake.jobs.pace, things: 0 }
  await work() // the deletions are on their way
  server.fails = ['remote_unreachable', 'no route to host']
  await work()
  await user.click(screen.getByRole('button', { name: 'End it' }))
  await user.click(within(screen.getByRole('dialog', { name: 'End it in the middle?' })).getByRole('button', { name: 'End it now' }))
  await screen.findByRole('heading', { name: 'It waits for the last answer of a server' })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByRole('button', { name: /^(Pause|End it)$/ })).toBeNull()
  await work(100 * 24 * 60 * 60)
  await user.click(screen.getByRole('button', { name: 'End it without waiting' })) // it still waits
  const dialog = screen.getByRole('dialog', { name: 'End it without waiting?' })
  expect(dialog.textContent).toMatch(/“Backup server” has not answered since .+ It may still delete 3 files or folders\. filebridge will not notice\./)
  await user.click(within(dialog).getByRole('button', { name: 'Go on waiting' }))
  await user.click(screen.getByRole('button', { name: 'End it without waiting' }))
  await user.click(within(screen.getByRole('dialog', { name: 'End it without waiting?' })).getByRole('button', { name: 'End it without waiting' }))
  await screen.findByRole('heading', { name: 'Cancelled in the middle' })
  expect((await row('x 1.txt')).textContent).toContain('Failed: Nobody knows whether this has happened; look for “x 1.txt”')
  expect(find(both.b, 'x 1.txt')).toBeTruthy()
})

test('a run that has ended is over as soon as its server has answered', async () => {
  sides({}, { 'x.txt': file(1, 9) })
  fake.jobs.pace = { folders: 40, things: 0, bytes: 1_000_000 }
  const job = fake.jobs.add(asked())
  const run = fake.jobs.finish(fake.jobs.compare(job.id).id)
  fake.jobs.startNow(run.id)
  fake.jobs.step(60)
  const server = fake.connections.find(({ id }) => id === backup)
  if (!server) throw new Error('no server')
  const { fails } = server
  server.fails = ['remote_unreachable', 'no route to host']
  fake.jobs.step(60)
  expect(await store.controlRun(run.id, 'cancel')).toMatchObject({ state: 'working', result: '', unanswered: { servers: ['Backup server'], deletions: 1 } })
  await expect(store.removeJob(job.id)).rejects.toThrow(/end it without waiting/)
  if (fails) server.fails = fails
  else delete server.fails
  fake.jobs.step(60)
  expect(await store.giveUpRun(run.id)).toMatchObject({ state: 'ended', result: 'cancelled', unanswered: null, steps: { failed: 0 } })
  await store.removeJob(job.id)
  expect(fake.jobs.jobs).toEqual([])
})
