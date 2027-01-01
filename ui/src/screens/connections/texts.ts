import { type EngineError, errorTitle, isUnsure } from '../../engine/errors'
import { isBuilt } from '../../engine/lens'
import type { Check, Connection, Field, OptionValue, ProviderSummary } from '../../engine/types'
import { plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { withEnd } from './volumeWords'

/** The providers that most people look for, in the order in which they are offered first. */
export const common: readonly { type: string; name: string; about: string }[] = [
  { type: 'sftp', name: 'SFTP', about: 'Any server that you reach with SSH' },
  { type: 's3', name: 'S3', about: 'Amazon S3 and services that work like it' },
  { type: 'drive', name: 'Google Drive', about: 'With a client id of your own from Google' },
  { type: 'onedrive', name: 'Microsoft OneDrive', about: 'OneDrive and SharePoint, private or at work' },
  { type: 'dropbox', name: 'Dropbox', about: 'You sign in with your browser' },
  { type: 'webdav', name: 'WebDAV', about: 'Nextcloud, ownCloud, SharePoint and others' },
  { type: 'smb', name: 'SMB', about: 'Windows shares, Samba and most NAS devices' },
  { type: 'ftp', name: 'FTP', about: 'Older web hosts; only with TLS' },
]

/** Connections that are built on folders of others. rclone calls them remotes. */
export const special: readonly { type: string; name: string; about: string }[] = [
  { type: 'crypt', name: 'Encrypted folder', about: 'A folder on any server in which others see only noise' },
  { type: 'cryptomator', name: 'Vault of Cryptomator', about: 'One that is there, to read and to copy out of it' },
  { type: 'combine', name: 'Several folders side by side', about: 'Folders of one or more connections, together in one' },
  { type: 'alias', name: 'Folder of a connection', about: 'A folder that you need often, under a name of its own' },
]

// What people type when they look for a provider whose title does not say it.
const keywords: Record<string, string> = {
  sftp: 'ssh scp linux server nas',
  ssh: 'jump bastion gateway proxyjump tunnel',
  s3: 'aws minio wasabi cloudflare r2 digitalocean spaces ceph garage hetzner scaleway linode ovh backblaze seaweedfs bucket',
  webdav: 'nextcloud owncloud sharepoint fastmail infinitescale nas http dav',
  smb: 'windows share samba cifs nas network drive',
  ftp: 'ftps web host',
  'google cloud storage': 'gcs bucket',
  drive: 'gdrive google docs',
  onedrive: 'sharepoint office 365 teams',
  azureblob: 'container bucket',
  mailru: 'mail.ru',
  crypt: 'encryption encrypted vault password',
  cryptomator: 'encrypted vault passphrase masterkey',
  alias: 'favourite favorite shortcut',
  combine: 'join merge together',
  local: 'disk folder this computer',
}

/** The name of a provider in a list, where rclone's titles are often a whole sentence. */
export function providerName(type: string, providers: readonly ProviderSummary[] | null): string {
  if (type === 'ssh') return 'SSH'
  const built = special.find((each) => each.type === type)?.name
  if (built !== undefined) return built
  return common.find((each) => each.type === type)?.name ?? providers?.find((each) => each.type === type)?.title ?? type
}

/** The name in a sentence: "Google Cloud Storage (this is not Google Drive)" is too much there. */
export function shortName(name: string): string {
  return name.replace(/ \(.*\)$/, '')
}

function rank(type: string): number {
  const at = common.findIndex((each) => each.type === type)
  return at < 0 ? common.length : at
}

/** The providers that fit every word of a search: those that begin with it, then the common ones. */
export function searchProviders(providers: readonly ProviderSummary[], search: string): ProviderSummary[] {
  const start = search.trim().toLowerCase()
  const words = start.split(/\s+/).filter(Boolean)
  // Enter takes the first one, and "Google Cloud Storage (this is not Google Drive)" is not it.
  const begins = ({ type, title }: ProviderSummary) => [type, title.toLowerCase()].some((text) => text.startsWith(start))
  return providers
    .filter(({ type, title }) => {
      const { name = '', about = '' } = [...common, ...special].find((each) => each.type === type) ?? {}
      const text = [type, title, name, about, keywords[type] ?? ''].join(' ').toLowerCase()
      return words.every((word) => text.includes(word))
    })
    .toSorted((a, b) => Number(begins(b)) - Number(begins(a)) || rank(a.type) - rank(b.type))
}

// Names of options that say too little or something else than the field asks for.
const labels: Record<string, string> = {
  host: 'Server',
  user: 'User name',
  username: 'User name',
  pass: 'Password',
  url: 'Address',
  vendor: 'Service',
  key_pem: 'Private key',
  key_file: 'Private key file',
  key_file_pass: 'Passphrase of the private key',
  key_use_agent: 'Always use the SSH agent',
  pubkey: 'Public certificate',
  pubkey_file: 'Public certificate file',
  tls: 'TLS from the start (implicit)',
  explicit_tls: 'TLS on the normal port (explicit)',
  jump: 'Reach it through',
  '2fa': 'Second factor (2FA)',
}

const capitals: Record<string, string> = Object.fromEntries(
  [
    'ACL', 'API', 'ARN', 'AWS', 'CDN', 'FTP', 'HTTP', 'HTTP2', 'IAM', 'IBM', 'ID', 'KMS', 'MD5', 'MFA', 'MSI', 'OTP',
    'PEM', 'SAS', 'SDK', 'SHA1', 'SHA256', 'SPN', 'SSE', 'SSH', 'STS', 'TLS', 'TLS13', 'UID', 'URL', 'UTF8', 'UUID',
  ].map((word) => [word.toLowerCase(), word]),
)

/** The label of an option: "secret_access_key" becomes "Secret access key". */
export function labelOf(name: string): string {
  const own = labels[name]
  if (own !== undefined) return own
  const text = name
    .split('_')
    .filter(Boolean)
    .map((word) => capitals[word] ?? word)
    .join(' ')
  return text.charAt(0).toUpperCase() + text.slice(1)
}

// rclone does not say how these are written, and its errors only appear after a try.
const formats: Partial<Record<Field['kind'], string>> = {
  size: 'A size such as 64Mi or 1.5Gi.',
  duration: 'A time span such as 30s, 5m or 1h.',
  time: 'A date such as 2026-12-31, or an age such as 2h.',
}

// What rclone says about the fields of a server that nearly everybody fills in, and what a person who has never heard of PEM or of an agent needs
// to know there. Another text of rclone is shown as it is.
const own: Record<string, string> = {
  'SSH host to connect to.': 'The name or the number of the server, such as nas.local or 192.0.2.10.',
  'SMB server hostname to connect to.': 'The name or the number of the server, such as nas.local or 192.0.2.10.',
  'FTP host to connect to.': 'The name of the server, such as ftp.example.com.',
  'SSH username.': 'Your name on the server.',
  'SMB username.': 'Your name on the server.',
  'FTP username.': 'Your name on the server.',
  'SSH port number.': 'Nearly always 22.',
  'SMB port number.': 'Nearly always 445.',
  'FTP port number.': 'Mostly 21.',
  'SSH password.': 'Your password on the server.',
  'SSH password, leave blank to use ssh-agent.': 'Your password on the server. Leave it empty if you sign in with a key.',
  'SMB password.': 'Your password on the server.',
  'FTP password.': 'Your password on the server.',
  'Raw PEM-encoded private key.': 'The key itself, if you would rather paste it than name its file.',
  'Path to PEM-encoded private key file.': 'If you sign in with a key: its file, such as ~/.ssh/id_ed25519.',
  'The passphrase to decrypt the PEM-encoded private key file.': 'Only if the key has one.',
}

// "SSH password, leave blank to use ssh-agent." or a sentence of its own.
const aboutBlank = /, leave blank\b[^.\n]*|(?<=^|[.\n] ?)(?:If you )?leave (?:it )?blank\b[^.\n]*\.?/gim

/**
 * The help of an option: what always stands below the field, and the rest for those who ask. If an empty field `keeps`
 * what is saved, it does not mean what rclone says about it, so that is left out.
 */
export function helpOf(field: Field, keeps = false): { short: string; more: string } {
  const text = (keeps ? field.help.replaceAll(aboutBlank, '') : field.help).trim()
  // Up to a line that begins something new: an empty one, a new sentence or a list. A line that
  // goes on in lower case only belongs to a text that was wrapped.
  const end = /\n(?=\s*(?:\n|[A-Z*-]))/.exec(text)?.index ?? text.length
  const extra = [formats[field.kind], field.class === 'file' && 'filebridge reads this file on the computer it runs on.']
  const said = text.slice(0, end).replaceAll(/\s*\n\s*/g, ' ')
  const more = text.slice(end).trim()
  return {
    short: [own[said] ?? said, ...extra].filter(Boolean).join(' '),
    more: own[said] !== undefined && /^E\.g\. "\S+"\.$/.test(more) ? '' : more, // ours has an example
  }
}

// Few people need these, and with them the button to save is far below what everybody has to fill in.
const rare: Record<string, readonly string[]> = {
  sftp: ['pubkey', 'pubkey_file', 'key_use_agent', 'disable_hashcheck'],
  smb: ['domain', 'spn', 'use_kerberos'],
}

/** Whether a setting that rclone counts among the usual ones stands with the advanced ones here. */
export function isRare(type: string, name: string): boolean {
  return rare[type]?.includes(name) ?? false
}

/** Why an option cannot be set, for the classes that the engine refuses; null for the others. */
export function refusedBecause(field: Field): string | null {
  switch (field.class) {
    case 'exec':
      return 'It can run a program on this computer.'
    case 'weakens':
      return 'It makes the connection less secure.'
    case 'reference':
      return 'It needs another connection, which is not supported yet.'
    case 'managed':
      return 'filebridge sets it itself.'
    default:
      return null
  }
}

// What an empty "Folder" means differs, and a wrong guess ends in a confusing error.
const rootHints: Record<string, string> = {
  sftp: 'Empty for your home folder. A path with / at the start begins at the top of the server.',
  s3: 'A bucket, or a bucket and a folder, such as photos/2026. Empty for all buckets.',
  smb: 'A share, or a share and a folder, such as public/scans. Empty for all shares.',
  local: 'Empty for your home folder.',
}

/** What to say below the field for the folder in which a connection begins. */
export function rootHint(type: string): string {
  return rootHints[type] ?? 'Where the connection begins. Empty for the start that the provider sets.'
}

// Options that hold an address, the most telling first.
const places = ['host', 'url', 'endpoint', 'namenode', 'site', 'auth', 'api_url', 'provider', 'region']
const people = ['user', 'username', 'email', 'account', 'apple_id']

/**
 * Where a connection leads, as people write it: "backup@192.0.2.10:2222". It is empty for a
 * provider with a single address, whose name already says it.
 */
export function serverOf({ options }: Pick<Connection, 'options'>): string {
  const first = (names: readonly string[]) => names.map((name) => options[name]?.value).find(Boolean) ?? ''
  const place = first(places)
  const person = first(people)
  // An address of a page is shown as it is: a name in front of "https://" would not be one.
  if (place.includes('://')) return place
  const port = options['host']?.value === place ? options['port']?.value : undefined
  const host = place.includes(':') && !place.startsWith('[') && port ? `[${place}]` : place
  return [person, host && host + (port ? `:${port}` : '')].filter(Boolean).join('@')
}

/** Where a connection leads by now, for somebody who has typed a secret for the place of before. */
export function movedText(connection: Pick<Connection, 'options'>): string {
  const place = serverOf(connection)
  const now = place && `It is ${visibleText(place)} now. `
  return `${now}What you have typed was for the server or the user of before, so it is gone. Enter it again if this one is right.`
}

/** Why something was not saved, for somebody who has left its page. Of a change, the name can be saved before a sign-in begins. */
export function leftText({ label }: Pick<Connection, 'label'>, failure: EngineError, what: 'new' | 'copy' | 'change'): string {
  const [name, refused] = {
    new: [`“${label}”`, `“${label}” was not saved`],
    copy: [`a second connection like “${label}”`, `There is no second connection like “${label}”`],
    change: [`the change of “${label}”`, `Not everything that is new for “${label}” was saved`],
  }[what]
  return `${isUnsure(failure) ? `It is not certain whether ${name} was saved` : refused}: ${errorTitle(failure)}. ${sentence(failure.message)}`
}

/** What the field for the secret of a client id says as soon as that is another one: the engine drops the old secret with the old id. */
export const oldSecret = 'The saved one belongs to the old client id and is not used with this one.'

/** The names of connections that need another one: those that are built on its folders, and those that are reached through it. */
export function usersOf(dependents: readonly Connection[]): { built: string[]; reached: string[] } {
  const named = (is: boolean) => dependents.filter((each) => isBuilt(each) === is).map((each) => `“${each.label}”`)
  return { built: named(true), reached: named(false) }
}

/** What a list shows of a note: its first line, and no more than fits on a wide screen. */
export function firstLine(note: string): string {
  const [line = ''] = note.trimStart().split('\n', 1)
  const letters = Array.from(line.trimEnd())
  return letters.length > 200 ? `${letters.slice(0, 200).join('')}…` : letters.join('')
}

/** A free name for a second connection: "NAS 2" beside "NAS", and "NAS 3" if both are there. */
export function copyName(label: string, taken: readonly string[]): string {
  const [, before = ''] = /^(.+) \d+$/.exec(label) ?? []
  const name = taken.includes(before) ? before : label
  let n = 2
  while (taken.includes(withEnd(name, ` ${n}`))) n++
  return withEnd(name, ` ${n}`)
}

/** The value of a stored option as text. A secret is never in it. */
export function shownValue({ value, set }: OptionValue): string {
  if (value && set) return `${value} (the password in it is saved and not shown)`
  return value || (set ? 'Saved, not shown' : 'Not set')
}

/**
 * How an object store keeps what is deleted there, as the last check has found it. Everywhere else it goes into a folder
 * beside it, which the trash says. An unknown way says nothing.
 */
export function keepsText({ trash, days }: Pick<Check, 'trash' | 'days'>): string | null {
  if (trash === 'copy') {
    const ends = days === null ? '' : ` The rules of the bucket delete what is there after ${plural(days, 'day')}.`
    return `What is deleted goes into a folder of filebridge beside it. The service cannot rename, so it copies every file for that, and it can charge for it.${ends}`
  }
  if (trash === 'none') return 'filebridge can neither delete nor rename anything there.'
  if (trash !== 'versions') return null
  const kept = 'The bucket itself keeps what is deleted'
  if (days === null) return `${kept}. Its rules may delete that for good, and nobody could read them (s3:GetLifecycleConfiguration).`
  return days === 0 ? `${kept}, until you delete it for good.` : `${kept} for ${plural(days, 'day')}.`
}

export const ignoresConditions = 'filebridge looks right before each step, but something can still come in between. While it moves or deletes something there, do not write to the old or the new place of that with another program.'
