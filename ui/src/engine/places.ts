// A browser opens at most six connections to one address, for all of its tabs together. An event
// stream holds one of them for as long as its page is open, and with six of them no request of any
// tab would get through. So only a few tabs have a stream, and leave the rest for requests.
const most = 3

/**
 * Does the work while this tab has one of the places for an event stream. Returns false without
 * doing it if other tabs have all of them.
 */
export async function withPlace(work: () => Promise<void>): Promise<boolean> {
  // Not every environment has them. Then nobody knows about the other tabs.
  const locks: LockManager | null | undefined = navigator.locks
  if (!locks) {
    await work()
    return true
  }
  for (let n = 1; n <= most; n++) {
    // The browser takes the lock back when the tab closes or crashes.
    const done = await locks.request(`filebridge.stream.${n}`, { ifAvailable: true }, async (lock) => {
      if (lock !== null) await work()
      return lock !== null
    })
    if (done) return true
  }
  return false
}
