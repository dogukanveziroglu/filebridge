import { expect, test, vi } from 'vitest'
import { markUsed, tabSession, takeTicket, wasUsed } from './session'

function address(hash: string) {
  return { hash, pathname: '/files', search: '?left=local' }
}

test('the ticket is taken out of the address at once', () => {
  const history = { replaceState: vi.fn<History['replaceState']>() }
  expect(takeTicket(address('#ticket=AB%2BC'), history)).toBe('AB+C')
  expect(history.replaceState).toHaveBeenCalledWith(null, '', '/files?left=local')
})

test('other addresses stay as they are', () => {
  const history = { replaceState: vi.fn<History['replaceState']>() }
  for (const hash of ['', '#', '#ticket=', '#other=1', '#ticket=a&b=c']) {
    expect(takeTicket(address(hash), history)).toBeNull()
  }
  expect(history.replaceState).not.toHaveBeenCalled()
})

test('the session lives in the session storage only', () => {
  const session = { client: 's_1', token: 'fbs_1', proof_key: 'ab' }
  tabSession.set(session)
  expect(tabSession.get()).toEqual(session)
  expect(JSON.stringify(localStorage)).not.toContain('fbs_1')
  expect(document.cookie).toBe('')
  tabSession.set(null)
  expect(tabSession.get()).toBeNull()
})

test.each(['fbs_1', '{}', '[]', '7'])('a stored session that makes no sense is none: %s', (text) => {
  sessionStorage.setItem('filebridge.session', text)
  expect(tabSession.get()).toBeNull()
})

test('used tickets are known to all tabs, and only as hashes', async () => {
  for (let n = 0; n < 101; n++) await markUsed(`T-${n}`)
  expect(await wasUsed('T-100')).toBe(true)
  expect(await wasUsed('T-1')).toBe(true)
  expect(await wasUsed('T-0')).toBe(false) // the oldest one made room
  expect(await wasUsed('T-101')).toBe(false)
  expect(localStorage.getItem('filebridge.tickets')).not.toContain('T-')
})
