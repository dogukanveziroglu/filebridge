import { visibleText } from '../lib/text'
import type { Connection, ErrorPayload } from './types'

interface Asking {
  /** The option that holds what the sign-in gives. Nobody can type it. */
  gives: string
  /** The user signs in on a page of the service. All others only ask questions. */
  browser: boolean
}

const page: Asking = { gives: 'token', browser: true }

// The providers that ask something before they are set up. The form of a provider does not say it.
const asking = new Map<string, Asking>([
  ['box', page],
  ['drive', page],
  ['dropbox', page],
  ['google cloud storage', page],
  ['google photos', page],
  ['hidrive', page],
  ['huaweidrive', page],
  ['jottacloud', page],
  ['kdrive', page],
  ['onedrive', page],
  ['pcloud', page],
  ['premiumizeme', page],
  ['putio', page],
  ['sharefile', page],
  ['yandex', page],
  ['zoho', page],
  ['iclouddrive', { gives: 'trust_token', browser: false }],
  ['internxt', { gives: 'token', browser: false }],
  ['pikpak', { gives: 'token', browser: false }],
  ['seafile', { gives: 'auth_token', browser: false }],
  ['sugarsync', { gives: 'refresh_token', browser: false }],
])

export const askingTypes: readonly string[] = [...asking.keys()]

/** Whether the user signs in to this kind of service on a page in the browser. */
export function usesBrowser(type: string): boolean {
  return asking.get(type)?.browser === true
}

/** Whether a sign-in can bring a client id of the user's own. For Jottacloud, rclone puts its own in place of any other each time. */
export function takesClient(type: string): boolean {
  return usesBrowser(type) && type !== 'jottacloud'
}

/** Whether a switch is on. An imported connection has the word from its file, and rclone takes several. */
export function isOn(value: string | undefined): boolean {
  return ['1', 't', 'true'].includes(value?.toLowerCase() ?? '')
}

// What takes the place of a sign-in. The engine has the same rule (internal/policy/signin.go).
const otherWays = ['access_token', 'api_key', 'box_config_file', 'service_account_credentials', 'service_account_file']
const switches = ['anonymous', 'client_credentials', 'env_auth']

/**
 * Whether the provider has a sign-in or questions with these options. Some options take the place of it, such as the key
 * file of a service account.
 */
export function asks(type: string, valueOf: (name: string) => string | undefined): boolean {
  if (type === 'seafile') return isOn(valueOf('2fa'))
  const has = otherWays.some((name) => valueOf(name)?.trim())
  const without = switches.some((name) => isOn(valueOf(name)))
  return asking.has(type) && !has && !without
}

/**
 * Whether the user can sign in again to a saved connection. What the last sign-in has given does not have to be there: an
 * imported connection can come without it.
 */
export function canSignInAgain({ type, options }: Pick<Connection, 'type' | 'options'>): boolean {
  return asks(type, (name) => options[name]?.value ?? (options[name]?.set ? 'secret' : undefined))
}

/** Whether only one connection can use its sign-in, so that a duplicate has none. The engine has the same rule (internal/policy/imports.go). */
export function hasOneHolder(connection: Pick<Connection, 'type' | 'options'>): boolean {
  return ['box', 'jottacloud'].includes(connection.type) && canSignInAgain(connection)
}

/** Whether nobody has signed in to an online service yet: a connection from another program can come without that. */
export function lacksSignIn(connection: Pick<Connection, 'type' | 'options'>): boolean {
  return usesBrowser(connection.type) && canSignInAgain(connection) && connection.options['token']?.set !== true
}

/** Whether a service does not take a client id any more, or its secret. */
export function refusesClient({ code, details }: { code: string; details?: ErrorPayload['details'] | undefined }): boolean {
  return code === 'remote_auth_failed' && details?.field === 'client_id'
}

/** Whether only a sign-in with another client id, or a new secret, repairs the connection after this error. */
export function needsOtherClient(error: Parameters<typeof refusesClient>[0], connection: Pick<Connection, 'type' | 'options'>): boolean {
  return refusesClient(error) && takesClient(connection.type) && canSignInAgain(connection)
}

/** Whether an option is what a sign-in gives. */
export function isGiven(type: string, name: string): boolean {
  return asking.get(type)?.gives === name
}

/** Whether a saved connection has a password too, which can be a new one at the service. */
export function hasPassword({ options }: Pick<Connection, 'options'>): boolean {
  return ['pass', 'password'].some((name) => options[name]?.set === true)
}

/** Whether a saved connection signs in with a private key, which can have a passphrase. */
export function hasKey({ options }: Pick<Connection, 'options'>): boolean {
  return Boolean(options['key_file']?.value) || options['key_pem']?.set === true
}

/** Whether a new password is what a refused sign-in needs. With a key, it can be the passphrase that is wrong or missing. */
export function hasOnlyPassword(connection: Pick<Connection, 'options'>): boolean {
  return hasPassword(connection) && !hasKey(connection)
}

/** Whether only a sign-in at the service repairs a connection that it has refused. One with a password too can get a new one, and that asks the rest. */
export const needsPage = ({ type, options }: Repaired) => type !== undefined && canSignInAgain({ type, options }) && !hasPassword({ options })

type Repaired = Pick<Connection, 'options'> & Partial<Pick<Connection, 'type'>>

/** The page of the connections that repairs one after this error, where the user is looking at another one. */
export function repairAt(connection: Pick<Connection, 'id' | 'type' | 'options'>, error: Parameters<typeof refusesClient>[0]): Record<string, string> {
  if (!needsPage(connection)) return { password: connection.id }
  return { sign_in: connection.id, ...(needsOtherClient(error, connection) && { client: 'new' }) }
}

/** The button that leads there. */
export function repairOf(connection: Repaired & Pick<Connection, 'label'>): string {
  if (connection.type === 'cryptomator') return `Unlock “${visibleText(connection.label)}”…`
  if (connection.type === 'crypt') return `Enter another password for “${visibleText(connection.label)}”`
  if (needsPage(connection)) return `Sign in again to “${visibleText(connection.label)}”`
  return `${hasOnlyPassword(connection) ? 'Enter the password' : 'Change the sign-in'} of “${visibleText(connection.label)}”`
}
