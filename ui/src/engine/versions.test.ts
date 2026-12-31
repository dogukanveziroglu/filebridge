import { expect, test } from 'vitest'
import cases from '../lib/versions.cases.json'
import type { FileVersions } from './types'
import { versionNotes, whatVersion } from './versions'

// The command line has a test with the same table.
test.each(cases)('what a list of versions says: $name', ({ found, what, notes }) => {
  const list = found as FileVersions
  expect(list.versions.map(whatVersion)).toEqual(what)
  expect(versionNotes(list)).toEqual(notes)
})
