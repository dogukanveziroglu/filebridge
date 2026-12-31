import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { App } from '../../app/App'
import { navigate } from '../../app/router'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import { comparedIn, likelyOriginal } from '../jobs/CompareDialog'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, file, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'

const backup = 'c_k3v7m2q9ab4x'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
  const tree = (id: string) => fake.connections.find((each) => each.id === id)?.tree as FakeFolder
  tree('local').children.set('Pictures', folder({ 'a.jpg': file(10, 1), backup: folder({}) }))
  tree(backup).children.set('store', folder({ 'b.jpg': file(10, 1) }))
})
afterEach(() => store.stop())

async function open(left: string, right: string) {
  act(() => navigate('files', { left, right }))
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  await screen.findByRole('button', { name: 'Compare…' })
}
const compare = async () => {
  await user.click(await screen.findByRole('button', { name: 'Compare…' }))
  return screen.findByRole('dialog', { name: /^Compare/ })
}

test('it asks what shall happen, which one is the original, and shows the plan', async () => {
  await open('local:Pictures', `${backup}:store`)
  const dialog = await compare()
  const copy = within(dialog).getByRole<HTMLInputElement>('radio', { name: 'store (Backup server) gets what is new and changed. Nothing is deleted there.' })
  expect(copy.checked).toBe(true)
  // Another original turns the sentences round.
  await user.click(within(dialog).getByRole('radio', { name: 'store (Backup server)' }))
  await user.click(within(dialog).getByRole('radio', { name: 'Pictures becomes like store (Backup server). What is only in Pictures goes to the trash there.' }))
  await user.click(within(dialog).getByRole('button', { name: 'Compare' }))
  await screen.findByRole('heading', { level: 1, name: 'store (Backup server) and Pictures' })
  expect(fake.jobs.jobs).toMatchObject([{ name: '', mode: 'mirror', a: { connection: backup, path: 'store' }, b: { connection: 'local', path: 'Pictures' } }])
  await act(async () => {
    for (let n = 0; n < 3; n++) fake.jobs.step(60)
  })
  await screen.findByRole('button', { name: 'Copy 1 file to Pictures and delete 1 there' })
})

test('the original is the folder on this computer, whichever pane was used last, and never an empty one', async () => {
  const [here, there] = [{ connection: 'local', path: 'Pictures' }, { connection: backup, path: 'store' }]
  expect(likelyOriginal([here, there], [false, false])).toBe(0)
  expect(likelyOriginal([there, here], [false, false])).toBe(1)
  expect(likelyOriginal([there, there], [false, false])).toBe(0)
  expect(likelyOriginal([here, there], [true, true])).toBe(0)
  expect(likelyOriginal([here, there], [true, false])).toBe(1)

  await open('local:Pictures', `${backup}:store`)
  // People open the original first and then its copy, so the pane with the copy is the one that they have used last.
  await user.click(await screen.findByRole('row', { name: /^b\.jpg/ }))
  const dialog = await compare()
  expect(within(dialog).getByRole<HTMLInputElement>('radio', { name: 'Pictures' }).checked).toBe(true)
  expect(within(dialog).getByText('These are the open folders. Of what is selected, only a single folder can be compared.')).toBeTruthy()
  // They also know from copying that a folder comes into the open one.
  expect(within(dialog).getByText('What is in Pictures goes right into store (Backup server), not into a folder “Pictures” there. If you want such a folder, make it first and open it.')).toBeTruthy()
})

test('a selected folder is meant, and its counterpart is made if it is not there', async () => {
  await open('local:', `${backup}:store`)
  await user.click(await screen.findByRole('row', { name: /^Pictures/ }))
  const dialog = await compare()
  expect(within(dialog).getByRole('heading', { name: 'Compare Pictures and Pictures (Backup server)' })).toBeTruthy()
  const make = within(dialog).getByRole<HTMLInputElement>('radio', { name: 'Make “Pictures” in store (Backup server) and compare with it' })
  expect(make.checked).toBe(true)
  // A folder that is only made now is no original.
  expect(within(dialog).queryByRole('group', { name: 'Which one is the original?' })).toBeNull()
  expect(within(dialog).getByRole('radio', { name: 'Pictures (Backup server) gets what is new and changed. Nothing is deleted there.' })).toBeTruthy()
  // Whoever means the open folder itself says so.
  await user.click(within(dialog).getByRole('radio', { name: 'store (Backup server) itself' }))
  expect(within(dialog).getByRole<HTMLInputElement>('radio', { name: 'Pictures' }).checked).toBe(true)
  expect(within(dialog).getByText('What is in Pictures goes right into store (Backup server), not into a folder “Pictures” there.')).toBeTruthy()
  await user.click(make)
  await user.click(within(dialog).getByRole('button', { name: 'Make “Pictures” and compare' }))
  await screen.findByRole('heading', { level: 1, name: 'Pictures and Pictures (Backup server)' })
  expect(fake.jobs.jobs).toMatchObject([{ mode: 'copy', a: { connection: 'local', path: 'Pictures' }, b: { connection: backup, path: 'store/Pictures' } }])
  const target = fake.connections.find((each) => each.id === backup)?.tree.children.get('store') as FakeFolder | undefined
  expect(target?.children.get('Pictures')).toMatchObject({ kind: 'folder' })
})

test('what is selected says which two folders are compared', () => {
  const at = (path: string, connection = 'local') => ({ connection, path })
  const pane = (place: string, picked: string | null, names: string[] = [], connection = 'local') => ({
    place: at(place, connection),
    picked: picked === null ? null : at(picked, connection),
    hasOthers: false,
    entries: names.map((each) => ({ name: each.replace('/', ''), path: `${place}/${each.replace('/', '')}`, kind: each.endsWith('/') ? ('folder' as const) : ('file' as const) })),
  })
  // Nothing, or one in each pane: there is nothing to ask.
  expect(comparedIn(pane('me', null), pane('nas', null, [], 'c'))).toEqual({ folders: [at('me'), at('nas', 'c')], hasOthers: false })
  expect(comparedIn(pane('me', 'me/Pictures'), pane('nas', 'nas/Old', [], 'c'))).toEqual({ folders: [at('me/Pictures'), at('nas/Old', 'c')], hasOthers: false })
  const counterpart = (...panes: Parameters<typeof comparedIn>) => comparedIn(...panes)?.counterpart
  expect(counterpart(pane('me', 'me/Pictures'), pane('nas', null, ['x', 'pictures/'], 'c'))).toEqual({ open: 1, folder: at('nas/pictures', 'c'), isThere: true })
  expect(counterpart(pane('me', null, []), pane('nas', 'nas/Pictures', [], 'c'))).toEqual({ open: 0, folder: at('me/Pictures'), isThere: false })
  expect(counterpart(pane('me', 'me/Cafe\u0301'), pane('nas', null, ['Caf\u00e9/'], 'c'))).toEqual({ open: 1, folder: at('nas/Caf\u00e9', 'c'), isThere: true })
  // It is open already, or a file has that name.
  expect(counterpart(pane('me', 'me/Cafe\u0301'), pane('nas/Caf\u00e9', null, [], 'c'))).toBeUndefined()
  expect(counterpart(pane('me', 'me/Pictures'), pane('nas/Pictures', null, [], 'c'))).toBeUndefined()
  expect(counterpart(pane('me', 'me/Pictures'), pane('nas', null, ['Pictures'], 'c'))).toBeUndefined()
  expect(counterpart(pane('me', 'me/Pictures'), pane('me', null, ['Pictures/']))).toBeUndefined()
  expect(comparedIn({ ...pane('me', null), place: null }, pane('nas', null, [], 'c'))).toBeNull()
})

test('one folder inside of the other is refused, with both names', async () => {
  await open('local:Pictures', 'local:Pictures/backup')
  const dialog = await compare()
  await user.click(within(dialog).getByRole('button', { name: 'Compare' }))
  expect(await within(dialog).findByRole('heading', { name: 'These two folders cannot be compared' })).toBeTruthy()
  expect(within(dialog).getByText('“Pictures” and “backup” are the same folder, or one is inside of the other.')).toBeTruthy()
})

test('two panes with one folder have nothing to compare', async () => {
  await open('local:Pictures', 'local:Pictures')
  const button = await screen.findByRole('button', { name: 'Compare…' })
  expect(button.getAttribute('aria-disabled')).toBe('true')
  expect(button.getAttribute('data-tip')).toBe('Both panes show the same folder. Open the other one beside it first')
})

test('a comparison that is at work already is shown in place of a second one', async () => {
  await open('local:Pictures', `${backup}:store`)
  await user.click(within(await compare()).getByRole('button', { name: 'Compare' }))
  await screen.findByRole('heading', { level: 1, name: 'Pictures and store (Backup server)' })
  await user.click(screen.getByRole('link', { name: 'Files' }))
  const dialog = await compare()
  await user.click(within(dialog).getByRole('button', { name: 'Compare' }))
  await user.click(await within(dialog).findByRole('button', { name: 'Show that comparison' }))
  await screen.findByRole('heading', { level: 1, name: 'Pictures and store (Backup server)' })
  expect(fake.jobs.runs).toHaveLength(1)
})

test('a pane is read again when a run of a job has changed its folder', async () => {
  await open('local:Pictures', `${backup}:store`)
  const [, right] = await screen.findAllByRole('grid')
  await within(right as HTMLElement).findByRole('row', { name: /^b\.jpg/ })
  await user.click(within(await compare()).getByRole('button', { name: 'Compare' }))
  await act(async () => {
    for (let n = 0; n < 3; n++) fake.jobs.step(60)
  })
  await user.click(await screen.findByRole('button', { name: 'Copy 1 file to store (Backup server)' }))
  // Somebody looks at the folder while the run is at work. No transfer tells of its end.
  await user.click(screen.getByRole('link', { name: 'Files' }))
  const [, again] = await screen.findAllByRole('grid')
  await within(again as HTMLElement).findByRole('row', { name: /^b\.jpg/ })
  expect(within(again as HTMLElement).queryByRole('row', { name: /^a\.jpg/ })).toBeNull()
  await act(async () => {
    for (let n = 0; n < 4; n++) fake.jobs.step(60)
  })
  expect(fake.jobs.runs[0]?.shown.result).toBe('done')
  await within(again as HTMLElement).findByRole('row', { name: /^a\.jpg/ })
})
