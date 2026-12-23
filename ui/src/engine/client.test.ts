import { expect, test, vi } from 'vitest'
import { EngineClient, type Fetch } from './client'
import type { EngineError } from './errors'

function client(answer: () => Response | Promise<Response>, token: string | null = 'fbs_1') {
  const fetch = vi.fn<Fetch>(async () => answer())
  const onRefused = vi.fn<(token: string | null, error: EngineError) => void>()
  return { client: new EngineClient({ fetch, token: () => token, prove: async () => {}, onRefused }), fetch, onRefused }
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })
const refused = { error: { code: 'unauthorized', message: 'no', retryable: false } }

test('the token goes into the header and never into the address', async () => {
  const { client: c, fetch } = client(() => json({}))
  await c.files('c_1/..', 'a b/ç?&=', 'cursor')
  const [url, init] = fetch.mock.calls[0] ?? []
  expect(url).toBe('/v1/connections/c_1%2F../files?path=a+b%2F%C3%A7%3F%26%3D&cursor=cursor')
  expect(init).toMatchObject({ method: 'GET', headers: { Authorization: 'Bearer fbs_1' }, credentials: 'omit', redirect: 'error' })
})

test('signing in sends the ticket in the body and no token', async () => {
  const { client: c, fetch } = client(() => json({ token: 'fbs_2' }, 201))
  await c.signIn({ ticket: 'AB' })
  const [url, init] = fetch.mock.calls[0] ?? []
  expect(url).toBe('/v1/ui/session')
  expect(init?.body).toBe('{"ticket":"AB"}')
  expect(init?.headers).toEqual({ 'Content-Type': 'application/json' })
})

test('an error of the engine keeps its code and its details', async () => {
  const details = { field: 'host' }
  const { client: c } = client(() => json({ error: { code: 'option_invalid', message: 'bad host', retryable: false, details } }, 422))
  await expect(c.engine()).rejects.toMatchObject({ code: 'option_invalid', message: 'bad host', retryable: false, details })
})

test('a refused token is reported, a refused ticket is not', async () => {
  const { client: c, onRefused } = client(() => json(refused, 401))
  await expect(c.signIn({ ticket: 'AB' })).rejects.toMatchObject({ code: 'unauthorized' })
  expect(onRefused).not.toHaveBeenCalled()
  await expect(c.engine()).rejects.toMatchObject({ code: 'unauthorized' })
  expect(onRefused).toHaveBeenCalledWith('fbs_1', expect.objectContaining({ code: 'unauthorized' }))
})

test('no answer means that the engine cannot be reached', async () => {
  const { client: c } = client(() => Promise.reject(new TypeError('Failed to fetch')))
  await expect(c.connections()).rejects.toMatchObject({ code: 'engine_unreachable', retryable: true })
})

test('an answer that is not from the engine is never taken for an empty list', async () => {
  for (const answer of [
    () => new Response('<html>', { status: 200 }),
    () => new Response('[{"id":"c_1"', { status: 200 }),
    () => json({}),
    () => json(null),
    () => new Response('Bad gateway', { status: 502 }),
  ]) {
    await expect(client(answer).client.connections()).rejects.toMatchObject({ code: 'bad_answer' })
  }
})

test('giving up is not an error to show', async () => {
  const { client: c } = client(() => Promise.reject(new DOMException('aborted', 'AbortError')))
  await expect(c.engine()).rejects.toMatchObject({ name: 'AbortError' })
})
