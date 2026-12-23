import { cleanup } from '@testing-library/react'
import { afterEach } from 'vitest'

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
