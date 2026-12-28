import { act, createEvent, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Activity } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { Toasts } from '../../components/Toast'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { file, find, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'
import { TransfersScreen } from '../transfers'
import { HiddenHandOvers } from './useUploads'

// Files from other programs: dropped, pasted, and chosen with "Upload…". How they get to the engine is in engine/handover.test.ts.

const backup = 'c_k3v7m2q9ab4x'
const media = 'c_w5t2hn6p3rzd' // an object store
const documents = 'local:home/user/Documents'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(async () => {
  for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
  store.stop()
})

const shown = (mode: 'visible' | 'hidden') => (
  <EngineProvider store={store}>
    <Activity mode={mode}>
      <FilesScreen />
    </Activity>
    <Activity mode={mode === 'visible' ? 'hidden' : 'visible'}>
      <TransfersScreen />
    </Activity>
    <HiddenHandOvers isHidden={mode === 'hidden'} />
    <Toasts />
  </EngineProvider>
)
function show(left: string, right: string) {
  act(() => navigate('files', { left, right }, { replace: true }))
  return render(shown('visible'))
}

type PaneName = 'Left' | 'Right'
const pane = (side: PaneName) => within(screen.getByRole('region', { name: `${side} pane` }))
const row = (side: PaneName, name: string) => pane(side).findByRole('row', { name: new RegExp(`^${name}(?! \\()`) })
const list = () => fake.transfers.list()
const goals = () => list().map(({ on_conflict: rule, target, sources, origin }) => [rule, `${target?.connection}:${target?.path}`, sources.map(({ path }) => path.replace(/^.*\/d_[^/]+\//, '')).join(), origin.slice(0, 5)])
const address = () => Object.fromEntries(new URLSearchParams(window.location.search))
const work = () => act(async () => [1, 2, 3, 4].forEach(() => fake.transfers.step(1)))

const aFile = (name: string, content = 'new') => new File([content], name, { lastModified: Date.UTC(2024, 4, 1) })
/** What a browser gives for something in a dropped folder. A folder that is `null` cannot be read. */
type Dropped = File | { name: string; inside: Dropped[] | null }
function entryOf(from: Dropped): FileSystemEntry {
  if (from instanceof File) return { name: from.name, isFile: true, isDirectory: false, file: (ok: (file: File) => void) => ok(from) } as unknown as FileSystemEntry
  const { name, inside } = from
  const createReader = () => {
    const left = inside?.map(entryOf)
    return { readEntries: (ok: (part: FileSystemEntry[]) => void, no: (err: Error) => void) => (left ? ok(left.splice(0, 100)) : no(new Error('refused'))) }
  }
  return { name, isFile: false, isDirectory: true, createReader } as unknown as FileSystemEntry
}
/** The data of a drag or of the clipboard of the system. A browser gives it out only in the event. */
function dataWith(...all: Dropped[]) {
  const data = { types: ['Files'], dropEffect: '', effectAllowed: 'all', isOver: false, items: all.map((each) => ({
    kind: 'file',
    webkitGetAsEntry: () => (data.isOver ? null : entryOf(each)),
    getAsFile: () => null,
  })) }
  return data
}
let moves = 0
/** Sends an event of a drag, and says what a drop here would do: null if nothing. */
function drag(type: 'dragOver' | 'drop', target: Element, dataTransfer: ReturnType<typeof dataWith>, shiftKey = false): string | null {
  const event = createEvent[type](target, { dataTransfer })
  Object.defineProperties(event, { shiftKey: { value: shiftKey }, clientX: { value: ++moves }, clientY: { value: 0 } })
  fireEvent(target, event)
  return event.defaultPrevented ? ((event as DragEvent).dataTransfer?.dropEffect ?? '') : null
}
function dropOn(target: Element, ...all: Dropped[]): void {
  const data = dataWith(...all)
  expect(drag('dragOver', target, data)).toBe('copy')
  drag('drop', target, data)
  data.isOver = true
}
/** The key for pasting, with files of another program in the clipboard. */
function paste(...all: Dropped[]): void {
  const event = new Event('paste', { bubbles: true, cancelable: true })
  const data = dataWith(...all)
  Object.defineProperty(event, 'clipboardData', { value: data })
  act(() => void document.body.dispatchEvent(event))
  data.isOver = true
}

test('a dropped folder goes into the folder below the pointer, also what comes after the first hundred, and is never moved', async () => {
  show(documents, `${backup}:photos`)
  const garden = await row('Right', '2023 Garden')
  const many = Array.from({ length: 250 }, (_, n) => aFile(`${n}.txt`))
  expect(drag('dragOver', garden, dataWith(), true)).toBe('copy')
  expect(pane('Right').getByText('Copy to "2023 Garden"')).toBeTruthy()
  dropOn(garden, { name: 'notes', inside: [...many, { name: 'empty', inside: [] }, { name: 'private', inside: null }] }, aFile('a.txt'))
  expect(screen.queryByText('Copy to "2023 Garden"')).toBeNull()
  await waitFor(() => expect(list()).toHaveLength(1))
  expect(goals()).toEqual([['keep_both', `${backup}:photos/2023 Garden`, 'notes,a.txt', 'drop:']])
  const own = find(fake.connections[0]?.tree ?? file(0) as never, `home/user/filebridge/.incoming/${fake.drops.kept[0]}/notes`)
  expect(own?.kind === 'folder' && [...own.children.keys()].length).toBe(251)
  // Below the panes until the next copy, and in a message until somebody closes it.
  expect(await screen.findAllByText('"notes/private" was not copied: its list cannot be read, or not all of it.')).toHaveLength(2)
  expect(screen.getByText(/^A browser leaves out links/)).toBeTruthy()
  await work()
  expect((await screen.findByRole('group', { name: 'Last copy' })).textContent).toContain('of 251 files copied')
})

test('what was not copied is said until somebody has read it, also after the next copy and without the transfer', async () => {
  const page = show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  const grid = pane('Right').getByRole('grid')
  const texts = () => document.body.textContent
  const unreadable = (name: string) => Object.assign(aFile(name), { slice: () => ({ arrayBuffer: () => Promise.reject(new DOMException('gone', 'NotReadableError')) }) })
  // Both end while another screen is open, and what is there goes off the list.
  dropOn(grid, aFile('a.txt'), unreadable('important.txt'))
  dropOn(grid, aFile('b.txt'), unreadable('letter.txt'))
  page.rerender(shown('hidden'))
  await waitFor(() => expect(list()).toHaveLength(2))
  // The transfers there have no word about it, and somebody can close the page now.
  for (const name of ['important.txt', 'letter.txt']) expect(await screen.findByText(`"${name}" was not copied: it was changed or cannot be read.`)).toBeTruthy()
  for (const button of screen.getAllByRole('button', { name: 'Close this message' })) await user.click(button)
  expect(texts()).not.toContain('was not copied')
  for (let n = 0; n < 3; n++) await work()
  await user.click(await screen.findByRole('button', { name: 'Remove finished ones' }))
  await waitFor(() => expect(list()).toEqual([]))
  page.rerender(shown('visible'))
  await waitFor(() => expect(texts()).toContain('"letter.txt" was not copied: it was changed or cannot be read.'))
  expect(texts()).toContain('"important.txt" was not copied: it was changed or cannot be read.')
  // The other way round: why one was refused stays when the next one begins.
  fake.drops.room = 1_000
  dropOn(grid, aFile('large.iso', 'x'.repeat(2_000)))
  dropOn(grid, aFile('c.txt'))
  await waitFor(() => expect(list()).toHaveLength(1))
  expect(texts()).toContain('There is not enough room on this computer')
  await user.click(screen.getByRole('group', { name: 'Handing over' }).querySelector('button') as HTMLElement)
  expect(texts()).not.toContain('There is not enough room on this computer')
  dropOn(grid, aFile('large.iso', 'x'.repeat(2_000)))
  page.rerender(shown('hidden'))
  expect(await screen.findByText(/^Nothing was copied\. There is not enough room on this computer/)).toBeTruthy()
  for (const button of screen.getAllByRole('button', { name: 'Close this message' })) await user.click(button)
  // Whoever has seen the line does not get a message too.
  page.rerender(shown('visible'))
  for (const button of screen.getAllByRole('button', { name: 'Hide this line' })) await user.click(button)
  dropOn(grid, aFile('large.iso', 'x'.repeat(2_000)))
  await screen.findByText(/^There is not enough room on this computer/)
  page.rerender(shown('hidden'))
  await act(async () => {})
  expect(screen.queryByRole('button', { name: 'Close this message' })).toBeNull()
})

test('what was handed over is never shown as failed, not even for a moment', async () => {
  show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  const gone: string[] = []
  const watch = new MutationObserver((changes) => {
    for (const { oldValue, removedNodes } of changes) gone.push(oldValue ?? '', ...Array.from(removedNodes, ({ textContent }) => textContent ?? ''))
  })
  watch.observe(document.body, { childList: true, subtree: true, characterData: true, characterDataOldValue: true })
  dropOn(pane('Right').getByRole('grid'), aFile('a.txt'))
  await screen.findByRole('group', { name: 'Last copy' })
  await act(async () => {})
  watch.disconnect()
  expect(gone.join()).toContain('Handing over 1 file')
  expect(gone.join()).not.toContain('Nothing was copied')
})

test('that links are left out is still there when the message has gone by itself', async () => {
  show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  dropOn(pane('Right').getByRole('grid'), { name: 'site', inside: [aFile('a.txt')] })
  await waitFor(() => expect(screen.getAllByText(/^A browser leaves out links/)).toHaveLength(2))
  await user.click(screen.getByRole('button', { name: 'Close this message' }))
  expect(screen.getAllByText(/^A browser leaves out links/)).toHaveLength(1)
  // It is no warning: nobody knows whether there were any.
  await work()
  const line = await screen.findByRole('group', { name: 'Last copy' })
  await waitFor(() => expect(line.textContent).toContain('1 file copied'))
  expect(line.nextElementSibling?.textContent).toMatch(/^A browser leaves out links/)
  expect(line.querySelector('[class*=warn]')).toBeNull()
})

test('says why it stands still, also to a screen reader, and promises nothing for an engine that was ended', async () => {
  show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  const original = store.client.sendPiece.bind(store.client)
  let state: 'full' | 'gone' | 'fine' = 'full'
  vi.spyOn(store.client, 'sendPiece').mockImplementation(async (...piece) => {
    if (state === 'full') throw new EngineError({ code: 'no_room', message: 'the disk is full', retryable: false })
    if (state === 'gone') throw new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
    return original(...piece)
  })
  const spoken = () => screen.getAllByRole('status').map(({ textContent }) => textContent).join(' ')
  dropOn(pane('Right').getByRole('grid'), aFile('a.txt'))
  const full = /There is not enough room on this computer\. The disk is full\. It goes on by itself when that is over\./
  expect(await screen.findByText(new RegExp(`^${full.source}$`))).toBeTruthy()
  expect(spoken()).toMatch(full)
  state = 'gone'
  const gone = /The engine cannot be reached\. .* It goes on by itself, unless the engine was ended: then choose the files once more\./
  expect(await screen.findByText(new RegExp(`^${gone.source}$`), {}, { timeout: 10_000 })).toBeTruthy()
  expect(spoken()).toMatch(gone)
  expect(spoken()).not.toContain('when that is over')
  state = 'fine'
  await waitFor(() => expect(list()).toHaveLength(1), { timeout: 10_000 })
})

test('taking a transfer with a failed file off the list says that filebridge deletes what it has kept of it', async () => {
  const page = show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  dropOn(pane('Right').getByRole('grid'), aFile('a.txt'), aFile('b.txt'))
  await waitFor(() => expect(list()).toHaveLength(1))
  const [transfer] = list()
  for (let n = 0; n < 3; n++) await work()
  act(() => fake.transfers.edit(transfer?.id ?? '', (_, n) => (n === 0 ? { state: 'failed', error: { code: 'remote_denied', message: 'no', retryable: false } } : null)))
  page.rerender(shown('hidden'))
  await user.click(await screen.findByRole('button', { name: 'Remove from the list' }))
  const question = screen.getByRole('dialog', { name: 'Remove this transfer from the list?' })
  expect(question.textContent).toContain('filebridge has kept what failed for another try, and deletes that with the transfer.')
  expect(question.textContent).not.toContain('No file is deleted')
})

test('the browser asks before the page goes as soon as something was dropped, also behind another screen', async () => {
  const asks = () => !window.dispatchEvent(new Event('beforeunload', { cancelable: true }))
  const page = show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  expect(asks()).toBe(false)
  dropOn(pane('Right').getByRole('grid'), { name: '2023 Garden', inside: [aFile('a.txt')] })
  await screen.findByRole('group', { name: 'Reading' })
  expect(asks()).toBe(true)
  page.rerender(shown('hidden'))
  await screen.findByText(/^"2023 Garden" is in ".*" already\.$/)
  expect(asks()).toBe(true)
  page.rerender(shown('visible'))
  const question = await screen.findByRole('dialog', { name: '"2023 Garden" is in use here' })
  await user.click(within(question).getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(asks()).toBe(false))
  expect(list()).toEqual([])

  // The question goes with the session, and has no answer then.
  dropOn(pane('Right').getByRole('grid'), { name: '2023 Garden', inside: [aFile('a.txt')] })
  await screen.findByRole('dialog', { name: '"2023 Garden" is in use here' })
  await act(() => store.signIn('a wrong code').catch(() => {})) // as after a new start of the engine
  page.unmount()
  expect(asks()).toBe(false)
  await act(() => store.signIn(fake.ticket()))
  show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  expect(asks()).toBe(false)
})

test('a disk that says nothing holds up neither "Cancel" nor what is dropped next', async () => {
  show(documents, `${backup}:photos`)
  await row('Right', '2023 Garden')
  const grid = pane('Right').getByRole('grid')
  let answer: (part: FileSystemEntry[]) => void = () => {}
  const silent = { name: 'stick', isFile: false, isDirectory: true, createReader: () => ({ readEntries: (ok: typeof answer) => (answer = ok) }) }
  const data = { types: ['Files'], dropEffect: '', effectAllowed: 'all', items: [{ kind: 'file', webkitGetAsEntry: () => silent }] }
  for (const type of ['dragOver', 'drop'] as const) drag(type, grid, data as unknown as ReturnType<typeof dataWith>)
  const reading = await screen.findByRole('group', { name: 'Reading' })
  dropOn(grid, aFile('next.txt'))
  await user.click(within(reading).getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(goals()).toEqual([['keep_both', `${backup}:photos`, 'next.txt', 'drop:']]))
  // It answers after all, and nobody wants to know.
  const clock = vi.spyOn(performance, 'now').mockReturnValue(performance.now() + 1_000)
  await act(async () => answer([entryOf(aFile('late.txt'))]))
  clock.mockRestore()
  expect(screen.queryByRole('group', { name: 'Reading' })).toBeNull()
  expect(screen.queryByText(/^Nothing was copied/)).toBeNull()
  expect(list()).toHaveLength(1)
})

test('what the end of the session takes away is said, also above the sign-in, and never copied later', async () => {
  act(() => navigate('files', { left: documents, right: `${backup}:photos` }, { replace: true }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const said = () => screen.findByText('Nothing was copied. The session has ended before these files were handed over. Sign in, and choose them once more.')
  const isBack = async () => {
    await screen.findByRole('region', { name: 'Right pane' })
    await row('Right', '2023 Garden')
  }
  const endSession = async () => {
    act(() => fake.endSessions())
    await screen.findByRole('heading', { name: 'Your session has ended' })
  }
  let answer: (part: FileSystemEntry[]) => void = () => {}
  const silent = { name: 'stick', isFile: false, isDirectory: true, createReader: () => ({ readEntries: (ok: typeof answer) => (answer = ok) }) }
  const data = { types: ['Files'], dropEffect: '', effectAllowed: 'all', items: [{ kind: 'file', webkitGetAsEntry: () => silent }] }
  await isBack()
  // One is being read, and one waits for it.
  for (const type of ['dragOver', 'drop'] as const) drag(type, pane('Right').getByRole('grid'), data as unknown as ReturnType<typeof dataWith>)
  dropOn(pane('Right').getByRole('grid'), aFile('next.txt'))
  await screen.findByRole('group', { name: 'Reading' })
  await endSession()
  await said()
  await act(() => store.signIn(fake.ticket()))
  await isBack()
  await act(async () => answer([entryOf(aFile('late.txt'))]))
  await user.click(within((await said()).parentElement as HTMLElement).getByRole('button', { name: 'Close this message' }))

  dropOn(pane('Right').getByRole('grid'), { name: '2023 Garden', inside: [aFile('a.txt')] })
  await screen.findByRole('dialog', { name: '"2023 Garden" is in use here' })
  await endSession()
  await said()
  await act(() => store.signIn(fake.ticket()))
  await isBack()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(list()).toEqual([])
  expect(fake.drops.kept).toEqual([])
})

test('names that are in use are asked for before anything is handed over', async () => {
  const begin = vi.spyOn(store.client, 'createDrop')
  show(documents, `${backup}:photos`)
  // Somebody has made it since the pane has read its folder.
  const grid = pane('Right').getByRole('grid')
  await row('Right', '2023 Garden')
  const photos = find(fake.connections.find(({ id }) => id === backup)?.tree ?? file(0) as never, 'photos')
  if (photos?.kind === 'folder') photos.children.set('Index.html', file(5)).set('çay.txt', file(5))
  const page = [aFile('index.html'), aFile('new.css'), aFile('\u0063\u0327ay.txt')]
  for (const answer of ['Cancel', 'Skip', 'Replace', 'Keep both']) {
    dropOn(grid, ...page)
    const question = await screen.findByRole('dialog', { name: '2 of 3 names are in use here' })
    expect(question.textContent).toContain('"Index.html" and "çay.txt" are in "Backup server: photos" already.')
    expect(question.textContent).not.toContain('a folder')
    await user.click(within(question).getByRole('button', { name: answer }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  }
  await waitFor(() => expect(begin.mock.calls.map(([{ on_conflict: rule }]) => rule)).toEqual(['skip', 'replace', 'keep_both']))
  // Until the names are free again, the last one waits for the one before it.
  expect(await screen.findByText(/^It is still in use\. .* It goes on by itself when that is over\.$/)).toBeTruthy()
  for (let n = 0; n < 3; n++) await work()
  await waitFor(() => expect(list()).toHaveLength(3))
  expect(begin.mock.lastCall?.[0]).toMatchObject({ files: 3, bytes: 9, target_has: '2023 Garden' })
  dropOn(grid, { name: '2023 Garden', inside: [aFile('a.txt')] })
  const question = await screen.findByRole('dialog', { name: '"2023 Garden" is in use here' })
  expect(question.textContent).toContain('Without “Keep both”, a folder goes into the one that is there')
  expect(question.textContent).toContain('A file never takes the place of a folder, nor a folder that of a file: then the new one is left out.')
  // What the copy itself can take away does not prove that the disk is there.
  await user.click(within(question).getByRole('button', { name: 'Replace' }))
  await waitFor(() => expect(begin.mock.lastCall?.[0]).toMatchObject({ on_conflict: 'replace', target_has: 'Index.html' }))
  // The other way round: a folder with the name of a file.
  dropOn(grid, { name: 'index.html', inside: [aFile('a.txt')] })
  expect((await screen.findByRole('dialog', { name: '"index.html" is in use here' })).textContent).toContain('nor a folder that of a file')
  await user.click(screen.getByRole('button', { name: 'Cancel' }))
})

test('of two names that differ only in their case, the question names the one that is replaced', async () => {
  const photos = find(fake.connections.find(({ id }) => id === backup)?.tree ?? file(0) as never, 'photos')
  if (photos?.kind === 'folder') photos.children.set('README', file(5)).set('readme', file(5))
  show(documents, `${backup}:photos`)
  await row('Right', 'README')
  dropOn(pane('Right').getByRole('grid'), aFile('README'))
  const question = await screen.findByRole('dialog', { name: '"README" is in use here' })
  expect(question.textContent).toContain('"README" is in "Backup server: photos" already.')
  await user.click(within(question).getByRole('button', { name: 'Cancel' }))
})

test('with "Skip", no file arrives under another name because two of them had the same one', async () => {
  const photos = find(fake.connections.find(({ id }) => id === backup)?.tree ?? file(0) as never, 'photos')
  if (photos?.kind === 'folder') photos.children.set('report.pdf', file(5))
  show(documents, `${backup}:photos`)
  await row('Right', 'report.pdf')
  dropOn(pane('Right').getByRole('grid'), aFile('report.pdf'), aFile('Report.pdf'), aFile('a.txt'), aFile('a.txt'))
  await user.click(within(await screen.findByRole('dialog', { name: /^1 of \d names is in use here$/ })).getByRole('button', { name: 'Skip' }))
  await waitFor(() => expect(goals()).toEqual([['skip', `${backup}:photos`, 'report.pdf,a.txt,a (2).txt', 'drop:']]))
  expect((await screen.findAllByText(/^"Report\.pdf" was not copied: its name is in use, and another file has it too\./)).length).toBeGreaterThan(0)
})

test('of two files with one name, the second never takes a name that the question has not named', async () => {
  const photos = find(fake.connections.find(({ id }) => id === backup)?.tree ?? file(0) as never, 'photos')
  if (photos?.kind === 'folder') photos.children.set('b.txt', file(5)).set('a (2).txt', file(5))
  show(documents, `${backup}:photos`)
  await row('Right', 'b.txt')
  dropOn(pane('Right').getByRole('grid'), aFile('a.txt'), aFile('a.txt'), aFile('b.txt'))
  const question = await screen.findByRole('dialog', { name: '1 of 2 names is in use here' })
  await user.click(within(question).getByRole('button', { name: 'Replace' }))
  await waitFor(() => expect(goals()).toEqual([['replace', `${backup}:photos`, 'a.txt,a (3).txt,b.txt', 'drop:']]))
  expect(await screen.findAllByText('There were two files called "a.txt", so one is called "a (3).txt".')).toHaveLength(2)
})

test('the key for undoing never brings back an older deletion after files were replaced', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Left', 'empty.txt'))
  await user.keyboard('{Delete}')
  await work()
  dropOn(pane('Left').getByRole('grid'), aFile('Budget 2026.xlsx'))
  await user.click(within(await screen.findByRole('dialog', { name: '"Budget 2026.xlsx" is in use here' })).getByRole('button', { name: 'Replace' }))
  await waitFor(() => expect(list()).toHaveLength(2))
  for (let n = 0; n < 3; n++) await work()
  expect((await screen.findByRole('group', { name: 'Last copy' })).textContent).toContain('1 file copied, 1 replaced')
  act(() => pane('Left').getByRole('grid').focus())
  await user.keyboard('{Control>}z{/Control}')
  expect(await screen.findByText(/^A copy that has replaced files cannot be undone in one step/)).toBeTruthy()
  expect(list()).toHaveLength(2)
})

test('files in the clipboard go nowhere without a question, and win over what was cut before', async () => {
  document.execCommand = () => false
  show('local:srv', `${backup}:photos`)
  await user.click(await row('Left', 'backup'))
  const cut = new Event('cut', { bubbles: true, cancelable: true })
  Object.defineProperty(cut, 'clipboardData', { value: { setData: () => {} } })
  act(() => void document.body.dispatchEvent(cut))
  expect((await row('Left', 'backup')).textContent).toContain('cut')
  act(() => pane('Right').getByRole('grid').focus())
  await row('Right', '2023 Garden')
  paste(aFile('salaries.xlsx'))
  let question = await screen.findByRole('dialog', { name: 'Upload "salaries.xlsx" to "Backup server: photos"?' })
  expect((await row('Left', 'backup')).textContent).not.toContain('cut')
  // It comes when the list of the target has arrived, and this key was meant for the pane.
  await user.keyboard('{Enter}')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(question.isConnected).toBe(false)
  act(() => pane('Right').getByRole('grid').focus())
  paste(aFile('salaries.xlsx'), { name: '2023 Garden', inside: [aFile('a.txt')] })
  question = await screen.findByRole('dialog', { name: 'Upload "salaries.xlsx" and "2023 Garden" to "Backup server: photos"?' })
  expect(list()).toEqual([])
  await user.click(within(question).getByRole('button', { name: 'Skip' }))
  await waitFor(() => expect(goals()).toEqual([['skip', `${backup}:photos`, 'salaries.xlsx,2023 Garden', 'drop:']]))
  act(() => pane('Right').getByRole('grid').focus())
  paste(aFile('1'), aFile('2'), aFile('3'))
  question = await screen.findByRole('dialog', { name: 'Upload 3 entries to "Backup server: photos"?' })
  expect(question.textContent).toContain('"1", "2" and "3". This is what was copied last')
  await user.click(within(question).getByRole('button', { name: 'Cancel' }))
  // The name of a file from outside can hide what it is.
  act(() => pane('Right').getByRole('grid').focus())
  paste(aFile('photo\u202egpj.exe'))
  expect(await screen.findByRole('dialog', { name: /^Upload "photo\\u202egpj\.exe" to/ })).toBeTruthy()
})

test('a folder that is just being deleted takes no files, and they do not go into the one around it either', async () => {
  show(documents, `${backup}:photos`)
  await user.click(await row('Right', '2023 Garden'))
  await user.keyboard('{Delete}')
  await waitFor(async () => expect((await row('Right', '2023 Garden')).textContent).toContain('being deleted'))
  const garden = await row('Right', '2023 Garden')
  const data = dataWith(aFile('a.txt'))
  expect(drag('dragOver', garden, data)).toBe('none')
  drag('drop', garden, data)
  await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
  expect(list().map(({ operation }) => operation)).toEqual(['delete'])
  expect(fake.drops.kept).toEqual([])
  // A file takes nothing, so what is dropped there is meant for the folder.
  dropOn(await row('Left', 'empty.txt'), aFile('a.txt'))
  await waitFor(() => expect(goals()[0]).toEqual(['keep_both', documents, 'a.txt', 'drop:']))
})

test('among the hits of a search, only a folder takes files', async () => {
  show(`${backup}:photos`, documents)
  await row('Left', '2023 Garden')
  await user.type(pane('Left').getByRole('searchbox'), 'garden{Shift>}{Enter}{/Shift}')
  const hit = await row('Left', '2023 Garden')
  expect(drag('dragOver', pane('Left').getByRole('grid'), dataWith())).toBe('none')
  expect(pane('Left').getByRole('button', { name: 'Upload…' })).toHaveProperty('disabled', true)
  act(() => pane('Left').getByRole('grid').focus())
  paste(aFile('a.txt'))
  expect(await screen.findByText(/^Nothing was pasted, because this pane shows what a search has found/)).toBeTruthy()
  dropOn(hit, aFile('a.txt'))
  await waitFor(() => expect(goals()).toEqual([['keep_both', `${backup}:photos/2023 Garden`, 'a.txt', 'drop:']]))
})

test('a folder opens below files that are held over it, and closes again when they leave the window', async () => {
  show(documents, `${backup}:photos`)
  const before = address()
  const held = dataWith(aFile('a.txt'))
  drag('dragOver', await row('Right', '2023 Garden'), held)
  await row('Right', 'IMG_00001')
  drag('dragOver', await row('Left', 'Projects'), held)
  await row('Left', 'website')
  // Some browsers say in the middle of the page, too, that nothing comes next.
  fireEvent.dragLeave(pane('Left').getByRole('grid'), { relatedTarget: null })
  drag('dragOver', pane('Left').getByRole('grid'), held)
  await act(() => new Promise((resolve) => setTimeout(resolve, 700)))
  expect(address()).not.toEqual(before)
  fireEvent.dragLeave(pane('Left').getByRole('grid'), { relatedTarget: null })
  await waitFor(() => expect(address()).toEqual(before))
  expect(screen.queryByText('Copy here')).toBeNull()

  // The pane that gets the files stays where it is, and the other one goes back.
  drag('dragOver', await row('Right', '2023 Garden'), held)
  await row('Right', 'IMG_00001')
  drag('dragOver', await row('Left', 'Projects'), held)
  await row('Left', 'website')
  drag('dragOver', pane('Left').getByRole('grid'), held)
  drag('drop', pane('Left').getByRole('grid'), held)
  await waitFor(() => expect(goals()).toEqual([['keep_both', 'local:home/user/Documents/Projects', 'a.txt', 'drop:']]))
  expect(address()).toEqual({ left: `${documents}/Projects`, right: `${backup}:photos` })
})

test('"Upload…" takes files or a folder, for the folder that was open when the user began', async () => {
  show('local:srv', `${backup}:photos`)
  await row('Left', 'backup')
  const field = document.querySelector<HTMLInputElement>('section input[type=file]')
  if (!field) throw new Error('no field for files')
  const click = vi.spyOn(field, 'click')
  await user.click(pane('Left').getByRole('button', { name: 'Upload…' }))
  await user.click(screen.getByRole('menuitem', { name: 'A folder…' }))
  expect(field.webkitdirectory).toBe(true)
  expect(click).toHaveBeenCalledTimes(1)
  act(() => navigate('files', { left: documents, right: `${backup}:photos` }))
  const inside = Object.defineProperty(aFile('logo.svg'), 'webkitRelativePath', { value: 'site/img/logo.svg' })
  await user.upload(field, [inside, aFile('b.txt')])
  await waitFor(() => expect(goals()).toEqual([['keep_both', 'local:srv', 'site,b.txt', 'drop:']]))
  await user.click(pane('Left').getByRole('button', { name: 'Upload…' }))
  await user.click(screen.getByRole('menuitem', { name: 'Files…' }))
  expect(field.webkitdirectory).toBe(false)
})

test('it goes on behind another screen, says there where the files come from, and can be cancelled', async () => {
  const page = show('local:srv', `${backup}:photos`)
  const grid = pane('Left').getByRole('grid')
  await row('Left', 'backup')
  // The engine says nothing to some of the pieces before somebody lets it.
  let go = () => {}
  const hold = () => new Promise<void>((resolve) => (go = resolve))
  let held = hold()
  const original = store.client.sendPiece.bind(store.client)
  vi.spyOn(store.client, 'sendPiece').mockImplementation(async (id, piece, bytes, signal) => {
    const isGivenUp = new Promise((resolve) => signal.addEventListener('abort', resolve))
    if (['docs/b.txt', 'e.txt'].includes(piece.path)) await Promise.race([held, isGivenUp])
    return original(id, piece, bytes, signal)
  })
  dropOn(grid, { name: 'docs', inside: [aFile('a.txt'), aFile('b.txt')] }, aFile('c.txt'))
  expect((await screen.findByRole('group', { name: 'Handing over' })).textContent).toMatch(/^Handing over 3 files, \d B of 9 B\. Do not close this page yet\./)
  page.rerender(shown('hidden'))
  go()
  await waitFor(() => expect(list()).toHaveLength(1))
  act(() => fake.transfers.step(1))
  const line = await screen.findByRole('link', { name: '3 files' })
  expect(line.closest('li, tr, [role=row], article')?.textContent ?? document.body.textContent).toContain('a browser')
  expect(document.body.textContent).not.toContain('.incoming')
  act(() => navigate('files', {}))
  page.rerender(shown('visible'))
  await screen.findByRole('group', { name: 'Last copy' })
  expect(screen.queryByRole('group', { name: 'Handing over' })).toBeNull()

  // Two at once, and only one of them is given up.
  held = hold()
  dropOn(grid, aFile('d.txt'))
  dropOn(grid, aFile('e.txt'), aFile('f.txt'))
  const second = () => screen.queryAllByRole('group', { name: 'Handing over' }).find(({ textContent }) => textContent?.includes('2 files'))
  await waitFor(() => expect(second()).toBeTruthy())
  await user.click(within(second() as HTMLElement).getByRole('button', { name: 'Cancel' }))
  expect(await screen.findAllByText('Cancelled: nothing was copied.')).toHaveLength(2)
  await waitFor(() => expect(goals().map(([, , names]) => names)).toEqual(['d.txt', 'docs,c.txt']))
  await user.click(screen.getByRole('group', { name: 'Handing over' }).querySelector('button') as HTMLElement)
  expect(screen.queryByText('Cancelled: nothing was copied.')).toBeNull()
})

test('says why nothing was copied', async () => {
  fake.drops.room = 1_000
  show(`${backup}:`, documents)
  await row('Left', 'photos')
  dropOn(pane('Left').getByRole('grid'), aFile('a.iso', 'x'.repeat(2_000)))
  // The reason has a paragraph of its own, in which all of it has room.
  expect(await screen.findByText(/^There is not enough room on this computer\. These files have 2\.00 kB, and there is only room for 1\.00 kB/)).toBeTruthy()
  expect(screen.getByRole('group', { name: 'Handing over' }).textContent).toBe('Nothing was copied.')
  dropOn(pane('Left').getByRole('grid'), { name: 'private', inside: null })
  expect(await screen.findByText('"private" was not copied: its list cannot be read, or not all of it.')).toBeTruthy()
  const one = aFile('a.txt')
  dropOn(pane('Left').getByRole('grid'), { name: 'many', inside: Array.from({ length: 100_100 }, () => one) })
  expect(await screen.findByText(/^These are more than 100,000 files, .* Open their folder in a pane and copy it from there/)).toBeTruthy()

  // All three are still there, and each of them has its button.
  for (const button of screen.getAllByRole('button', { name: 'Hide this line' })) await user.click(button)
  expect(screen.queryByText('Nothing was copied.')).toBeNull()

  // Without an answer at the end, the engine can copy them all the same.
  const lost = (code: 'internal' | 'engine_unreachable') => new EngineError({ code, message: 'no answer', retryable: false })
  vi.spyOn(store.client, 'sendDrop').mockRejectedValueOnce(lost('internal'))
  vi.spyOn(store.client, 'deleteDrop').mockRejectedValueOnce(lost('engine_unreachable'))
  dropOn(pane('Left').getByRole('grid'), one)
  expect(await screen.findByText(/^The engine has not answered at the end\. Look at the transfers/)).toBeTruthy()
  expect(screen.queryByText('Nothing was copied.')).toBeNull()

  // Nobody can replace anything in an object store.
  act(() => navigate('files', { left: `${media}:masters`, right: documents }))
  await row('Left', 'master-1.mov')
  dropOn(pane('Left').getByRole('grid'), aFile('master-1.mov'))
  const question = await screen.findByRole('dialog', { name: '"master-1.mov" is in use here' })
  expect(within(question).queryByRole('button', { name: 'Replace' })).toBeNull()
  await user.click(within(question).getByRole('button', { name: 'Cancel' }))
  act(() => navigate('files', { left: `${backup}:`, right: documents }))

  // The target cannot be read, so nobody knows which names are there.
  dropOn(await row('Left', 'private'), aFile('a.txt'))
  expect(await screen.findByText(/^Nothing was copied\. Access was refused\./)).toBeTruthy()
  expect(list()).toEqual([])
})

test('nobody knows the names in a folder that is there, so of two files with one name only the first goes into it', async () => {
  const photos = find(fake.connections.find(({ id }) => id === backup)?.tree ?? file(0) as never, 'photos')
  if (photos?.kind !== 'folder') throw new Error('no folder photos')
  const album = folder({ 'img.jpg': file(5), 'IMG (2).jpg': file(6) })
  photos.children.set('album', album)
  show(documents, `${backup}:photos`)
  await row('Right', 'album')
  for (const [n, rule] of (['Replace', 'Skip'] as const).entries()) {
    dropOn(pane('Right').getByRole('grid'), { name: 'album', inside: [aFile('img.jpg'), aFile('IMG.jpg')] }, { name: `new ${rule}`, inside: [aFile('a.txt'), aFile('A.txt')] })
    await user.click(within(await screen.findByRole('dialog', { name: /names? (is|are) in use here$/ })).getByRole('button', { name: rule }))
    await waitFor(() => expect(list()).toHaveLength(n + 1))
    const drop = `home/user/filebridge/.incoming/${fake.drops.kept.at(-1)}`
    const inside = (name: string) => {
      const own = find(fake.connections[0]?.tree ?? file(0) as never, `${drop}/${name}`)
      return own?.kind === 'folder' && [...own.children.keys()]
    }
    expect([inside('album'), inside(`new ${rule}`)]).toEqual([['img.jpg'], ['a.txt', 'A (2).txt']])
    await waitFor(() => expect(document.body.textContent).toContain('"album/IMG.jpg" was not copied: another file has the same name, and its folder is there already.'))
    for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await user.click(button)
    for (let steps = 0; steps < 3; steps++) await work()
    expect(album.children.get('IMG (2).jpg')).toMatchObject({ size: 6 })
  }
})

test('the question says when the list of the folder can lack something', async () => {
  show(documents, `${backup}:links`)
  await row('Right', 'dataset-1\\.csv')
  dropOn(pane('Right').getByRole('grid'), aFile('dataset-1.csv'))
  const question = await screen.findByRole('dialog', { name: '"dataset-1.csv" is in use here' })
  expect(question.textContent).toContain('The list of this folder is perhaps not complete, so more names can be in use.')
  await user.click(within(question).getByRole('button', { name: 'Cancel' }))
  act(() => navigate('files', { left: documents, right: `${backup}:photos` }))
  await row('Right', '2023 Garden')
  dropOn(pane('Right').getByRole('grid'), { name: '2023 Garden', inside: [aFile('a.txt')] })
  expect((await screen.findByRole('dialog', { name: '"2023 Garden" is in use here' })).textContent).not.toContain('perhaps not complete')
  await user.click(screen.getByRole('button', { name: 'Cancel' }))
})

test('what goes away through another connection to the same folder does not prove that the disk is there', async () => {
  const tree = fake.connections.find(({ id }) => id === backup)?.tree
  if (tree?.kind !== 'folder') throw new Error('no folder')
  tree.children.set('desk', folder({ 'old.txt': file(5_000_000) }))
  const { id: desk } = await store.createConnection({ label: 'Desk', type: 'alias', root: '', options: {}, builds_on: [{ connection: backup, path: 'desk' }] })
  const begin = vi.spyOn(store.client, 'createDrop')
  show(documents, `${backup}:desk`)
  await row('Right', 'old.txt')
  await act(() => store.startTransfer({ operation: 'move', sources: [{ connection: desk, path: 'old.txt' }], target: { connection: 'local', path: 'srv' } }))
  dropOn(pane('Right').getByRole('grid'), aFile('new.txt'))
  await waitFor(() => expect(begin).toHaveBeenCalledTimes(1))
  expect(begin.mock.lastCall?.[0]).not.toHaveProperty('target_has')
})

test('what this copy leaves alone proves that the disk is there', async () => {
  const photos = find(fake.connections.find(({ id }) => id === backup)?.tree ?? file(0) as never, 'photos')
  if (photos?.kind !== 'folder') throw new Error('no folder photos')
  photos.children.clear()
  photos.children.set('a.txt', file(5))
  const begin = vi.spyOn(store.client, 'createDrop')
  show(documents, `${backup}:photos`)
  await row('Right', 'a.txt')
  for (const [rule, has] of [['Skip', 'a.txt'], ['Replace', undefined]] as const) {
    begin.mockClear()
    dropOn(pane('Right').getByRole('grid'), aFile('a.txt'))
    await user.click(within(await screen.findByRole('dialog', { name: '"a.txt" is in use here' })).getByRole('button', { name: rule }))
    await waitFor(() => expect(begin).toHaveBeenCalledTimes(1))
    expect(begin.mock.lastCall?.[0].target_has).toBe(has)
  }
})

test('files that wait for something that a program has saved lead to it', async () => {
  Object.assign(store.handOvers.waits, { first: 5, longest: 20 })
  const { id } = fake.changes.add(backup, 'a.txt', { state: 'failed', reason: payload('remote_denied', 'you may not write there') })
  show(`${backup}:`, documents)
  await row('Left', 'photos')
  dropOn(pane('Left').getByRole('grid'), aFile('a.txt'))
  const line = await screen.findByRole('group', { name: 'Handing over' })
  await screen.findByText(/^It is still in use\. A program has saved "a\.txt" .* It goes on by itself when that file was sent or given up\.$/)
  expect(list()).toEqual([])
  await user.click(within(line).getByRole('button', { name: 'Show the files' }))
  expect(window.location.pathname).toBe('/unsent')
  act(() => fake.changes.giveUp(id, fake.changes.get(id).version))
  await waitFor(() => expect(goals()).toEqual([['keep_both', `${backup}:`, 'a.txt', expect.anything()]]))
})
