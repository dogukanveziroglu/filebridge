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
}

export interface ProviderSummary {
  type: string
  title: string
}

export interface Provider {
  type: string
  title: string
  fields: Field[]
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
  options: Record<string, string>
}

/** New values for the user name and for secrets. Nothing else of a connection can be changed. */
export interface ConnectionChange {
  options: Record<string, string>
}

export interface Connection {
  id: string
  label: string
  type: string
  root: string
  options: Record<string, OptionValue>
  built_in: boolean
  /** The folder to show first. Only this computer has one. */
  home?: string
  created_at: string | null
}

/** A stored option. A secret has only `set`; an address without its password has both. */
export interface OptionValue {
  value?: string
  set?: boolean
}

/** The last two are there, but can neither be opened nor copied. Only the local disk shows them. */
export type EntryKind = 'file' | 'folder' | 'link' | 'special'

/** One file or folder. `size` and `mtime` are null when unknown, which is not zero. */
export interface Entry {
  name: string
  path: string
  path_b64?: string
  kind: EntryKind
  size: number | null
  mtime: string | null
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
}

export interface Challenge {
  id: string
  address: string
  key_type: string
  fingerprint: string
  old_fingerprint?: string
  expires_at: string
}

export interface TrustDecision {
  decision: 'accept' | 'replace'
}

export interface Location {
  connection: string
  path: string
}

export type OnConflict = 'keep_both' | 'skip'

export interface NewTransfer {
  sources: Location[]
  target: Location
  on_conflict?: OnConflict
}

export type TransferState = 'active' | 'waiting' | 'paused' | 'finished' | 'cancelled'

/** One copy job. `finished` does not mean that every file arrived: that is in `files`. */
export interface Transfer {
  id: string
  sources: Location[]
  target: Location
  on_conflict: string
  state: TransferState
  reason: ErrorPayload | null
  scanned: boolean
  files: FileCounts
  bytes: ByteCounts
  speed: number
  eta: number | null
  warnings: string[]
  created_at: string
  finished_at: string | null
}

export interface FileCounts {
  total: number
  done: number
  skipped: number
  failed: number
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
  | 'done'
  | 'skipped'
  | 'failed'
  | 'cancelled'

export interface TransferItem {
  id: string
  source: Location
  target: Location
  state: ItemState
  size: number | null
  bytes: number
  verified: string
  error: ErrorPayload | null
  /** How many times it has failed. */
  attempts: number
}

export interface TransferItems {
  items: TransferItem[]
  next: string | null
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
  | 'option_invalid'
  | 'option_denied'
  | 'setup_required'
  | 'store_locked'
  | 'store_wrong_key'
  | 'store_damaged'
  | 'store_save_failed'
  | 'internal'
  | 'remote_auth_failed'
  | 'remote_denied'
  | 'remote_error'
  | 'remote_unreachable'
  | 'engine_stopping'
  | 'remote_timeout'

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
