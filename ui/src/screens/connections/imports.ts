import type { EngineError } from '../../engine/errors'
import type { ChosenEntry, Import, ImportChoice, ImportEntry, NewImport, OptionValue } from '../../engine/types'
import { serverOf } from './texts'

/**
 * What the user has decided and typed. What is missing here follows the preview. These are maps and not
 * objects, because the names come from a file: every object has something under the name "constructor".
 */
export interface Choices {
  /** Whether an entry is wanted, by its key. The others follow their state. */
  chosen: ReadonlyMap<string, boolean>
  labels: ReadonlyMap<string, string>
  /** What was missing in an entry, by its key. Inside are the names of the options, and those from `againOf`. */
  secrets: ReadonlyMap<string, Readonly<Record<string, string>>>
  /** Passphrases by the path of the key file, because many entries share one. */
  passphrases: ReadonlyMap<string, string>
  /** The key files that come from the SSH agent. */
  keysInAgent: ReadonlySet<string>
  /** The entries without a key file that take one from the SSH agent. */
  withAgent: ReadonlySet<string>
  /** The server keys that are not taken over, by `serverKeyOf`. */
  distrusted: ReadonlySet<string>
}

export const noChoices: Choices = {
  chosen: new Map(),
  labels: new Map(),
  secrets: new Map(),
  passphrases: new Map(),
  keysInAgent: new Set(),
  withAgent: new Set(),
  distrusted: new Set(),
}

/** The map with one more value. */
export function withEntry<T>(all: ReadonlyMap<string, T>, key: string, value: T): ReadonlyMap<string, T> {
  return new Map([...all, [key, value]])
}

/** The set with an element, or without it. */
export function withMember(all: ReadonlySet<string>, key: string, on: boolean): ReadonlySet<string> {
  return new Set(on ? [...all, key] : [...all].filter((each) => each !== key))
}

const passphrase = 'key_file_pass'

/**
 * The server key of an entry as a name for it, or null. The engine trusts a key for its address, so the answer
 * counts for all entries that lead there: a "no" for one of them must not be lost because of another one.
 */
export function serverKeyOf({ server_key: key }: ImportEntry): string | null {
  return key && `${key.address} ${key.fingerprint}`
}

/** The key file whose passphrase is missing, or null. A key that is not in a file belongs to its entry alone. */
export function lockedKeyOf(entry: ImportEntry): string | null {
  return entry.needs.includes(passphrase) ? (entry.options['key_file']?.value ?? null) : null
}

/**
 * Where `secrets` has something once more that has to be typed twice, or null. In an encrypted folder without a file all passwords are
 * right, and the first file keeps them there for ever, so nobody would see a mistake in time.
 */
export function againOf({ type }: ImportEntry, field: string): string | null {
  return type === 'crypt' && (field === 'password' || field === 'password2') ? `${field} again` : null
}

/** What has to be typed for this entry alone. */
export function ownNeedsOf(entry: ImportEntry): string[] {
  return lockedKeyOf(entry) === null ? entry.needs : entry.needs.filter((name) => name !== passphrase)
}

/** Whether the SSH agent can stand in for the password that is missing. For rclone, the engine takes it by itself. */
export function canUseAgent({ source, agent }: Import, entry: ImportEntry): boolean {
  return agent && source !== 'rclone' && ['sftp', 'ssh'].includes(entry.type) && entry.needs.includes('pass')
}

/** Whether the key of an entry has a certificate. With the SSH agent, no server would get to see that one. */
export function hasCertificate({ options }: ImportEntry): boolean {
  return Boolean(options['pubkey_file']?.value)
}

/**
 * Whether the SSH agent can stand in for the passphrase of a key. It cannot if the user wants an entry with a certificate for
 * it, or if there is no other one that it could help: the engine wants the passphrase then.
 */
export function canComeFromAgent(preview: Import, file: string, { chosen }: Choices): boolean {
  return preview.agent && !certifiedKeysOf(preview, chosen).has(file)
}

// The last answer for each preview. Every entry asks for it, and it takes a look at all of them.
const certifiedKeys = new WeakMap<Import, { chosen: Choices['chosen']; files: ReadonlySet<string | null> }>()

/**
 * The key files that need their passphrase because of a certificate. Whether an entry comes can depend on this answer, so it
 * only looks at what the user has said.
 */
function certifiedKeysOf(preview: Import, chosen: Choices['chosen']): ReadonlySet<string | null> {
  const last = certifiedKeys.get(preview)
  if (last?.chosen === chosen) return last.files
  const possible = preview.entries.filter((entry) => canChoose(entry) && (chosen.get(entry.key) ?? !isAside(entry)))
  const helped = new Set(possible.filter((entry) => !hasCertificate(entry)).map(lockedKeyOf))
  const certified = possible.filter(hasCertificate)
  const files = new Set(certified.filter((entry) => chosen.get(entry.key) || !helped.has(lockedKeyOf(entry))).map(lockedKeyOf))
  certifiedKeys.set(preview, { chosen, files })
  return files
}

/** Whether a key comes from the SSH agent. The user can have said so when that was still possible. */
export function isFromAgent(preview: Import, file: string, choices: Choices): boolean {
  return choices.keysInAgent.has(file) && canComeFromAgent(preview, file, choices)
}

/** Whether the answer for a key file is one for this entry too. The SSH agent is none for an entry with a certificate. */
export function isOpened(preview: Import, entry: ImportEntry, file: string, choices: Choices): boolean {
  return isFromAgent(preview, file, choices) ? !hasCertificate(entry) : Boolean(choices.passphrases.get(file))
}

/** What is missing in an entry, by the name of the option. */
function missingOf(preview: Import, entry: ImportEntry, choices: Choices): Record<string, string> {
  const missing: Record<string, string> = {}
  const file = lockedKeyOf(entry)
  if (file !== null && !isOpened(preview, entry, file, choices)) {
    missing[passphrase] = canComeFromAgent(preview, file, choices) ? 'Enter the passphrase, or use the SSH agent.' : 'Enter the passphrase.'
  }
  const agent = canUseAgent(preview, entry) && choices.withAgent.has(entry.key)
  const typed = choices.secrets.get(entry.key)
  for (const name of ownNeedsOf(entry)) {
    const again = againOf(entry, name)
    if (!typed?.[name] && !(agent && name === 'pass')) missing[name] = 'Fill this in.'
    else if (again !== null && typed?.[name] !== typed?.[again]) missing[again] = 'The two are not the same.'
  }
  return missing
}

/** Whether everything is there that the entry needs. */
export function isComplete(preview: Import, entry: ImportEntry, choices: Choices): boolean {
  return Object.keys(missingOf(preview, entry, choices)).length === 0
}

export function canChoose({ state }: ImportEntry): boolean {
  return state !== 'blocked'
}

/**
 * The entries without which another one cannot come: the server on its way, or those on whose folders it is built. The engine has a
 * connection for all others already.
 */
function waysOf(preview: Import, entry: ImportEntry): readonly ImportEntry[] {
  return waysIn(preview).ways.get(entry.key) ?? []
}

/** Those that are reached through an entry, or are built on it. */
function behind(preview: Import, { key }: ImportEntry): readonly ImportEntry[] {
  return waysIn(preview).behind.get(key) ?? []
}

/** What each entry needs, and those that need it, by the key. */
interface WaysIn {
  ways: ReadonlyMap<string, readonly ImportEntry[]>
  behind: ReadonlyMap<string, readonly ImportEntry[]>
}

// A file can have thousands of entries, and each one asks for its way and for those behind it.
const allWays = new WeakMap<Import, WaysIn>()

function waysIn(preview: Import): WaysIn {
  const known = allWays.get(preview)
  if (known) return known
  const open = new Map(preview.entries.filter(({ state }) => state !== 'known').map((each) => [each.key, each]))
  const ways = new Map<string, ImportEntry[]>()
  const followers = new Map<string, ImportEntry[]>()
  for (const each of preview.entries) {
    // One that cannot come needs nothing, and can lead to itself.
    const needs = canChoose(each) ? each.leads_to.map((key) => open.get(key)).filter((way) => way !== undefined) : []
    if (needs.length > 0) ways.set(each.key, needs)
    for (const { key } of needs) {
      const others = followers.get(key)
      if (others) others.push(each)
      else followers.set(key, [each])
    }
  }
  const found = { ways, behind: followers }
  allWays.set(preview, found)
  return found
}

/**
 * Whether an entry only comes if the user says so: it is there already, also with other settings, or it is the same as
 * another one, a server for source code, or one that the other program only reads. A passphrase that opens the key of many must not bring it along.
 */
function isAside({ state, notes }: ImportEntry): boolean {
  return state === 'known' || notes.some(({ code }) => ['same_entry', 'git_server', 'other_settings', 'read_only'].includes(code))
}

/**
 * Whether an entry comes. Without a word of the user, that is what the engine suggests, and one that lacks
 * something as soon as it is there. A server comes along with those that are reached through it or built on it.
 */
export function isChosen(preview: Import, entry: ImportEntry, choices: Choices): boolean {
  if (!canChoose(entry)) return false
  const wanted = choices.chosen.get(entry.key) ?? (entry.suggested || (lacksSomething(preview, entry) && !isAside(entry) && canCome(preview, entry, choices)))
  return wanted || behind(preview, entry).some((each) => isChosen(preview, each, choices))
}

/** Whether something is missing in an entry or on the way to it. */
function lacksSomething(preview: Import, entry: ImportEntry): boolean {
  return entry.state === 'needs' || waysOf(preview, entry).some((way) => lacksSomething(preview, way))
}

/** Whether nothing is missing any more, also on the way. */
function canCome(preview: Import, entry: ImportEntry, choices: Choices): boolean {
  return isComplete(preview, entry, choices) && waysOf(preview, entry).every((way) => canCome(preview, way, choices))
}

/** The choices with a word of the user about some entries. Without one, those that need it cannot come. */
export function choose(preview: Import, choices: Choices, entries: readonly ImportEntry[], on: boolean): Choices {
  const all = new Set(entries)
  // It grows here.
  if (!on) for (const each of all) for (const other of behind(preview, each)) all.add(other)
  return { ...choices, chosen: new Map([...choices.chosen, ...[...all].map(({ key }) => [key, on] as const)]) }
}

/** Whether to ask for what the entry lacks. Nobody has to answer for one that does not come. */
export function isAsked(preview: Import, entry: ImportEntry, choices: Choices): boolean {
  return canChoose(entry) && (!isAside(entry) || isChosen(preview, entry, choices))
}

export function chosenOf(preview: Import, choices: Choices): ImportEntry[] {
  return preview.entries.filter((entry) => isChosen(preview, entry, choices))
}

/** A key file with a passphrase, and the entries that use it. */
export interface LockedKey {
  file: string
  entries: ImportEntry[]
}

/** The keys to ask for, those of most entries first. One question for each, however many entries use it. */
export function lockedKeysOf(preview: Import, choices: Choices): LockedKey[] {
  const keys = new Map<string, ImportEntry[]>()
  for (const entry of preview.entries) {
    const file = lockedKeyOf(entry)
    if (file === null || !isAsked(preview, entry, choices)) continue
    const same = keys.get(file)
    if (same) same.push(entry)
    else keys.set(file, [entry])
  }
  return [...keys].map(([file, entries]) => ({ file, entries })).toSorted((a, b) => b.entries.length - a.entries.length)
}

/** What keeps the chosen ones from being saved. */
export interface Problems {
  /** By the path of the key file. */
  keys: ReadonlyMap<string, string>
  /** By the key of the entry. Inside are options, "label" for its name, and "" for the entry as a whole. */
  entries: ReadonlyMap<string, Readonly<Record<string, string>>>
}

export const noProblems: Problems = { keys: new Map(), entries: new Map() }

export function isProblem({ keys, entries }: Problems): boolean {
  return keys.size + entries.size > 0
}

/** What is missing in the entries that the user wants. */
export function problemsOf(preview: Import, choices: Choices): Problems {
  const keys = new Map<string, string>()
  const entries = new Map<string, Record<string, string>>()
  for (const entry of chosenOf(preview, choices)) {
    const missing = missingOf(preview, entry, choices)
    const file = lockedKeyOf(entry)
    if (file !== null && missing[passphrase]) {
      keys.set(file, missing[passphrase])
      delete missing[passphrase]
    }
    if (choices.labels.get(entry.key)?.trim() === '') missing['label'] = 'Give the connection a name.'
    if (Object.keys(missing).length > 0) entries.set(entry.key, missing)
  }
  return { keys, entries }
}

/** The place of an error that the engine has found in one entry, or null if it is not about one. */
export function placeOfError(preview: Import, { message, details }: Pick<EngineError, 'message' | 'details'>): Problems | null {
  const entry = preview.entries.find(({ key }) => key === details?.entry)
  if (!entry) return null
  const field = details?.field ?? ''
  const file = lockedKeyOf(entry)
  if ((field === passphrase || field === 'use_agent') && file !== null) return { ...noProblems, keys: new Map([[file, message]]) }
  const seen = field === 'label' || ownNeedsOf(entry).includes(field)
  return { ...noProblems, entries: new Map([[entry.key, { [seen ? field : '']: message }]]) }
}

/** What is sent to the engine. It has nothing that was typed for an entry which does not come. */
export function choiceOf(preview: Import, choices: Choices): ImportChoice {
  return { entries: chosenOf(preview, choices).map((entry) => chosenEntry(preview, entry, choices)) }
}

function chosenEntry(preview: Import, entry: ImportEntry, choices: Choices): ChosenEntry {
  const { key } = entry
  const serverKey = serverKeyOf(entry)
  const label = choices.labels.get(key)?.trim()
  const file = lockedKeyOf(entry)
  // The agent stands in for a password or for a passphrase. The other one can still be missing.
  const noPassword = canUseAgent(preview, entry) && choices.withAgent.has(key)
  const noPassphrase = file !== null && isFromAgent(preview, file, choices)
  const secrets: Record<string, string> = {}
  for (const name of ownNeedsOf(entry)) {
    const value = choices.secrets.get(key)?.[name]
    if (value && !(noPassword && name === 'pass')) secrets[name] = value
  }
  const phrase = file === null || noPassphrase ? undefined : choices.passphrases.get(file)
  if (phrase) secrets[passphrase] = phrase
  return {
    key,
    ...(label !== undefined && label !== entry.label && { label }),
    ...(Object.keys(secrets).length > 0 && { secrets }),
    ...((noPassword || noPassphrase) && { use_agent: true }),
    ...(serverKey !== null && !choices.distrusted.has(serverKey) && { trust: true }),
  }
}

/**
 * The choices for the same file after it was read again. An entry that leads to another place than before is
 * a new one: a password that was typed for the old server must not go to another one.
 */
export function carryOver(choices: Choices, before: Import, after: Import): Choices {
  const old = new Map(before.entries.map((entry) => [entry.key, entry]))
  const same = new Set<string>()
  // What was imported meanwhile is not wanted once more, unless the user says so again.
  const come = new Set<string>()
  for (const entry of after.entries) {
    const last = old.get(entry.key)
    if (last && placeOf(before, last) === placeOf(after, entry)) same.add(entry.key)
    if (entry.state === 'known' && last?.state !== 'known') come.add(entry.key)
  }
  const kept = <T>(all: ReadonlyMap<string, T>) => new Map([...all].filter(([key]) => same.has(key)))
  // Whoever does not trust the known key of a server does not trust another one either.
  const refused = after.entries.filter(({ server_key: key }) => key && [...choices.distrusted].some((each) => each.startsWith(`${key.address} `)))
  return {
    ...choices, // a passphrase belongs to a file on this computer
    distrusted: new Set([...choices.distrusted, ...refused.map(serverKeyOf).filter((each) => each !== null)]),
    // A "no" is never wrong, wherever the entry leads.
    chosen: new Map([...choices.chosen].filter(([key, on]) => !come.has(key) && (!on || same.has(key)))),
    labels: kept(choices.labels),
    secrets: kept(choices.secrets),
    withAgent: new Set([...choices.withAgent].filter((key) => same.has(key))),
  }
}

/**
 * What rclone writes into its file by itself when it uses a connection, and what says nothing about where that leads: those that
 * are "Passing" in the table of the engine, internal/policy/written.go.
 */
export const writtenByUse = new Set([
  '_auth_session',
  'asks',
  'authorization',
  'authorization_expiry',
  'captcha_token',
  'client_access_token',
  'client_refresh_token',
  'client_salted_key_pass',
  'client_uid',
  'configVersion',
  'cookies',
  'device_id',
  'hns',
  'master_key',
  'session_id',
  'shell_type',
  'token',
  'token_expiry',
  'version',
  'web_token',
])

/** Everything that says where an entry leads and what goes there, as one text. The same address behind another server is another place. */
const placeOf = (preview: Import, entry: ImportEntry): string => JSON.stringify(partsOf(preview, entry))

/** Not as text yet: each one around it would write all quotes in that once more. */
function partsOf(preview: Import, entry: ImportEntry): unknown[] {
  const { type, root, options, way, builds_on: folders } = entry
  const sorted = Object.entries(options)
    .filter(([name]) => !writtenByUse.has(name))
    .toSorted(([a], [b]) => (a < b ? -1 : 1))
  // What is built on another one leads somewhere else as soon as that does. One that cannot be chosen has nothing that could go to another
  // place, and it can be built on itself.
  const below = canChoose(entry) ? folders.map((folder) => preview.entries.find(({ key }) => key === folder.entry)) : []
  return [type, root, sorted.map(([name, { value, set }]) => [name, value, set]), way, folders, below.map((each) => each && partsOf(preview, each))]
}

/** The entries that have every word of a search in their name, service or address. */
export function searchEntries(entries: readonly ImportEntry[], search: string, nameOf: (type: string) => string): ImportEntry[] {
  const words = search.toLowerCase().split(/\s+/).filter(Boolean)
  return entries.filter((entry) => {
    const text = [entry.key, entry.label, entry.type, nameOf(entry.type), serverOf(entry), entry.root].join(' ').toLowerCase()
    return words.every((word) => text.includes(word))
  })
}

/**
 * The settings that say who gets something beside the server: a proxy on the way, addresses for the
 * sign-in, and files of this computer. The file can come from a stranger, so these are always in sight. The
 * engine has a note for some of them, which says more, or only that it is a file.
 */
export function worthSeeing({ options, notes }: ImportEntry): [name: string, option: OptionValue][] {
  const noted = (name: string, code: string) => notes.some((note) => note.field === name && note.code === code)
  return Object.entries(options)
    .filter(([name, { value }]) => {
      if (!value || noted(name, 'other_address')) return false
      return noted(name, 'reads_file') || /(^|_)(file|proxy|auth_url|token_url|tokenurl)$/i.test(name)
    })
    .toSorted(([a], [b]) => a.localeCompare(b, 'en'))
}

/** The most that a file can have, and all files together, as in the engine. A larger one is not even read. */
export const mostBytes = 1 << 20
export const mostTogether = 4 << 20

/** The request for some files: the usual ones, or those that the user has picked. The bytes of them stay as they are. */
export async function requestFor(source: string, files: readonly File[], password: string, without = false): Promise<NewImport> {
  const sent = await Promise.all(files.map(async (file) => ({ name: file.name, data: toBase64(new Uint8Array(await file.arrayBuffer())) })))
  const [first] = sent
  return {
    source,
    ...(first && (sent.length === 1 ? { data: first.data } : { files: sent })),
    ...(password && { password }),
    ...(without && { without_password: true }),
  }
}

function toBase64(bytes: Uint8Array): string {
  let text = ''
  // A call can have only so many arguments.
  for (let at = 0; at < bytes.length; at += 8192) text += String.fromCharCode(...bytes.subarray(at, at + 8192))
  return btoa(text)
}
