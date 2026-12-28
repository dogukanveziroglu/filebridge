/** How long to wait after an attempt without an answer. */
const patience = 5_000

/**
 * Reads something, and tries again a while after an error: no other event would ask for it once more. Call the result when
 * nobody needs it any more.
 */
export function readUntilAnswered(read: (signal: AbortSignal) => Promise<void>): () => void {
  const end = new AbortController()
  let timer: ReturnType<typeof setTimeout> | undefined
  const attempt = () => {
    read(end.signal).catch(() => {
      if (!end.signal.aborted) timer = setTimeout(attempt, patience)
    })
  }
  attempt()
  return () => {
    clearTimeout(timer)
    end.abort()
  }
}
