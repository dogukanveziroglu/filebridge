import { expect, test } from 'vitest'
import { quoted, sentence, visibleText } from './text'
import cases from './text.cases.json'

// The command line tool has to show the same names in the same way, so the table is made for
// tests in Go too.
test.each(cases)('$name', ({ text, shown }) => {
  expect(visibleText(text)).toBe(shown)
})

test('the sign that stands for damaged text is written out too', () => {
  expect(visibleText('a\ufffdb')).toBe('a\\ufffdb')
})

test('messages of the engine become sentences', () => {
  expect(sentence('the server refused access to "a"')).toBe('The server refused access to "a".')
  expect(sentence('Done.')).toBe('Done.')
  expect(sentence('no\u202e')).toBe('No\\u202e.')
  // A full stop would get into the command that somebody copies.
  expect(sentence('install fuse3, for example with: sudo apt install fuse3')).toBe('Install fuse3, for example with: sudo apt install fuse3')
  expect(sentence('nothing has this name. See: filebridge mounts')).toBe('Nothing has this name. See: filebridge mounts')
  expect(sentence('it is on a disk with: nothing')).toBe('It is on a disk with: nothing')
  expect(sentence('the server says: no')).toBe('The server says: no.')
})

// What fmt.Sprintf writes for %q.
test.each([
  ['a "b" \\ c', String.raw`"a \"b\" \\ c"`],
  ['Shot\u00a010.04\u202fAM.png', String.raw`"Shot\u00a010.04\u202fAM.png"`],
  ['\u0000\u0007\b\f\n\r\t\v\u001f\u007f\u0085', String.raw`"\x00\a\b\f\n\r\t\v\x1f\x7f\u0085"`],
  ['\u{1f468}\u200d\u{1f680} \u{e0001}\ue000', '"\u{1f468}\\u200d\u{1f680} \\U000e0001\\ue000"'],
  ['\u00fc\u0301\u65e5\ufffd', '"\u00fc\u0301\u65e5\ufffd"'],
])('a name is quoted as the engine does it', (name, text) => {
  expect(quoted(name)).toBe(text)
})
