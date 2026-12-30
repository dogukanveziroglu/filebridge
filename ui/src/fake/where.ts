import { askingTypes, isGiven } from '../engine/signin'
import type { ConnectionChange, Details, Provider } from '../engine/types'
import { Failure } from './fail'
import type { FakeConnection } from './world'

// What a change of the options and the root needs. It follows internal/connection/change.go, with only the options that people know.

const ofServer = ['host', 'port', 'url', 'endpoint', 'region', 'provider', 'socks_proxy', 'http_proxy', 'auth_url', 'token_url']
const ofUser = ['user', 'username', 'email', 'account', 'apple_id']

/** Nothing gets public before somebody has said so. */
export function mayBePublic(options: Record<string, string>, agreed = false): void {
  const name = ['acl', 'bucket_acl'].find((each) => options[each] && options[each] !== 'private')
  if (name === undefined || agreed) return
  const why = `with ${name}=${options[name]}, everybody on the internet can read what you upload here; if you want that, say so`
  throw new Failure('option_denied', why, { field: name, make_public: true })
}

export interface Plan {
  /** Those that are new. An empty value takes one away. */
  options: Record<string, string>
  /** The connection leads to another server, or somebody else signs in. */
  elsewhere: boolean
  /** Another server gets the password. */
  moves: boolean
  /** The provider asks something before it takes this. */
  asks: boolean
}

/** What a change does, or why it cannot be. `inUse` says what depends on the connection. */
export function planOf(connection: FakeConnection, { fields }: Provider, change: ConnectionChange, inUse: () => Details | undefined): Plan {
  const { options: old, type } = connection
  const refuse = (code: 'option_invalid' | 'option_denied', field: string, why: string) => new Failure(code, `${field}: ${why}`, { field })
  const options: Record<string, string> = {}
  const isSecret = (name: string) => fields.some((each) => each.name === name && each.class === 'secret')
  for (const [name, value] of Object.entries(change.options ?? {})) {
    const field = fields.find((each) => each.name === name)
    if (!field) throw refuse('option_invalid', name, 'there is no such option')
    if (isSecret(name) && value === '') throw refuse('option_invalid', name, 'the new value is empty')
    if (!isSecret(name) && (old[name]?.value ?? '') === value) continue
    if (!isSecret(name) && old[name]?.set && /^[^/?#]+:\/\/[^/?#:]*@/.test(value)) {
      throw refuse('option_invalid', name, 'the saved one has a password in it, and the new one has none; enter it with the password, or without the user name too')
    }
    if (['through', 'exec', 'weakens', 'managed', 'reference'].includes(field.class)) throw refuse('option_denied', name, 'it stays as it is')
    if (field.required && value === '') throw refuse('option_invalid', name, 'it is required')
    options[name] = value
  }
  mayBePublic(options, change.make_public)
  const names = Object.keys(options)
  if (names.some(isSecret)) {
    if (!change.where) throw new Failure('bad_request', 'a new secret needs the field where', { field: 'where' })
    if (change.where !== connection.where) throw new Failure('changed', 'This connection leads to another server or user now. Look at it again.')
  }
  const moves = names.some((name) => ofServer.includes(name))
  const elsewhere = moves || names.some((name) => ofUser.includes(name))
  const needed = Object.keys(old).filter(
    (name) => isSecret(name) && old[name]?.set && options[name] === undefined && !isGiven(type, name) && !['key_pem', 'key_file_pass'].includes(name),
  )
  if (moves && needed.length > 0) {
    const why = 'this is another server, or another way to it, and what you have entered before must not get there by itself. Enter it again'
    throw new Failure('secrets_required', `${why}: ${needed.join(', ')}`, { fields: needed })
  }
  const details = (elsewhere || (change.root ?? connection.root) !== connection.root) && !change.same_files ? inUse() : undefined
  if (details) throw new Failure('in_use', 'something depends on this connection, and other files can be at the new place', { ...details, same_files: true })
  const asks = type !== 'pikpak' && askingTypes.includes(type) && (elsewhere || names.includes('client_id') || names.some(isSecret))
  return { options, elsewhere, moves, asks }
}
