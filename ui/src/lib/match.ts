const marks = /[\u0300-\u036f]/g

/** A text for searching: "Çalışma" and "calisma" are the same, and so are I, İ, ı and i. */
export function fold(text: string): string {
  // Without the marks, the parts of a letter such as が or 각 belong together again. A Σ at the end of a word gets a small letter of its own.
  return text.normalize('NFKD').replace(marks, '').normalize('NFC').toLowerCase().replaceAll('ı', 'i').replaceAll('ς', 'σ')
}

/**
 * Which names fit a text: all that have it somewhere in them, or with * or ? in it, those that it describes as a whole. The
 * engine searches by the same rule, see internal/walk/folder.go, and both have the table match.cases.json for their tests.
 */
export function fitting(text: string): (name: string) => boolean {
  const wanted = fold(text)
  if (!/[*?]/.test(text)) return (name) => fold(name).includes(wanted)
  const pattern = Array.from(wanted)
  return (name) => describes(pattern, Array.from(fold(name)))
}

/** Whether a pattern describes a whole name: * stands for any characters, also none, and ? for one. */
function describes(pattern: readonly string[], name: readonly string[]): boolean {
  let star = -1 // where the last * is
  let after = 0 // what comes after what it stands for
  let p = 0
  for (let n = 0; n < name.length; ) {
    if (pattern[p] === '*') {
      star = p++
      after = n
    } else if (pattern[p] === '?' || pattern[p] === name[n]) {
      p++
      n++
    } else if (star >= 0) {
      // It stands for one more.
      p = star + 1
      n = ++after
    } else return false
  }
  return pattern.slice(p).every((char) => char === '*')
}
