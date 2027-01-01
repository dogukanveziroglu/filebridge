import type { ImportEntry, ImportNote } from '../../engine/types'
import { formatCount } from '../../lib/format'
import { folderText } from '../../lib/paths'
import { sentence, visibleText } from '../../lib/text'

/** The program that a file with settings belongs to. */
export function programName(source: string): string {
  return programs.get(source) ?? visibleText(source)
}

const programs = new Map([
  ['rclone', 'rclone'],
  ['ssh', 'SSH'],
  ['filezilla', 'FileZilla'],
  ['cyberduck', 'Cyberduck and Mountain Duck'],
  ['winscp', 'WinSCP'],
  ['filebridge', 'filebridge'],
])

/** What an entry says about folders and groups, in the words of people. */
export function wordsOf({ start, download_to: downloads, groups }: ImportEntry): string {
  return [start && `Begins in ${start}`, downloads && `Downloads go to ${downloads}`, groups.length > 0 && `${groups.length === 1 ? 'Group' : 'Groups'}: ${groups.join(', ')}`]
    .filter(Boolean)
    .map((text) => visibleText(String(text)))
    .join(' · ')
}

/** A message of the engine as a sentence. The names of programs and of the option keep their first letter. */
export function plain(message: string, option = ''): string {
  const text = sentence(message)
  if (option !== '' && message.startsWith(option)) return option.charAt(0) + text.slice(1)
  return text.replace(/^(Rclone|Filebridge|Ssh)\b/, (name) => (name === 'Ssh' ? 'SSH' : name.toLowerCase()))
}

/** The last part of a path, also of one from Windows. */
export function fileName(path: string): string {
  return visibleText(path.split(/[/\\]/).findLast(Boolean) ?? path)
}

/** "nas, web and 6 more". */
export function someOf(names: readonly string[], most = 3): string {
  const shown = names.map(visibleText)
  // "and 1 more" would be longer than most names.
  if (shown.length <= most + 1) return joined(shown)
  return `${shown.slice(0, most).join(', ')} and ${formatCount(shown.length - most)} more`
}

/** On which folders an entry is built: "in nas: backup/vault". For one that cannot come, only the names in the file are known. */
export function foldersOf({ type, builds_on: folders, leads_to: leads }: ImportEntry): string {
  if (folders.length === 0) {
    // For a server on the way, there is a note.
    return leads.length > 0 && !['sftp', 'ssh'].includes(type) ? `leads to ${someOf(leads)}` : ''
  }
  const all = folders.map(({ entry, path }) => (entry === '' ? `${folderText(`/${path}`)} on this computer` : path === '' ? entry : `${entry}: ${path}`))
  return `in ${someOf(all)}`
}

export function joined(names: readonly string[]): string {
  return names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} and ${names.at(-1)}`
}

const certificates = 'filebridge always checks certificates. If nobody can check the one of the server, the connection does not work.'
const methods = 'filebridge uses only methods that count as safe. A very old server may not have them.'

// Why a setting stays behind, by its name in rclone, where the engine only says that it is less secure.
const leftOut = new Map([
  ['no_check_certificate', certificates],
  ['plex_insecure', certificates],
  ['allow_insecure_tls_ciphers', methods],
  ['use_insecure_cipher', methods],
  ['ciphers', methods],
  ['key_exchange', methods],
  ['macs', methods],
  ['auth_redirect', 'filebridge does not pass your password on to another server.'],
])

/**
 * A note about an entry in the words of people. The engine adds codes over time, and its own text is good
 * enough for those that are unknown here. It also stays where only it knows the details, such as a path.
 */
export function noteText({ code, field, message }: ImportNote): string {
  switch (code) {
    case 'not_encrypted':
      return 'It is not encrypted, so others could read your password and your files. filebridge only allows that for this computer.'
    case 'password_as_text':
      return 'The password in the file is not written in the way of rclone, so it cannot be read. Enter it here.'
    case 'left_out': {
      const why = leftOut.get(field)
      return why ? `Left out: ${visibleText(field)}. ${why}` : plain(message, field)
    }
    case 'other_settings':
      return `${plain(message)} Choose it only if you want a second connection.`
    default:
      return plain(message)
  }
}

function kindOf({ code }: ImportNote): 'address' | 'left_out' | 'other' {
  if (code === 'other_address') return 'address'
  return code === 'left_out' ? code : 'other'
}

// The row says these in another place.
const inRow = new Set(['reads_file', 'other_secret', 'other_sign_in'])

// So many settings that are left out are named at once. A file can have a lot of them.
const mostLeftOut = 3

/**
 * The notes to show with an entry, and more settings that are left out. The addresses that get something of the
 * user beside the server stand out, because the file can come from a stranger. Notes about something that is
 * missing stand below its field, and what else is in sight in a row needs no note. One that is there already asks
 * for nothing after the import, unless it is `chosen` and comes a second time.
 */
export function notesOf(entry: ImportEntry, chosen = false): { addresses: string[]; notes: string[]; more: string[] } {
  const isDone = entry.state === 'known' && !chosen
  const all = entry.notes.filter(
    ({ code, field }) => !entry.needs.includes(field) && !inRow.has(code) && !(isDone && code === 'sign_in_later'),
  )
  const texts = (kind: ReturnType<typeof kindOf>) => [...new Set(all.filter((note) => kindOf(note) === kind).map(noteText))]
  const [addresses, others, left] = [texts('address'), texts('other'), texts('left_out')]
  if (entry.state === 'blocked') {
    // Nothing of it comes, so only the reason matters.
    const reasons = others.length > 0 ? others : left
    return { addresses: [], notes: reasons.length > 0 ? reasons : ['filebridge cannot import this entry.'], more: [] }
  }
  // One more line would be as long as the text about it.
  const shown = left.length > mostLeftOut + 1 ? mostLeftOut : left.length
  return { addresses, notes: [...others, ...left.slice(0, shown)], more: left.slice(shown) }
}

/** How an entry is like a connection that is there. `label` is the name of that one, if it is known. */
export function sameText({ notes }: ImportEntry, label: string | undefined): string {
  const other = notes.find(({ code }) => code === 'other_secret')
  const name = label === undefined ? 'that connection' : `“${visibleText(label)}”`
  if (!other) {
    // Many services renew it, so there is nothing to do. The engine knows whether anybody has signed in at all.
    const renewed = notes.find(({ code }) => code === 'other_sign_in')
    return renewed ? plain(renewed.message) : label === undefined ? 'It is there already.' : `Already there as ${name}.`
  }
  const text = label === undefined ? plain(other.message) : `Like ${name}, but with another password or key, or none.`
  return `${text} If that has changed, give ${name} the new one in the list of connections, with “Change the sign-in” or “Sign in again”.`
}

/** What stands below the field for something that is missing. */
export function hintOf(entry: ImportEntry, field: string): string | undefined {
  const note = entry.notes.find((each) => each.field === field)
  return note && noteText(note)
}

/** What the engine knows about the SSH agent and the passphrase of a key, such as that the agent does not have the key. */
export function agentHintOf(entries: readonly ImportEntry[]): string {
  const all = entries.flatMap(({ notes }) => notes.filter(({ code, field }) => code === 'agent' && field === 'key_file_pass'))
  return [...new Set(all.map(noteText))].join(' ')
}

/**
 * A preview that the engine does not have any more. It also ends when everything was saved, whose answer can be
 * lost or belong to another window, so nobody here knows that nothing was imported.
 */
export const overTitle = 'The file has to be read again'
export const overText =
  'filebridge forgets what it has read from a file after some minutes, when you leave the page, and when it has read several others since. If something was imported in between, it then stands under “Already there”.'
