import { fromHex, toHex } from '../lib/hex'

// When the engine has ended, any program on this computer can take its port. The page would
// not notice, and would send it the token and everything that the user types. So the engine
// proves that it still is the one that this page has signed in to: it answers a random number
// with an HMAC, made with a key that only the two of them know. See "Proof of identity" in
// docs/design/engine.md.

const thirtyTwoBytes = /^[0-9a-f]{64}$/

export function newNonce(): string {
  return toHex(crypto.getRandomValues(new Uint8Array(32)))
}

/** Whether `proof` answers `nonce`. `host` is the address that the page has asked. */
export async function isProof(proof: unknown, proofKey: string, nonce: string, host: string): Promise<boolean> {
  // Anybody could compute a proof that was made with an empty key.
  if (typeof proof !== 'string' || !thirtyTwoBytes.test(proof) || !thirtyTwoBytes.test(proofKey)) return false
  const hmac = { name: 'HMAC', hash: 'SHA-256' }
  const key = await crypto.subtle.importKey('raw', fromHex(proofKey), hmac, false, ['verify'])
  const question = new TextEncoder().encode(`filebridge-hello-v1\n${nonce}\n${host}`)
  return crypto.subtle.verify('HMAC', key, fromHex(proof), question)
}
