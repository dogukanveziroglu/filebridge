import { expect, test } from 'vitest'
import { isProof, newNonce } from './proof'

// Computed with Go's crypto/hmac, as api.Proof does it.
const key = '000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f'
const nonce = 'a0a1a2a3a4a5a6a7a8a9aaabacadaeafb0b1b2b3b4b5b6b7b8b9babbbcbdbebf'
const host = '127.0.0.1:41733'
const proof = 'a24d93e5cc740c63892fdedd38db56f52487dc1dd92928c549870f97d12a3680'

test('the proof of the engine is taken', async () => {
  expect(await isProof(proof, key, nonce, host)).toBe(true)
})

test('no other proof is taken', async () => {
  const otherKey = key.replace('1f', '1e')
  expect(await isProof(proof, otherKey, nonce, host)).toBe(false)
  expect(await isProof(proof, key, newNonce(), host)).toBe(false)
  expect(await isProof(proof, key, nonce, '127.0.0.1:41734')).toBe(false)
  for (const wrong of ['', proof.slice(2), `${proof}00`, proof.replace(/^../, 'zz'), undefined, null, 7]) {
    expect(await isProof(wrong, key, nonce, host)).toBe(false)
  }
  // Everybody can compute what an empty key gives.
  expect(await isProof(proof, '', nonce, host)).toBe(false)
})

test('every question is a new one', () => {
  expect(newNonce()).toMatch(/^[0-9a-f]{64}$/)
  expect(newNonce()).not.toBe(newNonce())
})
