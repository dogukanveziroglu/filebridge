import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, expect, test, vi } from 'vitest'
import { file, find } from '../fake/tree'
import { signedIn } from '../test/engine'
import { readFolder, useFolder } from './folder'
import { EngineProvider } from './hooks'
import type { EngineStore } from './store'

let store: EngineStore
afterEach(() => store.stop())

const media = 'c_w5t2hn6p3rzd'
const documents = 'home/user/Documents'

async function open(path: string, connection: string | null = 'local') {
  const opened = await signedIn()
  store = opened.store
  const wrapper = ({ children }: { children: ReactNode }) => <EngineProvider store={store}>{children}</EngineProvider>
  const hook = renderHook((place: { connection: string | null; path: string }) => useFolder(place.connection, place.path), {
    wrapper,
    initialProps: { connection, path },
  })
  return { ...hook, fake: opened.fake }
}

test('a large folder is read to its last page', async () => {
  store = (await signedIn()).store
  const onPage = vi.fn<(soFar: { complete: boolean }) => void>()
  const folder = await readFolder(store.client, media, 'thumbnails', { onPage })
  expect(folder.entries).toHaveLength(20_000)
  expect(new Set(folder.entries.map((entry) => entry.name)).size).toBe(20_000)
  expect(folder.complete).toBe(true)
  expect(onPage).toHaveBeenCalledTimes(3)
  expect(onPage.mock.calls.every(([soFar]) => !soFar.complete)).toBe(true)
})

test('one incomplete page makes the whole folder incomplete', async () => {
  const { fake, store: opened } = await signedIn()
  store = opened
  const original = store.client.files.bind(store.client)
  vi.spyOn(store.client, 'files').mockImplementation(async (id, path, cursor, signal) => {
    const page = await original(id, path, cursor, signal)
    return cursor === '5000' ? { ...page, complete: false, warnings: ['1 entry is left out'] } : page
  })
  expect(fake.connections.length).toBeGreaterThan(5)
  const folder = await readFolder(store.client, media, 'thumbnails')
  expect(folder).toMatchObject({ complete: false, warnings: ['1 entry is left out'] })
})

test('a page that fails is an error and not a shorter folder', async () => {
  store = (await signedIn()).store
  const original = store.client.files.bind(store.client)
  vi.spyOn(store.client, 'files').mockImplementation((id, path, cursor, signal) =>
    original(id, path, cursor === '10000' ? 'x' : cursor, signal).then((page) => {
      if (cursor === '10000') throw new Error('cut off')
      return page
    }),
  )
  await expect(readFolder(store.client, media, 'thumbnails')).rejects.toThrow('cut off')
})

test('a folder that cannot be read has an error and no entries', async () => {
  const { result } = await open('root')
  expect(result.current).toMatchObject({ folder: null, loading: true })
  await waitFor(() => expect(result.current.loading).toBe(false))
  expect(result.current).toMatchObject({ folder: null, error: { code: 'remote_denied' } })
})

test('another folder starts with nothing', async () => {
  const { result, rerender } = await open(documents)
  await waitFor(() => expect(result.current.folder?.entries.length).toBeGreaterThan(5))
  rerender({ connection: 'local', path: 'media' })
  expect(result.current).toMatchObject({ folder: null, loading: true })
  await waitFor(() => expect(result.current.folder?.entries.map((entry) => entry.name)).toEqual(['usb']))
  rerender({ connection: null, path: '' })
  expect(result.current).toMatchObject({ folder: null, loading: false })
})

test('a reload keeps the old entries, also when it fails', async () => {
  const { result, fake } = await open('media')
  await waitFor(() => expect(result.current.loading).toBe(false))
  const node = find(fake.connections[0]?.tree ?? never(), 'media')
  if (node?.kind !== 'folder') throw new Error('no such folder')
  node.trouble = { fails: ['remote_timeout', 'no answer'] }
  act(() => result.current.reload())
  expect(result.current).toMatchObject({ loading: true, folder: { complete: true } })
  await waitFor(() => expect(result.current.error?.code).toBe('remote_timeout'))
  expect(result.current.folder?.entries).toHaveLength(1)
})

function never(): never {
  throw new Error('the fake engine has no connections')
}

test('an old list stays if the folder cannot be read again, but not if there is no such folder any more', async () => {
  const { result, fake } = await open('home/user/Documents/Contracts')
  await waitFor(() => expect(result.current.folder?.entries).toHaveLength(38))
  const tree = fake.connections[0]?.tree
  const [contracts, above] = ['home/user/Documents/Contracts', 'home/user/Documents'].map((path) => tree && find(tree, path))
  if (contracts?.kind !== 'folder' || above?.kind !== 'folder') throw new Error('no folder')
  const again = async (code: string) => {
    act(() => result.current.reload())
    await waitFor(() => expect(result.current).toMatchObject({ loading: false, error: { code } }))
  }
  contracts.trouble.fails = ['remote_timeout', 'no answer']
  await again('remote_timeout')
  expect(result.current.folder?.entries).toHaveLength(38)
  above.children.delete('Contracts')
  await again('path_not_found')
  expect(result.current).toMatchObject({ folder: null, partial: false })

  // When it is back, it is read like any other one. A file can have taken its name too.
  delete contracts.trouble.fails
  above.children.set('Contracts', contracts)
  act(() => result.current.reload())
  await waitFor(() => expect(result.current.folder?.entries).toHaveLength(38))
  expect(result.current.error).toBeNull()
  above.children.set('Contracts', file(5))
  await again('not_a_folder')
  expect(result.current.folder).toBeNull()
})
