import { expect, test } from 'vitest'
import cases from '../lib/links.cases.json'
import { linkTerms, untilText } from './links'

// The command line has a test with the same table.
test.each(cases)('what somebody hears before a link is made: $name', ({ offer, ends, terms }) => {
  expect(linkTerms(offer, ends)).toEqual(terms)
})

test('of some links, the last end counts', () => {
  const [early, late] = [{ ends: '2027-01-04T10:30:00' }, { ends: '2027-01-05T09:05:59.5' }]
  expect(untilText([early])).toBe('until 4 January 2027, 10:30')
  expect(untilText([early, late, early])).toBe('until 5 January 2027, 09:05')
  expect(untilText([late, { ends: null }])).toBe('without an end')
})
