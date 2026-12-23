import { describe, expect, test } from 'vitest'
import type { Code, Connection, Details, ErrorPayload, ItemState, Transfer, TransferState } from '../../engine/types'
import { emptyText, filterNamed, filtersFor } from './filters'
import { aTransfer, anItem } from './samples'
import {
  conflictText,
  folderOf,
  itemReason,
  itemStatus,
  needsALook,
  numbersOf,
  originOf,
  placeName,
  problemsOf,
  progressOf,
  reasonOf,
  statusOf,
  timeOf,
  titleOf,
  verifiedText,
} from './words'

const files = (total: number, done: number, skipped = 0, failed = 0) => ({ total, done, skipped, failed })
const running = (change: Partial<Transfer> = {}) =>
  aTransfer({ state: 'active', finished_at: null, files: files(10, 4), bytes: { total: 1000, done: 480 }, ...change })
const reason = (code: Code, retryable = false): ErrorPayload => ({ code, message: 'some reason', retryable })

describe('the state of a transfer', () => {
  test.each<[string, string, Transfer]>([
    ['accent', 'Copying', running()],
    ['accent', 'Copying', running({ scanned: false })],
    ['accent', 'Reading folders', running({ scanned: false, files: files(0, 0) })],
    ['warn', 'Waiting', running({ state: 'waiting', reason: reason('remote_unreachable', true) })],
    ['warn', 'Waiting', running({ state: 'waiting' })],
    ['danger', 'Needs you', running({ state: 'waiting', reason: reason('trust_required') })],
    ['danger', 'Needs you', running({ state: 'waiting', reason: reason('remote_auth_failed') })],
    ['neutral', 'Paused', running({ state: 'paused' })],
    ['neutral', 'Cancelled', aTransfer({ state: 'cancelled', files: files(2, 1) })],
    ['ok', 'Copied', aTransfer()],
    ['danger', 'Not complete', aTransfer({ files: files(3, 2, 0, 1) })],
    ['danger', 'Nothing was copied', aTransfer({ files: files(3, 0, 1, 2) })],
    ['warn', 'Copied, with warnings', aTransfer({ warnings: ['the copy has another name'] })],
    ['warn', 'Ended with warnings', aTransfer({ warnings: ['the copy has another name'], files: files(0, 0) })],
    ['neutral', 'Copied, some skipped', aTransfer({ files: files(3, 2, 1) })],
    ['neutral', 'All skipped', aTransfer({ files: files(3, 0, 3) })],
    ['neutral', 'Nothing to copy', aTransfer({ files: files(0, 0) })],
  ])('%s: %s', (tone, text, transfer) => {
    expect(statusOf(transfer)).toMatchObject({ tone, text })
  })

  test('it sounds like success only when every file has arrived', () => {
    const states: TransferState[] = ['active', 'waiting', 'paused', 'finished', 'cancelled']
    let successes = 0
    for (const state of [...states, 'dreaming' as TransferState]) {
      for (const scanned of [true, false]) {
        for (const warnings of [[], ['w']]) {
          for (const total of [0, 1, 2, 3]) {
            for (const done of [0, 1, 2]) {
              for (const skipped of [0, 1]) {
                for (const failed of [0, 1]) {
                  const transfer = aTransfer({ state, scanned, warnings, files: files(total, done, skipped, failed) })
                  const good = state === 'finished' && scanned && warnings.length === 0 && failed === 0 && total > 0 && done === total
                  const { tone, text } = statusOf(transfer)
                  // More files than there are is not possible, except with an error in the engine.
                  if (done + skipped + failed > total) continue
                  expect({ transfer, ok: tone === 'ok' }).toEqual({ transfer, ok: good })
                  expect(text === 'Copied').toBe(good)
                  if (good) successes++
                }
              }
            }
          }
        }
      }
    }
    expect(successes).toBe(2)
  })

  test('a finished transfer that has not looked at everything is not complete', () => {
    expect(statusOf(aTransfer({ scanned: false }))).toMatchObject({ tone: 'danger', text: 'Not complete' })
    expect(statusOf(aTransfer({ files: files(3, 2) }))).toMatchObject({ tone: 'danger', text: 'Not complete' })
    expect(statusOf(aTransfer({ files: files(3, 2), warnings: ['w'] })).text).toBe('Not complete')
    expect(needsALook(aTransfer({ files: files(3, 2) }))).toBe(true)
    expect(needsALook(running())).toBe(false)
    expect(needsALook(aTransfer())).toBe(false)
  })

  test('a state that is not known yet is shown as it is', () => {
    expect(statusOf(aTransfer({ state: 'dreaming\u202e' as TransferState }))).toMatchObject({
      tone: 'warn',
      text: String.raw`Unknown state "dreaming\u202e"`,
    })
  })
})

test('what went wrong is counted, the worst first', () => {
  const texts = (transfer: Transfer) => problemsOf(transfer).map(({ text }) => text)
  expect(texts(aTransfer({ files: files(3000, 10, 1, 2400), warnings: ['a'] }))).toEqual(['2,400 failed', '1 warning', '1 skipped'])
  expect(texts(aTransfer({ warnings: ['a', 'b'] }))).toEqual(['2 warnings'])
  expect(texts(aTransfer())).toEqual([])
})

describe('the numbers', () => {
  test.each<[string, Transfer]>([
    ['48%, 4 of 10 files, 480 B of 1.00 kB, 12.0 MB/s, about 2 min left', running({ speed: 12_000_000, eta: 118 })],
    ['48%, 4 of 10 files, 480 B of 1.00 kB, 12.0 MB/s, a few seconds left', running({ speed: 12_000_000, eta: 0 })],
    // A speed of 0 means that it is not known.
    ['48%, 4 of 10 files, 480 B of 1.00 kB', running()],
    // While folders are read, the rest is not known, whatever the engine says about the time.
    ['4 of 10 files found so far, 480 B of 1.00 kB, 1.00 kB/s', running({ scanned: false, speed: 1000, eta: 1 })],
    ['', running({ scanned: false, files: files(0, 0), bytes: { total: 0, done: 0 } })],
    ['48%, 4 of 10 files, 480 B of 1.00 kB', running({ state: 'paused', speed: 1000, eta: 3 })],
    ['48%, 4 of 10 files, 480 B of 1.00 kB', running({ state: 'waiting', speed: 1000, eta: 3 })],
    ['2 files, 3.00 MB', aTransfer()],
    ['1 file, 3.00 MB', aTransfer({ files: files(1, 1) })],
    ['2 of 3 files, 2.00 MB of 3.00 MB', aTransfer({ files: files(3, 2, 0, 1), bytes: { total: 3_000_000, done: 2_000_000 } })],
    // Both sizes would read the same, as if everything was there.
    ['2,393 of 2,400 files', aTransfer({ files: files(2400, 2393, 2, 5), bytes: { total: 11_600_001_000, done: 11_600_000_000 } })],
    ['1 of 2 files, 1.00 MB of 3.00 MB', aTransfer({ state: 'cancelled', files: files(2, 1), bytes: { total: 3_000_000, done: 1_000_000 } })],
    ['1 of 1 file found', aTransfer({ state: 'cancelled', scanned: false, files: files(1, 1) })],
  ])('%s', (text, transfer) => {
    expect(numbersOf(transfer).join(', ')).toBe(text)
  })

  test('the progress is full only when no file is left', () => {
    expect(progressOf(running())).toBe(0.48)
    expect(progressOf(running({ bytes: { total: 1000, done: 1000 } }))).toBe(0.99)
    expect(progressOf(running({ files: files(10, 9, 0, 1), bytes: { total: 1000, done: 1000 } }))).toBe(0.99)
    expect(progressOf(running({ files: files(10, 10), bytes: { total: 1000, done: 1000 } }))).toBe(1)
  })

  test('files without bytes count one by one', () => {
    expect(progressOf(running({ bytes: { total: 0, done: 0 } }))).toBe(0.4)
  })

  test('without a total there is no progress', () => {
    expect(progressOf(running({ scanned: false }))).toBeNull()
    expect(progressOf(running({ files: files(0, 0), bytes: { total: 0, done: 0 } }))).toBeNull()
  })
})

describe('why a transfer waits', () => {
  const waiting = (code: Code, retryable = false) => reasonOf(running({ state: 'waiting', reason: reason(code, retryable) }))
  test.each<[Code, boolean, string, string]>([
    ['remote_unreachable', true, 'The server cannot be reached', 'It goes on by itself when this is over.'],
    ['remote_auth_failed', false, 'The server refused the sign-in', 'If the password was changed at the server, enter the new one under Connections, with “Change the sign-in”. Then the transfer goes on by itself.'],
    ['trust_required', false, 'The server key needs your approval', 'Look at the server key and decide whether you trust it.'],
    ['store_locked', false, 'The connections are locked', 'Unlock the connections, then try again.'],
    ['remote_denied', false, 'Access was refused', 'It does not go on by itself. Solve the problem, then try again.'],
  ])('%s', (code, retryable, title, next) => {
    expect(waiting(code, retryable)).toEqual({ title, message: 'Some reason.', next })
  })

  test('a key that has changed is not taken for a new server', () => {
    const challenge = { id: 'ch', address: '192.0.2.10:22', key_type: 'ssh-ed25519', fingerprint: 'SHA256:b', expires_at: '' }
    const title = (details: Details) =>
      reasonOf(running({ state: 'waiting', reason: { ...reason('trust_required'), details } }))?.title
    expect(title({ challenge })).toBe('The server key needs your approval')
    expect(title({ challenge: { ...challenge, old_fingerprint: 'SHA256:a' } })).toBe('The key of this server has changed')
  })

  test('a code that is not known yet still has its message', () => {
    expect(waiting('moon_phase' as Code)).toMatchObject({ title: 'Something went wrong', message: 'Some reason.' })
  })

  test('without a reason it says that, and other states have none', () => {
    expect(reasonOf(running({ state: 'waiting' }))?.title).toBe('The engine gave no reason')
    expect(reasonOf(running({ reason: reason('remote_error') }))).toBeNull()
  })
})

describe('names', () => {
  const connection = (id: string, label: string): Connection => ({ id, label, type: 'sftp', root: '', options: {}, built_in: false, created_at: null })
  const connections = [connection('local', 'This computer'), connection('c_1', 'Backup server')]
  const from = (...paths: string[]) => aTransfer({ sources: paths.map((path) => ({ connection: 'local', path })) })

  test('what is copied', () => {
    expect(titleOf(from('a/b.txt'), connections)).toBe('b.txt')
    expect(titleOf(from('a/b.txt', 'c'), connections)).toBe('b.txt and c')
    expect(titleOf(from('a', 'b', 'c'), connections)).toBe('a and 2 others')
    expect(titleOf(from(''), connections)).toBe('This computer')
  })

  test('where it comes from', () => {
    expect(originOf(from('a/b/c.txt', 'a/b/d.txt'), connections)).toBe('This computer: a/b')
    expect(originOf(from('a/b/c.txt', 'a/bc/d.txt'), connections)).toBe('This computer: a')
    expect(originOf(from('a.txt', 'b/c.txt'), connections)).toBe('This computer')
    const two = aTransfer({ sources: [{ connection: 'local', path: 'a' }, { connection: 'c_1', path: 'a' }] })
    expect(originOf(two, connections)).toBe('2 connections')
  })

  test('a connection that is not known is not left out', () => {
    expect(placeName({ connection: 'c_1', path: '' }, connections)).toBe('Backup server')
    expect(placeName({ connection: 'c_2', path: 'x/y' }, connections)).toBe('Unknown connection: x/y')
    expect(placeName({ connection: 'c_1', path: 'x' }, null)).toBe('Unknown connection: x')
  })

  test('the folder of a file begins at the folder that was chosen', () => {
    const at = (path: string) => anItem({ source: { connection: 'local', path } })
    expect(folderOf(at('a/b/c/d.txt'), from('a/b'))).toBe('b/c')
    expect(folderOf(at('a/b/d.txt'), from('a/b/d.txt'))).toBe('')
    expect(folderOf(at('b/d.txt'), from('b'))).toBe('b')
    expect(folderOf(at('a/bc/d.txt'), from('a/b'))).toBe('a/bc') // "a/b" is another folder
    expect(folderOf(at('a/d.txt'), from(''))).toBe('a')
  })
})

describe('the state of a file', () => {
  test.each<[string, string, Parameters<typeof anItem>[0]]>([
    ['neutral', 'Queued', { state: 'queued' }],
    ['accent', 'Copying 50%', { state: 'copying', bytes: 1_000_000 }],
    ['accent', 'Copying 99%', { state: 'copying' }],
    ['accent', 'Copying', { state: 'copying', size: null }],
    ['accent', 'Checking the copy', { state: 'verifying' }],
    ['accent', 'Putting it in place', { state: 'committing' }],
    ['ok', 'Copied', {}],
    ['ok', 'Copied as "a (2).pdf"', { target: { connection: 'c_1', path: 'photos/a (2).pdf' } }],
    ['warn', 'Copied, not verified', { verified: '' }],
    ['warn', 'Copied, not verified', { verified: 'size_only' }],
    ['warn', 'Copied, not verified', { verified: 'hash:' }],
    ['neutral', 'Skipped', { state: 'skipped' }],
    ['danger', 'Failed', { state: 'failed' }],
    ['neutral', 'Not copied', { state: 'cancelled' }],
    ['warn', 'Unknown state "needs_decision"', { state: 'needs_decision' as ItemState }],
  ])('%s: %s', (tone, text, change) => {
    expect(itemStatus(anItem(change))).toMatchObject({ tone, text })
  })

  test('how it was verified', () => {
    const verified = (text: string) => verifiedText(anItem({ verified: text }))
    expect(verified('hash:sha256')).toBe('Same checksum (SHA-256)')
    expect(verified('hash:quickxor')).toBe('Same checksum (quickxor)')
    expect(verified('readback')).toBe('Read back and compared')
    expect(verified('')).toBe('Not verified')
    expect(verified('size_only')).toBe('Only the size was compared')
    expect(verified('luck')).toBe('Unknown check "luck"')
    expect(verifiedText(anItem({ state: 'verifying', verified: 'readback' }))).toBe('–')
  })

  test('why it was skipped or has failed', () => {
    const error: ErrorPayload = { code: 'remote_denied', message: 'the server refused to write "a.pdf"', retryable: false }
    const skip = aTransfer({ on_conflict: 'skip' })
    expect(itemReason(anItem({ state: 'failed', error }), aTransfer())).toBe('Access was refused. The server refused to write "a.pdf".')
    expect(itemReason(anItem({ state: 'failed', error }), aTransfer(), true)).toBe('The server refused to write "a.pdf".')
    expect(itemReason(anItem({ state: 'skipped', error: { ...error, message: 'symbolic links are not copied' } }), skip, true)).toBe('Symbolic links are not copied.')
    const there: ErrorPayload = { code: 'bad_request', message: '"a.pdf" exists already at the target', retryable: false }
    expect(itemReason(anItem({ state: 'skipped', error: there }), skip)).toBe('"a.pdf" exists already at the target.')
    expect(itemReason(anItem({ state: 'skipped' }), skip)).toBe('A file with this name is there already.')
    expect(itemReason(anItem({ state: 'skipped' }), aTransfer())).toBe('The engine gave no reason.')
    expect(itemReason(anItem({ state: 'failed' }), skip)).toBe('The engine gave no reason.')
    expect(itemReason(anItem(), skip)).toBeNull()
  })
})

test('the rule for existing names, and the time', () => {
  expect(conflictText('keep_both')).toBe('Keep both: the new file gets a number')
  expect(conflictText('skip')).toBe('Skip the file')
  expect(conflictText('replace')).toBe('Unknown rule "replace"')
  expect(timeOf(aTransfer())).toMatch(/^2026-01-0\d \d\d:\d5$/)
  expect(timeOf(running())).toMatch(/^started 2026-01-0\d \d\d:\d4$/)
})

describe('the filters', () => {
  test('which ones there are depends on the state, but the present one stays', () => {
    expect(filtersFor(running(), 'all')).toEqual(['all', 'failed', 'skipped', 'copied', 'running', 'queued'])
    expect(filtersFor(aTransfer(), 'all')).toEqual(['all', 'failed', 'skipped', 'copied'])
    expect(filtersFor(aTransfer(), 'queued')).toEqual(['all', 'failed', 'skipped', 'copied', 'queued'])
    expect(filtersFor(aTransfer({ state: 'cancelled' }), 'all')).toContain('cancelled')
  })

  test('a name from the address can be anything', () => {
    expect(filterNamed('failed')).toBe('failed')
    expect(filterNamed('constructor')).toBe('all')
    expect(filterNamed(null)).toBe('all')
  })

  test('folders that were not read are not called empty', () => {
    expect(emptyText('all', aTransfer())).toBe('There are no files in this transfer')
    expect(emptyText('all', running({ scanned: false }))).toBe('No files found so far')
    expect(emptyText('all', aTransfer({ state: 'cancelled', scanned: false }))).toBe('The folders were not read, so no files are known')
    expect(emptyText('failed', running())).toBe('No file has failed so far')
    expect(emptyText('failed', aTransfer())).toBe('No file has failed')
    expect(emptyText('cancelled', aTransfer({ state: 'cancelled', scanned: false }))).toContain('nobody knows')
  })
})
