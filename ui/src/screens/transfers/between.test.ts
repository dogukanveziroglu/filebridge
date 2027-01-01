import { describe, expect, test } from 'vitest'
import { summarise } from '../../app/activity'
import type { ErrorPayload, Originals, Transfer, TransferItem } from '../../engine/types'
import { payload } from '../../fake/fail'
import { describeTransfer, together, whyStayed } from '../files/Lines'
import { signsOf } from '../trash/useTrash'
import { emptyText, filters, filtersFor } from './filters'
import { aMove, aMoveAway, anItem, anOriginal, aTransfer, counts } from './samples'
import {
  cancelText,
  countOf,
  failedOf,
  isAtOriginals,
  isOnlyLate,
  isOriginal,
  itemReason,
  itemStatus,
  numbersOf,
  pauseNote,
  problemsOf,
  progressOf,
  reasonOf,
  statusOf,
} from './words'

// The sentences about a move to another connection. Only what has happened to the originals says how it has ended.

const running = (change: Partial<Transfer> = {}, originals: Partial<Originals> = {}) =>
  aMoveAway(
    { state: 'active', finished_at: null, in_trash: 0, files: counts(120, 40), bytes: { total: 1000, done: 345 }, ...change },
    { done: 0, bytes: 0, ...originals },
  )
/** Nothing is left to copy. */
const atOriginals = (change: Partial<Transfer> = {}, originals: Partial<Originals> = {}) =>
  running({ files: counts(120, 120), bytes: { total: 1000, done: 1000 }, ...change }, originals)
const away = (reason: ErrorPayload) => ({ state: 'waiting' as const, reason })
const offline = away(payload('remote_unreachable', 'no route to host'))
const unsettled = 'It is not known yet whether "photos/b" got to the trash as it was copied. Until then, look for it at its old place and at "photos/.filebridge-trash/x/b".'

test('the numbers are those of files, and only the originals make it complete', () => {
  expect(countOf(aMoveAway(), 3)).toBe('3 files')
  expect(countOf(aMove(), 3)).toBe('3 entries')
  expect([running(), running({ scanned: false }), aMoveAway(), aTransfer()].map(isAtOriginals)).toEqual([false, false, true, false])
  // What has failed or was skipped is not left to copy either.
  expect(isAtOriginals(running({ files: counts(120, 100, 5, 15) }))).toBe(true)
  expect(progressOf(running())).toBe(0.345)
  expect(progressOf(atOriginals())).toBe(0.99)
  expect(progressOf(atOriginals({ in_trash: 2 }, { done: 2 }))).toBe(0.99)
  expect(progressOf(aMoveAway())).toBe(1)
  expect(progressOf(running({ scanned: false }))).toBeNull()
})

test.each<[string, string, Transfer]>([
  ['accent', 'Reading folders', running({ scanned: false })],
  ['accent', 'Moving', running()],
  ['accent', 'Moving the originals to the trash', atOriginals()],
  ['warn', 'Waiting', atOriginals(offline)],
  ['neutral', 'Paused', atOriginals({ state: 'paused' })],
  ['neutral', 'Cancelled', running({ state: 'cancelled' })],
  ['ok', 'Moved', aMoveAway()],
  // They are back, or gone for good. The move has worked all the same.
  ['ok', 'Moved', aMoveAway({ in_trash: 0 }, { bytes: 0 })],
  ['neutral', 'Moved, some skipped', aMoveAway({ files: counts(3, 2, 1), in_trash: 2 }, { done: 2 })],
  ['warn', 'Moved, with warnings', aMoveAway({ warnings: ['w'] })],
  ['danger', 'Not complete', aMoveAway({ in_trash: 2 }, { done: 2, failed: 1 })],
  // It is in the trash, but with something new in it.
  ['danger', 'Not complete', aMoveAway({ in_trash: 1 }, { total: 1, done: 0, failed: 1 })],
  ['danger', 'Not complete', aMoveAway({ files: counts(41, 40, 0, 1), in_trash: 2 }, { done: 2 })],
  // Everything was copied, and nothing says why the third one has stayed.
  ['danger', 'Not complete', aMoveAway({ in_trash: 2 }, { done: 2 })],
  ['danger', 'Nothing was moved', aMoveAway({ in_trash: 0 }, { done: 0, failed: 3 })],
  ['danger', 'Nothing was moved', aMoveAway({ files: counts(3, 0, 0, 3), in_trash: 0 }, { done: 0 })],
  ['neutral', 'Nothing was moved', aMoveAway({ files: counts(3, 0, 3), in_trash: 0 }, { done: 0 })],
])('its state is %s, "%s"', (tone, text, transfer) => {
  expect(statusOf(transfer)).toMatchObject({ tone, text })
})

test('its numbers have those of the copy and the originals, and no full percentage before the end', () => {
  expect(numbersOf(running({ speed: 52_000_000 }))).toEqual(['34%', '40 of 120 files', '345 B of 1.00 kB', '52.0 MB/s'])
  expect(numbersOf(atOriginals({ in_trash: 1 }, { done: 1 }))).toEqual(['120 of 120 files', '1.00 kB of 1.00 kB', '1 original in the trash'])
  expect(numbersOf(aMoveAway())).toEqual(['40 files', '48.2 GB', '3 originals in the trash'])
  expect(numbersOf(aMoveAway({ in_trash: 0 }))).toEqual(['40 files', '48.2 GB'])
  // Nobody knows whether these are there.
  expect(numbersOf(aMoveAway({}, { done: 1, failed: 2, unclear: 2 }))).toEqual(['40 files', '48.2 GB', '1 original in the trash', '2 originals may be in the trash'])
  expect(numbersOf(aMoveAway({ in_trash: 1 }, { done: 0, failed: 3, unclear: 1 }))).toEqual(['40 files', '48.2 GB', '1 original may be in the trash'])
})

test('"failed" counts files and originals, wherever it stands', () => {
  const transfer = aMoveAway({ files: counts(40, 38, 0, 2), in_trash: 1 }, { done: 1, failed: 2 })
  expect(failedOf(transfer)).toBe(4)
  expect(problemsOf(transfer)).toEqual([{ tone: 'danger', text: '4 failed' }])
  expect(filters.failed.count?.(transfer)).toBe(4)
  expect(filters.all.count?.(transfer)).toBe(42)
  expect(summarise([transfer])).toMatchObject({ failed: 4, warned: 0 })
  expect(summarise([aMoveAway({ warnings: ['w'] }, { failed: 1 })])).toMatchObject({ failed: 1, warned: 0 })
})

test('only what is in the trash and not done is beyond another try', () => {
  expect(isOnlyLate(aMoveAway({ in_trash: 3 }, { done: 2, failed: 1 }))).toBe(true)
  // One has stayed at its place, or a file has failed, or some are not in the trash any more.
  expect(isOnlyLate(aMoveAway({ in_trash: 2 }, { done: 1, failed: 2 }))).toBe(false)
  expect(isOnlyLate(aMoveAway({ in_trash: 3, files: counts(40, 39, 0, 1) }, { done: 2, failed: 1 }))).toBe(false)
  expect(isOnlyLate(aMoveAway({ in_trash: 1 }, { done: 1, failed: 1 }))).toBe(false)
  expect(isOnlyLate(aMoveAway())).toBe(false)
  expect(isOnlyLate(aTransfer({ files: counts(3, 2, 0, 1) }))).toBe(false)
})

test('a file of it is copied, and an original is told apart from that', () => {
  const transfer = aMoveAway()
  expect(itemStatus(anItem({ target: { connection: 'c_2', path: 'archive/a.pdf' } }), transfer).text).toBe('Copied')
  expect(itemStatus(anItem({ verified: '' }), transfer)).toMatchObject({ tone: 'warn', text: 'Copied, not verified' })
  expect(itemStatus(anItem({ state: 'cancelled' }), transfer).text).toBe('Not copied')
  expect([anOriginal(), anItem()].map((item) => isOriginal(item, transfer))).toEqual([true, false])
  // The items of a deletion have no target either.
  expect(isOriginal(anOriginal(), aTransfer({ operation: 'delete', target: null }))).toBe(false)
  expect(itemReason(anOriginal(), transfer)).toBe('Not everything was copied. 1 of the 40 files in "photos/b" was not copied.')
  expect(itemReason(anOriginal({ error: payload('cannot_move', 'it is a link') }), transfer)).toBe('It cannot be moved. It is a link.')
  expect(filters.copied.label(transfer)).toBe('Copied')
  expect(filtersFor(transfer, 'all')).toEqual(['all', 'failed', 'copied'])
  expect(emptyText('failed', transfer)).toBe('No file has failed')
  expect(emptyText('running', atOriginals())).toBe('No file is being copied now')
})

test('what a pause costs, and what to do if the target looks otherwise', () => {
  expect(pauseNote(running())).toBe('Files that are only half copied go on where they were, or begin anew if the server cannot do that.')
  expect(pauseNote(atOriginals())).toBeUndefined()
  const gone = away(payload('path_not_found', '"photos" is not in the target folder any more'))
  expect(reasonOf(running(gone))?.next).toBe(
    'It goes on by itself when that is back. If it does not come back, do what the reason says, or cancel the move: originals that have not gone yet stay where they are.',
  )
  expect(reasonOf(aMove(gone))?.next).toContain('pause the transfer and resume it')
  // One of them is on its way, and is not where it was.
  expect(reasonOf(atOriginals({ ...gone, warnings: [unsettled] }))?.next).toBe(
    'It goes on by itself when that is back. If it does not come back, do what the reason says, or cancel the move. The warning says where to look for an original that is on its way.',
  )
})

describe('the question before a cancellation', () => {
  const again = 'If you move them again later, everything is copied again and gets another name, such as one with "(2)" in it.'
  const stay = 'All originals stay where they are.'
  test.each<[string, Transfer]>([
    [`40 files copied so far stay at the target. What the server is doing now may still be finished. ${again} ${stay}`, running()],
    [`What the server is doing now may still be finished. Nothing else will be copied. ${stay}`, running({ files: counts(0, 0), scanned: false })],
    [`All files are copied, and the copies stay. ${stay} What the server is doing now may still be finished.`, atOriginals()],
    [
      '115 of 120 files are copied, and the copies stay. 1 of 3 originals is in the trash already, and you can put it back. The others stay where they are. ' +
        'What the server is doing now may still be finished.',
      atOriginals({ files: counts(120, 115, 0, 5), in_trash: 1 }, { done: 1 }),
    ],
  ])('%s', (text, transfer) => {
    expect(cancelText(transfer)).toBe(text)
  })

  test('as long as nobody knows where an original is, it does not say that it stays', () => {
    const waits = atOriginals({ ...away(payload('path_not_found', 'gone')), warnings: [unsettled] })
    expect(cancelText(waits)).toBe(`All files are copied, and the copies stay. ${unsettled} What the server is doing now may still be finished.`)
    const paused = atOriginals({ state: 'paused', warnings: [unsettled] })
    expect(cancelText(paused)).toBe(`All files are copied, and the copies stay. ${unsettled} What the server is doing now may still be finished.`)
    expect(cancelText({ ...paused, in_trash: 1 })).toContain(`1 of 3 originals is in the trash already, and you can put it back. ${unsettled} What`)
  })

  test.each<[string, Transfer]>([
    [
      '1 of 3 originals is in the trash already, and you can put it back. Nobody knows whether 1 more is. Look for it at its old place too. The others stay where they are.',
      atOriginals({ in_trash: 2 }, { done: 1, failed: 1, unclear: 1 }),
    ],
    ['Nobody knows whether 2 of 3 originals are in the trash. Look for them at their old place too. The others stay where they are.', atOriginals({ in_trash: 2 }, { failed: 2, unclear: 2 })],
    ['Nobody knows whether the original is in the trash. Look for it at its old place too.', atOriginals({ in_trash: 1 }, { total: 1, failed: 1, unclear: 1 })],
  ])('it says of which originals nobody knows where they are: %s', (text, transfer) => {
    expect(cancelText(transfer)).toBe(`All files are copied, and the copies stay. ${text} What the server is doing now may still be finished.`)
  })

  test('no original is said to stay where it is that can be back or gone for good', () => {
    const text = 'All files are copied, and the copies stay. What has not gone yet stays where it is. What the server is doing now may still be finished.'
    // It was in the trash after the first try, and somebody has deleted it for good before the second one.
    expect(cancelText(atOriginals({}, { done: 1 }))).toBe(text)
    expect(cancelText(atOriginals({}, { failed: 1 }))).toBe(text)
    const some = cancelText(atOriginals({ in_trash: 1 }, { done: 2 }))
    expect(some).toContain('1 of 3 originals is in the trash already, and you can put it back. What has not gone yet stays where it is.')
  })

  test('nobody knows the next name of a thing here, and with "skip" there is none', () => {
    // It is "example.com (2)" for a folder, and "example (2).com" for a file.
    expect(cancelText(running({ sources: [{ connection: 'c_1', path: 'a/example.com' }] }))).not.toContain('example')
    expect(cancelText(running({ on_conflict: 'skip' }))).toContain('what has a name that is taken by then is skipped')
  })
})

describe('the line below the panes', () => {
  const stayed = anOriginal()
  const inTrash = anOriginal({
    trashed: { connection: 'c_1', path: 'photos/.filebridge-trash/x/b' },
    error: payload('changed', '"photos/b" went to the trash, but "photos/b/a.txt" was written at the last moment'),
  })
  const refused = anItem({ source: { connection: 'c_1', path: 'photos/b' }, state: 'failed', error: payload('cannot_move', 'it is a link') })
  const text = (transfer: Transfer, item?: TransferItem) => describeTransfer(transfer, item?.error ?? undefined, item).text

  test.each<[string, Transfer, TransferItem?]>([
    ['Reading the folders: 120 files so far', running({ scanned: false, files: counts(120, 0) })],
    ['40 of 120 files copied', running()],
    ['All files are copied. Looking at the originals once more', atOriginals()],
    ['All files are copied. 1 of 3 originals is in the trash', atOriginals({ in_trash: 1 }, { done: 1 })],
    ['115 of 120 files are copied, 5 were not. Looking at the originals once more', atOriginals({ files: counts(120, 115, 0, 5) })],
    ['There were no files to copy. Looking at the originals once more', atOriginals({ files: counts(0, 0) })],
    ['The move is waiting: The server cannot be reached', running(offline)],
    ['All files are copied. The move is waiting: The server cannot be reached', atOriginals(offline)],
    ['The move is paused', running({ state: 'paused' })],
    ['3 entries moved. The originals (48.2 GB) are in the trash', aMoveAway()],
    ['1 entry moved. The original (5 B) is in the trash', aMoveAway({ in_trash: 1 }, { total: 1, done: 1, bytes: 5 })],
    ['3 entries moved. 1 of 3 originals is in the trash (5 B)', aMoveAway({ in_trash: 1 }, { bytes: 5 })],
    ['3 entries moved. Nothing is left to put back', aMoveAway({ in_trash: 0 }, { bytes: 0 })],
    ['3 entries moved, with warnings. The originals (48.2 GB) are in the trash', aMoveAway({ warnings: ['w'] })],
    ['2 of 3 entries moved. "b" stays where it is: 1 of the 40 files in "photos/b" was not copied.', aMoveAway({ in_trash: 2 }, { done: 2, failed: 1 }), stayed],
    ['2 of 3 entries moved. "b" stays where it is: It is a link.', aMoveAway({ files: counts(41, 40, 0, 1), in_trash: 2 }, { done: 2 }), refused],
    ['2 of 3 entries moved, 1 was not', aMoveAway({ in_trash: 2 }, { done: 2, failed: 1 })],
    ['2 of 5 entries moved, 3 were not', aMoveAway({ in_trash: 2 }, { total: 5, done: 2, failed: 3 })],
    ['1 of 3 entries moved. 2 are in the trash too, but you have to look at them first', aMoveAway({ in_trash: 3 }, { done: 1, failed: 2 })],
    ['0 of 3 entries moved. 3 are in the trash too, but you have to look at them first', aMoveAway({ in_trash: 3 }, { done: 0, failed: 3 })],
    ['1 of 4 entries moved, 2 were not. 1 is in the trash too, but you have to look at it first', aMoveAway({ in_trash: 2 }, { total: 4, done: 1, failed: 3 })],
    [
      '2 of 3 entries moved. "photos/b" went to the trash, but "photos/b/a.txt" was written at the last moment.',
      aMoveAway({ in_trash: 3 }, { done: 2, failed: 1 }),
      inTrash,
    ],
    [
      '0 of 1 entry moved. "photos/b" went to the trash, but "photos/b/a.txt" was written at the last moment.',
      aMoveAway({ in_trash: 1 }, { total: 1, done: 0, failed: 1 }),
      inTrash,
    ],
    ['Nothing was moved: It is a link.', aMoveAway({ files: counts(1, 0, 0, 1), in_trash: 0 }, { total: 1, done: 0 }), refused],
    ['Nothing was moved', aMoveAway({ in_trash: 0 }, { done: 0, failed: 3 })],
    ['Cancelled: 40 of 120 files are copied. The originals are where they were', running({ state: 'cancelled' })],
    ['Cancelled: 120 of 120 files are copied. Nothing is left to put back', atOriginals({ state: 'cancelled' }, { done: 1 })],
    ['Cancelled: 120 of 120 files are copied. Nothing is left to put back', atOriginals({ state: 'cancelled' }, { failed: 1 })],
    ['Cancelled: 120 of 120 files are copied. 1 of 3 originals is in the trash', atOriginals({ state: 'cancelled', in_trash: 1 }, { done: 1 })],
    [`Cancelled: 120 of 120 files are copied. ${unsettled}`, atOriginals({ state: 'cancelled', warnings: ['w', unsettled] })],
    [
      `Cancelled: 120 of 120 files are copied. 1 of 3 originals is in the trash. ${unsettled} The same is true of 1 more.`,
      atOriginals({ state: 'cancelled', in_trash: 1, warnings: [unsettled, unsettled] }, { done: 1 }),
    ],
    [`All files are copied. The move is paused. ${unsettled}`, atOriginals({ state: 'paused', warnings: [unsettled] })],
    [
      `All files are copied. The move needs you: "archive" is not there. ${unsettled}`,
      atOriginals({ ...away(payload('path_not_found', '"archive" is not there')), warnings: [unsettled] }),
    ],
    [`All files are copied. The move is waiting: The server cannot be reached. ${unsettled}`, atOriginals({ ...offline, warnings: [unsettled] })],
    // Nobody knows whether these are in the trash, so they are never counted as if they were.
    [
      'Cancelled: 120 of 120 files are copied. 1 of 3 originals is in the trash, and nobody knows whether 1 more is. Look for it at its old place too',
      atOriginals({ state: 'cancelled', in_trash: 2 }, { done: 1, failed: 1, unclear: 1 }),
    ],
    [
      'Cancelled: 120 of 120 files are copied. Nobody knows whether 1 of 3 originals is in the trash. Look for it at its old place too',
      atOriginals({ state: 'cancelled', in_trash: 1 }, { failed: 1, unclear: 1 }),
    ],
    [
      '1 of 3 entries moved, 1 was not. Nobody knows whether 1 more is in the trash. Look for it at its old place too',
      aMoveAway({ in_trash: 2 }, { done: 1, failed: 2, unclear: 1 }),
    ],
    [
      '1 of 5 entries moved, 1 was not. 1 is in the trash too, but you have to look at it first. Nobody knows whether 2 more are in the trash. Look for them at their old place too',
      aMoveAway({ in_trash: 4 }, { total: 5, done: 1, failed: 4, unclear: 2 }),
    ],
    // Putting it back has had no answer.
    [
      '3 entries moved. 2 of 3 originals are in the trash (5 B), and nobody knows whether 1 more is. Look for it at its old place too',
      aMoveAway({}, { unclear: 1, bytes: 5 }),
    ],
    [
      '0 of 1 entry moved. Nobody knows whether "photos/b" was moved.',
      aMoveAway({ in_trash: 1 }, { total: 1, done: 0, failed: 1, unclear: 1 }),
      anOriginal({ error: payload('remote_error', 'nobody knows whether "photos/b" was moved') }),
    ],
    // Whether it is back or gone for good, nobody here knows.
    [
      '2 of 3 entries moved. "photos/b" went to the trash, but "x" was written at the last moment (it is not in the trash any more).',
      aMoveAway({ in_trash: 2 }, { done: 2, failed: 1 }),
      anOriginal({ error: payload('changed', '"photos/b" went to the trash, but "x" was written at the last moment (it is not in the trash any more)') }),
    ],
    [
      '0 of 1 entry moved. "photos/b" went to the trash (it is not in the trash any more).',
      aMoveAway({ in_trash: 0 }, { total: 1, done: 0, failed: 1 }),
      anOriginal({ error: payload('changed', '"photos/b" went to the trash (it is not in the trash any more)') }),
    ],
  ])('%s', (expected, transfer, item) => {
    expect(text(transfer, item)).toBe(expected)
  })

  test('the reason is that of the thing, and not of a file in it, wherever they stand in the list', () => {
    const file = anItem({ id: 'i_9', source: { connection: 'c_1', path: 'photos/b/x.bin' }, state: 'failed', error: payload('remote_denied', 'no') })
    expect(whyStayed([file, stayed], aMoveAway())).toBe(stayed)
    expect(whyStayed([file, refused], aMoveAway())).toBe(refused)
    expect(whyStayed([file], aMoveAway())).toBeUndefined()
    expect(whyStayed([file, stayed], aMove())).toBe(file)
    // Nobody may say that nothing was moved then.
    const gone = anOriginal({ error: payload('changed', '"photos/a" went to the trash (it is not in the trash any more)') })
    expect(whyStayed([file, stayed, gone], aMoveAway())).toBe(gone)
  })

  test('only a move whose originals have all gone looks like a success', () => {
    const tone = (transfer: Transfer) => describeTransfer(transfer).tone
    expect(tone(aMoveAway())).toBe('ok')
    expect(tone(aMoveAway({ in_trash: 2 }, { done: 2, failed: 1 }))).toBe('danger')
    expect(tone(aMoveAway({ warnings: ['w'] }))).toBe('warn')
    expect(tone(aMoveAway({ files: counts(3, 2, 1), in_trash: 2 }, { done: 2 }))).toBe('warn')
    expect(tone(atOriginals({}, { failed: 1 }))).toBe('danger')
  })

  test('a very large wish adds up its originals', () => {
    expect(together([aMoveAway(), aMoveAway({ id: 't_2', in_trash: 2 }, { done: 2, failed: 1, bytes: 1 })])).toMatchObject({
      in_trash: 5,
      originals: { total: 6, done: 5, failed: 1, bytes: 48_200_000_001 },
    })
    expect(together([aMove(), aMove({ id: 't_2' })])?.originals).toBeNull()
  })
})

test('the list of the trash is read again for each original, and not for each copied file', () => {
  const signs = (move: Transfer) => signsOf([move], 'deleted')
  const one = signs(running())
  expect(signs(running({ files: counts(120, 41) }))).toBe(one)
  expect(signs(running({ files: counts(120, 41, 0, 1) }))).toBe(one)
  expect(signs(running({ in_trash: 1 }, { done: 1 }))).not.toBe(one)
  expect(signs(running({}, { failed: 1 }))).not.toBe(one)
})
