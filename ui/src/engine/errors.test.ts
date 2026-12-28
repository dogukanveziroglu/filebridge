import { expect, test } from 'vitest'
import room from '../../../internal/queue/room.go?raw'
import engine from '../../../internal/rcl/errors.go?raw'
import relocation from '../../../internal/rcl/transfer/relocate.go?raw'
import { errorTitle, givesNoFiles, noFilesText, roomText, waitsText } from './errors'

test('the engine still has the words by which a server without files is known', () => {
  expect(engine).toContain(noFilesText)
  const error = { code: 'remote_error', message: `the sign-in has worked, but this server ${noFilesText}` }
  expect(givesNoFiles(error)).toBe(true)
  expect(givesNoFiles({ ...error, details: { connection: 'c_gate' } })).toBe(false)
  expect(givesNoFiles({ ...error, code: 'remote_denied' })).toBe(false)
})

test('a server that has answered is not said to be silent when the engine only waits for the last request', () => {
  expect(relocation).toContain(`"${waitsText}two minutes, because `)
  const error = { code: 'remote_timeout', message: `${waitsText}two minutes, because the service can still be at work on the last request` }
  expect(errorTitle(error)).toBe('Waiting for the last request')
  expect(errorTitle({ ...error, message: 'no answer after 30 seconds' })).toBe('The server did not answer in time')
})

test('a folder that waits for others is not said to be in use', () => {
  expect(room).toContain(roomText)
  expect(errorTitle({ code: 'in_use', message: `"photos"${roomText}filebridge works with at most 500,000 files` })).toBe('Waiting for other large folders')
  expect(errorTitle({ code: 'in_use', message: 'another transfer still works with "photos"' })).toBe('It is still in use')
})
