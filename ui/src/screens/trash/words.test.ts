import { expect, test } from 'vitest'
import type { Code, TrashEntry } from '../../engine/types'
import { noDetails } from '../../fake/world'
import { formatTime } from '../../lib/format'
import { aMoveAway } from '../transfers/samples'
import { unsettledOf } from '../transfers/words'
import { canComeBack, emptyTitle, hasToBeSeen, isAboutName, keptBy, limitsFor, limitsText, movesOf, noteOf, numbersOf, questionFor, warningsOf, whatCanStay, whatGoes, whatIsEmptied, whatIsSaid, whereTheyWere, whyToLook } from './words'

const none = { count: 0, bytes: 0 }
const entry = (place: string, change: Partial<TrashEntry> = {}): TrashEntry => ({
  id: place,
  connection: 'c_1',
  path: place,
  place,
  way: 'folder',
  kind: 'file',
  size: 1000,
  deleted_at: '2026-01-02T03:04:05Z',
  transfer: '',
  until: null,
  until_unknown: false,
  objects: null,
  earlier: none,
  holds: 0,
  replaced: false,
  moved_to: null,
  restoring: false,
  erasing: false,
  incomplete: false,
  unclear: false,
  unproven: false,
  problem: null,
  mark: '',
  ...change,
})
const aConnection = { type: 'sftp', root: '', options: {}, ...noDetails, built_in: false, counts: false, can: [], created_at: null }
const folder = (place: string, holds = 0) => entry(place, { kind: 'folder', size: null, holds })
const problem = (code: Code) => ({ code, message: 'why', retryable: false })

test('the most important note of an entry comes first', () => {
  const text = (change: Partial<TrashEntry>) => noteOf(entry('a', change), null)?.text
  const all = { holds: 2, unclear: true, problem: problem('remote_denied'), incomplete: true, restoring: true }
  expect(text({ ...all, restoring: false, erasing: true })).toBe('being deleted for good')
  expect(text(all)).toBe('being put back')
  expect(text({ ...all, restoring: false })).toBe('A part of it may be gone')
  expect(text({ ...all, restoring: false, incomplete: false })).toBe('Access was refused')
  expect(text({ problem: problem('path_not_found') })).toBe('Not found at its place')
  expect(text({ problem: problem('cannot_erase') })).toBe('It cannot be deleted for good here')
  expect(text({ holds: 2, unclear: true })).toBe('It may not be here')
  expect(text({ holds: 2 })).toBe('2 other entries inside')
  expect(text({ holds: 1 })).toBe('1 other entry inside')
  expect(noteOf(entry('a'), null)).toBeNull()
})

test('what a bucket keeps says how, and until when', () => {
  const versions = { way: 'versions' } as const
  // Noon, so that it is the same day everywhere.
  const until = '2027-01-25T12:00:00Z'
  const kept = (change: Partial<TrashEntry>) => keptBy(entry('a', change))
  expect(kept({ ...versions, until })).toEqual({ text: 'kept by the bucket until 25 January 2027', rules: 'After that, the rules of the bucket can delete it for good' })
  expect(kept(versions)).toEqual({ text: 'kept by the bucket', rules: 'It stays there until it is deleted for good' })
  const unknown = 'The rules of the bucket may delete it, and nobody could read them (s3:GetLifecycleConfiguration)'
  expect(kept({ ...versions, until_unknown: true })).toEqual({ text: 'kept by the bucket', rules: unknown })
  // Rules can also be about the folder of filebridge.
  expect(kept({ way: 'copy', until })?.text).toBe('until 25 January 2027')
  expect(kept({ way: 'copy', until_unknown: true })).toEqual({ text: 'for an unknown time', rules: unknown })
  expect([kept({}), kept({ way: 'copy' })]).toEqual([null, null])

  const note = (change: Partial<TrashEntry>) => noteOf(entry('a', { ...versions, until, ...change }), null)
  expect(note({})).toMatchObject({ tone: 'neutral', text: 'kept by the bucket until 25 January 2027', tip: 'After that, the rules of the bucket can delete it for good' })
  // Whatever is wrong with it comes first.
  expect(note({ problem: problem('cannot_erase') })?.text).toBe('It cannot be deleted for good here')
  expect(note({ problem: problem('path_not_found') })?.tip).toBe('The rules of the bucket or another program have deleted it, or somebody has brought it back')
  expect(note({ restoring: true })?.text).toBe('being put back')
})

test('what a bucket hides is inside of nothing, although it has a path', () => {
  const hidden = (place: string, change: Partial<TrashEntry> = {}) => entry(place, { way: 'versions', earlier: { count: 3, bytes: 300 }, ...change })
  // The folder was deleted later, and has its own versions. Nobody may subtract one from the other.
  const both = numbersOf([hidden('photos', { kind: 'folder', size: 5000 }), hidden('photos/a.jpg')])
  expect(both).toMatchObject({ things: 2, bytes: 6000, holds: 0, earlier: { count: 6, bytes: 600 } })
  expect(whatGoes(both)).toEqual(['The files have 6.00 kB.', 'With them go 6 earlier versions, 600 B.', 'Nobody can bring them back.'])
  expect(whatGoes(numbersOf([hidden('a', { earlier: { count: 1, bytes: 10 } })]))[1]).toBe('With it goes 1 earlier version, 10 B.')
  // If that number changes while the question is open, it is another question.
  expect(whatIsSaid(hidden('a'))).toBe(whatIsSaid(hidden('a', { until_unknown: true })))
  expect(whatIsSaid(hidden('a', { earlier: { count: 4, bytes: 400 } }))).not.toBe(whatIsSaid(hidden('a')))
})

test('the question names what nobody could compare, or what is something else than before', () => {
  const moved_to = { connection: 'c_2', path: 'archive/b' }
  const has = (change: Partial<TrashEntry>) => hasToBeSeen(entry('a', change))
  expect(has({ problem: problem('changed'), mark: 'a' })).toBe(true)
  // Somebody could not put it back since.
  expect(has({ problem: problem('remote_denied'), mark: 'a' })).toBe(true)
  // Of an original, the engine says it.
  expect(has({ moved_to, unproven: true, problem: problem('remote_unreachable') })).toBe(true)
  expect(has({ moved_to, unproven: true })).toBe(true)
  expect(whyToLook(entry('docs/a', { moved_to, unclear: true }))).toBe('"a": Nobody knows whether all of it has got here, so look at its old place too.')
  expect(has({ moved_to })).toBe(false)
  for (const code of ['path_not_found', 'cannot_erase', 'remote_denied'] as const) expect(has({ moved_to, problem: problem(code) })).toBe(false)
  expect(has({ moved_to, problem: problem('changed'), mark: 'a' })).toBe(false)
  expect(has({ problem: problem('remote_denied') })).toBe(false)
})

test('the original of a move says where its copy went, or that somebody has to look at it', () => {
  const nas = { ...aConnection, id: 'c_2', label: 'NAS' }
  const moved = { moved_to: { connection: 'c_2', path: 'archive/b' } }
  const note = (change: Partial<TrashEntry>) => noteOf(entry('a', { ...moved, ...change }), [nas])
  expect(note({})).toMatchObject({ text: 'moved', tip: 'Its copy went to "NAS: archive/b"' })
  expect(note({ holds: 2 })).toMatchObject({ text: 'moved', tip: 'Its copy went to "NAS: archive/b". 2 other entries inside' })
  expect(note({ unproven: true, problem: problem('changed') })).toMatchObject({ tone: 'danger', text: 'Look at it before you delete it', tip: 'Why' })
  // Nobody could look at it, and no try has failed.
  expect(note({ unproven: true, problem: problem('remote_unreachable') })?.text).toBe('Look at it before you delete it')
  expect(note({ unproven: true })?.tip).toBe('Nobody knows whether all of it has got here, so look at its old place too')
  expect(note({ unproven: true, problem: problem('path_not_found') })?.text).toBe('Not found at its place')
  expect(note({ incomplete: true, problem: problem('changed') })?.text).toBe('A part of it may be gone')
  expect(note({ problem: problem('remote_denied') })?.text).toBe('Access was refused')
  // Of what was only deleted, the last try to delete it for good has found something else.
  expect(note({ moved_to: null, problem: problem('changed') })?.text).toBe('It is not the same any more')
  expect(note({ restoring: true })?.text).toBe('being put back')
})

test('before a try, only what is known of the server says that filebridge cannot delete the originals there', () => {
  const moved_to = { connection: 'c_2', path: 'archive/b' }
  const of = (type: string, ...entries: TrashEntry[]) => limitsFor(entries, [{ ...aConnection, type, id: 'c_1', label: 'NAS' }])
  const [one, all] = [entry('a', { moved_to }), { ...folder('b'), moved_to }]
  expect([of('sftp', one, all), of('webdav', one), of('webdav', one, all), of('drive', one)]).toEqual(['none', 'none', 'folders', 'everything'])
  // Nobody looks at what was only deleted, and "this server" has to be one.
  // An encrypted folder can do what the server below it can.
  const vault = (below: string) => [{ ...aConnection, label: 'NAS', type: below, id: 'c_2', servers: ['c_2'] }, { ...aConnection, label: 'Vault', type: 'crypt', id: 'c_1', servers: ['c_2'] }]
  expect([limitsFor([one], vault('drive')), limitsFor([one], vault('sftp'))]).toEqual(['everything', 'none'])
  expect([of('drive', one, entry('c')), of('drive', one, { ...one, connection: 'c_3' }), limitsFor([one], null)]).toEqual(['none', 'none', 'none'])
  expect(limitsText('none')).toBeUndefined()
  expect(limitsText('everything')).toBe(
    'On this server, filebridge cannot delete anything for good. It looks at the originals once more, and then says what to delete on the server itself.',
  )
})

test('the numbers of some entries count what goes with them once, and only if it was not chosen', () => {
  const [outer, inner, inmost] = [folder('t/1/a', 3), folder('t/1/a/t/2/b', 1), entry('t/1/a/t/2/b/t/3/c')]
  expect(numbersOf([entry('t/1/x'), folder('t/1/y')])).toEqual({ things: 2, bytes: 1000, unsized: 1, left: 0, holds: 0, replaced: 0, earlier: none })
  expect(numbersOf([entry('t/1/x', { replaced: true }), folder('t/1/y')]).replaced).toBe(1)
  expect(numbersOf([entry('t/1/link', { kind: 'link', size: null }), folder('t/1/link/t/2/b', 5)]).holds).toBe(5)
  // The original of a move has a size, also if it is a folder.
  expect(numbersOf([entry('t/1/x'), { ...folder('t/1/y'), size: 500 }])).toMatchObject({ things: 2, bytes: 1500, unsized: 0 })
  expect(numbersOf([outer]).holds).toBe(3)
  expect(numbersOf([inner]).holds).toBe(1)
  expect(numbersOf([outer, inner]).holds).toBe(2)
  expect(numbersOf([inmost, outer, inner]).holds).toBe(1)
  // The same place on another server, and a name that only begins in the same way.
  expect(numbersOf([outer, { ...inner, connection: 'c_2' }]).holds).toBe(4)
  expect(numbersOf([outer, entry('t/1/ab')]).holds).toBe(3)
})

test('the question says what goes, what stays, and what nobody knows', () => {
  const numbers = { things: 50_003, replaced: 0, bytes: 48_200_000_000, unsized: 0, left: 0, holds: 0, earlier: none }
  expect(whatGoes(numbers)).toEqual(['The files have 48.2 GB.', 'Nobody can bring them back.'])
  expect(whatGoes({ ...numbers, unsized: 2, left: 5, holds: 12, earlier: none })).toEqual([
    'The files have 48.2 GB. Nobody has counted the other 2, such as folders.',
    '12 more things of the trash, such as old versions of files, are inside of them and go too. Put them back first if you want to keep them.',
    'This does not touch 5 other things, because another transfer works with them, nobody knows whether all of it is there, or you have to look at it first.',
    'Nobody can bring them back.',
  ])
  expect(whatGoes({ things: 1, replaced: 0, bytes: 0, unsized: 1, left: 1, holds: 1, earlier: none })).toEqual([
    'Nobody has counted how large it is.',
    '1 more thing of the trash, such as an old version of a file, is inside of it and goes too. Put it back first if you want to keep it.',
    'This does not touch 1 other thing, because another transfer works with it, nobody knows whether all of it is there, or you have to look at it first.',
    'Nobody can bring it back.',
  ])
  expect(whatGoes({ ...numbers, things: 2, bytes: 0, unsized: 2 })[0]).toBe('Nobody has counted how large they are.')
  expect(whatGoes({ ...numbers, things: 1, bytes: 0 })[0]).toBe('It has 0 B.')
})

test('the question about old versions does not sound as if the new files would go', () => {
  const old = (path: string) => entry(path, { replaced: true })
  const [one, two] = [numbersOf([old('a')]), numbersOf([old('a'), old('b')])]
  expect(questionFor(two)).toBe('Delete 2 old versions for good?')
  // Nobody has looked whether the new files are still there.
  expect(whatGoes(one).at(-1)).toBe('Only this old version goes, and nothing else. Nobody can bring it back.')
  expect(whatGoes(two).at(-1)).toBe('Only old versions go, and nothing else. Nobody can bring them back.')
  const deleted = numbersOf([entry('a'), entry('b')])
  expect(questionFor(numbersOf([entry('a')]), entry('a\u202eb'))).toBe(String.raw`Delete "a\u202eb" for good?`)
  expect(questionFor(deleted)).toBe('Delete 2 things for good?')
  // Both kinds together are things.
  expect(questionFor({ ...two, things: 3 })).toBe('Delete 3 things for good?')
  expect(whatGoes({ ...two, things: 3 }).join()).not.toContain('old version')
})

test('the question says which one of many things with the same name it is about', () => {
  const [may, july] = ['2026-05-15T03:00:00Z', '2026-07-23T11:42:10Z']
  const version = (time: string, path = 'srv/Budget.xlsx') => entry(path, { id: time, connection: 'local', replaced: true, deleted_at: time })
  const connections = [{ id: 'local', label: 'This computer', type: 'local', root: '/', options: {}, ...noDetails, built_in: true, counts: false, can: [], created_at: null }]
  const question = questionFor(numbersOf([version(july)]), version(july))
  expect(question).toBe(`Delete the old version of "Budget.xlsx" from ${formatTime(july)} for good?`)
  const long = version(july, `srv/${'a'.repeat(4096)}Budget.xlsx`)
  expect(questionFor(numbersOf([long]), long)).toContain('Budget.xlsx" from ')
  expect(questionFor(numbersOf([version(may)]), version(may))).not.toBe(question)

  const where = (...entries: TrashEntry[]) => whereTheyWere(entries, connections)
  expect(where(version(july))).toBe(`It was in "This computer: srv" until ${formatTime(july)}.`)
  // The list has the newest first.
  expect(where(version(july), version(may))).toBe(
    `They were in "This computer: srv", the first one until ${formatTime(may)} and the last one until ${formatTime(july)}.`,
  )
  expect(where(version(may), version(may, 'srv/b'))).toBe(`They were in "This computer: srv" until ${formatTime(may)}.`)
  expect(where(version(may), version(may, 'media/b'), version(may, 'media/c'))).toBe(`They were in 2 folders until ${formatTime(may)}.`)
})

// The other half of this is in internal/queue. A warning has no code, so only these words tell them apart.
const queue = import.meta.glob<string>('../../../../internal/queue/*.go', { query: '?raw', import: 'default', eager: true })

test('the warnings about new names are known in the words of the engine, and no others', () => {
  const formats = Object.values(queue).flatMap((source) => [...source.matchAll(/"((?:%q|Warnings|An unfinished|Files that)[^"]*)"/g)].map(([, text = '']) => text))
  const known = formats.filter((text) => isAboutName(text.replaceAll('%q', '"a.txt"').replaceAll('%d', '3')))
  expect([...new Set(known)]).toEqual([
    '%q exists already there, so it is called %q now.',
    expect.stringMatching(/^Warnings that are not shown here: %d\. /),
  ])
  expect(formats.length).toBeGreaterThan(20)
})

test('the warnings of a move are known in the words of the engine: where an original is, and that a copy has another name', () => {
  const [unsettled, ...others] = Object.values(queue).flatMap((source) => [...source.matchAll(/"(It is not known yet whether %q got to the trash[^"]*)"/g)].map(([, text = '']) => text))
  expect(others).toEqual([])
  expect(unsettledOf(aMoveAway({ warnings: ['w', unsettled ?? ''] }))).toContain('That is found out as soon as possible.')
  expect(unsettledOf(aMoveAway({ warnings: ['w'] }))).toBeNull()

  const [renamed = ''] = Object.values(queue).flatMap((source) => source.match(/%q exists already at the target, so the copy is called [^"]*/) ?? [])
  const along = (path: string) => `"${path}" went to the trash with 1 thing in it that was there already. It was not copied.`
  const warnings = [renamed.replaceAll('%q', '"a"'), along('photos/a'), along('photos/b')]
  expect(warningsOf([aMoveAway({ warnings })])).toEqual([along('photos/a'), along('photos/b')])
  expect(warningsOf([aMoveAway({ warnings })], [entry('photos/b')])).toEqual([along('photos/b')])

  // The folder was deleted later, with the trash that is in it. The same name can also be a later file.
  const around = entry('photos', { kind: 'folder', holds: 1 })
  expect(movesOf([aMoveAway({ warnings }), aMoveAway({ in_trash: 0 })], [around])).toHaveLength(1)
  expect(warningsOf([aMoveAway({ warnings })], [around])).toEqual([along('photos/a'), along('photos/b')])
  expect(movesOf([aMoveAway({ warnings })], [entry('photos/b'), entry('photos', { kind: 'folder' }), entry('photo', { holds: 1 })])).toEqual([])

  const here = aMoveAway({ sources: ['home/a', 'home/b'].map((path) => ({ connection: 'local', path })), warnings: [along('/home/a'), along('/home/b')] })
  expect(warningsOf([here], [entry('home/b', { connection: 'local' })])).toEqual([along('/home/b')])

  // The engine writes a code for the narrow space in the names of screenshots.
  const shots = aMoveAway({ sources: ['Shot 1\u202fAM', 'Shot 2\u202fAM'].map((path) => ({ connection: 'c_1', path })), warnings: [1, 2].map((n) => along(String.raw`Shot ${n}\u202fAM`)) })
  expect(warningsOf([shots], [entry('Shot 2\u202fAM')])).toEqual([along(String.raw`Shot 2\u202fAM`)])
})

test('a button at the top says what it leaves', () => {
  expect(whatIsEmptied('deleted', '"NAS"', 0, 0)).toBe('This empties the trash of "NAS".')
  expect(whatIsEmptied('deleted', '"NAS"', 7, 0)).toBe('This empties the trash of "NAS". Old versions of files that were replaced stay there.')
  expect(whatIsEmptied('deleted', '"NAS"', 7, 2)).toBe(
    'This empties the trash of "NAS". Old versions of files that were replaced stay there, except for those inside of a folder that goes.',
  )
  expect(whatIsEmptied('replaced', 'all connections', 7, 0)).toBe('These are all old versions from all connections. What was deleted stays in the trash.')
  // As long as nobody knows whether there is something.
  expect(whatIsEmptied('replaced', 'all connections', null, 0)).toContain('What was deleted stays')
  expect(whatIsEmptied('replaced', 'all connections', 0, 0)).toBe('These are all old versions from all connections.')
})

test('the trash is only called empty if neither list has anything', () => {
  expect(emptyTitle('deleted', null, 0)).toBe('The trash is empty')
  expect(emptyTitle('deleted', null, 3)).toBe('Nothing that was deleted is in the trash')
  expect(emptyTitle('deleted', null, null)).toBe('Nothing that was deleted is in the trash')
  expect(emptyTitle('deleted', 'NAS', 0)).toBe('Nothing from "NAS" is in the trash')
  expect(emptyTitle('deleted', 'NAS', 3)).toBe('Nothing that was deleted from "NAS" is in the trash')
  expect(emptyTitle('replaced', null, 3)).toBe('No old versions are in the trash')
  expect(emptyTitle('replaced', 'NAS', 0)).toBe('No old versions from "NAS" are in the trash')
})

test('what is left of something that a bucket hides can come back, and nothing else after a part of it has gone', () => {
  const [part, hidden] = [entry('a', { incomplete: true }), entry('a', { incomplete: true, way: 'versions' })]
  expect([part, hidden, entry('a')].map(canComeBack)).toEqual([false, true, true])
  expect(noteOf(part, null)?.tip).toBe('It cannot be put back any more, only deleted for good')
  expect(noteOf(hidden, null)?.tip).toBe('What is left can still be put back')
})

test('what an object store has copied to the trash can have older versions, and nobody deletes those', () => {
  expect(whatCanStay([entry('a'), entry('b', { way: 'copy' })])).toBe('If the bucket keeps versions, or has kept some before, older ones can stay in it under the old names.')
  expect(whatCanStay([entry('a'), entry('b', { way: 'versions' })])).toBeUndefined()
})
