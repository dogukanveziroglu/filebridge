import { cleanup, configure } from '@testing-library/react'
import { afterEach, vi } from 'vitest'

// What a test waits for comes after a few milliseconds, but not on a computer that has to do ten
// other things. Both libraries give up after one second.
const patience = 20_000
configure({ asyncUtilTimeout: patience })
const { waitFor } = vi
vi.waitFor = (callback, options) => waitFor(callback, typeof options === 'number' ? options : { timeout: patience, ...options })

afterEach(() => {
  cleanup()
  localStorage.clear()
  sessionStorage.clear()
})

// The click of a test comes at once, and a question leaves out what comes before anybody can have read it. So
// every event is a second late here. The test of that gives its clicks a time of their own.
Object.defineProperty(Event.prototype, 'timeStamp', { configurable: true, get: () => performance.now() + 1000 })

// happy-dom has no popovers. The tests only need to know which ones are shown.
if (!('showPopover' in HTMLElement.prototype)) {
  Object.assign(HTMLElement.prototype, {
    showPopover(this: HTMLElement) {
      this.dataset['shown'] = ''
    },
    hidePopover(this: HTMLElement) {
      delete this.dataset['shown']
    },
  })
}
