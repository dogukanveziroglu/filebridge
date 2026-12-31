import { deletes, replaces } from '../../engine/jobs'
import type { Brake, BrakeKind, EntrySide, Job, LookProgress, Mode, Run, RunChoice, RunEntry, RunGroup, Side } from '../../engine/types'
import { formatBytes, formatCount, formatDay, formatDuration, formatMoment, formatTime, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'

// Every text about jobs and their runs. They are those of docs/design/sync.md, section 9, with the names of the two sides from `sideNames`, which are
// safe to show already.

export type Names = Record<Side, string>

/** What shall happen, for the dialogs and above a plan. */
export function modeText(mode: Mode, { a, b }: Names): string {
  if (mode === 'copy') return `${b} gets what is new and changed. Nothing is deleted there.`
  if (mode === 'mirror') return `${b} becomes like ${a}. What is only in ${b} goes to the trash there.`
  if (mode === 'merge') return 'Each gets what is new and changed in the other. Nothing is deleted.'
  return 'Each gets all changes of the other, also deletions.'
}

/** The same above a plan. Somebody can have chosen there that something of the target makes room, and then that sentence would not be true. */
export function planText(mode: Mode, { deleted, kinds }: Work, names: Names): string {
  if (mode !== 'copy' || deleted + kinds === 0) return modeText(mode, names)
  return `${names.b} gets what is new and changed. By your choice, what is in the way there goes to the trash.`
}

const isOne = (n: number) => n === 1
const it = (n: number) => (isOne(n) ? 'it' : 'them')

/** How many things of a plan change what. Of a group, `done` is how many of `files` will be done. */
export interface Line {
  group: RunGroup
  files: number
  bytes: number
  done: number
  /** False where the mode leaves everything as it is, so that nobody is asked. */
  canChoose: boolean
  /** How many of `files` are folders that nobody has read. */
  folders: number
}

/**
 * The groups of a plan as the page shows them, one line for each. The engine counts apart what changes a side and what stays, and here both are
 * one line that says how many of them are done.
 */
export function linesOf({ groups }: Pick<Run, 'groups'>): Line[] {
  const lines = new Map<RunGroup, Line>()
  for (const { group, to, files, bytes, undone, folders } of groups) {
    const line = lines.get(group) ?? { group, files: 0, bytes: 0, done: 0, canChoose: group !== 'left', folders: 0 }
    const isFixed = deletes.has(group) && to === ''
    lines.set(group, { group, files: line.files + files, bytes: line.bytes + bytes, done: line.done + (to === '' ? 0 : files - undone), canChoose: line.canChoose && !isFixed, folders: line.folders + folders })
  }
  return [...lines.values()]
}

/** The files of a group, and the folders in it that nobody has read. */
function thingsText({ files, folders }: Line): string {
  if (folders === 0) return plural(files, 'file')
  return files === folders ? plural(folders, 'folder') : `${plural(files - folders, 'file')} and ${plural(folders, 'folder')}`
}

/** The end of the number of files at the target: in the mode `copy`, nobody reads a folder that only the target has. */
export function notCounted(run: Pick<Run, 'groups'>): string {
  const folders = linesOf(run).reduce((all, line) => all + line.folders, 0)
  return folders === 0 ? '' : `, not counting what is in ${plural(folders, 'folder')} that only it has`
}

/**
 * What a group says about itself and what will happen with it: "12 new files: copy them to NAS". Nobody counts folders without a file, but with `isIdle`,
 * a plan in which nothing at all is to be done, they stay too.
 */
export function lineText(line: Line, { a, b }: Names, isIdle = false): string {
  const { group, files, done } = line
  const them = done === files ? it(files) : `${formatCount(done)} of them`
  const does = (all: string) => (done > 0 || (files === 0 && !isIdle) ? all : null)
  // A folder is no file. Only what is in it counts.
  const only = files === 0
  switch (group) {
    case 'new':
      if (only) return `New folders: ${does(`make them in ${b}`) ?? 'not this time'}`
      return `${plural(files, 'new file')}: ${does(`copy ${them} to ${b}`) ?? 'not this time'}`
    case 'changed':
      return `${plural(files, 'changed file')}: ${does(`replace ${them} in ${b}`) ?? `${isOne(files) ? 'it stays' : 'they stay'} in ${b} as ${isOne(files) ? 'it is' : 'they are'}`}`
    case 'moved':
      return `${plural(files, 'file')} ${isOne(files) ? 'has' : 'have'} another name or place: ${does(`rename ${them} in ${b}`) ?? 'not this time'}`
    case 'gone':
      if (only) return `Folders were deleted in ${a}: ${does(`delete them in ${b}`) ?? 'they stay'}`
      // Nobody has read these folders, so one of them can just have another name in A.
      return `${thingsText(line)} ${line.folders > 0 ? `${isOne(files) ? 'is' : 'are'} gone from` : `${isOne(files) ? 'was' : 'were'} deleted in`} ${a}: ${does(`delete ${them} in ${b}`) ?? stay(files)}`
    case 'only_there':
      if (only) return `Folders without files are only in ${b}: ${does('delete them there') ?? 'they stay'}`
      return `${thingsText(line)} ${isOne(files) ? 'is' : 'are'} only in ${b}: ${does(`delete ${them} there`) ?? stay(files)}`
    case 'kind':
      return `${plural(files, 'name')} ${isOne(files) ? 'is' : 'are'} a file at one side and a folder at the other: ${does(`what is in the way in ${b} goes to its trash`) ?? stay(files)}`
    case 'older':
      return `${plural(files, 'file')} ${isOne(files) ? 'is' : 'are'} newer in ${b}: ${does(`replace ${them} with the older ${isOne(done) ? 'one' : 'ones'}`) ?? stay(files)}`
    case 'other_changed':
      return `${plural(files, 'file')} ${isOne(files) ? 'was' : 'were'} changed in ${b}: ${does(`replace ${them} with ${isOne(done) ? 'that' : 'those'} of ${a}`) ?? stay(files)}`
    case 'returns':
      return `${plural(files, 'file')} ${isOne(files) ? 'is' : 'are'} missing in ${b}, where ${isOne(files) ? 'it was' : 'they were'} deleted: ${does(isOne(files) ? 'it comes back' : done === files ? 'they come back' : `${formatCount(done)} of them come back`) ?? 'not this time'}`
    case 'conflict':
      return `${plural(files, 'file')} ${isOne(files) ? 'is' : 'are'} different at the two sides, and no rule says which one is right`
    case 'unclear':
      return `${plural(files, 'file')} ${isOne(files) ? 'has' : 'have'} the same size, and nobody can tell whether ${isOne(files) ? 'it is' : 'they are'} the same${done > 0 ? `: replace ${them} in ${b}` : ''}`
    case 'left':
      return `${plural(files, 'thing')} cannot be compared or copied`
  }
}

const stay = (n: number) => (isOne(n) ? 'it stays' : 'they stay')

/** One thing that is a file at one side and a folder at the other: "“notes” is a file in Documents and a folder in NAS: …". */
export function kindText({ path, a }: Pick<RunEntry, 'path' | 'a'>, names: Names): string {
  const isFileInA = a?.kind !== 'folder'
  const [inA, inB] = isFileInA ? ['a file', 'a folder'] : ['a folder', 'a file']
  return `“${visibleText(lastName(path))}” is ${inA} in ${names.a} and ${inB} in ${names.b}: ${inB.replace('a ', 'the ')} goes to the trash of ${names.b}`
}

export const lastName = (path: string) => path.slice(path.lastIndexOf('/') + 1)

/** What a group is in a list whose lines have their own words: the title of a report. */
export const groupNames: Record<RunGroup, string> = {
  new: 'New',
  changed: 'Changed',
  moved: 'Renamed',
  gone: 'Deleted',
  only_there: 'Only there',
  kind: 'File or folder',
  older: 'Newer there',
  other_changed: 'Changed there',
  returns: 'Comes back',
  conflict: 'Different',
  unclear: 'Unclear',
  left: 'Left alone',
}

/** How many things a run will do, by what they do. */
export interface Work {
  /** All files that are copied, also those that replace one. */
  copied: number
  replaced: number
  renamed: number
  deleted: number
  /** One name that is a file at one side and a folder at the other. */
  kinds: number
}

export function workOf(lines: readonly Line[]): Work {
  const sum = (is: (group: RunGroup) => boolean) => lines.reduce((all, { group, done }) => all + (is(group) ? done : 0), 0)
  return {
    copied: sum((group) => ['new', 'returns'].includes(group) || replaces.has(group)),
    replaced: sum((group) => replaces.has(group)),
    renamed: sum((group) => group === 'moved'),
    deleted: sum((group) => deletes.has(group)),
    kinds: sum((group) => group === 'kind'),
  }
}

/** What is left of it if somebody holds back what waits for these brakes. `emptied` is how many files the brakes about single folders hold. */
export function withoutHeld(work: Work, held: readonly BrakeKind[], emptied: number): Work {
  const holds = (...kinds: BrakeKind[]) => kinds.some((kind) => held.includes(kind))
  const keepsReplaced = holds('many_replaced', 'went_back')
  const keepsAll = keepsReplaced || holds('many_deleted', 'empty')
  return {
    copied: work.copied - (keepsReplaced ? work.replaced : 0),
    replaced: keepsReplaced ? 0 : work.replaced,
    renamed: work.renamed,
    deleted: keepsAll ? 0 : Math.max(0, work.deleted - (holds('emptied_folder') ? emptied : 0)),
    kinds: keepsAll ? 0 : work.kinds,
  }
}

const joined = (parts: readonly string[]) => (parts.length < 2 ? parts.join('') : `${parts.slice(0, -1).join(', ')} and ${parts.at(-1)}`)
const capital = (text: string) => text.slice(0, 1).toUpperCase() + text.slice(1)

/**
 * The button that begins the work: "Copy 12 files to NAS, replace 40 there and delete 1,204 there". `folders` is how many folders without a file are made or deleted
 * if nothing else happens. With `isMost`, some of the copies have to wait for something that a brake holds back: a file that has the place of their folder.
 * Null if there is nothing to do.
 */
export function beginText({ copied, replaced, renamed, deleted, kinds }: Work, { b }: Names, folders: { made: number; deleted: number } = { made: 0, deleted: 0 }, isMost = false): string | null {
  const added = copied - replaced
  const parts: [n: number, first: string, next: string][] = [
    [added, `copy ${isMost ? 'up to ' : ''}${plural(added, 'file')} to ${b}`, ''],
    [replaced, `replace ${plural(replaced, 'file')} in ${b}`, `replace ${formatCount(replaced)} there`],
    [kinds, `replace ${plural(kinds, 'thing')} in ${b} by a file or folder of the same name`, `replace ${plural(kinds, 'thing')} there by a file or folder of the same name`],
    [renamed, `rename ${plural(renamed, 'file')} in ${b}`, `rename ${formatCount(renamed)} there`],
    [folders.made, `make ${plural(folders.made, 'folder')} in ${b}`, `make ${plural(folders.made, 'folder')} there`],
    [deleted, `delete ${plural(deleted, 'file')} in ${b}`, `delete ${formatCount(deleted)} there`],
    [folders.deleted, `delete ${plural(folders.deleted, 'empty folder')} in ${b}`, `delete ${plural(folders.deleted, 'empty folder')} there`],
  ]
  const does = parts.filter(([n]) => n > 0)
  if (does.length === 0) return null
  return capital(joined(does.map(([, first, next], n) => (n === 0 ? first : next))))
}

/** The same button if all that is left are folders without a file, and nobody has counted yet how many of them are made. */
export const foldersText = (n: number, { b }: Names) => `Make or delete ${plural(n, 'folder')} in ${b}`

// What somebody can say about entries.

const isReplaced = (group: RunGroup | '') => group !== '' && replaces.has(group)

/** The same choice for a group in which some files can have another size. Only their rows say which, so nobody knows how much has to be read. */
export const readSomeText = 'Compare the content of those with the same size'

/** A choice for one entry, or for all `files` of a group. `bytes` is what has to be read for a comparison of the content. */
export function choiceText(choice: RunChoice, group: RunGroup | '', { a, b }: Names, { files = 1, bytes = 0, isOut = false } = {}): string {
  const many = files > 1
  const them = many ? 'them' : 'it'
  switch (choice) {
    case 'leave':
      if (group === 'unclear' || group === 'conflict') return many ? 'Leave them' : 'Leave it'
      return ['new', 'returns', 'moved'].includes(group) ? 'Not this time' : `Leave ${them} in ${b}`
    case 'never':
      return many ? 'Never copy these' : 'Never copy this'
    case 'read':
      return `Compare the content (${formatBytes(bytes)})`
    case 'same':
      return many ? 'They are all the same' : 'They are the same'
    case 'both':
      return 'Keep both'
    case 'newer':
      return 'Use the newer one of each'
    case 'a':
      return `Use the one from ${a}`
    case 'b':
      return `Use the one from ${b}`
    case 'nothing':
      return 'Decide later'
    case 'do':
      if (isOut) return 'Take it in again'
      if (group === 'kind') return `Put what is in the way into the trash of ${b}`
      return group === 'unclear' || isReplaced(group) ? `Replace ${many ? plural(files, 'file') : 'it'} in ${b} with ${many ? 'those' : 'the one'} from ${a}` : `Do it in ${b}`
  }
}

/** What one side has of an entry. */
export function sideText(side: EntrySide | null): string {
  if (side === null) return 'Not there'
  if (side.kind === 'folder') return 'Folder'
  if (side.kind === 'link') return 'Link'
  return side.kind === 'special' ? 'No file and no folder' : `${formatBytes(side.size)}, ${formatTime(side.mtime)}`
}

/** What happens with an entry, for its line. */
export function stepText({ kind, group, step, choice, error, state, files, trash }: RunEntry, { a, b }: Names): string {
  const isMade = kind === 'folder' && (group === 'new' || group === 'returns')
  if (state === 'failed') return `Failed: ${error ? sentence(error.message) : 'nobody knows why'}`
  if (state === 'done') {
    const done = { copy: isReplaced(group) ? `Replaced in ${b}` : isMade ? `Made in ${b}` : `Copied to ${b}`, move: `Renamed in ${b}`, delete: `Deleted in ${b}`, both: 'Both are kept', none: 'The same', '': '' }
    return done[step] ?? 'The same'
  }
  if (group === '') return ''
  if (error) return sentence(error.message)
  if (choice === 'same') return 'They count as the same'
  // The run has ended before it came to this one, or a question about it was not answered.
  if (state === 'left' && step !== 'none' && step !== '') return trash !== '' && step === 'copy' ? `Not copied, and the old one is in the trash of ${b}` : 'Not done'
  if (choice === 'read') return 'Its content is compared'
  if (choice === 'never') return 'Left out from now on'
  if (step === 'copy') return replaces.has(group) ? `Replaced in ${b}` : group === 'kind' ? `Takes the place in ${b}` : isMade ? `Made in ${b}` : `Copied to ${b}`
  if (step === 'move') return `Renamed in ${b}`
  if (step === 'delete') return files > 0 ? `Deleted in ${b} with all in it` : `Deleted in ${b}`
  if (choice === 'leave') return ['new', 'returns', 'moved'].includes(group) ? 'Not this time' : `Left in ${b}`
  if (group === 'unclear') return 'Nobody can tell'
  if (group === 'new' || group === 'returns' || group === 'moved') return `Stays only in ${a}`
  return `Stays in ${b}`
}

/** What a tick in this group stands for, above its list. */
export function tickText(group: RunGroup, mode: Mode, { b }: Names): string | null {
  if (['new', 'returns', 'moved'].includes(group)) return 'What has no tick is left out this time, and the next comparison shows it again.'
  if (!deletes.has(group) && !replaces.has(group) && group !== 'kind') return null
  // Where a file stays anyway, no tick can also mean that nobody has decided yet.
  const isAsked = mode !== 'mirror' && ['older', 'other_changed', 'kind'].includes(group)
  return `What has no tick stays in ${b} as it is${isAsked ? '' : ', and nobody asks about it again until it changes'}.`
}

// The look.

/** How many differences the page knows of so far, and whether there are more of them than it has read. */
export interface Found {
  count: number
  more: boolean
}

/** What the look does. `now` is the time, for how long a slow folder takes already. */
export function lookTexts({ look, groups, state }: Pick<Run, 'look' | 'groups' | 'state'>, now: number, found: Found | null): string[] {
  const { folders, folders_known: known, files_a: a, files_b: b, now: slow, now_names: names, now_since: since } = look
  if (state === 'looking' && groups.length > 0) return ['Comparing the content of files. The work can begin when that is done.']
  if (folders > 0 && folders >= known) return [folders === 1 ? 'The folder is read. Now the plan is made.' : `All ${formatCount(folders)} folders are read. Now the plan is made.`]
  const differences = found && `${found.more ? 'more than ' : ''}${plural(found.count, 'difference')}`
  return [
    `Comparing: ${plural(folders, 'folder')} read, at least ${formatCount(known - folders)} to go. ${plural(a + b, 'file')} so far${differences ? `, ${differences}` : ''}.`,
    ...(since !== null ? [slowText({ now: slow, now_names: names, now_since: since }, now)] : []),
  ]
}

function slowText({ now: folder, now_names: names, now_since: since }: Pick<LookProgress, 'now' | 'now_names'> & { now_since: string }, now: number): string {
  const seconds = Math.max(1, Math.round((now - Date.parse(since)) / 1000))
  const time = seconds < 120 ? plural(seconds, 'second') : formatDuration(seconds)
  return `Reading “${visibleText(folder) || '/'}” for ${time}, ${plural(names, 'name')} so far.`
}

// The brakes.

const titles: Record<BrakeKind, string> = {
  other_side: 'This is not the place of the last run',
  empty: 'The original is empty',
  no_room: 'There is not enough room',
  many_deleted: 'Very many files would be deleted',
  many_replaced: 'Very many files would be replaced',
  went_back: 'The original is older than at the last run',
  emptied_folder: 'A folder has lost all of its files',
}

/** The title above the question about one kind of brake. */
export function brakeTitle(kind: BrakeKind, brakes: readonly Brake[]): string {
  // These two have the numbers of now, but for one of which all that waits is no replacement any more. The others are not true any more if they are only held
  // from an earlier run.
  const isOld = ({ held, files }: Brake) => held && kind !== 'many_deleted' && (kind !== 'many_replaced' || files === 0)
  if (brakes.every(isOld)) return 'A question from an earlier comparison'
  if (kind === 'other_side' && brakes.every(({ of }) => of > 0)) return 'This can be another disk than at the last run'
  // It can have new files.
  return kind === 'empty' && brakes.some(({ of }) => of > 0) ? 'The original has lost all of its files' : titles[kind]
}

/** The end of what `no_room` says, once somebody has read the trash. */
export const trashText = (bytes: number) => `Old versions in the trash take up ${formatBytes(bytes)}.`

/** What one brake says, as sentences. `lastRun` is the time of the last run, `first` are the first of the `deleted` names, and `isLocal` is about its side. */
export function brakeTexts(brake: Brake, names: Names, more: { deleted: number; isLocal: boolean; lastRun: string | null; first: readonly string[] }): string[] {
  const { kind, side, folder, files, of, held } = brake
  const [here, other] = [names[side], names[side === 'a' ? 'b' : 'a']]
  const place = folder === '' ? here : `“${visibleText(folder)}” in ${here}`
  const { deleted, first } = more
  const some = first.length > 0 ? [`The first ones: ${first.map((name) => visibleText(name)).join(', ')}${deleted > first.length ? ', …' : ''}`] : []
  const old = held ? ['This question is from an earlier comparison, and nobody has answered it yet.'] : []
  switch (kind) {
    case 'empty':
      return [
        held ? `${here} was empty in an earlier comparison.` : of > 0 ? `None of the ${plural(of, 'file')} of the last run is in ${here}.` : `${here} is empty.`,
        `If you go on, ${plural(files, 'file')} in ${other} ${isOne(files) ? 'goes' : 'go'} to its trash.${held ? '' : ' Is the disk there?'}`,
        ...some,
        ...(held ? ['Nobody has answered this question yet.'] : []),
      ]
    case 'many_deleted':
      return [`${formatCount(files)} of ${plural(of, 'file')} in ${here} would go to its trash.`, ...some, ...old]
    case 'emptied_folder':
      if (held) return [`In an earlier comparison, “${visibleText(folder)}” in ${here} had lost all of its ${plural(files, 'file')}. If you go on, what waits because of that goes to the trash of ${other}.`, 'Nobody has answered this question yet.']
      return [`“${visibleText(folder)}” in ${here} had ${plural(files, 'file')} at the last run, and none of them is there now. Is a disk missing?`, ...old]
    case 'went_back':
      if (held) return [`In an earlier comparison, ${here} showed older versions of ${plural(files, 'file')}. If you go on, what waits because of that is replaced or deleted in ${other}.`, 'Nobody has answered this question yet.']
      return [`${here} shows older versions of ${plural(files, 'file')} than at the last run. Was it restored from a backup? If you go on, they replace those in ${other}.`, ...old]
    case 'many_replaced':
      if (files === 0) return [`In an earlier comparison, very many files in ${here} would have been replaced. None would be now. If you go on, what waits because of that goes to the trash of ${here}.`, 'Nobody has answered this question yet.']
      return [`${formatCount(files)} of ${plural(of, 'file')} in ${here} would be replaced. If you have not changed so many, look at some of them in ${other} first: a program can have damaged them.`, ...old]
    case 'no_room':
      return [`${formatBytes(files)} are to be copied, and ${here} has ${formatBytes(of)} left.`]
    case 'other_side': {
      if (of > 0) {
        return [
          `None of the ${plural(of, 'file')} that ${place} had at the last run is as it was, and nothing tells this disk from others. If it is not the right one, connect that one and compare again. If it is, choose “This is the right disk”.`,
        ]
      }
      const when = more.lastRun === null ? '' : `, on ${formatDay(more.lastRun).replace(/ \d+$/, '')}`
      return more.isLocal
        ? [`${place} is on another disk than at the last run${when}. If that disk is not connected, connect it and compare again. If this is the right one now, choose “This is the right disk”.`]
        : [`${place} is opened with another user name than at the last run${when}. If that is a mistake, change the connection and compare again. If this is the right one now, choose “This is the right user”.`]
    }
  }
}

/** Whether a brake waits for the whole run. Then it can only be accepted, and nothing happens before. */
export const isForAll = ({ kind, held }: Brake) => kind === 'no_room' || kind === 'other_side' || (kind === 'empty' && !held)

/** What a brake can hold back, by what the button for it says. One answer counts for all brakes of a kind, so it names each thing that is another one. */
export function acceptText(brakes: readonly Brake[], names: Names, held: Work, isLocal: (side: Side) => boolean): string {
  const [{ kind, side } = { kind: 'many_deleted' as BrakeKind, side: 'b' as Side }] = brakes
  if (kind === 'other_side') {
    const what = [...new Set(brakes.map((brake) => (isLocal(brake.side) ? 'disk' : 'user')))]
    return `This is the right ${what.join(' and the right ')}`
  }
  if (kind === 'no_room') return `Copy to ${names[side]} until it is full`
  const { replaced, deleted, kinds } = held
  const loses = names[kind === 'many_deleted' || kind === 'many_replaced' ? side : side === 'a' ? 'b' : 'a']
  const gone = deleted + kinds
  if (replaced > 0) return `Replace these ${plural(replaced, 'file')} in ${loses}${gone > 0 ? ` and delete ${formatCount(gone)} there` : ''}`
  return isOne(gone) ? `Delete this file in ${loses}` : `Delete these ${plural(gone, 'file')} in ${loses}`
}

/** What each of the three answers means for the files. */
export function answerTexts(kind: BrakeKind, names: Names): { hold: string; holdHint: string; leave: string; leaveHint: string } {
  const what = kind === 'many_replaced' || kind === 'went_back' ? 'Keep the ones there for now' : 'Keep them for now'
  return {
    hold: what,
    holdHint: 'Everything else is done. The next run asks again.',
    leave: `Leave them in ${names.b}`,
    leaveHint: 'They stay as they are, and nobody asks again until one of them changes.',
  }
}

/** Which groups a brake is about, for the answer that leaves everything there. */
export const groupsOf = (kind: BrakeKind): readonly RunGroup[] =>
  kind === 'many_replaced' || kind === 'went_back' ? ['changed', 'older', 'other_changed', 'kind', 'gone', 'only_there'] : ['gone', 'only_there', 'kind']

// Jobs and the ends of their runs.

/**
 * Whether the original has no file at all while the target has some. Then nothing can be copied, and a page that only says "Done" makes people believe
 * that they have a backup: the two folders can be the wrong way round, or a disk is missing. A folder that nobody could read is no proof.
 */
export function isEmptyOriginal({ look, groups }: Pick<Run, 'look' | 'groups'>): boolean {
  return look.folders > 0 && look.folders >= look.folders_known && look.files_a === 0 && look.unread === 0 && (look.files_b > 0 || linesOf({ groups }).some(({ files }) => files > 0))
}

/** The same at the end of a run. A mirror can have emptied the target, because somebody has said so, and one that only copies can have made folders. */
export const hasCopiedNothing = (run: Pick<Run, 'result' | 'steps' | 'look' | 'groups' | 'mode'>): boolean =>
  (run.result === 'done' || run.result === 'needs_you') && isEmptyOriginal(run) && (run.steps.done === 0 || run.mode === 'copy')

/** How a run has ended, as a title. Of an older run, nobody knows the number of what needs somebody. */
export function endText(run: Pick<Run, 'result' | 'steps' | 'look' | 'groups' | 'mode'>, needsYou: number | null): string {
  if (run.result === 'cancelled') return run.steps.done > 0 ? 'Cancelled in the middle' : 'Cancelled'
  if (run.result === 'stopped') return 'Stopped'
  if (hasCopiedNothing(run)) return 'Nothing was copied: the original is empty'
  if (run.result === 'needs_you') return needsYou ? needsText(needsYou) : 'Some files need you'
  return run.steps.done > 0 ? 'Done' : 'Done: nothing had to be changed'
}

/** A folder with all that is in it counts as one, so this is no number of files. */
const needsText = (n: number) => `${fileOrFolder(n)} ${isOne(n) ? 'needs' : 'need'} you`

const since = (at: string | null | undefined) => (at ? ` since ${formatDay(at).replace(/ \d+$/, '')}` : '')

const fileOrFolder = (n: number) => plural(n, 'file or folder', 'files or folders')

/** What can still happen at a server if nobody waits for its answer any more. The commands say the same. */
export function giveUpText({ unanswered, waits_since: at }: Run): string {
  const { servers, renames, deletions, replacements, copies } = unanswered ?? { servers: [], renames: 0, deletions: 0, replacements: 0, copies: 0 }
  const who = servers.length === 0 ? 'The server' : servers.map((name) => `“${visibleText(name)}”`).join(' and ')
  const start = `${who} ${servers.length > 1 ? 'have' : 'has'} not answered${at === null ? '' : ` since ${formatMoment(at)}`}.`
  const does = [
    ...(renames > 0 ? [`rename ${fileOrFolder(renames)}`] : []),
    ...(deletions > 0 ? [`delete ${renames > 0 ? formatCount(deletions) : fileOrFolder(deletions)}`] : []),
    ...(replacements > 0 ? [`replace ${plural(replacements, 'file')}`] : []),
    ...(copies > 0 ? [`make ${plural(copies, 'copy', 'copies')}`] : []),
  ]
  if (does.length === 0) return `${start} No file there can change any more, but an unfinished copy can stay.`
  const last = does.pop() ?? ''
  return `${start} ${servers.length > 1 ? 'They' : 'It'} may still ${does.length > 0 ? `${does.join(', ')} and ` : ''}${last}. filebridge will not notice.`
}

/** What a job needs, for its line in the list and the navigation. Null if nothing. */
export function needsOf(job: Job, names: Names, label: string | null): string | null {
  const { needs, needs_you: n, last_run: run, last_complete: complete } = job
  switch (needs) {
    case 'waits': {
      const code = run?.reason?.code
      if (code === 'remote_auth_failed' || code === 'wrong_password') return `Waits for the password of ${label ?? names.b}${since(run?.waits_since)}`
      if (code === 'trust_required') return `Waits until you have looked at the ${run?.reason?.details?.challenge?.certificate ? 'certificate' : 'key'} of ${label ?? names.b}${since(run?.waits_since)}`
      if (code === 'code_required') return `Waits until you have signed in to ${label ?? names.b}${since(run?.waits_since)}`
      if (code?.startsWith('store_')) return `Waits until the connections are unlocked${since(run?.waits_since)}`
      if (run?.state === 'paused') return `Paused${since(run.waits_since)}`
      // Only the error knows whether it is a server, a disk of this computer, or something else that is at work in the same folder.
      return `Waits${since(run?.waits_since)}${run?.reason ? `: ${sentence(run.reason.message)}` : ''}`
    }
    case 'stopped': {
      if (run?.reason) return `Stopped: ${sentence(run.reason.message)}`
      // What holds up the whole run says more than what holds up a part.
      const brake = run?.brakes.find(isForAll) ?? run?.brakes[0]
      return brake ? `Stopped. ${brakeTitle(brake.kind, [brake])}` : 'Stopped: something in the plan looked like an accident'
    }
    case 'not_seen':
      return 'Does not run by itself until you have looked at it once'
    case 'late':
      return complete === null ? 'It has never run to its end' : `The last complete run was ${daysText(complete)} ago`
    case 'empty':
      return 'The original is empty, so nothing was copied'
    case 'entries':
      return needsText(n)
    case '':
      return null
  }
}

function daysText(iso: string): string {
  return plural(Math.max(1, Math.floor((Date.now() - Date.parse(iso)) / 86_400_000)), 'day')
}

/** How far the work is. The engine counts what a brake holds back among the steps, so with a brake nobody knows how many will come. */
export function progressText({ steps, brakes }: Pick<Run, 'steps' | 'brakes'>): string {
  const { done, total } = steps
  return brakes.length > 0 ? `${plural(done, 'step')} done` : `${formatCount(done)} of ${plural(total, 'step')} done`
}

/** What the last run of a job has done, or does now. */
export function lastText({ last_run: run }: Pick<Job, 'last_run'>, names: Names): string {
  if (run === null) return 'It has not run yet'
  const { state, steps, look, groups, result } = run
  if (state === 'looking') return `Compares now: ${plural(look.folders, 'folder')} read`
  if (state === 'ready') return 'The plan is ready and waits for you'
  if (state === 'paused') return 'Paused'
  if (state === 'working') return `At work: ${progressText(run)}`
  const day = run.ended_at ? formatDay(run.ended_at) : ''
  if (run.result === 'cancelled') return `Cancelled on ${day}`
  if (run.result === 'stopped') return `Stopped on ${day}`
  if (steps.failed > 0) return `${plural(steps.done, 'step')} done on ${day}, ${formatCount(steps.failed)} failed`
  if (hasCopiedNothing(run)) return `Nothing was copied on ${day}`
  if (steps.done > 0) return `${doneText(run, names) ?? 'Something was changed'} on ${day}`
  // What stays as it is can be different all the same: a file that nobody can compare, one that only the target has, or one that somebody has left once.
  const isSame = result === 'done' && groups.length === 0 && look.equal >= Math.max(look.files_a, look.files_b)
  return `${isSame ? 'Nothing was different' : 'Nothing was changed'} on ${day}`
}

/**
 * What a run has done. If it has come to its end by itself and nothing has failed, that is all of the plan but for what somebody has left out or held
 * back, and those are not among the numbers of the groups.
 */
export function reportText(run: Pick<Run, 'groups' | 'steps' | 'result'>, names: Names): string {
  const { steps, result } = run
  const text = doneText(run, names)
  if (text === null) return 'Nothing was changed.'
  if (isOnlyFolders(run) || (steps.failed === 0 && (result === 'done' || result === 'needs_you'))) return `${text}.`
  return `The plan was: ${text}. ${plural(steps.done, 'step')} ${isOne(steps.done) ? 'was' : 'were'} done${steps.failed > 0 ? `, and ${formatCount(steps.failed)} failed` : ''}.`
}

const isOnlyFolders = ({ groups }: Pick<Run, 'groups'>) => linesOf({ groups }).every(({ done }) => done === 0)

/** The files of a plan with what happens with them, as if all of it was done. Null if there is nothing. */
function doneText({ groups, steps }: Pick<Run, 'groups' | 'steps'>, { b }: Names): string | null {
  const { copied, replaced, renamed, deleted, kinds } = workOf(linesOf({ groups }))
  const added = copied - replaced
  const all: [n: number, first: string, next: string][] = [
    [added, `${plural(added, 'file')} copied to ${b}`, ''],
    [replaced, `${plural(replaced, 'file')} replaced in ${b}`, `${formatCount(replaced)} replaced there`],
    [kinds, `${plural(kinds, 'thing')} replaced in ${b}`, `${plural(kinds, 'thing')} replaced there`],
    [renamed, `${plural(renamed, 'file')} renamed in ${b}`, `${formatCount(renamed)} renamed there`],
    [deleted, `${plural(deleted, 'file')} deleted in ${b}`, `${formatCount(deleted)} deleted there`],
  ]
  const parts = all.filter(([n]) => n > 0).map(([, first, next], n) => (n === 0 ? first : next))
  if (parts.length > 0) return joined(parts)
  return steps.done > 0 ? `${plural(steps.done, 'folder')} made or deleted in ${b}` : null
}

/** The groups of a run that has come to its end of which nothing was done, such as "3 files are newer in NAS: they stay". They say what needs somebody. */
export function stayTexts(run: Pick<Run, 'groups' | 'steps' | 'result'>, names: Names): string[] {
  if (run.steps.failed > 0 || (run.result !== 'done' && run.result !== 'needs_you')) return []
  return linesOf(run).flatMap((line) => (line.done === 0 && (line.files > 0 || run.steps.done === 0) ? lineText(line, names, true) : []))
}

/** What a run that has done nothing has found, so that nobody takes an empty original or an old answer for a complete backup. */
export function nothingText(run: Pick<Run, 'groups' | 'look'>, { a, b }: Names, canSwap: boolean): string {
  const { look, groups } = run
  if (isEmptyOriginal(run)) {
    return `There is no file in ${a}, so ${b} got nothing. If there should be some, look whether the disk of ${a} is there${canSwap ? '. If the two are the wrong way round, press “Swap the two”' : ''}.`
  }
  const same = `${plural(look.equal, 'file')} ${isOne(look.equal) ? 'is' : 'are'} the same.`
  if (groups.length > 0 || look.equal >= Math.max(look.files_a, look.files_b)) return same
  // Files that are only seconds old are not counted, so it need not be somebody who has left something.
  return `${look.equal > 0 ? `${same} ` : ''}There is no new difference. If you have left something as it is before, that is not shown again: “Ask me again about what I have left” in the menu above changes that.`
}

/** What a screen reader says when a run has come to its next stage. The numbers change all the time, so they are not among it. */
export function stageText(run: Run | null, needsYou: number): string {
  if (run === null) return ''
  if (run.state === 'looking') return run.groups.length > 0 ? 'The content of files is being compared' : 'The two folders are being compared'
  if (run.state === 'ready') return run.brakes.length > 0 ? 'The plan is ready, and it has a question for you' : 'The plan is ready'
  if (run.unanswered !== null) return 'It ends as soon as a server has answered'
  if (run.state === 'working') return run.reason ? 'The work waits' : 'The work has begun'
  return run.state === 'paused' ? 'Paused' : endText(run, needsYou)
}
