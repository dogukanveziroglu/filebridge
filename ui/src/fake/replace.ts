import type { Transfer } from '../engine/types'
import type { FakeFile, FakeNode } from './tree'

// What a copy does with a file whose name is taken, if it may give that name to the new one. The rules are
// in docs/design/engine.md, "Replacing files".

/** Whether a copy gives new files the names of old ones. */
export const isReplacing = ({ operation, on_conflict: rule }: Pick<Transfer, 'operation' | 'on_conflict'>) =>
  operation === 'copy' && (rule === 'replace' || rule === 'update')

/** What an update finds out about a file: it replaces the one at the target, or that is the same, newer, or nobody can tell. */
export type Verdict = 'replace' | 'unchanged' | 'newer' | 'unknown'

/** Whether an update copies a file. `step` is how exactly the target keeps times, in milliseconds. */
export function compare(source: Omit<FakeFile, 'kind'>, target: Omit<FakeFile, 'kind'>, step = 1): Verdict {
  if (source.mtime === null || target.mtime === null) return 'unknown'
  const [ours, its] = [Date.parse(source.mtime), Date.parse(target.mtime)]
  const isRounded = Math.abs(ours - its) < step && (ours % step === 0 || its % step === 0)
  // A size that is not known says nothing against two times that are the same.
  const hasOtherSize = source.size !== null && target.size !== null && source.size !== target.size
  if (ours === its || isRounded) return hasOtherSize ? 'replace' : 'unchanged'
  return ours > its ? 'replace' : 'newer'
}

/** What a copy with one of these rules does with a file if `there` has its name. `keepsTimes` is about the target. */
export function decide(rule: string, source: FakeNode | null, there: FakeFile, keepsTimes: boolean): Verdict {
  if (rule === 'replace') return 'replace'
  // The servers keep whole seconds.
  return keepsTimes && source?.kind === 'file' ? compare(source, there, 1000) : 'unknown'
}

/** Why an update leaves out a file that differs, or can differ. */
export function whyLeftOut(verdict: 'newer' | 'unknown', name: string, source: FakeNode | null, there: FakeFile): string {
  if (verdict === 'unknown') return `"${name}" exists already at the target, and nobody can tell which of the two is newer`
  const [its, ours] = [there, source].map((node) => node?.mtime?.slice(0, 19).replace('T', ' '))
  return `"${name}" at the target is newer (${its} there, ${ours} here, in UTC)`
}
