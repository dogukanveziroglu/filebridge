import { describe, expect, test } from 'vitest'
import type { Code, Connection, Details, ErrorPayload, ItemState, Transfer, TransferState } from '../../engine/types'
import { emptyText, filterNamed, filters, filtersFor } from './filters'
import { aDelete, aMove, anErase, anItem, aRename, aReplacing, aRestore, aTransfer, counts as files } from './samples'
import {
  cancelText,
  conflictText,
  folderOf,
  itemReason,
  itemStatus,
  needsALook,
  numbersOf,
  originOf,
  pauseNote,
  placeName,
  problemsOf,
  progressOf,
  reasonOf,
  routeOf,
  statusOf,
  timeOf,
  titleOf,
  verifiedText,
} from './words'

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

  test('what is missing at the target comes back by itself, or somebody has taken it away', () => {
    const next = 'It goes on by itself when that is back. If you have taken it away yourself, pause the transfer and resume it.'
    expect(waiting('path_not_found')).toEqual({ title: 'Something is missing at the target', message: 'Some reason.', next })
    expect(reasonOf(aDelete({ state: 'waiting', reason: reason('path_not_found') }))?.title).toBe('It does not exist')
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
    expect(itemStatus(anItem(change), aTransfer())).toMatchObject({ tone, text })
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

describe('a copy that replaces files', () => {
  const update = (change: Partial<Transfer>) => aTransfer({ on_conflict: 'update', ...change })
  const unchanged = 9_988

  test.each<[string, string, Transfer]>([
    ['ok', 'Copied', aReplacing()],
    // A good nightly update is no failure, and nothing is missing.
    ['ok', 'Copied', update({ files: files(12, 12, 0, 0, { unchanged }) })],
    ['ok', 'Everything was up to date', update({ files: files(0, 0, 0, 0, { unchanged }) })],
    ['neutral', 'Up to date, some skipped', update({ files: files(1, 0, 1, 0, { unchanged }) })],
    ['warn', 'Ended with warnings', update({ files: files(2, 0, 2, 0, { unchanged }), warnings: ['w'] })],
    ['danger', 'Not complete', update({ files: files(12, 11, 0, 1, { unchanged }) })],
    ['danger', 'Not complete', update({ files: files(0, 0, 0, 0, { unchanged }), scanned: false })],
    ['neutral', 'Nothing to copy', update({ files: files(0, 0) })],
  ])('%s: %s', (tone, text, transfer) => {
    expect(statusOf(transfer)).toMatchObject({ tone, text })
  })

  test('the numbers say what was replaced, and what was left alone', () => {
    const numbers = (transfer: Transfer) => numbersOf(transfer).join(', ')
    expect(numbers(aReplacing())).toBe('12 files, 9 replaced, 3.00 MB')
    expect(numbers(update({ files: files(12, 12, 0, 0, { replaced: 9, unchanged }) }))).toBe('12 files, 9 replaced, 9,988 unchanged, 3.00 MB')
    const nothing = { bytes: { total: 0, done: 0 }, files: files(0, 0, 0, 0, { unchanged }) }
    expect(numbers(update(nothing))).toBe('9,988 files unchanged')
    expect(numbers(update({ ...nothing, files: files(0, 0, 0, 0, { unchanged: 1 }) }))).toBe('1 file unchanged')
  })

  test('what a cancelled one leaves, without a promise about the file that is being replaced', () => {
    const step = 'What the server is doing now may still be finished. Nothing else will be copied or replaced.'
    const text = (done: number, replaced: number) => cancelText(aReplacing({ files: files(20, done, 0, 0, { replaced }) }))
    expect(text(12, 3)).toBe(`12 files copied so far stay at the target, and the old versions of 3 went to the trash. ${step}`)
    expect(text(12, 1)).toBe(`12 files copied so far stay at the target, and the old version of 1 went to the trash. ${step}`)
    expect(text(1, 0)).toBe(`1 file copied so far stays at the target. ${step}`)
    expect(text(0, 0)).toBe(step)
    const copy = 'What the server is doing now may still be finished. Nothing else will be copied.'
    expect(cancelText(aTransfer({ files: files(2, 0) }))).toBe(copy)
    expect(cancelText(aTransfer({ files: files(2, 1) }))).toBe(`1 file copied so far stays at the target. ${copy}`)
  })

  test('the list of files does not call an update empty that had nothing to do', () => {
    const nothing = { files: files(0, 0, 0, 0, { unchanged }) }
    expect(emptyText('all', update(nothing))).toBe('Everything was up to date: 9,988 files')
    expect(emptyText('all', update({ ...nothing, scanned: false }))).toBe('No file to copy was found, but the folders were not read to the end')
    expect(emptyText('all', update({ ...nothing, state: 'active', finished_at: null }))).toBe('No file to copy was found so far')
    // Nobody has looked at the rest of the folders.
    expect(emptyText('all', update({ ...nothing, state: 'cancelled', scanned: false }))).toBe('No file to copy was found before it was cancelled')
    expect(emptyText('copied', update(nothing))).toBe('No file was copied')
  })
})

test('the rule for existing names, and the time', () => {
  expect(conflictText('keep_both')).toBe('Keep both: the new one gets a number')
  expect(conflictText('skip')).toBe('Skip it')
  expect(conflictText('fail')).toBe('Do nothing')
  expect(conflictText('replace')).toBe('Replace it; the old one goes to the trash')
  expect(conflictText('update')).toBe('Replace it if the new one is newer, or has another size at the same time; the old one goes to the trash')
  expect(conflictText('ask')).toBe('Unknown rule "ask"')
  expect(timeOf(aTransfer())).toMatch(/^2026-01-0\d \d\d:\d5$/)
  expect(timeOf(running())).toMatch(/^started 2026-01-0\d \d\d:\d4$/)
})

describe('what is not a copy', () => {
  const connections: Connection[] = [
    { id: 'c_1', label: 'Backup server', type: 'sftp', root: '', options: {}, built_in: false, created_at: null },
  ]
  const now = { state: 'active' as const, finished_at: null, files: files(500, 3) }

  test.each<[string, string, Transfer]>([
    ['accent', 'Moving', aMove(now)],
    ['accent', 'Renaming', aRename({ ...now, files: files(1, 0) })],
    ['accent', 'Deleting', aDelete(now)],
    ['accent', 'Putting back', aRestore(now)],
    ['accent', 'Deleting for good', anErase(now)],
    ['ok', 'Deleted for good', anErase()],
    ['neutral', 'Deleted for good, some skipped', anErase({ files: files(3, 2, 1) })],
    ['danger', 'Not complete', anErase({ files: files(4, 3, 0, 1) })],
    // The largest part of the folder can be gone.
    ['danger', 'Failed', anErase({ files: files(1, 0, 0, 1) })],
    ['neutral', 'Cancelled', anErase({ state: 'cancelled', files: files(2, 1) })],
    ['ok', 'Moved', aMove()],
    ['ok', 'Renamed', aRename()],
    ['ok', 'In the trash', aDelete()],
    ['ok', 'Put back', aRestore()],
    ['neutral', 'Moved, some skipped', aMove({ files: files(3, 2, 1) })],
    ['warn', 'In the trash, with warnings', aDelete({ warnings: ['w'] })],
    ['danger', 'Not complete', aDelete({ files: files(3, 2, 0, 1) })],
    // The answer of the server can have been lost, and then the thing may be at its new place.
    ['danger', 'Failed', aMove({ files: files(2, 0, 0, 2) })],
    ['danger', 'Failed', aRename({ files: files(1, 0, 0, 1) })],
    ['danger', 'Failed', aRestore({ files: files(1, 0, 0, 1) })],
    // Of a deletion, one can tell.
    ['danger', 'Nothing was deleted', aDelete({ files: files(1, 0, 0, 1), in_trash: 0 })],
    ['danger', 'Not certain', aDelete({ files: files(2, 0, 0, 2), in_trash: 2 })],
    // Somebody has put it back, and nobody should look for it in the trash.
    ['neutral', 'Nothing left to put back', aDelete({ in_trash: 0 })],
    ['ok', 'Finished', aMove({ operation: 'polish' as never })],
  ])('%s: %s', (tone, text, transfer) => {
    expect(statusOf(transfer)).toMatchObject({ tone, text })
  })

  test('a new name in another folder is a move', () => {
    expect(statusOf(aRename({ target: { connection: 'c_1', path: 'archive' } })).text).toBe('Moved')
  })

  test('it counts entries, because a folder is one of them', () => {
    expect(numbersOf(aMove()).join(', ')).toBe('2 entries')
    expect(numbersOf(aDelete(now)).join(', ')).toBe('0%, 3 of 500 entries')
    expect(numbersOf(aDelete({ files: files(3, 3), in_trash: 1 })).join(', ')).toBe('3 entries, 1 still in the trash')
    expect(numbersOf(aDelete({ files: files(3, 1, 0, 2), in_trash: 2 })).join(', ')).toBe('1 of 3 entries, 1 may be in the trash')
  })

  test('of an erase, nobody knows how far it is, only how much is gone', () => {
    expect(numbersOf(anErase({ ...now, erased: 12_345 })).join(', ')).toBe('3 of 500 entries, 12,345 files and folders gone since it last started')
    expect(numbersOf(anErase({ ...now, erased: 1 })).join(', ')).toBe('3 of 500 entries, 1 file or folder gone since it last started')
    expect(numbersOf(anErase(now)).join(', ')).toBe('3 of 500 entries')
    expect(numbersOf(anErase()).join(', ')).toBe('2 entries')
    expect(progressOf(anErase(now))).toBeNull()
    expect(progressOf(anErase())).toBeNull()
  })

  test('an erase has only its first things in the list', () => {
    expect(titleOf(anErase({ files: files(50_003, 0) }), connections)).toBe('a.jpg and 50,002 others')
    expect(titleOf(anErase(), connections)).toBe('a.jpg and 2024')
  })

  test('where it comes from and where it goes', () => {
    const route = (transfer: Transfer) => routeOf(transfer, connections).map(({ word, place }) => `${word} ${place}`).join(', ')
    expect(route(aMove())).toBe('From Backup server: photos, to Backup server: archive')
    expect(route(aRename())).toBe('In Backup server: photos, new name b.jpg')
    expect(route(aDelete())).toBe('From Backup server: photos, to the trash')
    expect(route(aRestore())).toBe('From the trash, to Backup server: photos')
    expect(route(anErase())).toBe('From the trash')
    const folders = ['a', 'b'].map((path) => ({ connection: 'c_1', path }))
    expect(route(aRestore({ folders }))).toBe('From the trash, to 2 folders')
    expect(titleOf(aRestore(), connections)).toBe('a.jpg and 2024')
  })

  const place = (path: string) => ({ connection: 'c_1', path })
  const item = { source: place('photos/a.jpg'), target: place('archive/a.jpg'), verified: 'moved' }
  test.each<[string, string, Transfer, Parameters<typeof anItem>[0]]>([
    ['accent', 'Moving', aMove(now), { state: 'moving' }],
    ['accent', 'Renaming', aRename(now), { state: 'moving' }],
    ['accent', 'Moving to the trash', aDelete(now), { state: 'moving' }],
    ['accent', 'Putting it back', aRestore(now), { state: 'moving' }],
    ['ok', 'Moved', aMove(), {}],
    ['ok', 'Moved as "a (2).jpg"', aMove(), { target: place('archive/a (2).jpg') }],
    ['ok', 'Renamed to "b.jpg"', aRename(), { target: place('photos/b.jpg') }],
    ['ok', 'In the trash', aDelete(), { target: null, trashed: place('photos/.filebridge-trash/x/a.jpg') }],
    ['neutral', 'Not in the trash any more', aDelete(), { target: null }],
    ['ok', 'Put back', aRestore(), {}],
    ['accent', 'Deleting for good', anErase(now), { state: 'erasing', target: null }],
    ['ok', 'Deleted for good', anErase(), { target: null, verified: '' }],
    ['neutral', 'Still in the trash', anErase(), { state: 'cancelled', target: null }],
    ['neutral', 'Not moved', aMove(), { state: 'cancelled' }],
    ['neutral', 'Not deleted', aDelete(), { state: 'cancelled', target: null }],
    ['neutral', 'Not put back', aRestore(), { state: 'cancelled' }],
    // For a copy, this is no proof.
    ['warn', 'Copied, not verified', aTransfer(), {}],
  ])('one of them, %s: %s', (tone, text, transfer, change) => {
    expect(itemStatus(anItem({ ...item, ...change }), transfer)).toMatchObject({ tone, text })
  })

  test('what the server has moved was not compared, and nobody claims that it was', () => {
    expect(verifiedText(anItem(item))).toBe('Moved by the server itself, so there was nothing to compare')
  })

  test('the folder of something that is put back is the one that it goes to', () => {
    const back = anItem({ source: place('photos/.filebridge-trash/x/a.jpg'), target: place('photos/a.jpg') })
    expect(folderOf(back, aRestore())).toBe('photos')
  })

  test('the folder of something that is deleted for good is the one that it was in', () => {
    const gone = anItem({ source: place('photos/.filebridge-trash/x/a.jpg'), target: null })
    expect(folderOf(gone, anErase())).toBe('photos')
  })

  test('what a cancelled one leaves behind, without a promise about the step that has begun', () => {
    const step = 'What the server is doing now may still be finished.'
    expect(cancelText(aDelete({ files: files(20, 12) }))).toBe(
      `12 entries are in the trash already and stay there. You can put them back. ${step} Nothing else will be deleted.`,
    )
    expect(cancelText(aDelete({ files: files(20, 1) }))).toMatch(/^1 entry is in the trash already and stays there. You can put it back. /)
    expect(cancelText(aDelete({ files: files(1, 0) }))).toBe(`${step} Nothing else will be deleted.`)
    expect(cancelText(aMove({ files: files(20, 12) }))).toBe(`12 entries moved so far stay at the target. ${step} Everything else stays where it is.`)
    expect(cancelText(aRename({ files: files(1, 0) }))).toBe(`${step} Everything else stays where it is.`)
    expect(cancelText(aRestore({ files: files(20, 0) }))).toBe(`${step} Everything else stays in the trash.`)
    const part = 'stays in the trash; of a folder that is just being deleted, a part can be gone.'
    expect(cancelText(anErase({ files: files(20, 3) }))).toBe(`3 entries are gone for good. Everything else ${part}`)
    expect(cancelText(anErase({ files: files(20, 1) }))).toBe(`1 entry is gone for good. Everything else ${part}`)
    expect(cancelText(anErase({ files: files(20, 0) }))).toBe(`What is not deleted yet ${part}`)
  })

  test('what a pause costs', () => {
    expect(pauseNote(aMove())).toBeUndefined()
    expect(pauseNote(anErase())).toBe('What is left cannot be put back before this is cancelled.')
  })

  test('the filters speak of entries, and there is none for what cannot happen', () => {
    expect(filtersFor(aDelete(), 'all')).toEqual(['all', 'failed', 'copied'])
    expect(filtersFor(aMove({ on_conflict: 'skip' }), 'all')).toContain('skipped')
    expect(filters.copied.label(aDelete())).toBe('In the trash')
    expect(filters.running.states).toContain('moving')
    expect(emptyText('copied', aDelete(now))).toBe('No entry was moved to the trash so far')
    expect(filtersFor(anErase({ state: 'cancelled' }), 'all')).toEqual(['all', 'failed', 'copied', 'cancelled'])
    expect(filters.cancelled.label(anErase())).toBe('Still in the trash')
    expect(filters.running.states).toContain('erasing')
    expect(emptyText('running', anErase(now))).toBe('Nothing is being deleted now')
    expect(emptyText('copied', anErase(now))).toBe('No entry was deleted for good so far')
  })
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
