import type { Problem } from '../../engine/types'
import { type Followed, mostHits } from '../../engine/walks'
import { formatBytes, formatCount, plural, unknown } from '../../lib/format'
import { isWithin } from '../../lib/paths'
import { sentence, visibleText } from '../../lib/text'

/** Why there can be more than what a walk has found or counted, in sentences. None if it is all. */
export function whyNotAll({ walk, end, error }: Followed): string[] {
  const reasons: string[] = []
  if (end === 'stopped') reasons.push('You have stopped it.')
  if (end === 'left') reasons.push('It has stopped because you have opened another folder.')
  if (end === 'full') reasons.push(`These are the first ${formatCount(mostHits)}. To see the others, search for more of the name.`)
  if (end === 'broken' && error) reasons.push(sentence(error.message))
  if (!walk) return reasons
  if (walk.state === 'stopped' && walk.reason) {
    const why = sentence(walk.reason.message)
    reasons.push(walk.reason.code === 'changed' ? why : `It has waited for too long. ${why}`)
  }
  if (walk.unread > 0) reasons.push(`${plural(walk.unread, 'folder')} could not be read, or not completely.`)
  if (walk.unsized > 0) reasons.push(`Nobody knows the size of ${plural(walk.unsized, 'file')}, such as documents of an online service.`)
  if (!walk.is_proven) reasons.push('This server never says whether a list is complete.')
  return reasons
}

/** The question of a service that can charge for requests. */
export function costText(requests: number): string {
  return `This has sent ${plural(requests, 'request')}, and the service may charge for them.`
}

/** What a walk waits for, or null if it is at work. Then its server, a person or another walk has to do something. */
export function waitText({ walk, end, error }: Followed): string | null {
  if (end !== null) return null
  if (error) return `Waiting: ${sentence(error.message)}`
  return walk?.state === 'waiting' && walk.reason ? `Waiting: ${sentence(walk.reason.message)}` : null
}

/** The place of a problem as it is below the folder of the walk. */
export function placeBelow(folder: string, path: string): string {
  if (path === folder || !isWithin(folder, path)) return path
  return folder === '' ? path : path.slice(folder.length + 1)
}

/** What stands in the list for the size of a folder. */
export interface SizeText {
  text: string
  /** How many files that are, and why it can be more. */
  tip: string
  tone: 'counting' | 'whole' | 'unsure'
}

const mostNamed = 3

/** Whether a count has ended and has a number. It has none if it has not even seen what is in the folder itself. */
export function isCounted({ walk, end }: Followed): boolean {
  return walk !== null && end !== null && (walk.files + walk.folders > 0 || (end === 'done' && walk.unread === 0))
}

export function sizeText(followed: Followed, path: string): SizeText {
  const { walk, end } = followed
  if (!walk) {
    return end === null ? { text: '…', tip: 'This is counted in a moment.', tone: 'counting' } : { text: unknown, tip: whyNotAll(followed).join(' '), tone: 'unsure' }
  }
  const what = `${plural(walk.files, 'file')} and ${plural(walk.folders, 'folder')}`
  const bytes = formatBytes(walk.bytes)
  if (end === null) {
    const waiting = walk.state === 'asks' ? costText(walk.requests) : waitText(followed)
    return { text: `${bytes}…`, tip: [waiting ?? 'Still counting.', `${what} so far.`].join(' '), tone: waiting === null ? 'counting' : 'unsure' }
  }
  const reasons = whyNotAll(followed)
  if (reasons.length === 0) return { text: bytes, tip: `${what}.`, tone: 'whole' }
  const tip = [...reasons, ...namesOf(walk.problems, walk.unread, path)].join(' ')
  if (!isCounted(followed)) return { text: unknown, tip, tone: 'unsure' }
  return { text: `at least ${bytes}`, tip: `${what}. ${tip}`, tone: 'unsure' }
}

/** The first folders that were not read, each with the reason. */
function namesOf(problems: readonly Problem[], unread: number, folder: string): string[] {
  const named = problems.slice(0, mostNamed).map(({ path, error }) => {
    const reason = sentence(error.message)
    return path === folder ? reason : `“${visibleText(placeBelow(folder, path))}”: ${reason}`
  })
  return unread > named.length && named.length > 0 ? [...named, `And ${formatCount(unread - named.length)} more.`] : named
}
