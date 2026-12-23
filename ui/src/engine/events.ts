/** One event of GET /v1/events. */
export interface ServerEvent {
  name: string
  data: string
}

/**
 * Reads server-sent events from an answer. EventSource cannot do it, because it does not send
 * the session token. `onBytes` is called for everything that arrives, comments included.
 */
export async function* readEvents(
  body: ReadableStream<Uint8Array>,
  onBytes: () => void = () => {},
): AsyncGenerator<ServerEvent> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let rest = ''
  let name = ''
  let data: string[] = []
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) return // an event without its empty line is not complete and does not count
      onBytes()
      rest += decoder.decode(value, { stream: true })
      // A CR at the very end can be the first half of CR LF.
      const lines = rest.split(/\r\n|\n|\r(?!$)/)
      rest = lines.pop() ?? ''
      for (const line of lines) {
        if (line === '') {
          if (name || data.length) yield { name: name || 'message', data: data.join('\n') }
          name = ''
          data = []
        } else if (line.startsWith('event:')) {
          name = fieldValue(line)
        } else if (line.startsWith('data:')) {
          data.push(fieldValue(line))
        }
        // "id" and "retry" are not used: after a break the store reads everything again.
      }
    }
  } finally {
    reader.cancel().catch(() => {}) // it fails when the stream has broken, which is known by now
  }
}

function fieldValue(line: string): string {
  const value = line.slice(line.indexOf(':') + 1)
  return value.startsWith(' ') ? value.slice(1) : value
}
