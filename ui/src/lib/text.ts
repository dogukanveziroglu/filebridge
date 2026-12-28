// Names, labels and messages can come from a server that means harm. Characters that change
// the order of the text (so that "gpj.exe" looks like "exe.jpg") or that cannot be seen (so
// that two names look the same) are written out, in the same form as the command line tool
// does it. The two joiners, U+200C and U+200D, stay: some scripts and many emoji need them. The
// last ones are letters and signs that are blank.
const dangerous = /(?![\u200c\u200d])[\p{Cc}\p{Cf}\u2028\u2029\ufffd\u115f\u1160\u3164\uffa0\u2800]/gu

/** Text from outside, safe to show. Everything that is not dangerous stays as it is. */
export function visibleText(text: string): string {
  return text.replace(dangerous, codeOf)
}

function codeOf(char: string): string {
  const code = char.codePointAt(0) ?? 0
  const hex = code.toString(16)
  if (code < 0x80) return `\\x${hex.padStart(2, '0')}`
  return code > 0xffff ? `\\U${hex.padStart(8, '0')}` : `\\u${hex.padStart(4, '0')}`
}

const short: Partial<Record<string, string>> = { '"': '\\"', '\\': '\\\\', '\u0007': '\\a', '\b': '\\b', '\f': '\\f', '\n': '\\n', '\r': '\\r', '\t': '\\t', '\v': '\\v' }

/**
 * A name with its quotes as the engine writes it in a message, to find it there. That has a code also for each space but
 * the ordinary one, such as the narrow one in the names of screenshots.
 */
export function quoted(name: string): string {
  return `"${name.replace(/["\\]|(?! )[\p{C}\p{Z}]/gu, (char) => short[char] ?? codeOf(char))}"`
}

/** Texts with a command at their end. Whoever copies it takes everything up to the end of the line. The command line has the same rule. */
const endsWithCommand = /\b(with|use|see): \S.*$/i

/** A message of the engine as a sentence. Go writes errors in lower case and without a full stop. */
export function sentence(message: string): string {
  const text = visibleText(message.trim())
  const [first = ''] = text
  return first.toUpperCase() + text.slice(first.length) + (/[.!?]$/.test(text) || endsWithCommand.test(text) ? '' : '.')
}
