/** "ssh-ed25519" as "ED25519", the way ssh and most servers print it. */
export function keyTypeName(type: string): string {
  if (type.includes('ed25519')) return 'ED25519'
  if (type.startsWith('ecdsa')) return 'ECDSA'
  if (type.includes('rsa')) return 'RSA'
  return type
}

/** The SHA-256 of a certificate, "AB:CD:EF:…", in groups of four bytes. The parts joined again are the fingerprint. */
export function certificateGroups(fingerprint: string): string[] {
  return fingerprint.match(/.{1,12}/gsu) ?? []
}

/**
 * A fingerprint in groups of four, because nobody can compare 43 letters in one go. The parts
 * joined again are the fingerprint.
 */
export function fingerprintGroups(fingerprint: string): string[] {
  const [, prefix = '', rest = ''] = /^([A-Za-z0-9-]+:)?(.*)$/su.exec(fingerprint) ?? []
  const groups = rest.match(/.{1,4}/gsu) ?? []
  return prefix ? [prefix, ...groups] : groups
}
