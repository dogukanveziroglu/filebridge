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
