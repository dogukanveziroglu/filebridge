import type { Brake, EntryKind, EntrySide, ErrorPayload, GroupCount, LeftOut, Mode, RunChoice, RunEntry, RunGroup } from '../engine/types'
import { isTemporary, isTrash } from '../engine/trash'
import { isOneOfSystems, readPatterns } from './patterns'
import { payload } from './fail'
import { join, nameOf, parentOf } from './moves'
import type { FakeFolder, FakeNode } from './tree'

// The rules of internal/compare and internal/jobs/settle*.go for one direction, as far as the screens can see them. They work on trees in the memory, and
// a plan is an array of rows.

/** What one side had when an entry was last the same at both. */
export interface Print {
  kind: 'file' | 'folder'
  size: number | null
  mtime: string | null
}

/** The memory of one entry. With `isLeft`, somebody wants the two sides to stay as different as they are. */
export interface Line {
  a: Print | null
  b: Print | null
  isLeft?: boolean
}

export interface Row {
  shown: RunEntry
  /** What the sides had when they were read. */
  a: FakeNode | null
  b: FakeNode | null
  line: Line | undefined
  /** The id of the folder with which it goes, or "". */
  whole: string
  /** The id of the folder with which somebody has left it out, or "". */
  leftWith: string
  /** B had this content alone, so a run without a person leaves it. */
  asks: boolean
  /** What the rules say about it alone. A folder is not in the plan as long as something in it stays. */
  own: Pick<RunEntry, 'group' | 'choices'>
}

export interface Asked {
  mode: Mode
  leave_out: readonly string[]
  with_system_files: boolean
  may_delete: number | null
}

/** The two sides as a look finds them. */
export interface Sides {
  a: FakeFolder
  b: FakeFolder
  asked: Asked
  lines: ReadonlyMap<string, Line>
  /** Whether a copy at B keeps the time of its file. Without that, two files of one size can be the same or not. */
  keepsTimes: boolean
  /** Whether the lists of A say what is gone. */
  proves: boolean
  /** How a sentence calls A and B. */
  names: { a: string; b: string }
}

export interface Look {
  rows: Row[]
  /** What stays in B because a rule leaves it out, and with it each folder around it. */
  holds: Set<string>
  files: { a: number; b: number }
  newest: { a: string | null; b: string | null }
  equal: number
  leftOut: LeftOut[]
  /** What is certainly the same. */
  same: Map<string, Line>
  /** Folders that nobody could read. */
  unread: string[]
}

export const newLook = ({ asked }: Pick<Sides, 'asked'>): Look => ({
  rows: [],
  holds: new Set(),
  files: { a: 0, b: 0 },
  newest: { a: null, b: null },
  equal: 0,
  leftOut: asked.leave_out.map((pattern) => ({ pattern, names: 0 })),
  same: new Map(),
  unread: [],
})

const printOf = (node: FakeNode | null): Print | null =>
  node?.kind === 'file' || node?.kind === 'folder' ? { kind: node.kind, size: node.kind === 'file' ? node.size : null, mtime: node.kind === 'file' ? node.mtime : null } : null

export const isSamePrint = (one: Print | null, other: Print | null) =>
  one === other || (one !== null && other !== null && one.kind === other.kind && (one.kind === 'folder' || (one.size === other.size && one.mtime === other.mtime)))

type State = 'none' | 'new' | 'known' | 'changed' | 'gone'

function stateOf(node: FakeNode | null, line: Line | undefined, side: 'a' | 'b'): State {
  const had = line && !line.isLeft ? line[side] : null
  if (node === null) return had ? 'gone' : 'none'
  if (!had) return 'new'
  return isSamePrint(printOf(node), had) ? 'known' : 'changed'
}

const isThere = (state: State) => ['new', 'known', 'changed'].includes(state)

interface Decision {
  group: RunGroup | ''
  /** What happens if nobody says anything. */
  choices: RunChoice[]
  asks?: boolean
}

const same: Decision = { group: '', choices: [] }

/** Table of section 4 of docs/design/sync.md, for two files or a file against a folder. */
export function decide(a: State, b: State, nodes: { a: FakeNode | null; b: FakeNode | null }, isMirror: boolean, answer: 'same' | 'differs' | 'unclear'): Decision {
  const [timeA, timeB] = [nodes.a?.mtime ?? null, nodes.b?.mtime ?? null]
  const isOlder = timeA !== null && timeB !== null && timeA < timeB
  const canRead = nodes.a?.kind === 'file' && nodes.b?.kind === 'file' && nodes.a.size === nodes.b.size && nodes.a.size !== null
  const withRead = (d: Decision): Decision => (canRead ? { ...d, choices: [...d.choices, 'read'] } : d)
  const replace = (group: RunGroup): Decision => withRead({ group: isOlder ? 'older' : group, choices: ['do', 'leave'], asks: b !== 'known' })
  const stays = (group: RunGroup, ...more: RunChoice[]): Decision => ({ group, choices: ['nothing', ...more] })
  if (!isThere(a) && !isThere(b)) return same
  if (!isThere(b)) return { group: b === 'gone' ? 'returns' : 'new', choices: ['do', 'leave', 'never'] }
  if (!isThere(a)) {
    const isGone = a === 'gone' && b === 'known'
    return { group: isGone ? 'gone' : 'only_there', choices: isMirror ? ['do', 'leave'] : [], asks: !isGone }
  }
  if ((nodes.a?.kind === 'folder') !== (nodes.b?.kind === 'folder')) return isMirror ? { group: 'kind', choices: ['do', 'leave'], asks: b !== 'known' } : stays('kind', 'do', 'leave')
  if (a === 'known' && b === 'known') return same
  if (a === 'changed' && b === 'known') return replace('changed')
  if (a === 'known' && b === 'changed') return isMirror ? replace('other_changed') : withRead(stays('other_changed', 'do', 'leave'))
  if (answer === 'same') return same
  if (answer === 'unclear') return withRead(stays('unclear', 'same', 'leave', 'do'))
  if (a === 'changed' || b === 'changed') return replace('other_changed')
  if (!isMirror && isOlder) return withRead(stays('older', 'do', 'leave'))
  return replace('changed')
}

/** Two files that no memory knows. */
export function answerOf(a: FakeNode | null, b: FakeNode | null, keepsTimes: boolean): 'same' | 'differs' | 'unclear' {
  if (a?.kind === 'folder' && b?.kind === 'folder') return 'same'
  if (a?.kind !== 'file' || b?.kind !== 'file' || a.size !== b.size) return 'differs'
  if (!keepsTimes || a.mtime === null || b.mtime === null) return a.size === 0 ? 'same' : 'unclear'
  return Math.abs(Date.parse(a.mtime) - Date.parse(b.mtime)) < 2000 ? 'same' : 'differs'
}

const sideOf = (root: string, path: string, node: FakeNode | null): EntrySide | null =>
  node && { path: root === '' ? path : join(root, path), kind: node.kind, size: node.kind === 'folder' ? null : node.size, mtime: node.mtime }

let count = 0

function rowOf(path: string, a: FakeNode | null, b: FakeNode | null, line: Line | undefined, roots: { a: string; b: string }, { group, choices, asks = false }: Decision): Row {
  const kind: EntryKind = (a ?? b)?.kind ?? 'file'
  const sized = a ?? b
  const shown: RunEntry = {
    id: `e_${++count}`,
    path,
    kind,
    group,
    step: 'none',
    to: '',
    from: '',
    a: sideOf(roots.a, path, a),
    b: sideOf(roots.b, path, b),
    files: 0,
    bytes: sized && sized.kind !== 'folder' ? (sized.size ?? 0) : 0,
    along: 0,
    choices,
    choice: choices[0] ?? 'nothing',
    state: 'open',
    error: null,
    trash: '',
  }
  return { shown, a, b, line, whole: '', leftWith: '', asks, own: { group, choices } }
}

/** Reads one folder after the other. Each result is the next one that it reads, and how long that takes in seconds. */
export function* look({ a, b, asked, lines, keepsTimes, proves, names }: Sides, found: Look, roots: { a: string; b: string }): Generator<{ folder: string; known: number; slow: number }> {
  const which = readPatterns(asked.leave_out)
  const isMirror = asked.mode === 'mirror'
  const folders: { path: string; a: FakeFolder | null; b: FakeFolder | null }[] = [{ path: '', a, b }]
  const newest = (side: 'a' | 'b', node: FakeNode | null) => {
    if (node?.kind !== 'file') return
    found.files[side]++
    if (node.mtime !== null && node.mtime > (found.newest[side] ?? '')) found.newest[side] = node.mtime
  }
  for (let n = 0; n < folders.length; n++) {
    const here = folders[n]
    if (!here) return
    yield { folder: here.path, known: folders.length, slow: Math.max(here.a?.trouble.slow ?? 0, here.b?.trouble.slow ?? 0) }
    const fails = here.a?.trouble.fails ?? here.b?.trouble.fails
    if (fails) {
      const row = rowOf(here.path, here.a, here.b, undefined, roots, { group: 'left', choices: [] })
      row.shown.error = payload('not_copied', fails[1])
      found.rows.push(row)
      found.unread.push(here.path)
      found.holds.add(here.path)
      continue
    }
    const all = new Set([...(here.a?.children.keys() ?? []), ...(here.b?.children.keys() ?? [])])
    for (const name of [...all].toSorted((x, y) => (x.toLowerCase() < y.toLowerCase() ? -1 : 1))) {
      const path = join(here.path, name)
      const [inA, inB] = [here.a?.children.get(name) ?? null, here.b?.children.get(name) ?? null]
      const isFolder = inA?.kind === 'folder' || inB?.kind === 'folder'
      if (isTrash(name)) continue
      const pattern = which(path, isFolder)
      if (isTemporary(name) || pattern >= 0) {
        const line = found.leftOut[pattern]
        if (line) line.names++
        found.holds.add(path)
        continue
      }
      if (!asked.with_system_files && !isFolder && isOneOfSystems(name)) continue
      newest('a', inA)
      newest('b', inB)
      const odd = [inA, inB].find((node) => node && !['file', 'folder'].includes(node.kind))
      if (odd) {
        const row = rowOf(path, inA, inB, undefined, roots, { group: 'left', choices: [] })
        row.shown.error = payload('not_copied', odd.kind === 'link' ? 'it is a link, and links are not copied' : 'it is neither a file nor a folder')
        found.rows.push(row)
        found.holds.add(path)
        continue
      }
      let line = lines.get(path)
      if (line?.isLeft) {
        if (isSamePrint(printOf(inA), line.a) && isSamePrint(printOf(inB), line.b)) {
          found.holds.add(path) // somebody wants it like this
          continue
        }
        line = undefined
      }
      const [stateA, stateB] = [stateOf(inA, line, 'a'), stateOf(inB, line, 'b')]
      if (inA?.kind === 'folder' && inB?.kind === 'folder') {
        found.same.set(path, { a: printOf(inA), b: printOf(inB) })
        folders.push({ path, a: inA, b: inB })
        continue
      }
      if (!proves && inA === null && inB !== null) {
        const row = rowOf(path, inA, inB, line, roots, { group: 'left', choices: [] })
        row.shown.error = payload('not_copied', `it is not in the list of ${names.a}, and such a list does not prove that something is gone`)
        found.rows.push(row)
        found.holds.add(path)
        continue
      }
      const d = decide(stateA, stateB, { a: inA, b: inB }, isMirror, answerOf(inA, inB, keepsTimes))
      if (d.group === '') {
        if (inA && inB) {
          found.same.set(path, { a: printOf(inA), b: printOf(inB) })
          found.equal++
        }
        continue
      }
      found.rows.push(rowOf(path, inA, inB, line, roots, d))
      // Nobody reads what is only in B if nothing there can change.
      if (inA?.kind === 'folder' || (inB?.kind === 'folder' && isMirror)) folders.push({ path, a: inA?.kind === 'folder' ? inA : null, b: inB?.kind === 'folder' ? inB : null })
    }
  }
}

/** Finds files that got another name in A. */
export function findRenames({ rows }: Look): Row[] {
  const trace = (print: Print | null) => (print?.kind === 'file' && print.size ? `${print.size} ${print.mtime}` : '')
  const [fresh, gone] = [new Map<string, Row[]>(), new Map<string, Row[]>()]
  for (const row of rows) {
    const [to, key] = row.shown.group === 'new' && !row.line ? [fresh, trace(printOf(row.a))] : row.shown.group === 'gone' ? [gone, trace(row.line?.a ?? null)] : [null, '']
    if (to && key !== '') to.set(key, [...(to.get(key) ?? []), row])
  }
  const away = new Set<Row>()
  for (const [key, [one, ...others]] of fresh) {
    const [old, ...more] = gone.get(key) ?? []
    if (!one || !old || others.length + more.length > 0) continue
    Object.assign(one.shown, { group: 'moved', from: old.shown.path })
    one.own = { ...one.own, group: 'moved' }
    one.b = old.b
    away.add(old)
  }
  return rows.filter((row) => !away.has(row))
}

const steps: Partial<Record<RunChoice, RunEntry['step']>> = { do: 'copy' }

function wished({ shown: { group, choice } }: Row): RunEntry['step'] {
  const step = steps[choice] ?? 'none'
  if (step === 'none') return 'none'
  return group === 'gone' || group === 'only_there' ? 'delete' : group === 'moved' ? 'move' : 'copy'
}

function* around(path: string): Generator<string> {
  for (let at = parentOf(path); at !== ''; at = parentOf(at)) yield at
}

/** Works out what each row does, and what a folder does with what is in it. */
export function settle(rows: readonly Row[], holds: ReadonlySet<string>): void {
  const folders = new Map(rows.filter((row) => row.shown.kind === 'folder' || row.b?.kind === 'folder').map((row) => [row.shown.path, row]))
  const [stays, comes] = [new Set<string>(), new Set<string>()]
  for (const path of holds) for (const each of around(path)) stays.add(each)
  const deepest = rows.toSorted((x, y) => y.shown.path.split('/').length - x.shown.path.split('/').length)
  for (const row of deepest) {
    const { shown } = row
    if (shown.state !== 'open' || row.own.group === '') continue
    Object.assign(shown, row.own)
    if (shown.choice === 'nothing' && shown.choices.length > 0 && !shown.choices.includes('nothing')) shown.choice = shown.choices[0] ?? 'nothing'
    shown.step = wished(row)
    shown.to = shown.choices.length === 0 || (shown.choices[0] === 'nothing' && shown.step === 'none') ? '' : 'b'
    if (folders.get(shown.path) === row) {
      if (shown.step === 'delete' && stays.has(shown.path)) Object.assign(shown, { group: '', step: 'none', to: '', choices: [], choice: 'nothing' })
      if (shown.step === 'none' && comes.has(shown.path) && ['new', 'returns'].includes(shown.group)) Object.assign(shown, { step: 'copy', choice: 'do' })
    }
    if (row.b && shown.step !== 'delete' && shown.group !== 'moved') for (const each of around(shown.path)) stays.add(each)
    if (shown.step === 'copy' || shown.step === 'move') for (const each of around(shown.path)) comes.add(each)
  }
  for (const row of folders.values()) Object.assign(row.shown, { files: 0, bytes: 0 })
  for (const row of rows) {
    const goes = row.shown.step === 'delete' ? [...around(row.shown.path)].toReversed().flatMap((path) => folders.get(path) ?? []) : []
    const top = goes.find(({ shown }) => shown.step === 'delete' || (shown.group === 'kind' && shown.step === 'copy'))
    row.whole = top?.shown.id ?? ''
    if (top && row.shown.kind !== 'folder') {
      top.shown.files++
      top.shown.bytes += row.shown.bytes
    }
  }
}

export const isGoing = ({ shown: { step }, whole }: Row) => step !== 'none' && step !== '' && whole === ''

const order: readonly RunGroup[] = ['new', 'changed', 'moved', 'returns', 'kind', 'older', 'other_changed', 'gone', 'only_there', 'conflict', 'unclear', 'left']

/** Counts files as people do: a folder is one only if it is a question by itself, or if nobody has looked into it. */
export function countGroups(rows: readonly Row[]): GroupCount[] {
  const groups = new Map<string, GroupCount>()
  for (const { shown } of rows) {
    const { group, to, kind, choices, step, bytes } = shown
    if (group === '') continue
    const isUnread = kind === 'folder' && choices.length === 0 && ['gone', 'only_there'].includes(group)
    const isOne = kind !== 'folder' || group === 'left' || group === 'kind' || isUnread
    const sum: GroupCount = groups.get(`${group} ${to}`) ?? { group, to, files: 0, bytes: 0, undone: 0, folders: 0 }
    sum.files += isOne ? 1 : 0
    sum.folders += isUnread ? 1 : 0
    sum.bytes += kind === 'folder' ? 0 : bytes
    if (step === 'none' && to !== '' && isOne) sum.undone++
    groups.set(`${group} ${to}`, sum)
  }
  return [...groups.values()].toSorted((x, y) => order.indexOf(x.group) - order.indexOf(y.group) || x.to.localeCompare(y.to))
}

/** What a plan does to B, for the brakes. */
export interface Losses {
  deleted: number
  replaced: number
  bytes: number
}

export function lossesOf(rows: readonly Row[]): Losses {
  const all: Losses = { deleted: 0, replaced: 0, bytes: 0 }
  for (const { shown, b } of rows) {
    if (shown.step === 'delete' && shown.kind !== 'folder') all.deleted++
    if (shown.step !== 'copy') continue
    if (shown.group === 'kind' && b?.kind === 'file') all.deleted++
    if (!['new', 'returns', 'kind'].includes(shown.group)) all.replaced++
    if (shown.kind !== 'folder') all.bytes += shown.bytes
  }
  return all
}

const isMuch = (files: number, limit: number | null) => (limit === null ? files >= 10 : files > limit)

/** The numbers of internal/compare/brakes.go. */
export function brakesOf(rows: readonly Row[], found: Look, sides: Pick<Sides, 'a' | 'lines' | 'asked'>, roomB: number | null, held: readonly Brake[]): Brake[] {
  const { deleted, replaced, bytes } = lossesOf(rows)
  const { may_delete: limit } = sides.asked
  const brake = (kind: Brake['kind'], side: 'a' | 'b', files: number, of: number, folder = ''): Brake => ({ kind, side, folder, files, of, held: false })
  const all: Brake[] = []
  const had = [...sides.lines].filter(([, line]) => line.a?.kind === 'file')
  const moved = new Set(rows.map(({ shown }) => shown.from))
  const isAway = new Set(rows.filter(({ shown }) => shown.group === 'gone').map(({ shown }) => shown.path))
  const still = had.filter(([path]) => !isAway.has(path) || moved.has(path)).length
  if (deleted > 0 && (found.files.a === 0 || (still === 0 && isMuch(had.length, limit)))) all.push(brake('empty', 'a', deleted, had.length))
  const older = rows.filter(({ a, line }) => a?.kind === 'file' && line?.a?.mtime && a.mtime !== null && a.mtime < line.a.mtime).length
  const changed = rows.filter(({ a, line }) => a?.kind === 'file' && line?.a && !isSamePrint(printOf(a), line.a)).length
  if (older >= 3 && older * 2 > changed && deleted + replaced > 0) all.push(brake('went_back', 'a', older, changed))
  if (deleted > 0 && still > 0) {
    const emptied = new Map<string, number>()
    for (const [path] of had) for (const each of around(path)) emptied.set(each, (emptied.get(each) ?? 0) + (isAway.has(path) ? 1 : -1_000_000))
    for (const [folder, files] of [...emptied].toSorted(([x], [y]) => (x < y ? -1 : 1))) {
      const isInOther = all.some((each) => each.kind === 'emptied_folder' && folder.startsWith(`${each.folder}/`))
      if (!isInOther && isMuch(files, limit) && isFolderIn(sides.a, folder)) all.push(brake('emptied_folder', 'a', files, files, folder))
    }
  }
  if (roomB !== null && bytes > roomB) all.push(brake('no_room', 'b', bytes, roomB))
  const isMany = limit !== null ? deleted > limit : (deleted > 20 && deleted * 4 > found.files.b) || (deleted > 5 && deleted * 2 > found.files.b) || deleted > 1000
  if (deleted > 0 && isMany) all.push(brake('many_deleted', 'b', deleted, found.files.b))
  if (replaced > 100 && replaced * 2 > found.files.b) all.push(brake('many_replaced', 'b', replaced, found.files.b))
  for (const old of held) {
    if (deleted + replaced > 0 && !all.some((each) => each.kind === old.kind && each.folder === old.folder)) all.push({ ...old, files: old.kind === 'many_deleted' || old.kind === 'empty' ? deleted : old.files, held: true })
  }
  // What goes because the original is empty is one question.
  return all.some(({ kind }) => kind === 'empty') ? all.filter(({ kind }) => kind !== 'many_deleted') : all
}

function isFolderIn(root: FakeFolder, path: string): boolean {
  let here: FakeNode | undefined = root
  for (const name of path.split('/')) here = here?.kind === 'folder' ? here.children.get(name) : undefined
  return here?.kind === 'folder'
}

/** Whether a row waits for the answer to a brake. */
export function isHeld({ shown }: Row, { kind, folder, side, held }: Brake): boolean {
  const deletes = shown.step === 'delete' || (shown.step === 'copy' && shown.group === 'kind')
  const replaces = shown.step === 'copy' && ['changed', 'older', 'other_changed', 'unclear'].includes(shown.group)
  if (shown.step === 'none' || shown.step === '') return false
  if (kind === 'many_deleted' || (kind === 'empty' && held)) return deletes
  if (kind === 'many_replaced' || kind === 'went_back') return deletes || replaces
  const isIn = folder === '' || shown.path === folder || shown.path.startsWith(`${folder}/`) || folder.startsWith(`${shown.path}/`)
  if (kind === 'emptied_folder') return deletes && isIn
  return kind === 'other_side' && side !== undefined ? isIn : true
}

/** The error of a step that finds something else than the plan has shown. */
export function changedSince(row: Row, names: { a: string; b: string }): ErrorPayload {
  const name = nameOf(row.shown.path)
  if (row.shown.step === 'delete') return payload('changed', `“${name}” was changed in ${names.b} after the comparison, so it was not deleted`)
  return payload('changed', `“${name}” was changed in ${names.b} after the comparison, so it was not replaced`)
}
