import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { EngineError } from '../../engine/errors'
import { EngineProvider } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { payload } from '../../fake/fail'
import { daysAgo, file, find } from '../../fake/tree'
import { formatSecond } from '../../lib/format'
import { signedIn } from '../../test/engine'

const website = 'c_h8d3k6v9n2qs'
const cloud = 'c_7yq4d2xj5mce'
const backup = 'c_k3v7m2q9ab4x'
const downloads = 'home/user/Downloads'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
})
afterEach(() => {
  vi.restoreAllMocks()
  store.stop()
})

function show(left = `${website}:`, right = `local:${downloads}`) {
  act(() => navigate('files', { left, right }, { replace: true }))
  render(
    <EngineProvider store={store}>
      <FilesScreen />
    </EngineProvider>,
  )
}

const tree = (id: string) => {
  const found = fake.connections.find((each) => each.id === id)
  if (!found) throw new Error(`no ${id}`)
  return found.tree
}
/** What is in a folder of this computer. */
const here = (path = downloads) => {
  const folder = find(tree('local'), path)
  return folder?.kind === 'folder' ? [...folder.children.keys()] : []
}
const pane = (side: 'Left' | 'Right') => screen.findByRole('region', { name: `${side} pane` })
const row = async (name: string, side: 'Left' | 'Right' = 'Left') => within(await pane(side)).findByRole('row', { name: new RegExp(`^${name}`) })
const openMenu = async (name: string) => user.pointer({ keys: '[MouseRight]', target: await row(name) })
const item = () => screen.queryByRole('menuitem', { name: 'Old versions…' })
const dialog = () => screen.getByRole('dialog')
const lines = () => within(screen.getByRole('list', { name: 'Versions' })).getAllByRole('listitem')
const words = () => lines().map((line) => line.querySelector('div')?.lastElementChild?.textContent?.replace(/ · .*/, ''))
const saveIn = (line: HTMLElement | undefined) => {
  if (!line) throw new Error('no such line')
  return within(line).getByRole('button', { name: /^Save to this computer/ })
}

/** Opens the dialog for a file, as a user does, and waits for the list. */
async function versionsOf(name: string) {
  await openMenu(name)
  await user.click(screen.getByRole('menuitem', { name: 'Old versions…' }))
  await waitFor(() => expect(dialog().textContent).not.toContain('Asking the service…'))
}

test('every version of a file in S3 can be saved, but not a deletion, and nothing is replaced', async () => {
  show()
  await versionsOf('index.html')
  expect(within(dialog()).getByRole('heading', { name: 'Old versions of "index.html"' })).toBeTruthy()
  expect(dialog().textContent).toContain('The service can delete an old version after 30 days.')
  expect(dialog().textContent).toContain('What you save goes into the folder for downloads of this computer')
  expect(words()).toEqual(['Current', 'Old version', 'Old version', 'Deleted', ...Array.from({ length: 11 }, () => 'Old version')])
  expect(within(lines()[3] as HTMLElement).queryByRole('button')).toBeNull()

  const { versions } = fake.versions.list({ connection: website, path: 'index.html' })
  const second = saveIn(lines()[2])
  // Who hears the button hears which version it is about.
  expect(second.getAttribute('aria-label')).toContain(formatSecond(versions[2]?.time ?? ''))
  await user.click(second)
  const name = `index (${formatSecond(versions[2]?.time ?? '').replaceAll(':', '.')}).html`
  await within(lines()[2] as HTMLElement).findByText(`Saved as “/${downloads}/${name}”.`)
  expect(within(dialog()).getByRole('status').textContent).toBe(`Saved as “/${downloads}/${name}”.`)
  expect(find(tree('local'), `${downloads}/${name}`)).toMatchObject({ size: versions[2]?.size, mtime: versions[2]?.time })
  // The other pane shows that folder, and nobody else tells it.
  await row(name.replaceAll(/[().]/g, '\\$&'), 'Right')

  await user.click(second)
  await within(lines()[2] as HTMLElement).findByText(/ \(2\)\.html”\.$/)
  expect(here().filter((each) => each.startsWith('index'))).toHaveLength(2)
  // A small version is here before the second half of a double click, which is no wish for one more.
  await user.click(saveIn(lines()[0]))
  await within(lines()[0] as HTMLElement).findByText(/^Saved as/)
  fireEvent.click(saveIn(lines()[0]), { detail: 2 })
  expect(saveIn(lines()[0]).getAttribute('aria-busy')).toBeNull()
  expect(here().filter((each) => each.startsWith('index'))).toHaveLength(3)
  await user.click(within(dialog()).getByText('Close'))
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('the menu has it for one file on every connection, and for no folder', async () => {
  show()
  await openMenu('assets')
  expect(item()).toBeNull()
  await user.keyboard('{Escape}')
  await openMenu('index.html')
  expect(item()?.getAttribute('aria-disabled')).toBeNull()
  await user.keyboard('{Escape}{Control>}a{/Control}')
  await openMenu('index.html')
  expect(item()?.getAttribute('aria-disabled')).toBe('true')
  await user.keyboard('{Escape}')
  act(() => navigate('files', { left: 'local:home/user/Documents', right: 'local:srv' }))
  await versionsOf('empty.txt')
  // It has not asked the service, so it says nothing about that.
  expect(dialog().textContent).not.toContain('There is no old version of this file.')
  expect(dialog().textContent).toContain(
    'filebridge itself has replaced nothing here, and it does not know what the service has: so far, filebridge can only ask S3 and Nextcloud for old versions.',
  )
  expect(screen.queryByRole('list', { name: 'Versions' })).toBeNull()
})

test('what filebridge has replaced is in the same list, at a Nextcloud by its time and elsewhere alone', async () => {
  const path = 'Minutes/Week 01.md'
  const own = fake.trash.put(cloud, path, { ...file(777), mtime: daysAgo(4_000) }, daysAgo(2), true)
  fake.trash.put(cloud, path, file(778), daysAgo(1)) // this one was deleted
  show(`${cloud}:Minutes`)
  await versionsOf('Week 01.md')
  expect(words()).toEqual(['Current', 'Old version', 'Old version', 'Old version', 'Replaced by filebridge'])
  const asked = vi.spyOn(store.client, 'saveVersion')
  await user.click(saveIn(lines()[4]))
  await within(lines()[4] as HTMLElement).findByText(/^Saved as/)
  expect(asked.mock.calls[0]?.slice(0, 2)).toEqual([cloud, { path, version: own }])
  expect(here().filter((name) => name.startsWith('Week 01 ('))).toHaveLength(1)
  await user.click(within(dialog()).getByText('Close'))

  tree(backup).children.set('letter.txt', file(12))
  fake.trash.put(backup, 'letter.txt', file(11), daysAgo(3), true)
  act(() => navigate('files', { left: `${backup}:`, right: 'local:srv' }))
  await versionsOf('letter.txt')
  expect(words()).toEqual(['Replaced by filebridge'])
})

test('while a version is on its way no other one begins, and the dialog stays until it is stopped', async () => {
  fake.versions.pause = 60_000
  show()
  await versionsOf('index.html')
  const before = here()
  const asked = vi.spyOn(store.client, 'saveVersion')
  await user.click(saveIn(lines()[1]))
  expect(saveIn(lines()[1]).getAttribute('aria-busy')).toBe('true')
  await user.click(saveIn(lines()[1]))
  await user.click(saveIn(lines()[2]))
  await user.click(within(dialog()).getByRole('button', { name: 'Choose another folder' }))
  await user.click(within(dialog()).getByText('Close'))
  expect(asked).toHaveBeenCalledTimes(1)
  const stop = within(dialog()).getByRole('button', { name: 'Stop' })
  await user.click(within(dialog()).getByLabelText('Close'))
  expect(screen.getAllByRole('dialog')).toHaveLength(1)
  expect(document.activeElement).toBe(stop)
  await user.keyboard('{Enter}')
  // The engine can have given the file its name a moment before.
  await within(lines()[1] as HTMLElement).findByText('Stopped. If all of it was here already, the version is in the folder all the same.')
  await expect(asked.mock.results[0]?.value).rejects.toHaveProperty('name', 'AbortError')
  expect(here()).toEqual(before)
  fake.versions.pause = 0
  await user.click(saveIn(lines()[1]))
  await within(lines()[1] as HTMLElement).findByText(/^Saved as/)
  await user.click(within(dialog()).getByText('Close'))
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('while a version is on its way, the error of another one cannot take away the button that stops it', async () => {
  show()
  await versionsOf('index.html')
  const save = vi.spyOn(store.client, 'saveVersion')
  save.mockRejectedValueOnce(new EngineError(payload('path_not_found', 'the service does not have this version any more')))
  await user.click(saveIn(lines()[1]))
  const again = await within(dialog()).findByRole('button', { name: 'Read the list again' })
  fake.versions.pause = 60_000
  await user.click(saveIn(lines()[2]))
  const stop = await within(dialog()).findByRole('button', { name: 'Stop' })
  await user.click(again)
  expect(stop.isConnected).toBe(true)
  await user.click(stop)
  await waitFor(() => expect(stop.isConnected).toBe(false))
  await user.click(again)
  await waitFor(() => expect(within(dialog()).queryByRole('alert')).toBeNull())
})

test('while a version is on its way, nobody can choose another folder because of the error of another one', async () => {
  show()
  await versionsOf('index.html')
  const { message, code } = payload('bad_request', 'this folder cannot be used')
  vi.spyOn(store.client, 'saveVersion').mockRejectedValueOnce(new EngineError({ code, message, retryable: false, details: { field: 'folder' } }))
  await user.click(saveIn(lines()[1]))
  const choose = await within(dialog()).findByRole('button', { name: 'Choose a folder' })
  fake.versions.pause = 60_000
  await user.click(saveIn(lines()[2]))
  const stop = await within(dialog()).findByRole('button', { name: 'Stop' })
  await user.click(choose)
  expect(screen.getAllByRole('dialog')).toHaveLength(1)
  await user.click(stop)
  await waitFor(() => expect(stop.isConnected).toBe(false))
  await user.click(choose)
  expect(screen.getAllByRole('dialog')).toHaveLength(2)
})

test('a pane that comes to the folder while the version is on its way shows the new file too', async () => {
  show(`${website}:`, 'local:srv')
  await versionsOf('index.html')
  let arrive = () => {}
  const isThere = new Promise<void>((resolve) => void (arrive = resolve))
  const save = store.client.saveVersion.bind(store.client)
  vi.spyOn(store.client, 'saveVersion').mockImplementationOnce(async (...what) => {
    await isThere
    return save(...what)
  })
  await user.click(saveIn(lines()[1]))
  // As the back button of the browser does.
  act(() => navigate('files', { left: `${website}:`, right: `local:${downloads}` }))
  await row('sources.tar.zst', 'Right')
  arrive()
  await within(lines()[1] as HTMLElement).findByText(/^Saved as/)
  expect(await row('index \\(', 'Right')).toBeTruthy()
})

test('after a lost answer or a late stop, a pane shows what has arrived all the same', async () => {
  show()
  await versionsOf('index.html')
  const save = store.client.saveVersion.bind(store.client)
  const ends = [new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true }), new DOMException('stopped', 'AbortError')]
  for (const [n, end] of ends.entries()) {
    vi.spyOn(store.client, 'saveVersion').mockImplementationOnce(async (...what) => {
      await save(...what)
      throw end
    })
    const line = lines()[n + 1] as HTMLElement
    await user.click(saveIn(line))
    await within(line).findByText(/all the same/)
    const right = within(await pane('Right'))
    await waitFor(() => expect(right.getAllByRole('row', { name: /^index \(/ })).toHaveLength(n + 1))
  }
})

test('a server with another key is asked about, and then the version is saved', async () => {
  const connection = fake.connections.find(({ id }) => id === backup)
  const known = fake.connections.find(({ key }) => key?.old_fingerprint)?.key
  if (!connection || !known) throw new Error('the fake engine has no such connection')
  connection.tree.children.set('letter.txt', file(12))
  fake.trash.put(backup, 'letter.txt', file(11), daysAgo(3), true)
  fake.trash.put(backup, 'letter.txt', file(10), daysAgo(4), true)
  show(`${backup}:`, 'local:srv')
  await versionsOf('letter.txt')
  // No server is asked for this list, so saving is the first that hears of the key.
  connection.key = known
  await user.click(saveIn(lines()[0]))
  const review = await within(lines()[0] as HTMLElement).findByRole('button', { name: 'Review the server key' })
  // One version at a time, also from here.
  const other = vi.spyOn(store.client, 'saveVersion').mockImplementationOnce(
    (_, __, signal) => new Promise((_resolve, reject) => signal.addEventListener('abort', () => reject(signal.reason))),
  )
  await user.click(saveIn(lines()[1]))
  expect(within(lines()[0] as HTMLElement).queryByRole('button', { name: 'Try again' })).toBeNull()
  await user.click(within(dialog()).getByRole('button', { name: 'Stop' }))
  other.mockClear()

  await user.click(review)
  await user.type(screen.getByRole('textbox', { name: /replace/ }), 'replace{Enter}')
  await within(lines()[0] as HTMLElement).findByText(/^Saved as/)
  expect(within(dialog()).queryByRole('alert')).toBeNull()
  expect(other).toHaveBeenCalledTimes(1)
  expect(here().filter((name) => name.startsWith('letter'))).toHaveLength(1)
})

test('the dialog names the folder for downloads as it is, also if another window has just changed it', async () => {
  show()
  await row('index.html')
  const bucket = fake.connections.find(({ id }) => id === website)
  if (bucket) bucket.download_to = '/home/user/Desktop'
  await versionsOf('index.html')
  await waitFor(() => expect(dialog().textContent).toContain('What you save goes into /home/user/Desktop, with'))
  await user.click(saveIn(lines()[1]))
  await within(lines()[1] as HTMLElement).findByText(/^Saved as “\/home\/user\/Desktop\/index \(/)
})

test('a folder on a drive of Windows has no slash in front', async () => {
  show()
  await row('index.html')
  const bucket = fake.connections.find(({ id }) => id === website)
  if (bucket) bucket.download_to = '/D:/Work'
  await versionsOf('index.html')
  await waitFor(() => expect(dialog().textContent).toContain('What you save goes into D:/Work, with'))
  vi.spyOn(store.client, 'saveVersion').mockResolvedValueOnce({ file: '/D:/Work/index.html' })
  await user.click(saveIn(lines()[1]))
  await within(lines()[1] as HTMLElement).findByText('Saved as “D:/Work/index.html”.')
  if (bucket) bucket.download_to = '/D:'
  act(() => store.refresh())
  await waitFor(() => expect(dialog().textContent).toContain('What you save goes into D:/, with'))
})

test('once the connection leads somewhere else, nothing of the list can be saved any more', async () => {
  const asked = vi.spyOn(store.client, 'saveVersion')
  show()
  await versionsOf('index.html')
  await user.click(saveIn(lines()[1]))
  await within(lines()[1] as HTMLElement).findByText(/^Saved as/)
  const saved = here()

  await act(() => store.changeConnection(website, { root: 'example-shop', same_files: true }))
  await within(dialog()).findByText(/leads somewhere else since you have begun/)
  expect(saveIn(lines()[2]).getAttribute('aria-disabled')).toBe('true')
  await user.click(saveIn(lines()[2]))
  expect(asked).toHaveBeenCalledOnce()
  expect(here()).toEqual(saved)
  expect(within(lines()[1] as HTMLElement).getByText(/^Saved as/)).toBeTruthy() // which is still true
  const [close] = within(dialog()).getAllByRole('button', { name: 'Close' })
  await user.click(close as HTMLElement)
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a folder that is not there leads to the choice of another one', async () => {
  const bucket = fake.connections.find(({ id }) => id === website)
  if (!bucket) throw new Error('no bucket')
  bucket.download_to = '/home/user/Customers'
  store.refresh()
  show()
  await versionsOf('index.html')
  await waitFor(() => expect(dialog().textContent).toContain('What you save goes into /home/user/Customers, with'))
  await user.click(saveIn(lines()[1]))
  const alert = await within(lines()[1] as HTMLElement).findByRole('alert')
  expect(alert.textContent).toContain('The folder "/home/user/Customers" does not exist on this computer; make it, or choose another one.')
  await user.click(within(lines()[1] as HTMLElement).getByRole('button', { name: 'Choose a folder' }))
  const choice = screen.getByRole('dialog', { name: 'Save old versions in another folder' })
  await user.click(await within(choice).findByRole('button', { name: 'Desktop' }))
  await user.click(within(choice).getByRole('button', { name: 'Use this folder' }))
  expect(screen.queryByRole('dialog', { name: 'Save old versions in another folder' })).toBeNull()
  expect(dialog().textContent).toContain('What you save goes into /home/user/Desktop, with')
  // The error was about the folder before.
  expect(within(dialog()).queryByRole('alert')).toBeNull()
  await user.click(saveIn(lines()[1]))
  await within(lines()[1] as HTMLElement).findByText(/^Saved as “\/home\/user\/Desktop\/index \(/)
  expect(here('home/user/Desktop')).toHaveLength(1)
  // The next question begins there.
  await user.click(within(dialog()).getByRole('button', { name: 'Choose another folder' }))
  expect(within(screen.getByRole('dialog', { name: /another folder$/ })).getByRole<HTMLInputElement>('textbox').value).toBe('/home/user/Desktop')
  await user.click(screen.getByRole('button', { name: 'Cancel' }))
  expect(dialog().textContent).toContain('goes into /home/user/Desktop')
})

test('a version that is gone, a lost answer and a refusal each say what to do', async () => {
  show()
  await versionsOf('press kit.zip')
  const bucket = tree(website).children
  // Somebody saves the file after the list was read.
  bucket.set('press kit.zip', { ...file(5, 0), earlier: 1 })
  await user.click(saveIn(lines()[0]))
  expect((await within(dialog()).findByRole('alert')).textContent).toContain('does not have this version any more')
  await user.click(within(dialog()).getByRole('button', { name: 'Read the list again' }))
  await waitFor(() => expect(lines()).toHaveLength(2))
  expect(within(dialog()).queryByRole('alert')).toBeNull()

  const save = vi.spyOn(store.client, 'saveVersion')
  save.mockRejectedValueOnce(new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true }))
  await user.click(saveIn(lines()[1]))
  await within(dialog()).findByText(/^Perhaps the version was saved all the same/)
  save.mockRejectedValueOnce(new EngineError(payload('remote_denied', 'this key may not read old versions \u202e (s3:GetObjectVersion); give it that right')))
  await user.click(saveIn(lines()[1]))
  expect(await within(dialog()).findByText(/^This key may not read old versions \\u202e \(s3:GetObjectVersion\)/)).toBeTruthy()
  expect(dialog().textContent).not.toContain('Perhaps')
  expect(within(dialog()).queryByRole('button', { name: 'Read the list again' })).toBeNull()
})

test('a list that cannot be read is an error, and never an empty list', async () => {
  show()
  const bucket = fake.connections.find(({ id }) => id === website)
  await row('index.html')
  if (bucket) bucket.fails = ['remote_unreachable', 'cannot connect']
  await versionsOf('index.html')
  expect(within(dialog()).getByRole('alert').textContent).toContain('The server cannot be reached')
  expect(dialog().textContent).not.toContain('There is no old version')
  delete bucket?.fails
  await user.click(within(dialog()).getByRole('button', { name: 'Try again' }))
  await waitFor(() => expect(lines()).toHaveLength(15))
})
