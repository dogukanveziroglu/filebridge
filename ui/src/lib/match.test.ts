import { expect, test } from 'vitest'
import cases from './match.cases.json'
import { fitting, fold } from './match'

test.each(cases)('$text and $name', ({ text, name, fits }) => {
  expect(fitting(text)(name)).toBe(fits)
})

test('letters that people type for each other are the same', () => {
  for (const text of ['ığdır gezisi', 'IĞDIR GEZİSİ', 'İğdir Gezisi']) expect(fold(text)).toBe('igdir gezisi')
  // The same letter as one character and as two.
  expect(fold('\u00e7')).toBe(fold('c\u0327'))
})

test('a pattern with many stars takes no time', () => {
  expect(fitting(`${'*a'.repeat(40)}*b`)('a'.repeat(250))).toBe(false)
})
