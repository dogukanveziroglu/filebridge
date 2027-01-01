import { afterEach, expect, test, vi } from 'vitest'
import { FakeEngine } from '../fake/engine'
import { memorySession, signedIn } from '../test/engine'
import { whenEnded } from './ended'
import type { Fetch } from './client'
import type { SessionStore } from './session'
import type { withPlace } from './places'
import { EngineStore, needsUser, type StoreOptions } from './store'
import type { Transfer } from './types'

const stores: EngineStore[] = []
afterEach(() => {
  for (const store of stores.splice(0)) store.stop()
})

async function open(...options: Parameters<typeof signedIn>) {
  const opened = await signedIn(...options)
  stores.push(opened.store)
  return opened
}

const usb = { connection: 'local', path: 'media/usb' }
const iso = { connection: 'local', path: 'home/user/Downloads/sources.tar.zst' }

test('signing in reads the engine, the connections and the transfers', async () => {
  const { store } = await open()
  const state = store.getState()
  expect(state.link).toEqual({ state: 'online' })
  expect(state.engine.data?.rclone_version).toBe('v1.76.1')
  expect(state.connections.data?.[0]?.label).toBe('This computer')
  expect(state.transfers).toEqual({ data: [], error: null })
})

test('a wrong code gives the reason and no session', async () => {
  const fake = new FakeEngine()
  const session = memorySession()
  const store = new EngineStore({ session, fetch: fake.fetch })
  await expect(store.signIn('nonsense')).rejects.toMatchObject({ code: 'unauthorized' })
  expect(store.getState().link).toMatchObject({ state: 'signed_out', ended: false, error: { message: 'this is not a valid sign-in code' } })
  expect(session.get()).toBeNull()
})

test('without a ticket and without a session it asks for a code', async () => {
  const store = new EngineStore({ session: memorySession(), fetch: new FakeEngine().fetch })
  await store.start(null)
  expect(store.getState().link).toEqual({ state: 'signed_out', ended: false, error: null })
})

test('events keep the transfers up to date', async () => {
  const { fake, store } = await open()
  const { id } = await store.startTransfer({ sources: [iso], target: usb })
  expect(store.getState().transfers.data).toHaveLength(1)
  fake.transfers.step(1)
  await vi.waitFor(() => expect(store.getState().transfers.data?.[0]?.bytes.done).toBe(64_000_000))
  for (let n = 0; n < 6; n++) fake.transfers.step(1)
  await vi.waitFor(() => expect(store.getState().transfers.data?.[0]?.state).toBe('finished'))
  await store.removeTransfer(id)
  expect(store.getState().transfers.data).toEqual([])
})

test('a transfer that another program removes goes away here too', async () => {
  const { fake, store } = await open()
  const { id } = await store.startTransfer({ sources: [iso], target: usb })
  await store.cancelTransfer(id)
  fake.transfers.remove(id)
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
})

test('an old list does not hide an event that came before it', async () => {
  const fake = new FakeEngine()
  let hold: Promise<void> | null = null
  let release = () => {}
  const store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const answer = await fake.fetch(url, init)
      if (url === '/v1/transfers' && init.method === 'GET') await hold
      return answer
    },
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  await store.startTransfer({ sources: [iso], target: usb })

  hold = new Promise((resolve) => {
    release = resolve
  })
  store.refresh() // this answer has been written now, but arrives last
  await new Promise((resolve) => setTimeout(resolve, 10))
  for (let n = 0; n < 6; n++) fake.transfers.step(1)
  await vi.waitFor(() => expect(store.getState().transfers.data?.[0]?.state).toBe('finished'))
  const states: string[] = []
  store.subscribe(() => states.push(store.getState().transfers.data?.[0]?.state ?? ''))
  release()
  await vi.waitFor(() => expect(states.length).toBeGreaterThan(0))
  expect(store.getState().transfers.data?.[0]?.state).toBe('finished')
})

const wanted = { connection: 'c_k3v7m2q9ab4x', path: '', name: 'NAS', place: '', read_only: true, at_start: false }

test('volumes that come, change and go are followed, whoever has done it', async () => {
  const { fake, store } = await open()
  const seen = () => store.getState().volumes.data?.map(({ name, state }) => `${name} ${state}`)
  const { id } = await store.createVolume(wanted)
  expect(seen()).toEqual(['NAS off'])
  await store.mountVolume(id)
  expect(seen()).toEqual(['NAS on'])
  await expect(store.removeVolume(id)).rejects.toMatchObject({ code: 'in_use' })
  expect(await store.changeVolume(id, { at_start: true })).toMatchObject({ name: 'NAS', at_start: true })

  // Another program has a volume too, and unmounts this one.
  const other = fake.volumes.create({ ...wanted, name: 'Work' })
  fake.volumes.eject(id)
  await vi.waitFor(() => expect(seen()).toEqual(['NAS off', 'Work off']))
  expect(store.getState().volumes.data?.[0]?.reason?.message).toBe('Another program has unmounted this folder.')
  fake.volumes.remove(other.id)
  await vi.waitFor(() => expect(seen()).toEqual(['NAS off']))
  await store.removeVolume(id)
  expect(seen()).toEqual([])
})

test('with a volume of an unknown connection, the connections are read again, but not without end', async () => {
  const { fake, store } = await open()
  const isKnown = () => store.getState().connections.data?.some(({ id }) => id === wanted.connection)
  const at = fake.connections.findIndex(({ id }) => id === wanted.connection)
  const [other] = fake.connections.splice(at, 1)
  if (!other) throw new Error(wanted.connection)
  store.refresh()
  await vi.waitFor(() => expect(isKnown()).toBe(false))
  // Another program adds it and makes a folder from it.
  fake.connections.push(other)
  const { id } = fake.volumes.create(wanted)
  await vi.waitFor(() => expect(isKnown()).toBe(true))

  // One whose connection is gone stays unknown.
  fake.connections.pop()
  store.refresh()
  await vi.waitFor(() => expect(isKnown()).toBe(false))
  const read = vi.spyOn(store.client, 'connections')
  fake.volumes.warn(id, 'something')
  await vi.waitFor(() => expect(store.getState().volumes.data?.[0]?.warnings).toEqual(['something']))
  await new Promise((resolve) => setTimeout(resolve, 50))
  expect(read.mock.calls.length).toBeLessThan(4)
})

test('a connection that a command has added is in the list as soon as its server has answered', async () => {
  const { fake, store } = await open()
  const other = fake.connections.find(({ id }) => id === wanted.connection)
  if (!other) throw new Error(wanted.connection)
  const isKnown = () => store.getState().connections.data?.find(({ id }) => id === other.id)
  fake.connections.splice(fake.connections.indexOf(other), 1)
  store.refresh()
  await vi.waitFor(() => expect(isKnown()).toBeUndefined())
  fake.connections.push({ ...other, contact: { ...other.contact, answered_at: null } })
  await store.client.files(other.id, '', null)
  await vi.waitFor(() => expect(isKnown()).toBeDefined())
  expect(isKnown()?.contact.answered_at).not.toBeNull()
})

test('an old list of the connections does not hide that a server has gone', async () => {
  const fake = new FakeEngine()
  let hold: Promise<void> | null = null
  let release = () => {}
  const store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const answer = await fake.fetch(url, init)
      if (url === '/v1/connections' && init.method === 'GET') await hold
      return answer
    },
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  const server = fake.connections.find(({ id }) => id === wanted.connection)
  if (!server) throw new Error(wanted.connection)
  const contact = () => store.getState().connections.data?.find(({ id }) => id === server.id)?.contact
  const failure = () => contact()?.failure?.code
  await vi.waitFor(() => expect(contact()).toBeDefined())
  await store.client.files(server.id, '', null)
  await vi.waitFor(() => expect(contact()?.answered_at).toBeTruthy())

  hold = new Promise((resolve) => {
    release = resolve
  })
  store.refresh() // this answer has been written now, but arrives last
  await new Promise((resolve) => setTimeout(resolve, 10))
  server.fails = ['remote_unreachable', '192.0.2.10 does not answer at port 22']
  await store.client.files(server.id, '', null).catch(() => {})
  await vi.waitFor(() => expect(failure()).toBe('remote_unreachable'))
  let news = 0
  store.subscribe(() => news++)
  release()
  await vi.waitFor(() => expect(news).toBeGreaterThan(0))
  await new Promise((resolve) => setTimeout(resolve, 10))
  expect(failure()).toBe('remote_unreachable')
})

test.each(['an event', 'a list'])('a connection is gone only if a list that was asked for after its volume does not have it: %s', async (way) => {
  // Without a stream, only the lists bring something new.
  const { fake, store } = await open(way === 'a list' ? { place: async () => false, pollEvery: 100_000 } : {})
  await vi.waitFor(() => expect(store.getState().volumes.data).toEqual([]))
  const read = store.client.connections.bind(store.client)
  let release = () => {}
  const hold = new Promise<void>((resolve) => {
    release = resolve
  })
  // This answer was written before another program has made the connection.
  store.client.connections = async (signal) => {
    const answer = await read(signal)
    await hold
    return answer.filter(({ id }) => id !== wanted.connection)
  }
  store.refresh()
  await new Promise((resolve) => setTimeout(resolve, 10))
  fake.volumes.create(wanted)
  const reads = vi.fn<typeof read>(read)
  store.client.connections = reads
  if (way === 'a list') store.refresh()
  release()
  await vi.waitFor(() => expect(store.getState().volumes.data).toHaveLength(1))
  await vi.waitFor(() => expect(reads).toHaveBeenCalled())
  expect(store.getState().gone).toEqual(new Set())
  await vi.waitFor(() => expect(store.getState().connections.data?.some(({ id }) => id === wanted.connection)).toBe(true))

  fake.connections.splice(fake.connections.findIndex(({ id }) => id === wanted.connection), 1)
  store.refresh()
  await vi.waitFor(() => expect(store.getState().gone).toEqual(new Set([wanted.connection])))
})

test('the volumes of a connection go with it', async () => {
  const { store } = await open({ place: async () => false, pollEvery: 100_000 })
  await store.createVolume(wanted)
  await store.deleteConnection(wanted.connection)
  expect(store.getState().volumes.data).toEqual([])
})

test('unsent files that come, change and go are followed, and many events are one change of the state', async () => {
  const { fake, store } = await open({ news: 30 })
  const seen = () => store.getState().changes.data?.map(({ path, state }) => `${path} ${state}`)
  expect(seen()).toEqual([])
  let count = 0
  store.subscribe(() => count++)
  for (let n = 0; n < 300; n++) fake.changes.add(wanted.connection, `${n}`)
  await vi.waitFor(() => expect(seen()).toHaveLength(300))
  expect(count).toBeLessThan(30)
  const [first, second] = store.getState().changes.data ?? []
  for (const { id } of store.getState().changes.data?.slice(2) ?? []) fake.changes.giveUp(id, fake.changes.get(id).version)
  await vi.waitFor(() => expect(seen()).toEqual(['0 settling', '1 settling']))
  fake.changes.edit(second?.id ?? '', { state: 'failed' })
  await vi.waitFor(() => expect(seen()).toEqual(['0 settling', '1 failed']))
  expect(await store.retryChange(second?.id ?? '', { path: '2' })).toMatchObject({ path: '2', state: 'settling' })
  expect(seen()).toEqual(['0 settling', '2 settling'])
  await expect(store.giveUpChange({ id: first?.id ?? '', version: 0 })).rejects.toMatchObject({ code: 'changed' })
  if (first) await store.giveUpChange(first)
  expect(seen()).toEqual(['2 settling'])
})

test('an old answer about unsent files does not bring back one that was sent meanwhile', async () => {
  const fake = new FakeEngine()
  let hold: Promise<void> | null = null
  let release = () => {}
  const store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const answer = await fake.fetch(url, init)
      if (url === '/v1/changes') await hold
      return answer
    },
    news: 1,
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().changes.data).toEqual([]))
  const { id, version } = fake.changes.add(wanted.connection, 'a')
  await vi.waitFor(() => expect(store.getState().changes.data).toHaveLength(1))
  hold = new Promise((resolve) => {
    release = resolve
  })
  store.refresh()
  await vi.waitFor(() => expect(store.getState().engine.data).not.toBeNull())
  fake.changes.giveUp(id, version)
  await vi.waitFor(() => expect(store.getState().changes.data).toEqual([]))
  let brought = false
  store.subscribe(() => {
    brought ||= store.getState().changes.data?.length !== 0
  })
  release()
  await new Promise((resolve) => setTimeout(resolve, 50))
  expect(store.getState().changes.data).toEqual([])
  expect(brought).toBe(false)
})

test('news from before a request does not hide its answer', async () => {
  const fake = new FakeEngine()
  let isSent = false // and its event is still on its way
  const store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => (isSent && url === '/v1/changes' ? new Response('[]') : fake.fetch(url, init)),
    news: 100_000,
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().changes.data).toEqual([]))
  fake.changes.add(wanted.connection, 'a')
  fake.volumes.create(wanted)
  await vi.waitFor(() => expect(store.getState().volumes.data).toHaveLength(1)) // so the event before it has come too
  isSent = true
  store.refresh()
  const { data } = store.getState().changes
  await vi.waitFor(() => expect(store.getState().changes.data).not.toBe(data))
  await vi.waitFor(() => expect(store.getState().changes.data).toEqual([]))
  await new Promise((resolve) => setTimeout(resolve, 50))
  expect(store.getState().changes.data).toEqual([])
})

test('a mount that takes long does not bring back what was before a break', async () => {
  const fake = new FakeEngine()
  let release = () => {}
  const hold = new Promise<void>((resolve) => {
    release = resolve
  })
  const store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const answer = await fake.fetch(url, init)
      if (url.endsWith('/mount')) await hold
      return answer
    },
    retryFirst: 5,
    retryMost: 20,
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().volumes.data).toEqual([]))
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  const { id } = await store.createVolume(wanted)
  await store.startTransfer({ sources: [iso], target: usb })
  const mounting = store.mountVolume(id)
  await vi.waitFor(() => expect(store.getState().volumes.data?.[0]?.state).toBe('on'))
  fake.transfers.step(1)
  await vi.waitFor(() => expect(store.getState().transfers.data?.[0]?.bytes.done).toBeGreaterThan(0))

  fake.offline = true
  for (let n = 0; n < 6; n++) fake.transfers.step(1)
  fake.offline = false
  await vi.waitFor(() => expect(store.getState().transfers.data?.[0]?.state).toBe('finished'))
  release()
  await mounting
  expect(store.getState().transfers.data?.[0]?.state).toBe('finished')
})

test('after a break it says so, comes back by itself and reads everything again', async () => {
  const { fake, store } = await open()
  fake.offline = true
  await vi.waitFor(() => expect(store.getState().link.state).toBe('unreachable'))
  expect(store.getState().connections.data).not.toBeNull()
  fake.transfers.create({ sources: [iso], target: usb })
  fake.offline = false
  await vi.waitFor(() => expect(store.getState().link.state).toBe('online'))
  await vi.waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
})

/** A store whose engine can end, after which another program has its port. */
async function withForeigner(answer: Fetch, session = memorySession(), retryFirst = 5) {
  const fake = new FakeEngine()
  const seen: { url: string; init: RequestInit }[] = []
  let taken = false
  const store = new EngineStore({
    session,
    fetch: async (url, init) => {
      if (!taken) return fake.fetch(url, init)
      seen.push({ url, init })
      return answer(url, init)
    },
    retryFirst,
    retryMost: retryFirst,
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().connections.data).not.toBeNull())
  const takeOver = async () => {
    fake.offline = true
    taken = true
    await new Promise((resolve) => setTimeout(resolve)) // the browser reports the end of the stream
  }
  return { fake, store, session, seen, takeOver }
}

const form = { label: 'My server', type: 'sftp', root: '', options: { host: '192.0.2.1', pass: 'secret' } }

test.each([
  ['says yes to everything', async () => new Response('{}')],
  ['invents a proof', async () => new Response(JSON.stringify({ product: 'filebridge', api: 1, proof: 'ab'.repeat(32) }))],
  ['is a web server', async () => new Response('<html>', { status: 404 })],
])('a program on the port of the ended engine that %s gets no token and no password', async (_, answer) => {
  // The user is faster than the next attempt of the page itself.
  const { store, session, seen, takeOver } = await withForeigner(answer, undefined, 60_000)
  await takeOver()
  await expect(store.createConnection(form)).rejects.toMatchObject({ code: 'not_the_engine' })
  expect(store.getState().link).toMatchObject({ state: 'signed_out', ended: true, error: { code: 'not_the_engine' } })
  expect(session.get()).toBeNull()
  await expect(store.createConnection(form)).rejects.toMatchObject({ code: 'unauthorized' })
  expect(seen.length).toBeGreaterThan(0)
  for (const { url, init } of seen) {
    expect(url).toMatch(/^\/v1\/hello\?client=s_\d+&nonce=[0-9a-f]{64}$/)
    expect(init).toMatchObject({ headers: {}, body: null })
  }
})

test('without a click too, the page finds out that another program has answered', async () => {
  const { store, seen, takeOver } = await withForeigner(async () => new Response('{}'))
  await takeOver()
  await vi.waitFor(() => expect(store.getState().link).toMatchObject({ error: { code: 'not_the_engine' } }))
  expect(seen).toHaveLength(1)
})

test('a new engine on the same port does not know the session, and gets no token either', async () => {
  const { store, seen, takeOver } = await withForeigner(new FakeEngine().fetch)
  await takeOver()
  await vi.waitFor(() => expect(store.getState().link).toMatchObject({ state: 'signed_out', ended: true, error: { code: 'unauthorized' } }))
  expect(seen.map(({ url }) => url.replace(/\?.*/, ''))).toEqual(['/v1/hello'])
})

test('an engine that gives no key for the proof is only trusted until the first break', async () => {
  const kept = memorySession()
  const session: SessionStore = {
    get: () => kept.get(),
    set: (next) => kept.set(next && { token: next.token }),
  }
  const { fake, store } = await withForeigner(async () => new Response('{}'), session)
  await store.createConnection({ ...form, options: { host: '192.0.2.1' } })
  fake.offline = true
  fake.offline = false
  await vi.waitFor(() => expect(store.getState().link).toMatchObject({ state: 'signed_out', ended: true }))
})

test('a page that is loaded again asks for the proof first', async () => {
  const { fake, session } = await withForeigner(async () => new Response('{}'))
  const urls: string[] = []
  const store = new EngineStore({
    session,
    fetch: (url, init) => {
      urls.push(url.replace(/\?.*/, ''))
      return fake.fetch(url, init)
    },
  })
  stores.push(store)
  await store.start(null)
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  // One proof is enough for as long as the event stream is open.
  expect(urls).toEqual(['/v1/hello', '/v1/events', '/v1/engine', '/v1/connections', '/v1/transfers', '/v1/volumes', '/v1/changes', '/v1/edits', '/v1/speed', '/v1/pause', '/v1/changes/room', '/v1/shown', '/v1/jobs'])
})

test('a used ticket from the history is not sent again, and costs no session', async () => {
  const session = memorySession()
  const fake = new FakeEngine()
  const store = new EngineStore({ session, fetch: fake.fetch })
  stores.push(store)
  const ticket = fake.ticket()
  await store.start(ticket)
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  await store.start(ticket) // in the same tab
  expect(store.getState().link).toEqual({ state: 'online' })

  const other = new EngineStore({ session: memorySession(), fetch: fake.fetch })
  await other.start(ticket) // in a new one
  expect(other.getState().link).toMatchObject({ state: 'signed_out', error: { message: expect.stringContaining('used in this browser before') } })
  await expect(store.client.engine()).resolves.toMatchObject({ api: 1 })
})

test('a new ticket takes the place of the old session', async () => {
  const { fake, store } = await open()
  await store.start(fake.ticket())
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  expect(store.getState().link).toEqual({ state: 'online' })
})

test('a proof that is late does not end the session that came after it', async () => {
  const fake = new FakeEngine()
  let hold: Promise<void> = Promise.resolve()
  let release = () => {}
  const store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const answer = await fake.fetch(url, init)
      if (url.startsWith('/v1/hello')) await hold
      return answer
    },
    retryFirst: 5,
    retryMost: 5,
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  hold = new Promise((resolve) => {
    release = resolve
  })
  fake.endSessions()
  await new Promise((resolve) => setTimeout(resolve, 20)) // the question about the old session is on its way
  await store.signIn(fake.ticket())
  release()
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  expect(store.getState().link).toEqual({ state: 'online' })
})

test('an attempt that the user asks for tells when it is over', async () => {
  const { fake, store } = await open({ retryMost: 60_000, retryFirst: 60 })
  fake.offline = true
  await vi.waitFor(() => expect(store.getState().link.state).toBe('unreachable'))
  await store.retryNow()
  expect(store.getState().link.state).toBe('unreachable')
  fake.offline = false
  await store.retryNow()
  expect(store.getState().link.state).toBe('online')
})

test('a stream that is silent for long is opened again', async () => {
  let streams = 0
  const fake = new FakeEngine()
  const store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => {
      if (url === '/v1/events') streams++
      return fake.fetch(url, init)
    },
    silence: 20,
    retryFirst: 1,
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(streams).toBeGreaterThan(2))
  expect(store.getState().link.state).toBe('online')
})

/** A store that counts its event streams. */
async function counted(options: Partial<StoreOptions>) {
  const fake = new FakeEngine()
  const streams = { opened: 0, open: 0 }
  const store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => {
      if (url === '/v1/events') {
        streams.opened++
        streams.open++
        init.signal?.addEventListener('abort', () => streams.open--)
      }
      return fake.fetch(url, init)
    },
    retryFirst: 1,
    ...options,
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  return { fake, store, streams }
}

test('a tab without a place for an event stream keeps up all the same, and takes one as soon as it can', async () => {
  let full = true
  const place: typeof withPlace = async (work) => {
    if (!full) await work()
    return !full
  }
  const { fake, store, streams } = await counted({ place, pollEvery: 5 })
  const { id } = fake.transfers.create({ sources: [iso], target: usb })
  await vi.waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  // The buttons work, and their answer is there at once.
  await store.pauseTransfer(id)
  expect(store.getState().transfers.data?.[0]?.state).toBe('paused')
  expect(store.getState().link.state).toBe('online')
  expect(streams.opened).toBe(0)

  fake.offline = true
  await vi.waitFor(() => expect(store.getState().link.state).toBe('unreachable'))
  fake.offline = false
  await vi.waitFor(() => expect(store.getState().link.state).toBe('online'))

  full = false
  await vi.waitFor(() => expect(streams.open).toBe(1))
  await store.resumeTransfer(id)
  fake.transfers.step(1)
  await vi.waitFor(() => expect(store.getState().transfers.data?.[0]?.bytes.done).toBe(64_000_000))
})

test('a tab without an event stream does not ask the user again and again to unlock the store', async () => {
  const fake = new FakeEngine()
  let asked = 0
  const store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => {
      if (url !== '/v1/connections') return fake.fetch(url, init)
      asked++
      if (fake.info.store === 'ready') return fake.fetch(url, init)
      const error = { code: 'store_locked', message: 'the store is locked', retryable: false }
      return Promise.resolve(new Response(JSON.stringify({ error }), { status: 423 }))
    },
    place: async () => false,
    pollEvery: 2,
  })
  stores.push(store)
  fake.info.store = 'locked'
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().connections.error?.code).toBe('store_locked'))
  fake.transfers.create({ sources: [iso], target: usb })
  fake.volumes.create(wanted)
  await vi.waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  await vi.waitFor(() => expect(store.getState().volumes.data).toHaveLength(1))
  await new Promise((resolve) => setTimeout(resolve, 30))
  expect(asked).toBe(1)
  fake.info.store = 'ready'
  await vi.waitFor(() => expect(store.getState().connections.data).not.toBeNull())
})

test('a tab that nobody looks at gives its event stream up until somebody does', async () => {
  const visibility = vi.spyOn(document, 'visibilityState', 'get')
  const show = (state: DocumentVisibilityState) => {
    visibility.mockReturnValue(state)
    document.dispatchEvent(new Event('visibilitychange'))
  }
  try {
    const { fake, store, streams } = await counted({ hidden: 10 })
    show('hidden')
    show('visible') // only for a moment
    await new Promise((resolve) => setTimeout(resolve, 30))
    expect(streams).toEqual({ opened: 1, open: 1 })

    show('hidden')
    await vi.waitFor(() => expect(streams.open).toBe(0))
    fake.transfers.create({ sources: [iso], target: usb })
    await new Promise((resolve) => setTimeout(resolve, 30))
    expect(streams.opened).toBe(1)
    expect(store.getState().link.state).toBe('online')

    show('visible')
    store.refresh() // as main.tsx does
    await vi.waitFor(() => expect(streams).toEqual({ opened: 2, open: 1 }))
    await vi.waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  } finally {
    visibility.mockRestore()
  }
})

test('an engine without events is still used', async () => {
  const fake = new FakeEngine()
  const store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) => fake.fetch(url.replace('/v1/events', '/v1/nothing'), init),
    retryFirst: 5,
    retryMost: 5,
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().transfers.data).toEqual([]))
  fake.transfers.create({ sources: [iso], target: usb })
  await vi.waitFor(() => expect(store.getState().transfers.data).toHaveLength(1))
  expect(store.getState().link.state).toBe('online')
})

test('when the session ends, everything that was read is forgotten', async () => {
  const { fake, store } = await open()
  fake.endSessions()
  await vi.waitFor(() => expect(store.getState().link).toMatchObject({ state: 'signed_out', ended: true }))
  expect(store.getState().connections).toEqual({ data: null, error: null })
})

test('a list that cannot be read is an error and not an empty list', async () => {
  const fake = new FakeEngine()
  let broken = false
  const store = new EngineStore({
    session: memorySession(),
    fetch: (url, init) =>
      broken && url === '/v1/connections' ? Promise.resolve(new Response('oops', { status: 500 })) : fake.fetch(url, init),
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  await vi.waitFor(() => expect(store.getState().connections.data).not.toBeNull())
  broken = true
  store.refresh()
  await vi.waitFor(() => expect(store.getState().connections.error?.code).toBe('bad_answer'))
  expect(store.getState().connections.data?.length).toBeGreaterThan(1)
})

test('connections that are added, changed and deleted here show up at once', async () => {
  const { store } = await open()
  const added = await store.createConnection({
    label: 'Test',
    type: 'webdav',
    root: '',
    options: { url: 'https://example.com' },
  })
  expect(store.getState().connections.data?.at(-1)?.id).toBe(added.id)
  await store.deleteConnection(added.id)
  expect(store.getState().connections.data?.some((c) => c.id === added.id)).toBe(false)
  const changed = await store.changeConnection('c_k3v7m2q9ab4x', { options: { user: 'other', pass: 'new' }, where: 'w_1', same_files: true })
  expect(changed.options['user']).toEqual({ value: 'other' })
  expect(store.getState().connections.data?.find((c) => c.id === changed.id)).toEqual(changed)
  await expect(store.deleteConnection('local')).rejects.toMatchObject({ code: 'bad_request' })
  expect(store.getState().connections.data?.some((c) => c.id === 'local')).toBe(true)
})

test('a connection that is deleted while somebody reads its new sign-in does not come back', async () => {
  const { store } = await open()
  const added = await store.createConnection({ label: 'Test', type: 'webdav', root: '', options: { url: 'https://example.com' } })
  const read = store.client.connection.bind(store.client)
  let goOn = () => {}
  const held = new Promise<void>((resolve) => (goOn = resolve))
  vi.spyOn(store.client, 'connection').mockImplementationOnce(async (id) => {
    const answer = await read(id)
    await held
    return answer
  })
  const saved = store.draftSaved(added.id)
  await store.deleteConnection(added.id)
  goOn()
  await saved
  expect(store.getState().connections.data?.some((c) => c.id === added.id)).toBe(false)
})

test('a late answer does not bring back what was deleted meanwhile, nor an older sign-in', async () => {
  const { fake, store } = await open()
  const list = () => store.getState().connections.data ?? []
  /** The engine has done this, and its answer waits until something else has happened. */
  const late = async <T,>(name: 'createConnection' | 'changeConnection' | 'copyConnection' | 'takeOver', ask: () => Promise<T>, meanwhile: () => Promise<unknown>) => {
    const real = store.client[name].bind(store.client) as (...args: unknown[]) => Promise<never>
    let [goOn, arrive] = [() => {}, () => {}]
    const held = new Promise<void>((resolve) => (goOn = resolve))
    const done = new Promise<void>((resolve) => (arrive = resolve))
    vi.spyOn(store.client, name).mockImplementationOnce(async (...args: unknown[]) => {
      const answer = await real(...args)
      arrive()
      await held
      return answer
    })
    const asked = ask()
    await done
    await meanwhile()
    goOn()
    return asked
  }
  /** Shows what the engine has. */
  const show = async () => {
    store.refresh()
    await vi.waitFor(() => expect(list().map(({ id }) => id)).toEqual(fake.connections.map(({ id }) => id)))
  }

  const preview = await store.client.newImport({ source: 'ssh' })
  const entries = preview.entries.filter(({ suggested }) => suggested).map(({ key }) => ({ key }))
  let deleted = ''
  const imported = await late('takeOver', () => store.takeOver(preview.id, { entries }), async () => {
    await show()
    deleted = fake.connections.at(-1)?.id ?? ''
    await store.deleteConnection(deleted)
  })
  expect(imported.map(({ id }) => id)).toContain(deleted)
  expect(list().map(({ id }) => id)).not.toContain(deleted)

  // Another program has deleted it, so only the list says so.
  const created = await late(
    'createConnection',
    () => store.createConnection({ label: 'Test', type: 'webdav', root: '', options: { url: 'https://example.com' } }),
    async () => {
      await show()
      fake.connections.pop()
      await show()
    },
  )
  expect(list().map(({ id }) => id)).not.toContain(created.id)

  const id = 'c_k3v7m2q9ab4x'
  const copied = await late('copyConnection', () => store.copyConnection(id, { label: 'Copy', root: '/other' }), async () => {
    await show()
    fake.connections.pop()
    await show()
  })
  expect(list().map((each) => each.id)).not.toContain(copied.connection.id)
  await late('changeConnection', () => store.changeConnection(id, { label: 'first' }), () => store.changeConnection(id, { label: 'second' }))
  expect(list().find((c) => c.id === id)?.label).toBe('second')
})

test('a new connection that needs another list waits for nothing else, and is in it whatever happens meanwhile', async () => {
  const fake = new FakeEngine()
  const [transfers, created, lists] = [gate(), gate(), gate()]
  let [holding, late] = [false, false]
  const store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const answer = await fake.fetch(url, init)
      const route = `${init.method} ${url}`
      if (holding && route === 'GET /v1/transfers') await transfers.opened
      if (route === 'POST /v1/connections') await created.pass()
      if (late && route === 'GET /v1/connections') await lists.pass()
      return answer
    },
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  const list = () => (store.getState().connections.data ?? []).map(({ id }) => id)
  await vi.waitFor(() => expect(list()).not.toHaveLength(0))
  await vi.waitFor(() => expect(store.getState().transfers.data).not.toBeNull())

  holding = true
  const asked = store.createConnection({ label: 'Test', type: 'webdav', root: '', options: { url: 'https://example.com' } })
  await created.reached
  store.refresh() // its list arrives before the answer, and its transfers do not
  await vi.waitFor(() => expect(list()).toEqual(fake.connections.map(({ id }) => id)))
  late = true
  created.open()
  await lists.reached
  // The list on its way does not know of this.
  await store.deleteConnection('c_k3v7m2q9ab4x')
  lists.open()
  const { id } = await asked
  expect(list()).toContain(id)
  expect(list()).toEqual(fake.connections.map((c) => c.id))
  transfers.open()
})

test('many who need a new list of the connections at once share it, and one that gets lost says nothing about the next one', async () => {
  const fake = new FakeEngine()
  const [created, lost] = [gate(), gate()]
  let [lists, transfers, breaks] = [0, 0, false]
  const store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const route = `${init.method} ${url}`
      const breaksNow = breaks && route === 'GET /v1/connections'
      if (breaksNow) breaks = false
      const answer = await fake.fetch(url, init)
      if (route === 'GET /v1/connections') lists++
      if (route === 'GET /v1/transfers') transfers++
      if (route === 'POST /v1/connections') await created.pass()
      if (breaksNow) {
        await lost.pass()
        throw new TypeError('the connection has broken off')
      }
      return answer
    },
  })
  stores.push(store)
  await store.signIn(fake.ticket())
  const list = () => (store.getState().connections.data ?? []).map(({ id }) => id)
  const all = () => fake.connections.map(({ id }) => id)
  await vi.waitFor(() => expect(list()).toEqual(all()))
  await vi.waitFor(() => expect(transfers).toBe(1))

  const before = all().length
  const asked = [1, 2, 3, 4].map((n) => store.createConnection({ label: `${n}`, type: 'webdav', root: '', options: { url: `https://${n}.example` } }))
  await vi.waitFor(() => expect(all()).toHaveLength(before + 4))
  store.refresh() // its list arrives before all four answers, so each of them needs another one
  await vi.waitFor(() => expect(list()).toEqual(all()))
  await vi.waitFor(() => expect(transfers).toBe(2))
  lists = 0
  breaks = true
  created.open()
  await lost.reached
  store.refresh()
  await vi.waitFor(() => expect(transfers).toBe(3))
  lost.open()
  await Promise.all(asked)
  expect(store.getState().connections.error).toBeNull()
  expect(list()).toEqual(all())
  expect(lists).toBeLessThan(4)
})

/** A place where an answer waits until the test lets it go on. */
function gate() {
  let [release, reach] = [() => {}, () => {}]
  const opened = new Promise<void>((resolve) => (release = resolve))
  const reached = new Promise<void>((resolve) => (reach = resolve))
  const pass = () => {
    reach()
    return opened
  }
  return { opened, reached, open: () => release(), pass }
}

test('only an error that the user has to solve needs the user', () => {
  const waiting = (retryable: boolean) =>
    ({ state: 'waiting', reason: { code: 'remote_error', message: '', retryable } }) as Transfer
  expect(needsUser(waiting(false))).toBe(true)
  expect(needsUser(waiting(true))).toBe(false)
  expect(needsUser({ ...waiting(false), state: 'active' })).toBe(false)
})

test('when something is back from the trash, the transfer that has deleted it knows', async () => {
  const { fake, store } = await open()
  const of = (id: string) => store.getState().transfers.data?.find((transfer) => transfer.id === id)
  const { id } = await store.startTransfer({ operation: 'delete', sources: [iso] })
  fake.transfers.step(1)
  fake.transfers.step(1)
  await vi.waitFor(() => expect(of(id)).toMatchObject({ state: 'finished', in_trash: 1 }))
  const back = await store.restoreTransfer(id)
  expect(store.getState().transfers.data?.map((transfer) => transfer.id)).toEqual([back.id, id])
  fake.transfers.step(1)
  fake.transfers.step(1)
  // The engine need not send an event for the first one.
  await vi.waitFor(() => expect(of(id)?.in_trash).toBe(0))
})

test('what was deleted for good cannot be put back by the transfer that has deleted it', async () => {
  const { fake, store } = await open()
  const of = (id: string) => store.getState().transfers.data?.find((transfer) => transfer.id === id)
  const downloads = (name: string) => ({ connection: 'local', path: `home/user/Downloads/${name}` })
  const step = () => {
    for (let n = 0; n < 2; n++) fake.transfers.step(1)
  }
  const { id } = await store.startTransfer({ operation: 'delete', sources: [iso, downloads('recording.mkv'), downloads('latest.iso')] })
  step()
  await vi.waitFor(() => expect(of(id)?.in_trash).toBe(3))
  const { entries } = await store.client.trash()
  const [first = '', second = '', third = ''] = entries.map((entry) => entry.id)

  // Nobody sends an event for the first transfer.
  const erase = await store.eraseTrash({ ids: [first] })
  expect(store.getState().transfers.data?.map((transfer) => transfer.id)).toEqual([erase.id, id])
  step()
  await vi.waitFor(() => expect(of(id)?.in_trash).toBe(2))

  // What was under way can come to its end after a cancellation.
  const cancelled = await store.eraseTrash({ ids: [second] })
  fake.transfers.step(1)
  const read = vi.spyOn(store.client, 'transfers')
  await store.cancelTransfer(cancelled.id)
  await vi.waitFor(() => expect(read).toHaveBeenCalled())
  await Promise.all(read.mock.results.map(({ value }) => value))
  expect(of(id)?.in_trash).toBe(2)
  const [entry] = fake.trash.withIds([second])
  if (entry) fake.trash.erase(second, { connection: 'local', path: entry.place }, 1)
  fake.transfers.edit(cancelled.id, () => ({ state: 'done' }))
  await vi.waitFor(() => expect(of(id)?.in_trash).toBe(1))

  fake.trash.setProblem(third, { code: 'path_not_found', message: 'gone', retryable: false })
  expect(await store.forgetTrash({ ids: [third] })).toMatchObject({ removed: 1, entries: [{ id: third }] })
  await vi.waitFor(() => expect(of(id)?.in_trash).toBe(0))
})

test('somebody can wait for the end of a transfer, but not for ever', async () => {
  const { fake, store } = await open()
  const { id } = await store.startTransfer({ operation: 'delete', sources: [iso] })
  const end = whenEnded(store, id, 5_000)
  expect(await whenEnded(store, id, 5)).toBeNull()
  fake.transfers.step(1)
  fake.transfers.step(1)
  expect(await end).toMatchObject({ id, state: 'finished' })
  expect(await whenEnded(store, id, 0)).toMatchObject({ id })

  const away = await store.startTransfer({ operation: 'delete', sources: [{ connection: 'c_z3m5x7c2h6fq', path: 'x' }] })
  const never = whenEnded(store, away.id, 60_000)
  fake.transfers.step(1)
  expect(await never).toBeNull()
})
