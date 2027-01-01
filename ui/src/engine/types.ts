// The JSON types of the engine's API. They follow internal/wire, field by field and name by
// name; types.test.ts compares the two and fails when they differ.

export interface Engine {
  api: number
  engine_version: string
  rclone_version: string
  pid: number
  started_at: string
  store: string
  warnings: string[]
  volumes: VolumeSupport
}

/** Whether the system starts this engine when the user signs in. */
export interface AtSignIn {
  on: boolean
  /** Where that is written: a file, or a value in the registry of Windows. It is empty if there is nothing. */
  file: string
  /** What the system starts, if it is another program than this engine. */
  program?: string
  /** Why no engine will start although it is on, or why it cannot be switched. */
  problem?: string
  /** It is on, and to switch it on once more ends the problem. */
  can_repair?: boolean
  notes: string[]
}

export interface AtSignInChange {
  on: boolean | null
}

/** The limits for the speed of everything together, as the user has set them, in bytes per second. 0 is none. */
export interface SpeedLimits {
  /** What leaves this computer for a server. */
  up: number
  /** What comes from one. */
  down: number
  /** Other limits for some hours. The first one that fits counts. */
  times: SpeedTime[]
}

export interface SpeedTime {
  /** "mon" to "sun". None is every day. */
  days: string[]
  /** "08:00". If `to` is not later, it is on the next day. */
  from: string
  to: string
  up: number
  down: number
}

export interface Speed extends SpeedLimits {
  /** No limit holds, although there are some. */
  off: boolean
  until: string | null
  /** The limits of this moment. */
  now: SpeedNow
  /** When there will be other ones. */
  changes: string | null
}

export interface SpeedNow {
  up: number
  down: number
}

export interface SpeedOff {
  /** For how long. 0 is until somebody turns the limits on again. */
  seconds: number
}

/** Whether everything is paused: every transfer, every run of a job, and what programs have saved. */
export interface Pause {
  paused: boolean
  since: string | null
  /** When it ends by itself, or null if somebody has to end it. */
  until: string | null
}

/** Without any of the two, somebody has to end the pause. */
export interface NewPause {
  seconds?: number
  /** A time such as "08:00", by the clock of the computer with the engine. */
  until?: string
}

/** How much of the room for files that were not sent yet is used, in bytes. If it is full, programs cannot save in folders any more. */
export interface UnsentRoom {
  used: number
  most: number
  is_low: boolean
}

/** What the icon tells with notifications: everything, only what needs somebody, or nothing. */
export type NoticeLevel = 'all' | 'needs' | 'off'

export interface Notices {
  show: NoticeLevel
  /** Whether they can have the names of connections and jobs. Those of files are in none. */
  names: boolean
  /** Why this computer shows none, or "". */
  problem: string
}

export interface NewNotices {
  show: NoticeLevel
  names: boolean
}

/** Whether somebody looks at a page. It says so again at least every 30 seconds. */
export interface PageInFront {
  /** A random name, other for each window. */
  page: string
  front: boolean
}

export interface TransferSpeed {
  limit: number
}

export interface ProviderSummary {
  type: string
  title: string
}

export interface Provider {
  type: string
  title: string
  fields: Field[]
  /** On how many folders of other connections one of this type is built. It is missing if the type has a server of its own. */
  builds_on?: Bases
}

/** On how many folders of other connections one can be built. `most` is 0 for no limit, and with `named` each of them needs a name. */
export interface Bases {
  least: number
  most: number
  named: boolean
}

/** A folder of another connection, on which one is built. */
export interface Reference {
  connection: string
  /** Empty for all of it. */
  path: string
  /** The name of the folder in a `combine`. */
  name?: string
}

export type Kind =
  | 'text'
  | 'password'
  | 'bool'
  | 'int'
  | 'float'
  | 'size'
  | 'duration'
  | 'time'
  | 'tristate'
  | 'list'
  | 'choice'
  | 'multi_choice'
  | 'encoding'
  | 'connection_ref'

/** One option of a provider. Names repeat with different provider filters: never use them as keys. */
export interface Field {
  name: string
  kind: Kind
  help: string
  default: string
  required: boolean
  advanced: boolean
  class: string
  provider?: string
  choices?: Choice[]
  only_choices: boolean
  accepts?: string[]
}

export interface Choice {
  value: string
  help: string
  provider?: string
}

export interface NewConnection {
  label: string
  type: string
  root: string
  /** The folder that is shown first, see Connection. */
  start?: string
  options: Record<string, string>
  /** Everybody may read what is uploaded, if the options say so. */
  make_public?: boolean
  /** The folders on which it is built. It can never have others. */
  builds_on?: Reference[]
  /** The engine makes a password that nobody can guess, for `crypt`. */
  make_password?: boolean
  /** False if the passphrase of a vault of Cryptomator shall not be saved. */
  remember?: boolean
  /** Create a Cryptomator vault in an empty folder. Without this, only open one that exists. */
  new_vault?: boolean
}

/** How a connection is that shows a vault of Cryptomator. */
export interface Vault {
  /** Nothing can be read before somebody types the passphrase. */
  locked: boolean
  /** The passphrase is saved. */
  remembered: boolean
  /** Creating this vault was interrupted. */
  pending?: boolean
}

/** Locks a vault. `in_use` if a transfer or a program is at work there, and it is not `anyway`. */
export interface Lock {
  anyway?: boolean
}

export interface Unlock {
  password: string
  /** Save the passphrase, or take the saved one away. */
  remember: boolean
  /** The user agreed to finish creating this vault. */
  finish_new?: boolean
}

/** Only here does a page ever get a password from the engine: once, to show it. */
export interface Created extends Connection {
  recovery?: Recovery
}

/** What somebody needs to read the files of an encrypted folder without filebridge. */
export interface Recovery {
  password: string
  password2?: string
  /** A text file. */
  sheet: string
  /** Base64 ZIP of the protected key file and configuration. The password and sheet above are empty for a vault. */
  vault_backup?: string
}

/** What is missing stays as it is. If two windows change the same field, the last one wins, but see `where`. */
export interface ConnectionChange {
  label?: string
  note?: string
  /** All groups of the connection. An empty list takes it out of all of them. */
  groups?: string[]
  start?: string
  download_to?: string
  root?: string
  /** Only those that are new. An empty value takes one away. */
  options?: Record<string, string>
  /** `Connection.where` as it was when somebody began to type. A secret needs it, or it could get to another server. */
  where?: string
  /** The same files are at the new place. Without it, the answer is `in_use` as long as something depends on the connection. */
  same_files?: boolean
  make_public?: boolean
}

/** A second connection like one that is there, and how it differs. Nothing depends on it, so `same_files` says nothing. */
export interface NewCopy extends ConnectionChange {
  label: string
}

export interface ConnectionCopy {
  connection: Connection
  /** What the copy does not have, and why. */
  notes: ImportNote[]
}

export interface Connection {
  id: string
  label: string
  type: string
  root: string
  options: Record<string, OptionValue>
  /** Up to 10,000 characters in several lines. People write secrets into it. */
  note: string
  /** Up to 10 names of up to 50 characters. All connections of a group spell it in the same way. */
  groups: string[]
  /** The folder to show first, relative to the root. It can be gone, and the folders above it are open too. */
  start: string
  /** A folder of this computer for downloads: a slash, and its path in the built-in connection. It can be gone. */
  download_to: string
  /** Another one whenever the connection leads to another server or another user. See `ConnectionChange`. */
  where: string
  built_in: boolean
  /** For an object store: before something there is moved or deleted, ask for its Size. */
  counts: boolean
  /** What else is possible there: `links` and `vault_write`. What is not in it has no place in a menu. */
  can: string[]
  /** That of the folder in `start`, without a password. It is empty if no address can say where the connection leads. */
  address: string
  /** The folder to show first. Only this computer has one. */
  home?: string
  created_at: string | null
  /** The folders of other connections on which it is built. */
  builds_on: Reference[]
  /** All connections that need this one, directly or through others. */
  used_by: string[]
  /** The connections that have its files: itself, or what is below. */
  servers: string[]
  /** When somebody has used it for the last time. It can be a minute old. */
  used_at: string | null
  /** What its server has said to the last use. For one that is built on others, look at `servers`. */
  contact: Contact
  certificates: Certificate[]
  /** Only for a connection that shows a vault of Cryptomator. */
  vault?: Vault
  /** Its SSH server has wanted something from a person at the last sign-in, such as a one-time code. */
  asks_person: boolean
}

/** What the last window has shown, see `EngineStore.keepShown`. */
export interface Shown {
  left: Location | null
  right: Location | null
  active: 'left' | 'right'
  /** What a double-click on a file does. Whoever leaves it out changes nothing about it. */
  double_click?: DoubleClick
}

export type DoubleClick = 'preview' | 'details' | 'edit' | 'read'

/** How it was when the engine has used a server for the last time, whatever for. All of it is null if nothing was asked since the engine has started. */
export interface Contact {
  connection: string
  answered_at: string | null
  /** About the last use if it has not come through. Both are null as soon as the server answers again. */
  failed_at: string | null
  failure: ErrorPayload | null
}

/** What somebody has typed, pasted or dropped. A password can be in it. */
export interface TypedAddress {
  address: string
  /** Asks for the connection that begins highest on the server, and not for the one that begins closest to the place. */
  highest?: boolean
}

/** What somebody means with an address. No server was asked, and nothing in it is secret. */
export interface Address {
  /** The saved connections that have the place. If there are several, ask which one is meant. */
  matches: Match[]
  /** The ids of connections to the same server with the same user, if the place is in the root of none of them. */
  other_root: string[]
  /**
   * The providers that a new connection could have, the most likely first. The rest is for that connection too. Without a type, the
   * address is only the name of a saved connection, or a place on this computer.
   */
  types: string[]
  label: string
  root: string
  start: string
  options: Record<string, string>
  /** Secrets that the address has: `password` or `access_key_id`. The form asks for them. */
  left_out: string[]
  notes: ImportNote[]
}

export interface Match {
  connection: string
  path: string
}

/** A stored option. A secret has only `set`; an address without its password has both. */
export interface OptionValue {
  value?: string
  set?: boolean
}

/**
 * The last three are there, but can neither be opened nor copied. Only the local disk shows links and what is special. `foreign` is for what
 * is in an encrypted folder without being encrypted with its password. One of our own can have the same path, so tell entries apart by path
 * and kind, and never send the name of a foreign one.
 */
export type EntryKind = 'file' | 'folder' | 'link' | 'special' | 'foreign'

/** One file or folder. `size` and `mtime` are null when unknown, which is not zero. */
export interface Entry {
  name: string
  path: string
  path_b64?: string
  kind: EntryKind
  size: number | null
  mtime: string | null
  /** The name of the volume that a drive of this computer shows, only in the list of the drives. */
  volume?: string
  /** What is the matter with something foreign in a vault, as in "is damaged: its folder is missing". Without it, it is not encrypted with the password. */
  why?: string
}

/** One folder. Without `complete`, entries can be missing, and `warnings` says why. */
export interface Listing {
  entries: Entry[]
  complete: boolean
  warnings: string[]
  next: string | null
}

export interface Check {
  complete: boolean
  warnings: string[]
  /** How things are deleted there, or "" if nobody knows. */
  trash: Way | ''
  /** How long a bucket keeps what is deleted: 0 if there is no end, and null if nobody may read its rules. */
  days: number | null
  /** False if the server replaces files although it was asked not to, and null as long as nobody knows. */
  conditions: boolean | null
  /** What a new look at an encrypted folder has found, and "" for all other connections. */
  encryption: LookState | ''
}

/** A folder that is perhaps encrypted, and the password for it. */
export interface NewLook {
  connection: string
  path: string
  /** Without it, the answer says only whether the folder is encrypted. */
  password?: string
  password2?: string
  /** The settings with which the files were written. Without them, they are found out. */
  options?: Record<string, string>
}

/** What the engine has found there. It has changed nothing. */
export interface Look {
  state: LookState
  /** With `fits`, the settings that are not the default. */
  options: Record<string, string>
  /** Up to five that have opened. */
  names: LookName[]
  /** How many there are in the folder itself, and how many of them do not open. */
  entries: number
  foreign: number
  /** The first one that does not open, or "". */
  first: string
  /** The settings that the folder does not tell, so somebody has to be asked for them. */
  unsure: string[]
  /** A trash with something in it, or an unfinished copy, is there. So it is no place for a new encrypted folder. */
  ours: boolean
  /** That of a vault of Cryptomator: 7 or 8. */
  format?: number
  /** With `fits`, the folder that is the encrypted one, if somebody has chosen one above it. */
  inside?: string
}

export interface LookName {
  written: string
  shown: string
}

export type LookState =
  | 'missing'
  | 'empty'
  | 'plain'
  | 'encrypted'
  | 'fits'
  | 'wrong_password'
  | 'other_settings'
  | 'unknown'
  | 'vault'

export interface Challenge {
  id: string
  address: string
  key_type: string
  fingerprint: string
  old_fingerprint?: string
  expires_at: string
  via?: Hop[]
  certificate?: Certificate
}

/** What a server with TLS shows to say who it is. */
export interface Certificate {
  address: string
  fingerprint: string
  names: string[]
  /** How many more there are. */
  more_names?: number
  signed_by: string
  self_signed: boolean
  valid_from: string
  valid_until: string
  accepted_at?: string
  why?: string[]
  question?: CertificateQuestion
}

/** The words in which every client asks about a certificate. */
export interface CertificateQuestion {
  title: string
  text: string[]
  advice: string[]
  yes: string
  /** What somebody has to type for a yes. Without it, a button is enough. */
  word?: string
}

export interface Hop {
  connection: string
  label: string
  address: string
}

export type SignInState = 'working' | 'question' | 'done' | 'failed'

/** A sign-in to an SSH server that wants something which only a person has. All texts but that of the error are the words of the server. */
export interface ServerSignIn {
  id: string
  connection: string
  /** With `working`, the server is asked or checks an answer. It can also wait for a yes on a phone. */
  state: SignInState
  /** The server that is asked at the moment, which can be one on the way. */
  server: Hop | null
  /** The number of the question. */
  step: number
  title: string
  text: string
  questions: SignInQuestion[]
  /** What the server has said last without a question. */
  said: string
  expires_at: string | null
  error: ErrorPayload | null
}

export interface SignInQuestion {
  text: string
  /** Whether others may see what somebody types. */
  echo: boolean
}

export interface SignInAnswer {
  step: number
  /** One for each question. An empty one means a yes on the phone at some servers. */
  answers: string[]
}

export interface TrustDecision {
  decision: 'accept' | 'replace'
}

export interface Location {
  connection: string
  path: string
}

/**
 * What a transfer does. A restore is only made by restoreTransfer and restoreTrash, and an erase, which
 * deletes for good, only by eraseTrash.
 */
export type Operation = 'copy' | 'move' | 'delete' | 'restore' | 'erase' | 'volume'

/**
 * What happens if the name exists already at the target. `fail` is only for a move. The last two are only for a
 * copy: they give a file the name of an older one, which goes to the trash.
 */
export type OnConflict = 'keep_both' | 'skip' | 'fail' | 'replace' | 'update'

/** Something that the user has chosen, and what the screen has shown of it. */
export interface Source extends Location {
  kind?: EntryKind
  size?: number
  mtime?: string
}

/** To rename something, move it into the folder that it is in, with a new `name`. */
export interface NewTransfer {
  operation?: Operation
  sources: Source[]
  /** Only a delete has none. */
  target?: Location
  /** The name of something that was seen in the target folder. */
  target_has?: string
  name?: string
  on_conflict?: OnConflict
  /** Things go into an encrypted folder as they are, past the connection that would encrypt them. */
  unencrypted?: boolean
  /** That of the transfer. */
  speed_limit?: number
}

/** Files that a page hands over, because it gets only their content and never their place. */
export interface NewDrop {
  target: Location
  target_has?: string
  on_conflict?: OnConflict
  /** Without the folders. 100,000 are the most. */
  files: number
  bytes: number
}

/** The engine forgets it after ten minutes without a piece. */
export interface Drop {
  id: string
}

/** The query of a piece of a file. The body is the piece, of 4 MiB at most, and the pieces of a file come one after the other. */
export interface DropPiece {
  /** The number of the file, from 1. */
  n: number
  path: string
  from: number
  /** Of the whole file. */
  size: number
  mtime: string
}

/** For a folder without files. */
export interface DropFolder {
  path: string
}

/** How many files the page has handed over to their ends. The others are not copied. */
export interface SendDrop {
  files: number
}

export type TransferState = 'active' | 'waiting' | 'paused' | 'finished' | 'cancelled'

/** One job. `finished` does not mean that everything has worked: that is in `files`. */
export interface Transfer {
  id: string
  operation: Operation
  /** `drop:` with the id of a drop, `run:` with that of a run of which it is a part, or empty. The sources of a drop are in a folder of the engine, and nobody has chosen their places. */
  origin: string
  /** What the user has chosen. An erase and a drop show only the first ones: `files.total` is how many files there are. */
  sources: Location[]
  /** Null for a delete, a restore and an erase. */
  target: Location | null
  name: string
  on_conflict: string
  /** The folders in which something appears or disappears. */
  folders: Location[]
  /** How many of its things are in the trash and can be put back. 0 for a copy, whatever it has replaced. */
  in_trash: number
  /** How many files and folders an erase has deleted since it has begun or gone on. */
  erased: number
  state: TransferState
  reason: ErrorPayload | null
  scanned: boolean
  files: FileCounts
  bytes: ByteCounts
  /** Null for everything but a move to another connection. There, `files` and `bytes` count only the copy. */
  originals: Originals | null
  /** Null unless something gets another place in an object store right now. */
  objects: ObjectProgress | null
  /** Only for `volume`: what programs have done in a volume within an hour. Nobody can pause, cancel or repeat that. */
  volume?: VolumeWork
  speed: number
  eta: number | null
  /** The limit of this transfer alone, for each of the two ways in bytes per second. 0 is none. */
  speed_limit: number
  warnings: string[]
  /** What the user has chosen, such as the new names with `keep_both`. Nothing is wrong then. */
  notes: string[]
  created_at: string
  finished_at: string | null
}

/** The things that were chosen for a move to another connection. They go to the trash when nothing is left to copy. */
export interface Originals {
  total: number
  done: number
  /** They have stayed, or they are in the trash with something new in them. Each has an item without a target. */
  failed: number
  /** Nobody knows whether these have got to the trash. `in_trash` counts them too: putting one back finds it out. */
  unclear: number
  /** Of the files in those that are certainly still in the trash. */
  bytes: number
}

/** A folder that is moved as a whole counts as one. */
export interface FileCounts {
  total: number
  done: number
  skipped: number
  failed: number
  /** Those of `done` whose name an older file had. That one went to the trash. */
  replaced: number
  /** What an update has left alone, because the target has it already. No other number and no list has these. */
  unchanged: number
}

export interface ByteCounts {
  total: number
  done: number
}

export interface ClearedTransfers {
  removed: number
}

export type ItemState =
  | 'queued'
  | 'copying'
  | 'verifying'
  | 'committing'
  | 'moving'
  | 'erasing'
  | 'done'
  | 'skipped'
  | 'failed'
  | 'cancelled'

export interface TransferItem {
  id: string
  /** Null as long as nobody has looked. */
  kind: EntryKind | null
  /** For a restore and an erase, the place in the trash. */
  source: Location
  /** Null for a delete and an erase. */
  target: Location | null
  /** Where a deleted thing is now. Null if it is not in the trash, or not any more. */
  trashed: Location | null
  state: ItemState
  size: number | null
  bytes: number
  /** Where a copy that was broken off goes on: so many of `bytes` the target has already. Null for a file that is sent from its start. */
  resumed_at: number | null
  verified: string
  error: ErrorPayload | null
  /** How many times it has failed. */
  attempts: number
}

export interface TransferItems {
  items: TransferItem[]
  next: string | null
}

/** Something in the trash. `path` is where it was, and `place` is where it is now: with the way `versions`, the same. */
export interface TrashEntry {
  id: string
  connection: string
  path: string
  place: string
  way: Way
  kind: EntryKind | null
  /** Of a file, or of all files in the original of a move to another connection or in a folder of an object store. */
  size: number | null
  deleted_at: string
  /** The transfer that has put it there, or "". It can be gone from the list. */
  transfer: string
  /** When the rules of the bucket can delete it for good. Null if there is no such rule. */
  until: string | null
  /** Nobody may read the rules of the bucket, so they may delete it at any time. */
  until_unknown: boolean
  /** How many files there are in a thing of an object store. */
  objects: number | null
  /** They go with it if it is deleted for good. */
  earlier: Versions
  /** How many other entries are inside of it. They go with it. */
  holds: number
  /** It is the old version of a file whose name a copy has got. Otherwise somebody has deleted it. */
  replaced: boolean
  /** Where its copy went, if it was moved to another connection. */
  moved_to: Location | null
  /** A transfer is on its way that brings it back. */
  restoring: boolean
  /** A transfer is on its way that deletes it for good. */
  erasing: boolean
  /** A part of this folder can be gone. It cannot be put back any more, only deleted for good. */
  incomplete: boolean
  /** Nobody knows whether it has got here, and whether all of it has. */
  unclear: boolean
  /**
   * It is the original of a move to another connection and was not found here as it was copied, or was changed since. Or
   * such a thing is inside of it that was taken off the list. Something in it can be nowhere else, so an erase of
   * everything leaves it.
   */
  unproven: boolean
  /** Why the last try to put it back or to delete it for good has failed. With a mark, it says what that is about too. */
  problem: ErrorPayload | null
  /**
   * Stands for what an erase has found if something else is at its place. It stays until the entry is gone. Only if an erase finds
   * something else once more it is another one, also if the problem is the same. Otherwise it is empty.
   */
  mark: string
}

/** One page of the trash, the newest first. Only the first page has the totals. */
export interface Trash {
  entries: TrashEntry[]
  next: string | null
  totals: TrashTotals | null
}

/** What an erase of all entries that match would take. */
export interface TrashTotals {
  things: number
  /** How many of them are old versions. */
  replaced: number
  /** Of the files. */
  bytes: number
  /** How many of them have no known size, such as all folders. */
  unsized: number
  /** Those that would stay. The other numbers do not count them. */
  left: number
  /** How many entries do not match and are inside of one that does. They go with it. */
  holds: number
  /** The earlier versions of files that go with them. */
  earlier: Versions
  /** Stands for exactly these entries. An erase of all of them has to send it. */
  seen: string
}

/**
 * How a connection deletes things: it renames them into a folder of filebridge, the bucket hides them behind a marker,
 * each file is copied and then removed, or not at all.
 */
export type Way = 'folder' | 'versions' | 'copy' | 'none'

/** Earlier versions of files. */
export interface Versions {
  count: number
  bytes: number
}

/** How far a transfer is with the files of what it works on now. */
export interface ObjectProgress {
  phase: ObjectPhase
  /** While counting, those that were found so far. */
  total: number
  done: number
  bytes_total: number
  bytes_done: number
}

/** In this order. Where nothing is copied, there is only counting and removing, and checking when it goes on after a break. */
export type ObjectPhase = 'counting' | 'copying' | 'checking' | 'removing' | 'undoing'

/** What it would mean to delete or to move something. It is asked for before that, if the connection `counts`. */
export interface Size {
  /** Nothing was counted unless this is `copy`. */
  way: Way
  /** At least that many if it is not `complete`: counting ends after ten seconds. */
  objects: number
  bytes: number
  complete: boolean
  /** About how many the service gets for it. It can charge for them. */
  requests: number
  /** Why it certainly cannot be done. */
  refused: ErrorPayload | null
}

export interface RestoreTrash {
  ids: string[]
}

/** Has either `ids` or `all`. */
export interface EraseTrash {
  ids?: string[]
  /** The `holds` of these entries that the user has seen, by id. If one has more by now, the error is `changed`. */
  holds?: Record<string, number>
  /**
   * What the user has read of these entries and of what is inside of them, by id: each `mark` that is not empty. If one has
   * another one by now, the error is `changed` too.
   */
  marks?: Record<string, string>
  all?: AllTrash
}

export interface TrashFilter {
  /** Without it, those of all connections. */
  connection?: string
  before?: string
  /** With true only old versions, and with false only what was deleted. */
  replaced?: boolean
  /** The id of the transfer that has put them there. */
  transfer?: string
  /** The id of the run that has put them there. */
  run?: string
}

export interface AllTrash extends TrashFilter {
  /** That of the totals which the user has seen. */
  seen: string
}

/** Has either `ids` or `missing`, which stands for all entries that were not found at their places. */
export interface ForgetTrash {
  ids?: string[]
  missing?: boolean
  connection?: string
}

/** Afterwards, nothing says any more where these things were. */
export interface ForgottenTrash {
  removed: number
  entries: TrashEntry[]
}

export interface NewFolder {
  path: string
  parents?: boolean
}

/** The file is empty. */
export interface NewFile {
  path: string
}

export interface RemovedTransfer {
  id: string
}

export type Code =
  | 'bad_request'
  | 'unauthorized'
  | 'bad_origin'
  | 'bad_host'
  | 'not_found'
  | 'path_not_found'
  | 'trust_required'
  | 'not_a_folder'
  | 'store_uninitialised'
  | 'in_use'
  | 'exists'
  | 'changed'
  | 'not_copied'
  | 'cannot_move'
  | 'cannot_erase'
  | 'option_invalid'
  | 'option_denied'
  | 'setup_required'
  | 'secrets_required'
  | 'store_locked'
  | 'store_wrong_key'
  | 'store_damaged'
  | 'store_save_failed'
  | 'internal'
  | 'remote_auth_failed'
  | 'code_required'
  | 'remote_denied'
  | 'wrong_password'
  | 'locked'
  | 'wrong_vault'
  | 'remote_error'
  | 'remote_unreachable'
  | 'engine_stopping'
  | 'remote_timeout'
  | 'password_required'
  | 'file_invalid'
  | 'cannot_write'
  | 'mount_unavailable'
  | 'not_supported'
  | 'no_room'
  | 'cannot_open'
  | 'needs_answer'
  | 'paused'

export interface ErrorBody {
  error: ErrorPayload
}

export interface ErrorPayload {
  code: Code
  message: string
  retryable: boolean
  details?: Details
}

export interface Details {
  field?: string
  challenge?: Challenge
  /** The transfer that is in the way, for `in_use`. */
  transfer?: string
  connection?: string
  connections?: string[]
  /** The last question of the server that is not about the password, for `code_required`. */
  asked?: string
  /** The connection to whose server the user has to sign in, for `code_required`. */
  sign_in?: string
  /** The one that an import cannot take over. */
  entry?: string
  /** The number of the line that nobody can read. */
  line?: number
  /** For `password_required`: only the passwords in the file of this source are locked, so an import also goes on `without_password`. */
  source?: string
  /** What this computer needs to show volumes, for `mount_unavailable`: `fuse3` or `/dev/fuse`, on a Mac `/sbin/mount_nfs`, and on Windows `winfsp`. */
  missing?: string[]
  /** The programs that use a folder, for `in_use`. */
  programs?: Program[]
  /** The ids of the volumes that are in the way, for `in_use`. */
  volumes?: string[]
  /** The ids of the files that were not sent yet and are in the way, for `in_use`. */
  changes?: string[]
  /** The ids of the files that are open in programs and are in the way, for `in_use`. */
  edits?: string[]
  /** The names of the secrets that somebody has to enter again, for `secrets_required`. */
  fields?: string[]
  /**
   * What depends on a connection that is to lead somewhere else, with `volumes` and `connections`, for `in_use`. Of one that is to be deleted,
   * only the files that a page is still handing over, as `transfers`.
   */
  uses?: Uses
  /** The change works once it says that the same files are at the new place. */
  same_files?: boolean
  /** The option is denied only because the change does not say that everybody may read what is uploaded. */
  make_public?: boolean
  /** Those that nobody has answered, for `needs_answer`. */
  brakes?: Brake[]
  /** The run that is in the way, for `in_use`. */
  run?: string
  /** The ids of the jobs that have a side in a connection, for `in_use`. */
  jobs?: string[]
}

/** How many things name places in a connection. */
export interface Uses {
  /** Those that have not ended or can be tried again. */
  transfers: number
  /** Copies and moves that no transfer in the list goes on with. */
  unfinished: number
  in_trash: number
  /** Files that programs have saved in volumes, and that the server does not have yet. */
  unsent: number
  /** Those that still work. */
  links: number
  /** Files that are open in programs without a mounted folder. */
  edits?: number
  /** Those that have a side there, also comparisons that nobody has saved. */
  jobs?: number
}

/** Whether this computer can show volumes. */
export interface VolumeSupport {
  problem: ErrorPayload | null
  /** In which a volume is if nobody names another place. */
  folder: string
  /** Why programs can save in no folder of this computer, or empty. */
  only_read: string
  /** An unmount with force ends what programs have open there. Otherwise they keep it until they close it. */
  closes_files: boolean
  /** The place of a volume has to be one where nothing is yet, because the engine makes every folder itself. */
  makes_folders: boolean
  /** The letters that a new volume can get, the usual one first, where a volume is a drive, as on Windows. Null where it is a folder. */
  drives: string[] | null
}

/** Looks for something in all folders below `at`, or adds up what is there. Either `find` or `count` is set. */
export interface NewWalk {
  at: Location[]
  find?: Find
  count?: boolean
}

/** Everything that is set has to fit. Only files have a size. */
export interface Find {
  /** Fits every name that has it somewhere in it, or with `*` or `?` every one that it describes as a whole. */
  name?: string
  /** `file` or `folder`. */
  kind?: EntryKind
  /** Also names with a dot in front, and what is in such folders. */
  hidden?: boolean
  larger?: number
  smaller?: number
  /** Changed at this time or later, or for an object store, stored there. */
  after?: string
  before?: string
}

/** `working` also stands for a walk that waits until the client fetches what was found. */
export type WalkState = 'working' | 'waiting' | 'asks' | 'done' | 'stopped'

/** The engine forgets it when nobody has asked for it for five minutes. */
export interface Walk {
  id: string
  state: WalkState
  /** What it waits for, or why it has ended before it was done. */
  reason: ErrorPayload | null
  folders: number
  files: number
  bytes: number
  /** To services that can charge for them. */
  requests: number
  /** Files of which nobody knows the size. */
  unsized: number
  /** Files and folders of which nobody knows whether they fit, because the server shows no size or time. */
  unknown: number
  /** Folders that were not read, or not wholly. */
  unread: number
  /** The first 100 of the unread folders. */
  problems: Problem[]
  /** False if a server never says whether a list is whole. */
  is_proven: boolean
  hits: Hit[]
  /** Gets what comes after these hits. Without it, nothing more will come. */
  next: string | null
}

export interface Hit extends Entry {
  connection: string
}

export interface Problem extends Location {
  error: ErrorPayload
}

/** `waiting`: programs can use the folder, but the server does not answer or wants something from the user. Without a reason, it was asked and has not answered yet. */
export type VolumeState = 'off' | 'starting' | 'on' | 'waiting' | 'stopping'

/** A folder of a connection that this computer shows as a folder of its own, or as a drive on Windows. */
export interface Volume {
  id: string
  connection: string
  path: string
  name: string
  /** The folder on this computer, or a drive such as `S:`. */
  place: string
  /** Another path of the same, for programs that do not see the drive. Only a drive that is there has one. */
  network_path?: string
  read_only: boolean
  at_start: boolean
  state: VolumeState
  /** Why it is off, if it was not the user, or what it waits for. */
  reason: ErrorPayload | null
  warnings: string[]
  /** Null as long as nobody has asked. */
  space: Space | null
  created_at: string
}

/** With an empty name or place, the engine chooses one. `cannot_write` if programs shall save there and the connection cannot do that. */
export interface NewVolume {
  connection: string
  path: string
  name: string
  place: string
  read_only: boolean
  at_start: boolean
}

/** What is null stays. Only `at_start` can change while the volume is not off. */
export interface VolumeChange {
  name: string | null
  place: string | null
  read_only: boolean | null
  at_start: boolean | null
}

/** With `force`, the folder goes also while programs use it. */
export interface Unmount {
  force: boolean
}

export interface RemovedVolume {
  id: string
}

/** How much room there is at the server, in bytes. Null is unknown. */
export interface Space {
  total: number | null
  free: number | null
}

export interface Program {
  pid: number
  name: string
}

/** The answer to the question what a link to something can be. */
export interface LinksAt {
  offer: LinkOffer
  /** Those to exactly this that still work. Without `known`, the service has no list, and these are only those of filebridge. */
  links: SharedLink[]
  known: boolean
}

export interface LinkOffer {
  /** Why there can be none. Then nothing else here means anything. */
  refused: ErrorPayload | null
  /** For whom a link can be: `anyone`. */
  opens: string[]
  /** How long it can work, in seconds; 0 for no limit. */
  longest: number
  must_end: boolean
  /** The key of the connection is a temporary one. A link ends with it, and nobody knows when. */
  key_ends: boolean
  /** It can be taken back before its end. */
  removable: boolean
  /** Each download can cost the owner money. */
  pays: boolean
}

/** `ends` is null for a link without an end. */
export interface NewLink {
  path: string
  kind: EntryKind
  opens: string
  ends: string | null
}

/** Who has the address has the file. It is only in the answer to a new link, and empty in every list. */
export interface SharedLink {
  id: string
  address: string
  path: string
  opens: string
  ends: string | null
  warnings: string[]
}

/** A link that filebridge has made and that still works. */
export interface MadeLink {
  id: string
  connection: string
  path: string
  kind: EntryKind
  ends: string | null
  removable: boolean
  created_at: string
}

/** What the service has kept of a file, and what filebridge itself has replaced. The version of now is the first one. */
export interface FileVersions {
  versions: FileVersion[]
  /** False if there are older ones. */
  complete: boolean
  /** Whether the service keeps the old versions of this file, or empty if nobody knows. */
  kept: 'yes' | 'no' | ''
  /** After how many days the service deletes one. 0 is never, and null means that nobody knows. */
  days: number | null
  /** Why the list has only what filebridge itself has replaced. */
  refused: ErrorPayload | null
}

export interface FileVersion {
  id: string
  /** The id in the trash of what filebridge has replaced, and empty for what the service has. */
  trash: string
  size: number | null
  time: string | null
  current: boolean
  /** The file was deleted then, so there is no content. */
  deleted: boolean
}

/** What a page may show of a file. The first line of the answer has it, and `bytes` bytes come after that, see preview.ts. */
export interface Preview {
  kind: 'picture' | 'text' | 'nothing'
  /** `png`, `jpeg`, `gif` or `webp` for a picture, `UTF-8` or `UTF-16` for a text, and otherwise what people call such a file, or empty. */
  format: string
  /** Those of the picture in the file, or 0. */
  width: number
  height: number
  /** The file has more than one picture. */
  moves: boolean
  /** Those of the file that was read. */
  size: number | null
  mtime: string | null
  /** False if the text goes on in the file. */
  whole: boolean
  bytes: number
  /** Why there is nothing to see. */
  refused: ErrorPayload | null
}

/** Everything that is known about one thing. What nobody knows is empty or null. */
export interface Info extends Entry {
  /** The whole path as the server knows it. */
  shown: string
  leads_to: string
  /** Such as `rw-r--r--`. */
  mode: string
  owner: string
  group: string
  created: string | null
  read: string | null
  type: string
  hashes: Record<string, string>
  /** What else the service says, by its own words. */
  more: Record<string, string>
  /** The server has it only in an encrypted form. */
  encrypted: boolean
}

export interface Checksum {
  sha256: string
}

/** Without a folder, a version goes into the one for downloads, and without a name it gets that of the file with its time. */
export interface SaveVersion {
  path: string
  version: string
  folder?: string
  name?: string
}

/** Where a version is on this computer. */
export interface SavedVersion {
  file: string
}

/** The answer to GET /v1/hello. `proof` shows who has answered; see proof.ts. */
export interface Hello {
  product: string
  api: number
  proof: string
}

/** The body of POST /v1/ui/session: the ticket from the address, or the code that the CLI shows. */
export interface NewSession {
  ticket: string
}

export interface Session {
  client: string
  token: string
  proof_key: string
}

/** What a draft waits for. */
export type DraftState = 'working' | 'question' | 'sign_in' | 'failed' | 'done'

/**
 * A connection that is about to be made, or the id of one that signs in again. That one can only have new secrets, another
 * user name and another client id.
 */
export interface NewDraft {
  label?: string
  type?: string
  root?: string
  start?: string
  /** Of a connection that signs in again, only those that are new. They are saved together with the sign-in. */
  options?: Record<string, string>
  connection?: string
  /** These are as in `ConnectionChange`. The first two are only for a connection that signs in again. */
  where?: string
  same_files?: boolean
  make_public?: boolean
}

/**
 * A connection on its way: many providers need a sign-in in the browser or ask questions, one after the other. Nothing is
 * saved before it is done.
 */
export interface Draft {
  id: string
  state: DraftState
  /** Goes up with every question and every sign-in. An answer names the step that it is for. */
  step: number
  type: string
  label: string
  /** The one that signs in again, or the new one when the draft is done. */
  connection: string | null
  question: Question | null
  sign_in: SignIn | null
  /** What the provider has said about the last answer, or "". */
  note: string
  error: ErrorPayload | null
  /** When the draft fails if nobody answers. */
  expires_at: string
}

/** How to ask. The answer to `yes_no` is "true" or "false". */
export type QuestionKind = 'text' | 'choice' | 'yes_no'

/** One question of a provider. */
export interface Question {
  /** How rclone calls it. The screens have words of their own for those that they know. */
  name: string
  kind: QuestionKind
  title: string
  help: string
  default: string
  required: boolean
  secret: boolean
  /** No other answer than one of the choices is taken. */
  only_choices: boolean
  choices: Choice[]
}

/** A sign-in in the browser. */
export interface SignIn {
  /** The page of the service. */
  url: string
  /** Of `url`, for people. */
  host: string
  /** How the last address begins. A browser on another computer cannot open that, so the user pastes it. */
  returns_to: string
  /** The servers that get the sign-in, or what it gives, because the options of the connection name them. */
  own_servers: string[]
}

export interface DraftAnswer {
  step: number
  answer: string
}

/** The address at which the browser has ended. */
export interface DraftAddress {
  step: number
  address: string
}

/** The last question again, or a new address for the sign-in. */
export interface DraftStep {
  step: number
}

/** Settings of another program from which connections can be taken over. */
export interface ImportSource {
  source: string
  /** Where it is, or where it usually would be. */
  path: string
  found: boolean
  /** It needs a password to be read, or the passwords in it do. */
  encrypted: boolean
}

/** The engine reads the file at its usual place, or takes the content of another one. */
export interface NewImport {
  /** "" for a file that is sent: the engine sees from which program it is. */
  source: string
  /** In base64: the text of a file would change bytes that are not UTF-8. */
  data?: string
  /** In place of `data`, for several bookmarks of Cyberduck. */
  files?: ImportFile[]
  password?: string
  /** Goes on without the master password with which FileZilla has locked the passwords in its file. */
  without_password?: boolean
}

/** One of several files. */
export interface ImportFile {
  /** For messages. */
  name: string
  /** In base64. */
  data: string
}

/** Which connections go into a file for another person or another computer. No password goes along. */
export interface NewExport {
  connections: string[]
  /** With the names of the users. */
  users: boolean
  notes: boolean
}

export interface Export {
  /** The text of the file. */
  file: string
  /** The labels of the connections in it, and of those among them that nobody has chosen, but that others need. */
  names: string[]
  added: string[]
  /** What is not in the file beside passwords. */
  left_out: ExportNote[]
  /** The connections whose folder or address has the name of the user in it, although nobody wanted the names. */
  still_named: string[]
}

export interface ExportNote {
  /** The label. */
  connection: string
  /** The option, or "". */
  field: string
  message: string
}

/** What can be taken over. Nothing is saved before the user has chosen, and it lives for some minutes only. */
export interface Import {
  id: string
  source: string
  /** "" if the content was sent. */
  path: string
  expires_at: string
  /** The engine can use the SSH agent of the user. */
  agent: boolean
  /** About the file as a whole. */
  warnings: string[]
  entries: ImportEntry[]
}

/** `needs`: something in `needs` is missing. `known`: there is a connection to the same place, `same_as`. */
export type ImportState = 'ready' | 'needs' | 'known' | 'blocked'

/** One connection in the settings of another program. */
export interface ImportEntry {
  /** Unique in the file. */
  key: string
  label: string
  /** "" if filebridge does not know it. */
  type: string
  root: string
  options: Record<string, OptionValue>
  /** What the user has written about it in the other program. */
  note: string
  groups: string[]
  /** The folder that is shown first. */
  start: string
  /** Only from a file at its usual place. */
  download_to: string
  state: ImportState
  /** Chosen until the user says something else. */
  suggested: boolean
  /** Names of options. */
  needs: string[]
  same_as: string
  /** The other entries that come along: a server on the way, and those on whose folders this one is built. */
  leads_to: string[]
  /** Stands for the servers over which it is reached and the user at each, also if saved connections lead there. Or "". */
  way: string
  /** The key by which SSH knows the server already. */
  server_key: ImportKey | null
  /** The folders on which it is built. */
  builds_on: ImportFolder[]
  notes: ImportNote[]
}

/** A folder on which an entry is built. */
export interface ImportFolder {
  /** The key of the entry that has it, or "" for this computer. */
  entry: string
  path: string
  /** Under which a `combine` shows it. */
  name: string
}

/** A server key from a list of known servers. */
export interface ImportKey {
  address: string
  key_type: string
  fingerprint: string
}

/** What was left out or is different, and why. The screens have words of their own for the codes that they know. */
export interface ImportNote {
  code: string
  /** The option that it is about, or "". */
  field: string
  message: string
}

/** All of them are saved, or none. */
export interface ImportChoice {
  entries: ChosenEntry[]
}

/** One that the user wants to have. */
export interface ChosenEntry {
  key: string
  /** Left out for the one in the preview. */
  label?: string
  /** What was missing, by the names of the options. */
  secrets?: Record<string, string>
  /** Takes the key from the SSH agent, in place of a passphrase. */
  use_agent?: boolean
  /** Takes over the server key of the preview. */
  trust?: boolean
}

export interface Imported {
  connections: Connection[]
}

/**
 * How far a file has come that a program has written in a volume. `settling`: whole for a moment. `incomplete`: a write has failed
 * on this computer. `interrupted`: the engine has ended meanwhile, or the program was killed. `kept`: its name stays on this computer. The last four are not
 * sent by themselves.
 */
export type ChangeState =
  | 'open'
  | 'settling'
  | 'queued'
  | 'sending'
  | 'failed'
  | 'incomplete'
  | 'interrupted'
  | 'deleted'
  | 'kept'

/** A file that a program has written in a volume and that is not at the server yet. */
export interface Change {
  id: string
  /** The volume through which it was begun. It can be gone. */
  volume: string
  connection: string
  /** Its place, or where it was. */
  path: string
  state: ChangeState
  /** Which content this is. Whoever gives the change up names it. */
  version: number
  size: number
  /** Nothing was at its place at the server. */
  is_new: boolean
  /** A program is writing the next version, or has not closed it. */
  is_written: boolean
  /** When the first version came that was not sent, or when the one began that is being written. */
  since: string
  /** When a program has last closed the content. Null if something was written since. */
  closed_at: string | null
  /** The transfer that sends or has deleted it, or empty. */
  transfer: string
  /** Why it was not sent, or what it waits for. */
  reason: ErrorPayload | null
  /** The edit that has saved it. Then everything about it is decided there, see `Edit`. */
  edit?: string
}

/** `start` opens the copy in the usual program as soon as it is here, on the desktop of the one who has opened this page with `filebridge ui`. */
export interface NewEdit {
  connection: string
  path: string
  read_only?: boolean
  start?: boolean
}

export type EditState = 'fetching' | 'open' | 'saved' | 'sending' | 'waiting' | 'asks'
export type EditQuestion = 'changed' | 'gone' | 'empty' | 'missing' | 'refused' | 'read_only'
export type EditChoice = 'mine' | 'theirs' | 'both' | 'again' | 'retry' | 'keep' | 'stop'

/** One file of a server that is open in a program of the computer of the engine, and what has become of each save. */
export interface Edit {
  /** Empty for a file of this computer, which is opened where it is. */
  id: string
  connection: string
  path: string
  /** The copy, as a path of this computer. Empty until it is here. */
  file: string
  read_only: boolean
  state: EditState
  /** Of fetching. */
  bytes: ByteCounts
  saved_at: string | null
  /** The last save that is at the server. */
  sent_at: string | null
  question: EditQuestion | ''
  /** The answers that it can have. */
  choices: EditChoice[]
  mine: Entry | null
  /** What the server has instead. The answer `mine` sends it back. Null: nobody knows, or nothing is there. */
  theirs: Entry | null
  /** What it waits for, why it asks, or why no program was started. */
  reason: ErrorPayload | null
  /** The server has the file only in an encrypted form, and the copy can be read. */
  is_encrypted: boolean
  created_at: string
}

export interface EditAnswer {
  question: EditQuestion
  choice: EditChoice
  seen?: Entry
}

/** `folder` shows the folder of the copy instead of its program. With `here`, whoever asks opens the copy. */
export interface OpenEdit {
  folder?: boolean
  here?: boolean
}

export interface RemovedEdit {
  id: string
}

export interface Edits {
  edits: Edit[]
  /** Folders with copies that no edit names. */
  strays: string[]
  /** Files that programs have put beside copies that are not open any more. Nobody deletes them. A copy that nobody could delete yet is one of them too. */
  left: string[]
  /** Whoever looks at this page sits in front of the desktop of the engine, which can show a folder there. */
  has_desktop: boolean
}

/** One of `left` or `strays`. */
export interface ShowLeft {
  file: string
}

/** `file` is where the copy was kept, and `stays` has other files beside it, which nobody deletes. `copy` is the copy itself if it is still there. */
export interface EndedEdit {
  file: string
  copy: string
  stays: string[]
}

/** `path` is another place in the same connection, or empty. `force`: the folder at the server is the right one. */
export interface RetryChange {
  path: string
  force: boolean
}

export interface RemovedChange {
  id: string
}

/** What a transfer with the operation `volume` has done. */
export interface VolumeWork {
  id: string
  name: string
  sent: number
  deleted: number
  moved: number
  /** Those of `sent` that got another name, because somebody else has changed the file. */
  conflicts: number
}

/** What a job does with the differences between its two sides. `copy`: what is new or changed in A goes to B. `mirror`: B becomes like A. */
export type Mode = 'copy' | 'mirror' | 'both' | 'merge'

/** One of the two folders of a job. In one direction, A is the original. People never read these letters. */
export type Side = 'a' | 'b'

/** Two folders that are compared. Without a name, nobody has saved it. */
export interface NewJob {
  name: string
  a: Location
  b: Location
  mode: Mode
  /** One pattern in each. */
  leave_out: string[]
  /** Also what each computer makes by itself, such as `.DS_Store`. */
  with_system_files: boolean
  /** Both versions stay in a conflict. */
  keep_both: boolean
  /** How many files a run may delete, or null for the usual numbers. */
  may_delete: number | null
  schedule: Schedule | null
  /** Null if nothing of this job ever leaves the trash by itself. */
  keep: Keep | null
}

/** What is missing stays as it is, and null takes it away. */
export interface JobChange {
  name?: string
  mode?: Mode
  leave_out?: string[]
  with_system_files?: boolean
  keep_both?: boolean
  may_delete?: number | null
  schedule?: Schedule | null
  keep?: Keep | null
}

/** `at` or `every`, or `changes`, or `changes` beside one of the two. */
export interface Schedule {
  /** "03:00", in the time of this computer. */
  at?: string[]
  /** `mon` to `sun`, only with `at`. None means every day. */
  days?: string[]
  /** Minutes after the end of the last run. */
  every?: number
  changes?: boolean
}

/** How long old versions stay at least. */
export interface Keep {
  days: number
  /** So many of each file that still exists stay for longer. */
  versions: number
}

export interface Job extends NewJob {
  id: string
  /** What sentences call the two folders, such as "backup (NAS)". The screens have `sideNames`, which also follows a connection that gets another name. */
  a_name: string
  b_name: string
  /** False until somebody has begun a run of the job as it is now. */
  seen: boolean
  /** Only the schedule. */
  paused: boolean
  next_run: string | null
  /** The newest one, also if it is at work. */
  last_run: Run | null
  /** The end of the last run that was `done` or `needs_you`. */
  last_complete: string | null
  /** Why it needs somebody. */
  needs: 'waits' | 'stopped' | 'not_seen' | 'late' | 'empty' | 'entries' | ''
  /** How many entries of the last run wait for somebody. */
  needs_you: number
  created_at: string
}

export interface RemovedJob {
  id: string
}

/** What a new job could rely on. The warnings are sentences, the most important one first. */
export interface JobCheck {
  a: SideFacts
  b: SideFacts
  warnings: string[]
}

export interface SideFacts {
  writes: boolean
  replaces: boolean
  /** To the trash. */
  deletes: boolean
  /** Old versions can go for good. */
  erases: boolean
  /** Its lists say what is gone. */
  proves: boolean
  /** By what a changed file is known. */
  sees: 'stamp' | 'time' | 'size'
  keeps_times: boolean
  ignore_case: boolean
  /** False for object stores, where empty folders are not compared. */
  folders: boolean
}

/** `ready`: the plan waits for a person. */
export type RunState = 'looking' | 'ready' | 'working' | 'paused' | 'ended'

/** `needs_you`: it is done, but some entries wait for a person. `stopped`: it did not come to its end. */
export type RunResult = 'done' | 'needs_you' | 'stopped' | 'cancelled'

/** What has begun a run. Only `person` and `undo` stand for somebody who has seen the plan. */
export type RunBy = 'person' | 'schedule' | 'change' | 'script' | 'undo'

/** One look at both sides, one plan, and the work. */
export interface Run {
  id: string
  job: string
  by: RunBy
  /** That of the job when the run began. The plan is about this one, also if the job has another one by now. */
  mode: Mode
  state: RunState
  /** Somebody has paused it, but a server has not answered yet what it was asked for before. Until then, `state` is still that of a run at work. */
  pausing?: boolean
  /** Empty until it has ended. */
  result: RunResult | ''
  /** What it waits for, since `waits_since`, or why it was stopped. */
  reason: ErrorPayload | null
  waits_since: string | null
  /**
   * Not null if somebody has ended the run, or it was stopped, and the server has not answered yet what it was asked for before. The run waits for that, for
   * as long as it takes. Only a person can say that the server never comes back.
   */
  unanswered: Unanswered | null
  look: LookProgress
  /** Only those that are not empty. */
  groups: GroupCount[]
  brakes: Brake[]
  /** To copy. */
  bytes: ByteCounts
  steps: StepCounts
  /** How much is free at each side, null if nobody says it. */
  room_a: number | null
  room_b: number | null
  /** Stands for exactly this plan. Whoever begins the work sends it. */
  seen: string
  /** Sentences about the whole run. */
  notes: string[]
  started_at: string
  ended_at: string | null
}

/** What a server can still do for a run that has ended, or has done without an answer. All of them are 0 if no file there can change any more. */
export interface Unanswered {
  /** The names of the connections that have not answered. */
  servers: string[]
  renames: number
  deletions: number
  replacements: number
  copies: number
}

/** With `give_up`, a run that was cancelled already does not wait any more for a server that has not answered. */
export interface CancelRun {
  give_up: boolean
}

/** A folder that goes as a whole counts as one. */
export interface StepCounts {
  total: number
  done: number
  failed: number
}

/** How far the comparison is. Nobody knows the total before its end. */
export interface LookProgress {
  /** Read at both sides. */
  folders: number
  /** Read or found so far. */
  folders_known: number
  /** How many of `folders` nobody could read, or not completely. From the plan on. */
  unread: number
  files_a: number
  files_b: number
  /** The time of the newest file. */
  newest_a: string | null
  newest_b: string | null
  equal: number
  /** The folder that takes longest at the moment. */
  now: string
  /** How many names of it have come so far, since `now_since`. */
  now_names: number
  now_since: string | null
  /** For each pattern of the job, in their order. */
  left_out: LeftOut[]
}

export interface LeftOut {
  pattern: string
  /** How many files and folders it has left out, not counting what is in a folder. */
  names: number
}

/** Under what a plan shows an entry. */
export type RunGroup =
  | 'new'
  | 'changed'
  | 'older'
  | 'other_changed'
  | 'kind'
  | 'moved'
  | 'gone'
  | 'only_there'
  | 'returns'
  | 'conflict'
  | 'unclear'
  | 'left'

export interface GroupCount {
  group: RunGroup
  /** The side that changes. */
  to: Side | ''
  files: number
  bytes: number
  /** How many of them will not be done, because somebody, a brake or a rule has said so. */
  undone: number
  /** How many of them are folders into which nobody has looked, because they stay anyway. Nobody knows how many files they have. */
  folders: number
}

/** Why a run, or a part of it, waits for a person. */
export type BrakeKind = 'other_side' | 'empty' | 'no_room' | 'many_deleted' | 'many_replaced' | 'went_back' | 'emptied_folder'

export interface Brake {
  kind: BrakeKind
  /** The one that the condition is about, and not always the one that would lose something. */
  side: Side
  /** Empty for the whole side. */
  folder: string
  /** How many files it is about, and of how many. For `no_room` these are bytes. */
  files: number
  of: number
  /** It is from an earlier run, and its condition is not true any more. */
  held: boolean
}

export interface Runs {
  runs: Run[]
  next: string | null
  /** Some older runs are not kept any more. Those that are can be older still. */
  older_gone: boolean
}

export interface RunEntries {
  entries: RunEntry[]
  next: string | null
}

/** What somebody can say about an entry. `nothing`: it stays as it is, and the next run asks again. `newer` is only for many at once. */
export type RunChoice = 'nothing' | 'do' | 'leave' | 'never' | 'a' | 'b' | 'both' | 'newer' | 'same' | 'read'

/** One name in a plan, and what became of it. */
export interface RunEntry {
  id: string
  /** Relative to the sides. */
  path: string
  kind: EntryKind
  /** Empty as long as both folders are still being read: nobody has decided yet. */
  group: RunGroup | ''
  /** Empty like `group`. */
  step: 'copy' | 'move' | 'delete' | 'both' | 'none' | ''
  /** The side that changes. */
  to: Side | ''
  /** Of a rename, the old path. */
  from: string
  /** Null if there is nothing. */
  a: EntrySide | null
  b: EntrySide | null
  /** What is in a folder that goes as a whole. */
  files: number
  bytes: number
  /** Files in it that a computer has made by itself, such as .DS_Store. Nobody compares them, and they go with it. */
  along: number
  /** The first one is what happens if nobody says anything. There are none if nobody can say anything. */
  choices: RunChoice[]
  choice: RunChoice
  state: 'open' | 'given' | 'done' | 'failed' | 'left'
  /** Why the step has failed, or, in the group `left` and for a deletion that waits for another file, why nothing can happen. */
  error: ErrorPayload | null
  /** The id of what this step has put into the trash. */
  trash: string
}

export interface EntrySide {
  path: string
  kind: EntryKind
  size: number | null
  mtime: string | null
}

/** With `unseen`, it is a run without a person: it does not wait for a start. */
export interface NewRun {
  unseen: boolean
}

/** The paths that somebody has once left as they are, or none for all of them. */
export interface AskAgain {
  paths?: string[]
}

/** Either `ids` or `group`. The other two go only with `group`. */
export interface Choose {
  ids?: string[]
  group?: RunGroup
  to?: Side
  folder?: string
  choice: RunChoice
}

/** Without an answer to each brake, the error is `needs_answer`. */
export interface StartRun {
  seen: string
  accept?: BrakeKind[]
  /** What these hold back waits for another run. */
  hold?: BrakeKind[]
}
