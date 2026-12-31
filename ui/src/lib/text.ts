// Names, labels and messages can come from a server that means harm. Characters that change
// the order of the text (so that "gpj.exe" looks like "exe.jpg") or that cannot be seen (so
// that two names look the same) are written out, in the same form as the command line tool
// does it. The two joiners, U+200C and U+200D, and the signs that choose the look of an emoji,
// U+FE0E and U+FE0F, stay: some scripts and many emoji need them. But no text needs one behind
// the other, except U+200D behind U+FE0F, and with many of them a file can hide a whole program
// between two letters.
const dangerous =
  /(?!\u200c|\u200d|\ufe0e|\ufe0f)[\p{Cc}\p{Cf}\p{DI}\u2028\u2029\ufffd\u2800]|(?<=\u200c|\u200d|\ufe0e)(?:\u200c|\u200d|\ufe0e|\ufe0f)|(?<=\ufe0f)(?:\u200c|\ufe0e|\ufe0f)/gu

/** Text from outside, safe to show. Everything that is not dangerous stays as it is. */
export function visibleText(text: string): string {
  return text.replace(dangerous, codeOf)
}

/** visibleText for a text with several lines. The ends of the lines and the tabs in it stay what they are. */
export function visibleLines(text: string): string {
  return text.replaceAll('\r\n', '\n').replace(dangerous, (char) => (char === '\n' || char === '\t' ? char : codeOf(char)))
}

/**
 * A text in pieces, for boxes of their own. The time that a browser needs for one box grows with the square of its length if the text in it turns
 * around at each letter: 17 seconds for 256 KiB, in which the page does nothing else. A piece ends with a line, if there is an end in reach.
 */
export const inPieces = (text: string): string[] => text.match(/.{0,4095}\n|.{1,4096}/gsu) ?? []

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
