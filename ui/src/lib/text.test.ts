import { expect, test } from 'vitest'
import { sentence, visibleText } from './text'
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
})
