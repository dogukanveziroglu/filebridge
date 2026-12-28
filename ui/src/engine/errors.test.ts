import { expect, test } from 'vitest'
import engine from '../../../internal/rcl/errors.go?raw'
import { givesNoFiles, noFilesText } from './errors'

test('the engine still has the words by which a server without files is known', () => {
  expect(engine).toContain(noFilesText)
  const error = { code: 'remote_error', message: `the sign-in has worked, but this server ${noFilesText}` }
  expect(givesNoFiles(error)).toBe(true)
  expect(givesNoFiles({ ...error, details: { connection: 'c_gate' } })).toBe(false)
  expect(givesNoFiles({ ...error, code: 'remote_denied' })).toBe(false)
})
