import { expect, test } from 'vitest'
import { readEvents, type ServerEvent } from './events'

function stream(...parts: (string | Uint8Array)[]): ReadableStream<Uint8Array> {
  return new ReadableStream({
    start(controller) {
      for (const part of parts) controller.enqueue(typeof part === 'string' ? new TextEncoder().encode(part) : part)
      controller.close()
    },
  })
}

async function all(body: ReadableStream<Uint8Array>): Promise<ServerEvent[]> {
  const events: ServerEvent[] = []
  for await (const event of readEvents(body)) events.push(event)
  return events
}

test('events are read however the bytes are cut', async () => {
  const text = 'id: 7\nevent: transfer\ndata: {"id":"ğ"}\n\n: still here\n\nevent: resync\r\n\r\ndata: a\rdata:b\r\r'
  const expected = [
    { name: 'transfer', data: '{"id":"ğ"}' },
    { name: 'resync', data: '' },
    { name: 'message', data: 'a\nb' },
  ]
  const bytes = new TextEncoder().encode(text)
  // The last CR could be the first half of CR LF, so the reader needs one byte more.
  expect(await all(stream(bytes, '\n'))).toEqual(expected)
  expect(await all(stream(...Array.from(bytes, (byte) => Uint8Array.of(byte)), '\n'))).toEqual(expected)
})

test('an event that was cut off does not count', async () => {
  expect(await all(stream('event: transfer\ndata: {"id"'))).toEqual([])
  expect(await all(stream('event: transfer\ndata: {}\n'))).toEqual([])
})
