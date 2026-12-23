import { expect, test } from 'vitest'
import { addressOf, navigate, reset } from './router'

test('the end of something on another screen does not pull the user back', () => {
  navigate('connections', { add: 'smb' })
  navigate('files', { left: 'local:home' })
  reset('connections')
  expect(window.location.pathname + window.location.search).toBe('/files?left=local%3Ahome')
  expect(addressOf('connections')).toBe('/connections')
})

test('on the screen itself it goes back to the beginning, and the back button skips the old address', () => {
  navigate('files', {})
  navigate('connections', { add: 'smb' })
  const steps = window.history.length
  reset('connections')
  expect(window.location.pathname + window.location.search).toBe('/connections')
  expect(window.history.length).toBe(steps)
})
