import { expect, test } from 'vitest'
import type { Brake, Details, GroupCount, Job, Run, RunEntry, RunGroup, Unanswered } from '../../engine/types'
import { sideNames } from '../../engine/jobs'
import { newJob, newRun } from '../../fake/jobs'
import { acceptText, beginText, brakeTexts, brakeTitle, choiceText, endText, giveUpText, kindText, lastText, linesOf, lineText, lookTexts, modeText, needsOf, nothingText, reportText, stayTexts, stepText, tickText, withoutHeld, workOf } from './words'

// The texts of docs/design/sync.md, section 9.

const names = { a: 'Documents', b: 'NAS' }
const now = new Date('2026-12-31T10:00:00Z')
const count = (group: RunGroup, files: number, undone = 0, to: GroupCount['to'] = 'b', bytes = 0, folders = 0): GroupCount => ({ group, to, files, bytes, undone, folders })
const says = (...groups: GroupCount[]) => linesOf({ groups }).map((line) => lineText(line, names))
const work = (some: Partial<ReturnType<typeof workOf>>) => ({ copied: 0, replaced: 0, renamed: 0, deleted: 0, kinds: 0, ...some })

test('each group says how many files it has and what happens with them', () => {
  expect(says(count('new', 12), count('changed', 40), count('moved', 30))).toEqual([
    '12 new files: copy them to NAS',
    '40 changed files: replace them in NAS',
    '30 files have another name or place: rename them in NAS',
  ])
  expect(says(count('gone', 12), count('only_there', 1204))).toEqual(['12 files were deleted in Documents: delete them in NAS', '1,204 files are only in NAS: delete them there'])
  expect(says(count('gone', 12, 0, ''), count('only_there', 1204, 0, ''))).toEqual(['12 files were deleted in Documents: they stay', '1,204 files are only in NAS: they stay'])
  expect(says(count('older', 3), count('other_changed', 2), count('returns', 1))).toEqual([
    '3 files are newer in NAS: replace them with the older ones',
    '2 files were changed in NAS: replace them with those of Documents',
    '1 file is missing in NAS, where it was deleted: it comes back',
  ])
  expect(says(count('older', 3, 0, ''), count('other_changed', 2, 0, ''))).toEqual(['3 files are newer in NAS: they stay', '2 files were changed in NAS: they stay'])
  expect(says(count('conflict', 4, 0, ''), count('unclear', 7, 0, ''), count('left', 5, 0, ''))).toEqual([
    '4 files are different at the two sides, and no rule says which one is right',
    '7 files have the same size, and nobody can tell whether they are the same',
    '5 things cannot be compared or copied',
  ])
})

test('folders that nobody counts stay if nothing at all is to be done', () => {
  const [made, gone, extra] = [count('new', 0), count('gone', 0), count('only_there', 0)].map((group) => linesOf({ groups: [group] }).map((line) => [lineText(line, names), lineText(line, names, true)]).flat())
  expect(made).toEqual(['New folders: make them in NAS', 'New folders: not this time'])
  expect(gone).toEqual(['Folders were deleted in Documents: delete them in NAS', 'Folders were deleted in Documents: they stay'])
  expect(extra).toEqual(['Folders without files are only in NAS: delete them there', 'Folders without files are only in NAS: they stay'])
})

test('a group of which only a part is done says how large that part is', () => {
  expect(says(count('new', 12, 2), count('gone', 12, 12), count('changed', 1, 1))).toEqual([
    '12 new files: copy 10 of them to NAS',
    '12 files were deleted in Documents: they stay',
    '1 changed file: it stays in NAS as it is',
  ])
  // The engine counts apart what stays and what somebody has chosen, and one line says both.
  expect(says(count('older', 2, 0, ''), count('older', 1))).toEqual(['3 files are newer in NAS: replace 1 of them with the older one'])
})

test('a file against a folder is named', () => {
  const side = (kind: 'file' | 'folder') => ({ path: 'notes', kind, size: null, mtime: null })
  expect(kindText({ path: 'x/notes', a: side('file') }, names)).toBe('“notes” is a file in Documents and a folder in NAS: the folder goes to the trash of NAS')
  expect(kindText({ path: 'notes', a: side('folder') }, names)).toBe('“notes” is a folder in Documents and a file in NAS: the file goes to the trash of NAS')
})

test('the button has the side and the number of all that is deleted or replaced', () => {
  const label = (...groups: GroupCount[]) => beginText(workOf(linesOf({ groups })), names)
  expect(label(count('new', 12), count('changed', 40))).toBe('Copy 12 files to NAS and replace 40 there')
  expect(label(count('new', 12), count('changed', 40), count('only_there', 1204))).toBe('Copy 12 files to NAS, replace 40 there and delete 1,204 there')
  expect(label(count('older', 9), count('only_there', 10))).toBe('Replace 9 files in NAS and delete 10 there')
  expect(label(count('new', 1), count('moved', 3), count('gone', 2))).toBe('Copy 1 file to NAS, rename 3 there and delete 2 there')
  expect(label(count('gone', 2))).toBe('Delete 2 files in NAS')
  // A file of NAS has the place of a folder, and a brake holds it. Nobody knows how many files wait for that.
  expect(beginText(withoutHeld(work({ copied: 31, kinds: 1, deleted: 30 }), ['many_deleted'], 0), names, undefined, true)).toBe('Copy up to 31 files to NAS')
  // What was not read is no file.
  expect(says(count('only_there', 400, 0, '', 0, 400), count('gone', 3, 0, '', 0, 1))).toEqual(['400 folders are only in NAS: they stay', '2 files and 1 folder are gone from Documents: they stay'])
  expect(label(count('moved', 3))).toBe('Rename 3 files in NAS')
  expect(label(count('kind', 1))).toBe('Replace 1 thing in NAS by a file or folder of the same name')
  expect(label(count('unclear', 3, 0, ''), count('left', 1, 0, ''))).toBeNull()
  expect(beginText(work({}), names, { made: 2, deleted: 1 })).toBe('Make 2 folders in NAS and delete 1 empty folder there')
})

test('what a brake holds back is not on the button', () => {
  const all = work({ copied: 52, replaced: 40, deleted: 1204, kinds: 1 })
  expect(withoutHeld(all, ['many_deleted'], 0)).toEqual(work({ copied: 52, replaced: 40 }))
  expect(withoutHeld(all, ['went_back'], 0)).toEqual(work({ copied: 12 }))
  expect(withoutHeld(all, ['emptied_folder'], 212)).toEqual(work({ copied: 52, replaced: 40, deleted: 992, kinds: 1 }))
})

const brake = (kind: Brake['kind'], more: Partial<Brake> = {}): Brake => ({ kind, side: 'b', folder: '', files: 1204, of: 13_603, held: false, ...more })
const asks = (one: Brake, more = {}) => brakeTexts(one, names, { deleted: 1204, isLocal: true, lastRun: '2026-12-26T12:00:00Z', first: [], ...more }).join(' ')

test('each brake says what looks like an accident', () => {
  expect(asks(brake('empty', { side: 'a', files: 13_603, of: 0 }))).toBe('Documents is empty. If you go on, 13,603 files in NAS go to its trash. Is the disk there?')
  expect(asks(brake('empty', { side: 'a', files: 13_603, of: 12_411 }))).toBe('None of the 12,411 files of the last run is in Documents. If you go on, 13,603 files in NAS go to its trash. Is the disk there?')
  expect(asks(brake('many_deleted'), { first: ['photos/2019/a.jpg'] })).toBe('1,204 of 13,603 files in NAS would go to its trash. The first ones: photos/2019/a.jpg, …')
  expect(asks(brake('emptied_folder', { side: 'a', folder: 'photos/2019', files: 212, of: 212 }))).toBe('“photos/2019” in Documents had 212 files at the last run, and none of them is there now. Is a disk missing?')
  expect(asks(brake('went_back', { side: 'a', files: 40, of: 41 }))).toBe('Documents shows older versions of 40 files than at the last run. Was it restored from a backup? If you go on, they replace those in NAS.')
  expect(asks(brake('other_side', { side: 'a', of: 0 }))).toBe(
    'Documents is on another disk than at the last run, on 26 December. If that disk is not connected, connect it and compare again. If this is the right one now, choose “This is the right disk”.',
  )
  expect(asks(brake('other_side', { side: 'a', files: 6, of: 5 }))).toBe(
    'None of the 5 files that Documents had at the last run is as it was, and nothing tells this disk from others. If it is not the right one, connect that one and compare again. If it is, choose “This is the right disk”.',
  )
  expect(asks(brake('many_replaced', { files: 9_100, of: 12_411 }))).toBe('9,100 of 12,411 files in NAS would be replaced. If you have not changed so many, look at some of them in Documents first: a program can have damaged them.')
  expect(asks(brake('many_replaced', { files: 0, of: 12_411, held: true }))).toBe(
    'In an earlier comparison, very many files in NAS would have been replaced. None would be now. If you go on, what waits because of that goes to the trash of NAS. Nobody has answered this question yet.',
  )
  expect(asks(brake('no_room', { files: 40_000_000_000, of: 12_000_000_000 }))).toBe('40.0 GB are to be copied, and NAS has 12.0 GB left.')
  expect(asks(brake('many_deleted', { held: true }))).toContain('nobody has answered it yet')
  expect(asks(brake('empty', { side: 'a', held: true }))).not.toContain('is empty')
  // What is only held is not so any more.
  expect(asks(brake('emptied_folder', { side: 'a', folder: 'music', files: 11, held: true }))).toBe(
    'In an earlier comparison, “music” in Documents had lost all of its 11 files. If you go on, what waits because of that goes to the trash of NAS. Nobody has answered this question yet.',
  )
  expect(asks(brake('went_back', { side: 'a', files: 40, held: true }))).toBe(
    'In an earlier comparison, Documents showed older versions of 40 files. If you go on, what waits because of that is replaced or deleted in NAS. Nobody has answered this question yet.',
  )
})

test('the title of a question does not say more than its sentences', () => {
  expect(brakeTitle('empty', [brake('empty', { side: 'a', of: 0 })])).toBe('The original is empty')
  expect(brakeTitle('empty', [brake('empty', { side: 'a', of: 12 })])).toBe('The original has lost all of its files') // there can be new ones
  expect(brakeTitle('empty', [brake('empty', { side: 'a', of: 12, held: true })])).toBe('A question from an earlier comparison')
  expect(brakeTitle('emptied_folder', [brake('emptied_folder', { held: true }), brake('emptied_folder', { folder: 'x' })])).toBe('A folder has lost all of its files')
  expect(brakeTitle('other_side', [brake('other_side', { of: 5 })])).toBe('This can be another disk than at the last run')
  expect(brakeTitle('other_side', [brake('other_side', { of: 0 })])).toBe('This is not the place of the last run')
  expect(brakeTitle('many_deleted', [brake('many_deleted', { held: true })])).toBe('Very many files would be deleted')
  expect(brakeTitle('many_replaced', [brake('many_replaced', { files: 9_100, held: true })])).toBe('Very many files would be replaced')
  expect(brakeTitle('many_replaced', [brake('many_replaced', { files: 0, held: true })])).toBe('A question from an earlier comparison') // no replacement waits any more
  expect(brakeTitle('many_replaced', [brake('many_replaced', { files: 0, held: true }), brake('many_replaced', { side: 'a', files: 3 })])).toBe('Very many files would be replaced')
})

test('the answer that lets a brake go has the side and the number', () => {
  const yes = (one: Brake, held = {}) => acceptText([one], names, work(held), () => true)
  expect(yes(brake('many_deleted'), { deleted: 1204 })).toBe('Delete these 1,204 files in NAS')
  expect(yes(brake('empty', { side: 'a' }), { deleted: 1 })).toBe('Delete this file in NAS')
  expect(yes(brake('went_back', { side: 'a' }), { replaced: 40, deleted: 3 })).toBe('Replace these 40 files in NAS and delete 3 there')
  expect(yes(brake('many_replaced'), { replaced: 9100 })).toBe('Replace these 9,100 files in NAS')
  expect(yes(brake('other_side'))).toBe('This is the right disk')
  expect(acceptText([brake('other_side')], names, work({}), () => false)).toBe('This is the right user')
  // One answer is for both.
  expect(acceptText([brake('other_side', { side: 'a' }), brake('other_side')], names, work({}), (side) => side === 'a')).toBe('This is the right disk and the right user')
  expect(yes(brake('no_room'))).toBe('Copy to NAS until it is full')
})

test('it says what no tick means for the next comparison', () => {
  expect(tickText('new', 'mirror', names)).toBe('What has no tick is left out this time, and the next comparison shows it again.')
  expect(tickText('gone', 'mirror', names)).toBe('What has no tick stays in NAS as it is, and nobody asks about it again until it changes.')
  expect(tickText('older', 'copy', names)).toBe('What has no tick stays in NAS as it is.')
  expect(tickText('left', 'copy', names)).toBeNull()
})

test('no button says "Sync", "OK" or "Go on anyway"', () => {
  const choices = ['do', 'leave', 'never', 'read', 'same', 'nothing', 'a', 'b', 'both', 'newer'] as const
  const groups = ['new', 'changed', 'moved', 'gone', 'only_there', 'kind', 'older', 'other_changed', 'returns', 'conflict', 'unclear', 'left'] as const
  const all = groups.flatMap((group) => choices.flatMap((choice) => [choiceText(choice, group, names), choiceText(choice, group, names, { files: 3 })]))
  expect(all.filter((text) => /^(sync|ok|go on anyway)$/i.test(text) || text === '')).toEqual([])
  expect(choiceText('leave', 'gone', names)).toBe('Leave it in NAS')
  expect(choiceText('leave', 'new', names)).toBe('Not this time')
  expect(choiceText('leave', 'unclear', names)).toBe('Leave it')
  expect(choiceText('read', 'unclear', names, { bytes: 3_100_000_000 })).toBe('Compare the content (3.10 GB)')
  expect(choiceText('do', 'new', names, { isOut: true })).toBe('Take it in again')
  expect(choiceText('do', 'unclear', names, { files: 7 })).toBe('Replace 7 files in NAS with those from Documents')
})

test('the look has no per cent, and a slow folder is named', () => {
  const look = { ...newRun('r_1', job(), 'person', now).shown.look, folders: 12_400, folders_known: 15_500, files_a: 212_000, files_b: 200_000 }
  expect(lookTexts({ look, groups: [], state: 'looking' }, 0, { count: 214, more: false })).toEqual(['Comparing: 12,400 folders read, at least 3,100 to go. 412,000 files so far, 214 differences.'])
  const slow = { ...look, now: 'photos/raw', now_names: 120_000, now_since: now.toISOString() }
  expect(lookTexts({ look: slow, groups: [], state: 'looking' }, now.getTime() + 40_000, null)[1]).toBe('Reading “photos/raw” for 40 seconds, 120,000 names so far.')
  expect(lookTexts({ look: { ...look, folders: 9, folders_known: 9 }, groups: [], state: 'looking' }, 0, null)).toEqual(['All 9 folders are read. Now the plan is made.'])
  expect(lookTexts({ look, groups: [], state: 'looking' }, 0, { count: 200, more: true })[0]).toContain('more than 200 differences')
})

function job(more: Partial<Job> = {}): Job {
  const asked = { name: 'Papers', a: { connection: 'local', path: 'Documents' }, b: { connection: 'c_1', path: '' }, mode: 'copy', leave_out: [], with_system_files: false, keep_both: false, may_delete: null, schedule: null, keep: null } as const
  return { ...newJob('j_1', { ...asked, leave_out: [] }, now), ...more }
}
const run = (more: Partial<Run>): Run => ({ ...newRun('r_1', job(), 'person', now).shown, ...more })

test('a job says what it needs', () => {
  const reason = { code: 'remote_auth_failed', message: 'no', retryable: false } as const
  expect(needsOf(job({ needs: 'entries', needs_you: 4 }), names, null)).toBe('4 files or folders need you')
  expect(needsOf(job({ needs: 'waits', last_run: run({ reason, waits_since: '2026-03-03T12:00:00Z' }) }), names, 'NAS')).toBe('Waits for the password of NAS since 3 March')
  expect(needsOf(job({ needs: 'waits', last_run: run({ reason: { ...reason, code: 'code_required' } }) }), names, 'NAS')).toBe('Waits until you have signed in to NAS')
  expect(needsOf(job({ needs: 'waits', last_run: run({ reason: { ...reason, code: 'locked' } }) }), names, 'Letters')).toBe('Waits until Letters is unlocked')
  const certificate = { challenge: { certificate: {} } } as unknown as Details
  expect(needsOf(job({ needs: 'waits', last_run: run({ reason: { ...reason, code: 'trust_required', details: certificate } }) }), names, 'NAS')).toBe('Waits until you have looked at the certificate of NAS')
  expect(needsOf(job({ needs: 'stopped', last_run: run({ reason: { ...reason, code: 'path_not_found', message: 'Documents is not there' } }) }), names, null)).toBe('Stopped: Documents is not there.')
  // Where a disk of this computer is missing, or something else is at work, it is not the server that keeps it waiting.
  const waits = (code: 'path_not_found' | 'in_use' | 'remote_unreachable', message: string) => needsOf(job({ needs: 'waits', last_run: run({ reason: { code, message, retryable: false }, waits_since: '2026-03-03T12:00:00Z' }) }), names, 'NAS')
  expect(waits('remote_unreachable', '“NAS”: no answer')).toBe('Waits since 3 March: “NAS”: no answer.')
  expect(waits('path_not_found', 'Documents is not there')).toBe('Waits since 3 March: Documents is not there.')
  expect(waits('in_use', '“Other” is at work in the same folder')).toBe('Waits since 3 March: “Other” is at work in the same folder.')
  expect(needsOf(job({ needs: 'not_seen' }), names, null)).toBe('Does not run by itself until you have looked at it once')
  expect(needsOf(job(), names, null)).toBeNull()
})

test('a job says that nothing was different only if all files are the same', () => {
  const last = (more: Partial<Run>, look: Partial<Run['look']> = {}) =>
    lastText({ last_run: run({ state: 'ended', result: 'done', ended_at: '2026-03-03T12:00:00Z', ...more, look: { ...run({}).look, files_a: 2, files_b: 2, equal: 2, ...look } }) }, names)
  expect(last({})).toBe('Nothing was different on 3 March 2026')
  expect(last({ result: 'needs_you', groups: [count('unclear', 1, 0, '')] }, { equal: 1 })).toBe('Nothing was changed on 3 March 2026')
  expect(last({ groups: [count('only_there', 1, 0, '')] }, { files_b: 3 })).toBe('Nothing was changed on 3 March 2026')
  // What somebody has left as it is has no row any more, and a list that lacks something never had one.
  expect(last({}, { files_b: 3 })).toBe('Nothing was changed on 3 March 2026')
  expect(last({ result: 'needs_you' })).toBe('Nothing was changed on 3 March 2026')
  expect(last({ steps: { total: 3, done: 2, failed: 1 } })).toBe('2 steps done on 3 March 2026, 1 failed')
  expect(last({ groups: [count('new', 12), count('changed', 1)], steps: { total: 14, done: 14, failed: 0 } })).toBe('12 files copied to NAS and 1 replaced there on 3 March 2026')
  expect(last({ groups: [count('gone', 2, 0, '')] }, { folders: 1, folders_known: 1, files_a: 0 })).toBe('Nothing was copied on 3 March 2026')
})

test('a report says only what was done', () => {
  const groups = [count('new', 12), count('only_there', 3)]
  expect(reportText({ groups, steps: { total: 15, done: 15, failed: 0 }, result: 'done' }, names)).toBe('12 files copied to NAS and 3 deleted there.')
  expect(reportText({ groups: [count('gone', 31)], steps: { total: 2, done: 2, failed: 0 }, result: 'done' }, names)).toBe('31 files deleted in NAS.')
  expect(reportText({ groups: [count('new', 0)], steps: { total: 2, done: 2, failed: 0 }, result: 'done' }, names)).toBe('2 folders made or deleted in NAS.')
  // The engine counts what a brake has held back among the steps, and not among the files that are done.
  expect(reportText({ groups: [count('new', 12), count('only_there', 30, 30)], steps: { total: 42, done: 12, failed: 0 }, result: 'needs_you' }, names)).toBe('12 files copied to NAS.')
  expect(reportText({ groups, steps: { total: 15, done: 9, failed: 1 }, result: 'needs_you' }, names)).toBe('The plan was: 12 files copied to NAS and 3 deleted there. 9 steps were done, and 1 failed.')
  expect(reportText({ groups, steps: { total: 15, done: 1, failed: 0 }, result: 'cancelled' }, names)).toBe('The plan was: 12 files copied to NAS and 3 deleted there. 1 step was done.')
  expect(endText(run({ result: 'needs_you' }), 4)).toBe('4 files or folders need you')
  expect(endText(run({ result: 'done', steps: { total: 1, done: 1, failed: 0 } }), 0)).toBe('Done')
  expect(endText(run({ result: 'cancelled' }), 0)).toBe('Cancelled')
})

test('a run that has done nothing says why, so that nobody takes it for a backup', () => {
  const ended = (look: Partial<Run['look']>, groups: GroupCount[] = []) => run({ state: 'ended', result: 'done', groups, look: { ...run({}).look, folders: 1, folders_known: 1, ...look } })
  const empty = ended({ files_b: 2 }, [count('only_there', 2, 0, '')])
  expect(endText(empty, 0)).toBe('Nothing was copied: the original is empty')
  expect(nothingText(empty, names, false)).toBe('There is no file in Documents, so NAS got nothing. If there should be some, look whether the disk of Documents is there.')
  expect(nothingText(empty, names, true)).toContain('If the two are the wrong way round, press “Swap the two”.')
  // Nobody has read the folders that only the target has.
  expect(endText(ended({}, [count('only_there', 8, 0, '', 0, 8)]), 0)).toBe('Nothing was copied: the original is empty')
  expect(endText(ended({}), 0)).toBe('Done: nothing had to be changed')
  // All of its files can be in a folder that nobody may read.
  expect(endText({ ...ended({ files_b: 2, unread: 1 }), result: 'needs_you' }, 1)).toBe('1 file or folder needs you')
  expect(nothingText(ended({ files_a: 3, files_b: 3, equal: 3 }), names, false)).toBe('3 files are the same.')
  expect(nothingText(ended({ files_a: 3, files_b: 5, equal: 3 }), names, false)).toMatch(/^3 files are the same\. There is no new difference: what you have left as it is before is not shown again\./)
})

test('a report names what was left, and not what was done', () => {
  const groups = [count('new', 12), count('older', 3, 0, ''), count('gone', 1400, 1400)]
  const steps = { total: 1412, done: 12, failed: 0 }
  expect(stayTexts({ groups, steps, result: 'needs_you' }, names)).toEqual(['3 files are newer in NAS: they stay', '1,400 files were deleted in Documents: they stay'])
  expect(stayTexts({ groups, steps: { ...steps, failed: 1 }, result: 'needs_you' }, names)).toEqual([])
  expect(stayTexts({ groups, steps, result: 'cancelled' }, names)).toEqual([])
})

test('the reason why a run was stopped is not always an accident', () => {
  const stopped = (...brakes: Brake[]) => needsOf(job({ needs: 'stopped', last_run: run({ brakes }) }), names, null)
  expect(stopped(brake('no_room'))).toBe('Stopped. There is not enough room')
  expect(stopped(brake('many_deleted'), brake('empty', { side: 'a', of: 0 }))).toBe('Stopped. The original is empty')
  expect(stopped()).toBe('Stopped: something in the plan looked like an accident')
})

test('a row that nobody has come to is not called done, and one without its copy says where the old one is', () => {
  const entry: RunEntry = { id: 'e_1', path: 'a', kind: 'file', group: 'changed', step: 'copy', to: 'b', from: '', a: null, b: null, files: 0, bytes: 1, along: 0, choices: ['do', 'leave'], choice: 'do', state: 'left', error: null, trash: '' }
  expect(stepText(entry, names)).toBe('Not done')
  expect(stepText({ ...entry, trash: 'x_1' }, names)).toBe('Not copied, and the old one is in the trash of NAS')
  expect(stepText({ ...entry, state: 'done' }, names)).toBe('Replaced in NAS')
  expect(stepText({ ...entry, state: 'failed', error: { code: 'changed', message: '“a” was changed in NAS after the comparison, so it was not replaced', retryable: false } }, names)).toBe(
    'Failed: “a” was changed in NAS after the comparison, so it was not replaced.',
  )
})

test('sides are called by their folder and connection, and by the whole paths if both would have one name', () => {
  const connections = [{ id: 'c_1', label: 'NAS' }, { id: 'c_2', label: 'NAS' }] as unknown as Parameters<typeof sideNames>[1]
  const named = (a: [string, string], b: [string, string]) => sideNames({ a: { connection: a[0], path: a[1] }, b: { connection: b[0], path: b[1] } }, connections)
  expect(named(['local', 'home/user/Documents'], ['c_1', 'x/backup'])).toEqual({ a: 'Documents', b: 'backup (NAS)' })
  expect(named(['local', ''], ['c_1', ''])).toEqual({ a: '/', b: 'all of NAS' })
  expect(named(['local', 'a/x'], ['local', 'b/x'])).toEqual({ a: '/a/x', b: '/b/x' })
  expect(named(['c_1', 'a/x'], ['c_1', 'b/x'])).toEqual({ a: 'NAS:a/x', b: 'NAS:b/x' })
  expect(named(['c_1', 'x'], ['c_2', 'x'])).toEqual({ a: 'c_1:x', b: 'c_2:x' })
  expect(named(['local', 'gpj\u202eexe'], ['c_1', 'y']).a).toBe('gpj\\u202eexe')
  expect(modeText('copy', names)).toBe('NAS gets what is new and changed. Nothing is deleted there.')
  expect(modeText('mirror', names)).toBe('NAS becomes like Documents. What is only in NAS goes to the trash there.')
})

test('the question before nobody waits for a server any more says what is known', () => {
  const text = (servers: string[], numbers: Partial<Unanswered>, waits_since: string | null = null) => giveUpText(run({ waits_since, unanswered: { servers, renames: 0, deletions: 0, replacements: 0, copies: 0, ...numbers } }))
  expect(text(['NAS'], { renames: 3, deletions: 2 }, '2026-03-03T12:00:00Z')).toMatch(/^“NAS” has not answered since .+, \d\d:\d\d\. It may still rename 3 files or folders and delete 2\. filebridge will not notice\.$/)
  expect(text(['NAS', 'Cloud'], { deletions: 1_200, replacements: 1, copies: 2 })).toBe('“NAS” and “Cloud” have not answered. They may still delete 1,200 files or folders, replace 1 file and make 2 copies. filebridge will not notice.')
  expect(text(['NAS'], { deletions: 1 })).toBe('“NAS” has not answered. It may still delete 1 file or folder. filebridge will not notice.')
  expect(text([], {})).toBe('The server has not answered. No file there can change any more, but an unfinished copy can stay.')
})
