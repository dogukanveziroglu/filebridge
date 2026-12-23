import { expect, test } from 'vitest'
import { fingerprintGroups, keyTypeName } from './fingerprint'

test('a fingerprint is only split up, never changed', () => {
  const print = 'SHA256:q8Zr1hT0sVwJmP4nXcD7eLkYbU2fGa9oRiN5tM3xWvE'
  const groups = fingerprintGroups(print)
  expect(groups.slice(0, 3)).toEqual(['SHA256:', 'q8Zr', '1hT0'])
  expect(groups.at(-1)).toBe('WvE')
  for (const text of [print, 'unknown', '', 'MD5:16:27:ac:a5', 'no prefix here'])
    expect(fingerprintGroups(text).join('')).toBe(text)
})

test('key types have the names that ssh prints', () => {
  expect(['ssh-ed25519', 'ecdsa-sha2-nistp256', 'rsa-sha2-512', 'ssh-rsa', 'something-new'].map(keyTypeName)).toEqual([
    'ED25519',
    'ECDSA',
    'RSA',
    'RSA',
    'something-new',
  ])
})
