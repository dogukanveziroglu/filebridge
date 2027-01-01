/** Like a password made by the engine, with five bits from each random byte. Hyphens are part of the passphrase. */
export function newPassword(): string {
  const alphabet = '23456789ABCDEFGHJKLMNPQRSTUVWXYZ'
  const letters = Array.from(crypto.getRandomValues(new Uint8Array(25)), (byte) => alphabet.charAt(byte & 31))
  return Array.from({ length: 5 }, (_, n) => letters.slice(n * 5, (n + 1) * 5).join('')).join('-')
}
