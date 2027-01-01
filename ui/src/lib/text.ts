// Names, labels and messages can come from a server that means harm. Characters that change
// the order of the text (so that "gpj.exe" looks like "exe.jpg") or that cannot be seen (so
// that two names look the same) are written out, in the same form as the command line tool
// does it. The two joiners, U+200C and U+200D, and the signs that choose the look of an emoji,
// U+FE0E and U+FE0F, stay: some scripts and many emoji need them. But no text needs one behind
// the other, except U+200D behind U+FE0F, and with many of them a file can hide a whole program
// between two letters.
const dangerous = remembered(/[\p{Cc}\p{Cf}\p{DI}\u2028\u2029\ufffd\u2800]/u)
const joiners = '\u200c\u200d\ufe0e\ufe0f'

function isDangerous(char: string, before: string): boolean {
  if (!joiners.includes(char)) return dangerous(char)
  return before === '\ufe0f' ? char !== '\u200d' : before !== '' && joiners.includes(before)
}

/**
 * Asks a regular expression about each character only once. WebKit needs 30 µs for every one that is not Latin, which is a second for a text of
 * 64 KB, and the screens show their names again and again.
 */
function remembered(expression: RegExp): (char: string) => boolean {
  const known = new Map<string, boolean>()
  return (char) => {
    const before = known.get(char)
    if (before !== undefined) return before
    if (known.size >= 50_000) known.clear() // a text with everything in it must not stay in the memory
    const is = expression.test(char)
    known.set(char, is)
    return is
  }
}

/** Writes out what is dangerous, except for what `stays`. */
function withCodes(text: string, stays = ''): string {
  if (/^[ -~]*$/.test(text)) return text // as most names are
  let [all, start, at, before] = ['', 0, 0, '']
  for (const char of text) {
    if (isDangerous(char, before) && !stays.includes(char)) {
      all += text.slice(start, at) + codeOf(char)
      start = at + char.length
    }
    at += char.length
    before = char
  }
  return all + text.slice(start)
}

/**
 * As long as a path can be, and longer than a name on any disk or service. But a server can send a name of 250 kB, and a list with some of
 * those in sight would hold up the page for half a minute.
 */
const mostShown = 4096
const nameEnd = 64
const letters = new Intl.Segmenter()

/** The whole text as one line, for the clipboard. A line break in a name must not start another line there. */
export const visibleLine = (text: string): string => withCodes(text)

/** Text from outside, safe to show. Everything that is not dangerous stays as it is, and what is far too long ends with "…". */
export const visibleText = (text: string): string => shortened(text, false)

/** Two names can differ only at the end. Leave room for that in a tooltip and in a question about a file. */
export const visibleName = (name: string): string => shortened(name, true)

function shortened(text: string, keepEnd: boolean): string {
  // One more letter tells where the last one ends, even for an emoji made of several parts.
  const all = visibleLine(text.slice(0, mostShown + 2))
  if (all.length <= mostShown) return all
  if (!keepEnd) return `${all.slice(0, letters.segment(all).containing(mostShown)?.index ?? mostShown)}…`
  // Take both ends from the name itself so that a code is never cut in half. Skip the first letter of the tail:
  // it can begin in the middle of one.
  const end = text.slice(-nameEnd - 1)
  const first = letters.segment(text.slice(0, nameEnd + 2)).containing(nameEnd)?.index ?? nameEnd
  const last = letters.segment(end).containing(0)?.segment.length ?? 1
  return `${visibleLine(text.slice(0, first))}…${visibleLine(end.slice(last))}`
}

/** The same for a text with several lines, however long it is. The ends of the lines and the tabs in it stay what they are. */
export const visibleLines = (text: string): string => withCodes(text.replaceAll('\r\n', '\n'), '\n\t')

const [mostSigns, mostTurns] = [4096, 128]
/** What Unicode has kept for scripts that are written from the right to the left. */
const fromRight = remembered(/[\u0590-\u08ff\ufb1d-\ufdff\ufe70-\ufeff\u{10800}-\u{10fff}\u{1e800}-\u{1efff}]/u)
/** Letters and digits of everybody else. Signs and spaces go along with what is before them. */
const fromLeft = remembered(/[\p{L}\p{N}]/u)
/** Signs that are put over or under the letter before them, and belong to no script of their own. The vowels of Thai and others are not among them. */
const isMark = remembered(/\p{Script=Inherited}/u)
/** No word has so many letters from the right, or so many marks. And so many signs of it are always less than a line. */
const [longWord, partOfWord] = [256, 64]

/**
 * A text in pieces, for boxes of their own. The time that a browser needs for one box grows with the square of its length if the text in it turns
 * around at each letter: 17 seconds for 256 KiB in Chromium, in which the page does nothing else, and WebKit needs that for a tenth of it. So
 * a piece is at most 4,096 signs long, and turns around at most 128 times. It ends with a line, if there is an end in reach.
 * To break a line in the middle of an Arabic word, WebKit works through all of it, so one that has no end is cut before that.
 */
export function inPieces(text: string): string[] {
  const pieces: string[] = []
  let [start, at, signs, turns] = [0, 0, 0, 0]
  let line = { end: 0, signs: 0, turns: 0 }
  let wasRight: boolean | undefined
  let word = 0
  for (const sign of text) {
    if (sign === ' ' || sign === '\n' || sign === '\t') word = 0
    else if (fromRight(sign) || isMark(sign)) word++
    const isRight = fromRight(sign) || (fromLeft(sign) ? false : wasRight)
    const isTurn = isRight !== wasRight
    const limit = word > longWord && !isMark(sign) ? partOfWord : mostSigns
    const beforeTurn = isTurn ? mostTurns : Infinity
    // Taking off a line need not take off a single turn, so check what is left before adding the next sign.
    while (signs >= limit || turns >= beforeTurn) {
      const last = line.end > start ? line : { end: at, signs, turns }
      pieces.push(text.slice(start, last.end))
      start = last.end
      signs -= last.signs
      turns -= last.turns
    }
    at += sign.length
    signs++
    if (isTurn) turns++
    wasRight = isRight
    if (sign === '\n') line = { end: at, signs, turns }
  }
  if (start < text.length) pieces.push(text.slice(start))
  return pieces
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
