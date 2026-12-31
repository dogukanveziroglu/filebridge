import { isBuilt } from '../../engine/lens'
import type { Connection, Contact, ErrorPayload } from '../../engine/types'
import type { Checked } from './checks'
import { isAway } from './volumeWords'

/** What the last use of a connection says about it, whatever has used it: a list, a transfer, or a program in a mounted folder. */
export type LastUse =
  | { state: 'answered'; at: string }
  /** The server did not answer. */
  | { state: 'silent'; at: string; failure: ErrorPayload }
  /** The server wants something first, such as another password. */
  | { state: 'refused'; at: string; failure: ErrorPayload }
  /** Before the engine has started. */
  | { state: 'used'; at: string }
  | { state: 'never' }

/** For a connection that is built on others, their servers say it. `behind` are those that are reached through it, see `Ways`. */
export function lastUseOf(connection: Connection, all: readonly Connection[], behind: readonly Connection[] = []): LastUse {
  const { used_at: usedAt, servers, contact } = connection
  const contacts = isBuilt(connection) ? all.filter(({ id }) => servers.includes(id)).map((each) => each.contact) : [throughIt(contact, behind)]
  const failed = contacts.find(({ failure }) => failure !== null)
  if (failed?.failure && failed.failed_at !== null) return { state: isAway(failed.failure) ? 'silent' : 'refused', at: failed.failed_at, failure: failed.failure }
  if (isBuilt(connection) && usedAt === null) return { state: 'never' } // the others can have been used without it
  const answers = contacts.flatMap((each: Contact) => each.answered_at ?? [])
  const first = answers.toSorted((a, b) => Date.parse(a) - Date.parse(b))[0]
  if (first !== undefined && answers.length === contacts.length) return { state: 'answered', at: first }
  return usedAt === null ? { state: 'never' } : { state: 'used', at: usedAt }
}

const when = (at: string | null) => (at === null ? 0 : Date.parse(at))

/** An answer that came through a server is an answer of that one too, and the engine notes it only for the last one. So is a failure that names it. */
function throughIt(contact: Contact, behind: readonly Connection[]): Contact {
  let last = contact
  const isNews = (at: string | null) => when(at) > Math.max(when(last.answered_at), when(last.failed_at))
  for (const { contact: other } of behind) {
    if (isNews(other.answered_at)) last = { ...last, answered_at: other.answered_at, failed_at: null, failure: null }
    if (other.failure?.details?.connection === contact.connection && isNews(other.failed_at)) last = { ...last, failed_at: other.failed_at, failure: other.failure }
  }
  return last
}

/**
 * What a check still says after the last use, or nothing. The engine hears of every answer and of every failure, so a server that has
 * answered since then has settled what a check has met. And one that has refused the sign-in since then does not work any more.
 */
export function stillTrue(checked: Checked | undefined, use: LastUse): Checked | undefined {
  if (!checked || checked.state === 'checking' || !('at' in use) || Date.parse(use.at) <= Date.parse(checked.at)) return checked
  if (checked.state === 'works') return use.state === 'refused' ? undefined : checked
  const isAboutServer = ['remote_unreachable', 'remote_timeout', 'remote_auth_failed', 'trust_required', 'code_required'].includes(checked.error.code)
  return isAboutServer && use.state === 'answered' ? undefined : checked
}
