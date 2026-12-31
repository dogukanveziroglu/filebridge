import { describe, expect, test } from 'vitest'
import type { Code, Connection, Details, ErrorPayload, ItemState, Location, ObjectPhase, ObjectProgress, Transfer, TransferState } from '../../engine/types'
import { noDetails } from '../../fake/world'
import { emptyText, filterNamed, filters, filtersFor } from './filters'
import { aDelete, aMove, anErase, anItem, aRename, aReplacing, aRestore, aTransfer, counts as files } from './samples'
import {
  beingFinished,
  cancelledInStore,
  cancelText,
  conflictText,
  folderOf,
  goesOnAnyway,
  isBeingFinished,
  isTooEarly,
  itemReason,
  itemStatus,
  needsALook,
  numbersOf,
  objectsText,
  originOf,
  pauseNote,
  placeName,
  problemsOf,
  progressOf,
  reasonOf,
  routeOf,
  shownWarnings,
  statusOf,
  timeOf,
  titleOf,
  tooLateText,
  unsettledOf,
  verifiedText,
} from './words'

const running = (change: Partial<Transfer> = {}) =>
  aTransfer({ state: 'active', finished_at: null, files: files(10, 4), bytes: { total: 1000, done: 480 }, ...change })
const reason = (code: Code, retryable = false): ErrorPayload => ({ code, message: 'some reason', retryable })

// A warning has no code, so the screens go by its words.
const relocations = Object.values(import.meta.glob<string>('../../../../internal/queue/relocate.go', { query: '?raw', import: 'default', eager: true })).join('')
const plan = Object.values(import.meta.glob<string>('../../../../internal/queue/plan.go', { query: '?raw', import: 'default', eager: true })).join('')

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
    ['remote_auth_failed', false, 'The server refused the sign-in', 'If the password was changed at the server, enter the new one under Connections. If a service has ended the sign-in, sign in again there. Then the transfer goes on by itself.'],
    ['wrong_password', false, 'The encrypted folder cannot be used with this password', 'The reason says what to do. The transfer goes on by itself as soon as a check of the connection finds nothing against it. To remove the connection, cancel the transfer first.'],
    ['trust_required', false, 'The server key needs your approval', 'Look at the server key and decide whether you trust it.'],
    ['store_locked', false, 'The connections are locked', 'Unlock the connections, then try again.'],
    ['remote_denied', false, 'Access was refused', 'It does not go on by itself. Solve the problem, then try again.'],
  ])('%s', (code, retryable, title, next) => {
    expect(waiting(code, retryable)).toEqual({ title, message: 'Some reason.', next })
  })

  test('nobody can cancel what programs do', () => {
    const next = reasonOf(running({ state: 'waiting', volume: { id: 'v_1', name: 'NAS', sent: 0, deleted: 0, moved: 0, conflicts: 0 }, reason: reason('wrong_password', false) }))?.next
    expect(next).toMatch(/as soon as a check of the connection finds nothing against it\. Under “Not sent” you can see what waits\.$/)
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
  const connection = (id: string, label: string): Connection => ({ id, label, type: 'sftp', root: '', options: {}, ...noDetails, built_in: false, counts: false, can: [], created_at: null })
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

  test('files from a page come from no folder that anybody knows', () => {
    const folder = 'home/user/filebridge/.incoming/d_1'
    const sources = [`${folder}/docs`, `${folder}/a.txt`].map((path) => ({ connection: 'local', path }))
    const dropped = aTransfer({ origin: 'drop:d_1', sources, files: files(214, 0) })
    expect(titleOf(dropped, connections)).toBe('214 files')
    expect(titleOf({ ...dropped, files: files(0, 0) }, connections)).toBe('docs and a.txt')
    expect(titleOf({ ...dropped, sources: sources.slice(0, 1) }, connections)).toBe('docs')
    expect(routeOf(dropped, connections)[0]).toEqual({ word: 'From', place: 'a browser' })
    const inside = (path: string) => folderOf(anItem({ source: { connection: 'local', path: `${folder}/${path}` } }), dropped)
    expect([inside('a.txt'), inside('docs/2024/b.txt'), inside('others/c.txt')]).toEqual(['', 'docs/2024', 'others'])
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
    { id: 'c_1', label: 'Backup server', type: 'sftp', root: '', options: {}, ...noDetails, built_in: false, counts: false, can: [], created_at: null },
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
    const rest = `${step} Everything else stays in the trash; of a folder that is just being deleted, a part can be gone.`
    expect(cancelText(anErase({ files: files(20, 3) }))).toBe(`3 entries are gone for good. ${rest}`)
    expect(cancelText(anErase({ files: files(20, 1) }))).toBe(`1 entry is gone for good. ${rest}`)
    expect(cancelText(anErase({ files: files(20, 0) }))).toBe(rest)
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
    // What the server was asked for before the cancellation.
    expect(filters.cancelled.states).toEqual(['cancelled', 'moving', 'erasing'])
    expect(filters.running.states).toContain('erasing')
    expect(emptyText('running', anErase(now))).toBe('Nothing is being deleted now')
    expect(emptyText('copied', anErase(now))).toBe('No entry was deleted for good so far')
  })
})

describe('something that gets another place in an object store', () => {
  const progress = (phase: ObjectPhase, change: Partial<ObjectProgress> = {}): ObjectProgress => ({
    phase,
    total: 100_000,
    done: 42_000,
    bytes_total: 1_200_000_000_000,
    bytes_done: 300_000_000_000,
    ...change,
  })
  const now = { state: 'active', finished_at: null, in_trash: 0 } as const
  const rename = (phase: ObjectPhase, change: Partial<ObjectProgress> = {}) => aRename({ ...now, files: files(1, 0), objects: progress(phase, change) })

  test('it says what happens to its files, and how far that is', () => {
    const text = (phase: ObjectPhase, change = {}) => objectsText(rename(phase, change))
    expect(text('counting', { total: 34_000, done: 0 })).toBe('Counting… 34,000 files')
    expect(text('counting', { total: 0, done: 0 })).toBe('Counting')
    expect(text('copying')).toBe('Copying on the server: 42,000 of 100,000')
    expect(text('checking')).toBe('Checking')
    expect(text('removing')).toBe('Removing the originals: 42,000 of 100,000')
    expect(text('undoing')).toBe('Taking the copies back: 42,000 of 100,000')
    expect(objectsText(aRestore({ ...now, objects: progress('removing') }))).toBe('Taking it out of the trash: 42,000 of 100,000')
    expect(objectsText(aDelete({ ...now, objects: progress('removing') }))).toBe('Moving to the trash: 42,000 of 100,000')
    expect(objectsText(aRename(now))).toBeNull()
    // An engine that is newer than this page.
    expect(text('dreaming' as ObjectPhase)).toBe('Renaming: 42,000 of 100,000')
    expect(statusOf(rename('copying'))).toMatchObject({ tone: 'accent', text: 'Copying on the server' })
    expect(statusOf(aRename({ ...now, files: files(1, 0) })).text).toBe('Renaming')
  })

  test('the bar and the numbers are about its files, and are never full before the end', () => {
    expect(progressOf(rename('copying'))).toBe(0.25)
    expect(progressOf(rename('copying', { bytes_total: 0 }))).toBe(0.42)
    expect(progressOf(rename('removing'))).toBe(0.42)
    expect(progressOf(rename('removing', { done: 100_000 }))).toBe(0.99)
    expect([progressOf(rename('counting')), progressOf(rename('checking')), progressOf(rename('removing', { total: 0, done: 0 }))]).toEqual([null, null, null])
    expect(numbersOf(rename('copying'))).toEqual(['25%', '42,000 of 100,000 files', '300 GB of 1.20 TB'])
    expect(numbersOf(rename('counting', { total: 34_000 }))).toEqual(['34,000 files so far'])
    expect(numbersOf(rename('removing'))).toEqual(['42%', '42,000 of 100,000 files'])
    // Of several things, one can be through while another one is still counted.
    const two = aMove({ ...now, files: files(2, 1), objects: progress('counting', { total: 5 }) })
    expect(progressOf(two)).toBe(0.5)
    expect(numbersOf(two)).toEqual(['50%', '5 files so far', '1 of 2 entries'])
  })

  test('a cancellation takes everything back before the seal, and nothing after it', () => {
    const back = 'The copies that were made so far are removed again. The originals are not touched.'
    expect(cancelText(rename('copying'))).toBe(back)
    // After a pause it counts once more, and then there can be copies already.
    expect(cancelText(rename('counting'))).toBe(back)
    const all = { files: files(1, 0), objects: progress('removing') }
    const sealed = 'All of "a" is at its new place, and originals can still be at the old one.'
    expect(cancelText(aRename({ ...now, ...all, warnings: [sealed] }))).toBe('All copies are there already, so filebridge finishes.')
    expect(cancelText(aDelete({ ...now, ...all, warnings: ['"a" is on its way to the trash.'] }))).toBe('The rest goes to the trash too.')
    expect(cancelText(aRestore({ ...now, ...all, warnings: ['"a" is on its way back from the trash.'] }))).toBe('The rest comes back too.')
    expect(cancelText(aDelete({ ...now, files: files(4, 1), objects: progress('copying') }))).toBe(
      '1 entry is in the trash already and stays there. Copies are removed again, and their originals are not touched. ' +
        'Where all copies are there already, filebridge finishes. What has not begun stays where it is.',
    )
  })

  test('of many things, nobody says that all of them go on although only some have begun', () => {
    const onItsWay = (count: number) => Array.from({ length: count }, (_, n) => `"v${n}" is on its way to the trash.`)
    const deletion = (going: number, change: Partial<Transfer> = {}) => aDelete({ ...now, files: files(20, 0), warnings: onItsWay(going), objects: progress('removing'), ...change })
    const some = 'What is on its way still goes to the trash. What has not begun stays where it is.'
    expect(cancelText(deletion(8))).toBe(some)
    expect(cancelText(deletion(8, { files: files(20, 5) }))).toBe(`5 entries are in the trash already and stay there. ${some}`)
    for (const objects of [null, progress('removing')]) {
      const cancelled = (going: number, done = 0) => deletion(going, { state: 'cancelled', files: files(20, done), objects })
      expect(cancelledInStore(cancelled(8))).toBe(some)
      expect(cancelledInStore(cancelled(3, 5))).toBe(some)
      expect(unsettledOf(cancelled(8))).toBe(some)
      expect(cancelledInStore(cancelled(8, 12))).toBe('The rest goes to the trash too.')
      expect(cancelledInStore(cancelled(1, 19))).toBe('The rest goes to the trash too.')
    }
    // All of them have begun while the question was open, so nothing stays.
    expect(cancelText(deletion(8, { files: files(20, 12) }))).toBe('12 entries are in the trash already and stay there. The rest goes to the trash too.')

    const back = { files: files(3, 0), warnings: ['"a" is on its way back from the trash.'] }
    const comesBack = 'What is on its way still comes back. What has not begun stays in the trash.'
    expect(cancelText(aRestore({ ...now, ...back, objects: progress('removing') }))).toBe(comesBack)
    expect(cancelledInStore(aRestore({ ...back, state: 'cancelled' }))).toBe(comesBack)
    const moved = { files: files(3, 0), warnings: ['All of "a" is at its new place, and the originals are being removed.'] }
    const isMoved = 'Where all copies are there already, filebridge finishes. What has not begun stays where it is.'
    expect(cancelText(aMove({ ...now, ...moved, objects: progress('removing') }))).toBe(isMoved)
    expect(cancelledInStore(aMove({ ...moved, state: 'cancelled' }))).toBe(isMoved)
  })

  test('of a paused one, the warnings say what a cancellation does', () => {
    const paused = (...warnings: string[]) => cancelText(aDelete({ state: 'paused', files: files(1, 0), in_trash: 0, warnings }))
    expect(paused('Copies of "a" can be at "b" already. The originals are all there.')).toMatch(/^The copies that were made so far are removed again\./)
    for (const warning of ['All of "a" is at its new place, and originals can still be at the old one.', '"a" is on its way to the trash.']) {
      expect(paused(warning)).toBe('The rest goes to the trash too.')
    }
    expect(paused('something else')).toBe('What the server is doing now may still be finished. Nothing else will be deleted.')
  })

  test('the words of the engine are known: all of those for something that is between its two places, and no others', () => {
    const said = (text: string) => cancelledInStore(aDelete({ state: 'cancelled', files: files(1, 0), warnings: [text.replaceAll('%q', '"a"').replaceAll('%s', 'x')] })) !== null
    const [between = ''] = /func \(u upload\) relocating\([^]*?\n}\n/.exec(relocations) ?? []
    const others = relocations.replace(between, '')
    const texts = (source: string) => [...source.matchAll(/Sprintf\("([^"]*)"/g)].map(([, text = '']) => text)
    expect(texts(between).filter((text) => !said(text))).toEqual(['%q is being counted, and nothing has happened to it yet.'])
    expect(texts(between).length).toBeGreaterThanOrEqual(7)
    const quiet = texts(between).map((text) => text.replaceAll('%q', '"a\nb"'))
    expect(shownWarnings(aDelete({ ...now, warnings: quiet }))).toEqual([])
    expect(texts(others).length).toBeGreaterThan(2)
    expect(texts(others).filter((text) => said(text.slice(0, 1).toUpperCase() + text.slice(1)))).toEqual([])
  })

  test('that a second copy has a new name is no news, and everything else is', () => {
    const named = (n: number) => `"${n}.txt" exists already at the target, so the copy is called "${n} (2).txt".`
    const more = 'Warnings that are not shown here: 3. The list of files has all new names.'
    const ten = Array.from({ length: 10 }, (_, n) => named(n))
    const own = { connection: 'local', path: 'a' }
    const duplicate = (warnings: string[], change: Partial<Transfer> = {}) =>
      aTransfer({ sources: [{ connection: 'local', path: 'a/1.txt' }, { connection: 'local', path: 'a/2.txt' }], target: own, warnings, ...change })
    expect(shownWarnings(duplicate([...ten, more]))).toEqual([])
    expect(statusOf(duplicate([...ten, more]))).toMatchObject({ tone: 'ok', text: 'Copied' })
    expect(needsALook(duplicate(ten))).toBe(false)
    const loud = 'an unfinished copy of "x" could not be deleted'
    expect(shownWarnings(duplicate([named(1), loud]))).toEqual([loud])
    expect(statusOf(duplicate([named(1), loud]))).toMatchObject({ text: 'Copied, with warnings' })
    // With so many of them, one of the others can be missing.
    expect(plan).toMatch(/mostWarnings = 50\n/)
    expect(shownWarnings(duplicate([...ten, ...Array.from({ length: 40 }, () => loud), more]))).toContain(more)
    // Elsewhere, nobody has asked for another name.
    for (const target of [{ connection: 'local', path: 'b' }, { connection: 'c_abc', path: 'a' }, { connection: 'local', path: '' }]) {
      expect(shownWarnings(duplicate([named(1)], { target }))).toEqual([named(1)])
    }
  })

  test('after a cancellation, the warnings say which things go back, also between two steps', () => {
    const [back, on, hidden] = [
      'The copies of "a" are being removed. The originals are all there.',
      'All of "b" is at its new place, and the originals are being removed.',
      '"c\nd" is on its way to the trash.',
    ]
    const after = (warnings: string[], change: Partial<Transfer> = {}) => cancelledInStore(aDelete({ state: 'cancelled', files: files(1, 0), in_trash: 0, warnings, ...change }))
    const isBack = 'The copies are being removed. The originals were not touched.'
    expect(after([back])).toBe(isBack)
    for (const phase of ['copying', 'undoing'] as const) expect(after([], { objects: progress(phase) })).toBe(isBack)
    expect(after([back], { files: files(3, 1) })).toBe('The copies of the others are being removed. Their originals were not touched.')
    for (const warning of [on, hidden]) expect(after([warning])).toBe('The rest goes to the trash too.')
    expect(after([on], { operation: 'move' })).toBe('All copies are there already, so filebridge finishes.')
    expect(after(['"c" is on its way back from the trash.'], { operation: 'restore' })).toBe('The rest comes back too.')
    // The numbers are only about one of the two.
    expect(after([back, on], { objects: progress('removing') })).toBe(
      'What has all of its copies already is finished. The other copies are being removed, and their originals were not touched.',
    )
    for (const over of ['something else', 'Some copies of "a" may still be at "b", because they could not be removed: the service does not answer; the originals are all there.']) {
      expect(after([over])).toBeNull()
    }
    expect(after([back], { state: 'active', objects: progress('copying') })).toBeNull()
  })

  test('while the largest thing is still counted, the warnings say what becomes of the others', () => {
    const counting = { files: files(3, 0), in_trash: 0, objects: progress('counting', { total: 1_500, done: 0 }) }
    const onItsWay = (...names: string[]) => names.map((name) => `"${name}" is on its way to the trash.`)
    const [all, one] = [aDelete({ ...counting, warnings: onItsWay('a', 'b', 'c') }), aDelete({ ...counting, warnings: onItsWay('a') })]
    const some = 'What is on its way still goes to the trash. What has not begun stays where it is.'
    expect(cancelledInStore({ ...all, state: 'cancelled' })).toBe('The rest goes to the trash too.')
    expect(cancelledInStore({ ...one, state: 'cancelled' })).toBe(some)
    expect(cancelText({ ...one, state: 'active' })).toBe(some)
    const back = aRestore({ ...counting, warnings: ['"a" is on its way back from the trash.'], state: 'cancelled' })
    expect(cancelledInStore(back)).toBe('What is on its way still comes back. What has not begun stays in the trash.')
    // Between the seal and the first original that goes.
    const sealed = { objects: progress('checking'), warnings: ['All of "a" is at its new place, and the originals are being removed.'] }
    expect(cancelledInStore({ ...rename('checking'), ...sealed, state: 'cancelled' })).toBe('All copies are there already, so filebridge finishes.')
    // Of one thing copies go back, and another one is finished.
    const both = [...onItsWay('a'), 'The copies of "b" are being removed. The originals are all there.']
    expect(cancelledInStore({ ...one, warnings: both, state: 'cancelled' })).toMatch(/^What has all of its copies already is finished\. The other copies are being removed/)
  })

  test('the numbers of something that has just ended promise nothing about the others', () => {
    // Of three things, two are done. Nothing has happened to the third one, or the engine would name it.
    const ended = { files: files(3, 2), objects: progress('removing', { total: 60, done: 60 }) }
    for (const transfer of [aRestore(ended), aDelete(ended), aMove(ended)]) {
      expect(cancelledInStore({ ...transfer, state: 'cancelled' })).toBeNull()
      expect(goesOnAnyway({ ...transfer, state: 'cancelled' })).toBe(false)
      expect(isTooEarly({ ...transfer, state: 'cancelled' })).toBe(false)
      expect(tooLateText({ ...transfer, ...now })).toBeNull()
    }
  })

  test('nobody says that copies are being removed if they wait for other large folders', () => {
    const waiting = 'The copies of "a" go as soon as other large folders are done. The originals are all there.'
    const removing = 'The copies of "b" are being removed. The originals are all there.'
    const on = 'All of "c" is at its new place, and the originals go as soon as other large folders are done.'
    const after = (total: number, done: number, ...warnings: string[]) => cancelledInStore(aMove({ state: 'cancelled', files: files(total, done), warnings }))
    expect(after(1, 0, waiting)).toBe('The copies go as soon as other large folders are done. The originals were not touched.')
    expect(after(2, 1, waiting)).toBe('The copies of the others go as soon as other large folders are done. Their originals were not touched.')
    expect(after(2, 0, waiting, on)).toBe('What has all of its copies already is finished. The other copies go as soon as other large folders are done, and their originals were not touched.')
    expect(after(2, 0, waiting, removing)).toBe('The copies are being removed. The originals were not touched.')
    expect(after(2, 0, removing, on)).toContain('The other copies are being removed')
    expect(relocations).toContain('"go as soon as other large folders are done"')
  })

  test('a deletion that goes on after its cancellation is not over, and one that goes back is', () => {
    const cancelled = (phase: ObjectPhase, ...warnings: string[]) => aDelete({ state: 'cancelled', files: files(1, 0), in_trash: 0, objects: progress(phase), warnings })
    expect(unsettledOf(cancelled('removing', '"a" is on its way to the trash.'))).toBe('The rest goes to the trash too.')
    expect(unsettledOf(cancelled('undoing'))).toBeNull()
    expect(unsettledOf(aDelete({ ...now, objects: progress('removing') }))).toBeNull()
    expect(unsettledOf(aRename({ state: 'cancelled', objects: progress('removing') }))).toBeNull()
    expect(numbersOf(cancelled('removing'))).toContain('Moving to the trash: 42,000 of 100,000')
  })

  test('from the last way back on, nothing offers a cancellation, and the way back afterwards is named', () => {
    const one = { files: files(1, 0), in_trash: 0 }
    const [toTrash, moved] = ['"a" is on its way to the trash.', 'All of "a" is at its new place, and originals can still be at the old one.']
    const waits = { state: 'waiting', reason: { code: 'remote_timeout', message: 'filebridge waits for about two minutes', retryable: true } } as const
    for (const [transfer, text] of [
      [aRename({ ...now, ...one, warnings: [moved] }), 'This cannot be cancelled any more. When it has ended, you can give it its old name again.'],
      [aMove({ ...now, ...one, objects: progress('removing'), warnings: [moved] }), 'This cannot be cancelled any more. When it has ended, you can move it back.'],
      [aRestore({ ...now, ...one, objects: progress('removing'), warnings: ['"a" is on its way back from the trash.'] }), 'This cannot be cancelled any more. When it has ended, you can delete it again.'],
      [aDelete({ ...one, ...waits, warnings: [toTrash] }), 'This cannot be cancelled any more. When it has ended, you can put it back.'],
      [aDelete({ ...one, state: 'paused', warnings: [toTrash] }), 'This cannot be cancelled any more, so resume it. When it has ended, you can put it back.'],
      [aMove({ state: 'paused', files: files(2, 0), warnings: [moved, moved] }), 'This cannot be cancelled any more, so resume it. When it has ended, you can move it back.'],
    ] as const) {
      expect(tooLateText(transfer)).toBe(text)
      expect(isBeingFinished(transfer)).toBe(true)
      // Of a paused one, nothing goes on.
      expect(goesOnAnyway(transfer)).toBe(transfer.state !== 'paused')
    }
    for (const open of [
      rename('copying'),
      rename('undoing'),
      aRename(now),
      aMove({ ...now, files: files(3, 1), objects: progress('removing'), warnings: [moved] }), // the third one can have to wait for its turn
      aDelete({ state: 'paused', files: files(2, 0), in_trash: 0, warnings: [toTrash] }),
      aDelete({ ...one, state: 'paused', warnings: ['Copies of "a" can be at "b" already. The originals are all there.'] }),
      aDelete({ ...one, ...waits, warnings: ['Copies of "a" can be at "b" already. The originals are all there.'] }),
    ]) {
      expect(isBeingFinished(open)).toBe(false)
      expect(tooLateText(open)).toBeNull()
    }
  })

  test('what an active transfer works on is no warning, but it says whether anything can still be stopped', () => {
    const [a, b] = ['"a" is on its way to the trash.', '"b" is on its way to the trash.']
    const deletion = (total: number, ...warnings: string[]) => aDelete({ ...now, files: files(total, 0), in_trash: 0, objects: progress('removing'), warnings })
    expect(isBeingFinished(deletion(2, a, b))).toBe(true)
    expect(tooLateText(deletion(2, a, b))).toBe('This cannot be cancelled any more. When it has ended, you can put it back.')
    // The third one has not begun, or the numbers are about one that is less far.
    expect(isBeingFinished(deletion(3, a, b))).toBe(false)
    expect(isBeingFinished({ ...deletion(2, a), objects: progress('counting') })).toBe(false)
    const quiet = [
      a,
      '"a" is on its way back from the trash.',
      '"a" is being counted, and nothing has happened to it yet.',
      'Copies of "a" can be at "b" already. The originals are all there.',
      'The copies of "a" are being removed. The originals are all there.',
      'All of "a" is at its new place, and originals can still be at the old one.',
    ]
    const loud = '"a" is being counted, and nothing has happened to it yet. Nobody knows why'
    expect(shownWarnings(deletion(1, ...quiet, loud))).toEqual([loud])
    expect(problemsOf(deletion(1, ...quiet))).toEqual([])
    expect(problemsOf(deletion(1, ...quiet, loud))).toEqual([{ tone: 'warn', text: '1 warning' }])
    expect(needsALook(deletion(1, a))).toBe(false)
    // Of one that has stopped, nothing else says where everything is.
    for (const state of ['paused', 'waiting', 'cancelled'] as const) expect(shownWarnings({ ...deletion(1, a), state })).toEqual([a])
  })

  test('nothing of a deletion comes back as long as something of it goes on whatever anybody does', () => {
    const warnings = ['"a" is on its way to the trash.']
    const deletion = (state: Transfer['state'], total: number) => aDelete({ state, files: files(total, 1), in_trash: 1, warnings })
    for (const state of ['active', 'waiting', 'paused', 'cancelled'] as const) expect(isTooEarly(deletion(state, 2))).toBe(true)
    // Somebody can still stop the third thing. The engine looks only at the second one.
    for (const state of ['active', 'waiting', 'paused', 'cancelled'] as const) expect(isTooEarly(deletion(state, 3))).toBe(true)
    expect(isTooEarly(deletion('finished', 3))).toBe(false)
    expect(isTooEarly({ ...deletion('cancelled', 2), warnings: ['The copies of "a" are being removed. The originals are all there.'] })).toBe(false)
    expect(isTooEarly({ ...deletion('cancelled', 2), warnings: [] })).toBe(false)
    expect(isTooEarly(aRestore({ state: 'cancelled', files: files(2, 1), warnings: ['"a" is on its way back from the trash.'] }))).toBe(false)
  })

  test('what goes on after a cancellation is not called "Not deleted"', () => {
    const warnings = ['"photos/2024" is on its way to the trash.']
    const cancelled = (total: number, done = 0, change: Partial<Transfer> = {}) => aDelete({ state: 'cancelled', files: files(total, done), in_trash: 0, warnings, ...change })
    const left = (transfer: Transfer, path: string) => itemStatus(anItem({ state: 'cancelled', source: { connection: 'c_1', path }, target: null, error: null }), transfer).text
    expect(left(cancelled(1), 'photos/2024')).toBe(beingFinished)
    expect(filters.cancelled.label(cancelled(1))).toBe(beingFinished)
    expect(goesOnAnyway(cancelled(1))).toBe(true)
    expect(tooLateText(cancelled(1))).toBeNull() // it has no buttons any more
    // Of three, one is on its way, and nothing has begun with the others.
    expect(left(cancelled(3), 'photos/2024')).toBe(beingFinished)
    expect(left(cancelled(3), 'photos/a.jpg')).toBe('Not deleted')
    expect(filters.cancelled.label(cancelled(3))).toBe('Cancelled')
    for (const back of [cancelled(1, 0, { warnings: ['The copies of "photos/2024" are being removed. The originals are all there.'] }), cancelled(2, 1, { warnings: [] })]) {
      expect(left(back, 'photos/2024')).toBe('Not deleted')
      expect(filters.cancelled.label(back)).toBe('Not deleted')
      expect(goesOnAnyway(back)).toBe(false)
    }
    // The warning about something that comes back has its new place.
    const back = aRestore({ state: 'cancelled', files: files(2, 0), warnings: ['"photos/a.jpg" is on its way back from the trash.'] })
    const item = anItem({ state: 'cancelled', source: { connection: 'c_1', path: 'x' }, target: { connection: 'c_1', path: 'photos/a.jpg' }, error: null })
    expect(itemStatus(item, back).text).toBe(beingFinished)
    // The engine writes a code for the narrow space in the names of screenshots.
    const shot = cancelled(3, 0, { warnings: [String.raw`"Shot 10.04\u202fAM.png" is on its way to the trash.`] })
    expect(left(shot, 'Shot 10.04\u202fAM.png')).toBe(beingFinished)
    expect(left(shot, 'Shot 10.04 AM.png')).toBe('Not deleted')
  })

  test('after a cancellation, nothing whose copies go back is still called on its way', () => {
    const left = (path: string, change: Partial<Transfer>) =>
      itemStatus(anItem({ state: 'moving', source: { connection: 'c_1', path }, target: null }), aDelete({ state: 'cancelled', files: files(2, 0), in_trash: 0, ...change })).text
    const warnings = ['The copies of "a" are being removed. The originals are all there.', 'All of "b" is at its new place, and the originals are being removed.']
    expect([left('a', { warnings }), left('b', { warnings })]).toEqual(['Not deleted', beingFinished])
    // Nobody has said anything about this one, and another server can still be at work on it.
    expect(left('c', { warnings })).toBe('Moving to the trash')
    expect(left('a', { warnings, state: 'active', objects: progress('copying') })).toBe('Moving to the trash')
  })

  test('if two connections have the same path, nobody says which of the two things goes on', () => {
    const [on, hides, back] = ['All of "photos" is at its new place, and the originals are being removed.', '"photos" is on its way to the trash.', 'The copies of "photos" are being removed. The originals are all there.']
    const at = (connection: string, path = 'photos') => ({ connection, path })
    const text = (state: ItemState, source: Location, ...warnings: string[]) =>
      itemStatus(anItem({ state, source, target: null, error: null }), aDelete({ state: 'cancelled', files: files(3, 0), in_trash: 0, sources: [at('c_1'), at('c_2'), at('c_1', 'other')], warnings })).text
    for (const connection of ['c_1', 'c_2']) {
      for (const state of ['moving', 'cancelled'] as const) for (const warning of [on, hides]) expect(text(state, at(connection), warning, back)).toBe('Cancelled')
      expect(text('moving', at(connection), back)).toBe('Cancelled')
      expect(text('cancelled', at(connection), back)).toBe('Not deleted')
      expect(text('moving', at(connection))).toBe('Moving to the trash')
    }
    expect(text('moving', at('c_1', 'other'), on.replace('photos', 'other'))).toBe(beingFinished)

    // By copies, the thing was in a folder for the trash, and the warning about it says so.
    const place = '.filebridge-trash/20261229-1/photos'
    const restore = (source: Location, ...warnings: string[]) =>
      itemStatus(
        anItem({ state: 'moving', source, target: at(source.connection), error: null }),
        aRestore({ state: 'cancelled', files: files(3, 0), sources: [at('c_1'), at('c_2', place), at('c_1', 'other')], warnings }),
      ).text
    const [comes, stays] = ['"photos" is on its way back from the trash.', `The copies of "${place}" are being removed. The originals are all there.`]
    expect([restore(at('c_1'), comes, stays), restore(at('c_2', place), comes, stays)]).toEqual([beingFinished, 'Not put back'])
  })

  test('if two things that were deleted one after the other had the same path, nobody says which of the two comes back', () => {
    const photos = { connection: 'c_1', path: 'photos' }
    const text = (state: ItemState, sources: Location[], ...warnings: string[]) =>
      itemStatus(anItem({ state, source: photos, target: photos, error: null }), aRestore({ state: 'cancelled', files: files(2, 0), sources, warnings })).text
    const comes = '"photos" is on its way back from the trash.'
    for (const state of ['moving', 'cancelled'] as const) expect(text(state, [photos, photos], comes)).toBe('Cancelled')
    expect(text('cancelled', [photos, photos])).toBe('Not put back')
    expect(text('cancelled', [photos, { ...photos, path: 'other' }], comes)).toBe(beingFinished)
  })

  test('what the server has done itself was checked all the same', () => {
    expect(verifiedText(anItem({ verified: 'server' }))).toBe('Done by the server itself, and checked before anything was removed')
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

test('what programs do in a folder is one transfer, with its own numbers', () => {
  const work = (change: Partial<NonNullable<Transfer['volume']>> = {}, more: Partial<Transfer> = {}) =>
    aTransfer({
      operation: 'volume',
      sources: [],
      target: { connection: 'c_1', path: 'docs' },
      on_conflict: 'fail',
      files: files(216, 216),
      volume: { id: 'v_1', name: 'NAS', sent: 3, deleted: 212, moved: 1, conflicts: 0, ...change },
      ...more,
    })
  const connections = [{ id: 'c_1', label: 'Office NAS' } as Connection]
  expect(titleOf(work(), connections)).toBe('In the folder NAS')
  const { volume, ...rest } = work()
  expect(titleOf({ ...rest, volume: volume && { ...volume, name: '' } }, connections)).toBe('In a folder that is not in the list any more')
  expect(routeOf(work(), connections)).toEqual([{ word: 'on', place: 'Office NAS: docs' }])
  expect(numbersOf(work())).toEqual(['3 sent', '212 deleted', '1 renamed or moved'])
  expect(statusOf(work())).toMatchObject({ tone: 'ok', text: 'Done' })
  expect(statusOf(work({}, { state: 'active', finished_at: null }))).toMatchObject({ text: 'Working' })

  // Nobody can pause, resume or cancel it, so no advice says that.
  const waits = (code: string, retryable = false) => {
    const why = work({}, { state: 'waiting', finished_at: null, reason: { code, message: 'no', retryable } as Transfer['reason'] })
    return `${reasonOf(why)?.title}. ${reasonOf(why)?.next}`
  }
  expect(waits('path_not_found', true)).toBe(
    'A folder is missing at the server. What was saved there is sent when the folder is back. Under “Not sent” you can choose another place for it, or send it all the same.',
  )
  expect(waits('remote_unreachable', true)).toContain('It goes on by itself when this is over.')
  expect(waits('remote_auth_failed')).toContain('enter the new one under Connections')
  expect(waits('trust_required')).toContain('decide whether you trust it')
  for (const code of ['path_not_found', 'store_locked', 'remote_denied', 'remote_error']) expect(waits(code)).not.toMatch(/pause|cancel|try again/)

  // Nobody else says that somebody has changed the same file.
  const conflict = work({ conflicts: 1 })
  expect(statusOf(conflict)).toMatchObject({ tone: 'warn', text: 'Done, with warnings' })
  expect(needsALook(conflict)).toBe(true)
  expect(shownWarnings(conflict)).toEqual([
    '1 file can have been changed at the server too, so nothing was replaced: what was saved here has a name with “conflict” in it, beside the other version. Compare it and keep what you need.',
  ])
  expect(shownWarnings(work({ conflicts: 2 }))[0]).toMatch(/^2 files can have been changed .* have a name .* Compare them /)
})
