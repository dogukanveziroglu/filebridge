import type { EngineError } from '../../engine/errors'
import { asks, canSignInAgain, hasKey, isGiven, isOn, takesClient, usesBrowser } from '../../engine/signin'
import type { Address, Choice, Connection, Field, Provider } from '../../engine/types'
import { helpOf, isRare, labelOf, refusedBecause } from './texts'

/**
 * What the user has entered. A value that is missing or empty means "not set", and then the
 * provider's default counts. Names of options repeat, so the keys are those of `keyOf`.
 */
export interface Draft {
  label: string
  root: string
  values: Record<string, string>
}

/** What is wrong, by "label", "root" or the key of a field. */
export type Problems = Record<string, string>

export function keyOf(field: Field): string {
  return field.provider ? `${field.name} (${field.provider})` : field.name
}

/** Whether a filter such as "AWS,Minio" or "!Storj" lets a variant pass, like rclone's MatchProvider. */
export function matches(filter: string | undefined, variant: string): boolean {
  if (!filter || !variant) return true
  const not = filter.startsWith('!')
  return (not ? filter.slice(1) : filter).split(',').includes(variant) !== not
}

/** The field on which the filters of the other fields depend, such as the service behind S3. */
export function variantField(form: Provider): Field | undefined {
  return form.fields.some((field) => field.provider) ? form.fields.find((field) => field.name === 'provider') : undefined
}

export function variantOf(form: Provider, values: Draft['values']): string {
  const field = variantField(form)
  return field ? values[keyOf(field)] || field.default : ''
}

export function isRequired(form: Provider, field: Field): boolean {
  // Without the variant, nobody could say which fields belong to the form.
  return field.required || field === variantField(form)
}

/** The choices that belong to the variant. rclone repeats some of them for every service. */
export function choicesOf(field: Field, variant: string): Choice[] {
  const fitting = (field.choices ?? []).filter((choice) => matches(choice.provider, variant))
  return fitting.filter((choice, n) => fitting.findIndex((other) => other.value === choice.value) === n)
}

export interface Sections {
  /** The required fields first. */
  main: Field[]
  advanced: Field[]
  /** Settings that the engine does not take. They are named, so that nobody searches in vain. */
  refused: Field[]
}

/** Whether a field asks for the connection through which the server is reached. */
export function isWay(field: Field): boolean {
  return field.class === 'through'
}

/** The fields that belong to the chosen variant, in the order of the form. The way to a server stands next to its address. */
export function sectionsOf(form: Provider, values: Draft['values']): Sections {
  const first = variantField(form)
  const variant = variantOf(form, values)
  if (first && !variant) return { main: [first], advanced: [], refused: [] }
  const useless = (field: Field) => usesBrowser(form.type) && !takesClient(form.type) && isClient(field)
  const fitting = form.fields.filter((field) => matches(field.provider, variant) && !useless(field))
  const open = fitting.filter((field) => refusedBecause(field) === null && !isOwnClient(form, field))
  const isAdvanced = (field: Field) => field.advanced || isRare(form.type, field.name) || (usesBrowser(form.type) && isClient(field))
  const main = open.filter((field) => isRequired(form, field) || !isAdvanced(field))
  const ordered = main.filter((field) => !isWay(field)).toSorted((a, b) => rank(a) - rank(b))
  ordered.splice(ordered.findIndex(({ name }) => name === 'port') + 1 || ordered.length, 0, ...main.filter(isWay))
  return {
    main: ordered,
    advanced: open.filter((field) => !main.includes(field)),
    refused: fitting.filter((field) => refusedBecause(field) !== null),
  }

  function rank(field: Field): number {
    return field === first ? 0 : field.required ? 1 : 2
  }
}

/** True for providers that build on another connection without a list of its folders, such as `archive`: the engine refuses every one of them. */
export function needsConnection(form: Provider): boolean {
  return form.fields.some((field) => field.required && field.class === 'reference')
}

/** Who asks a service for a sign-in: filebridge with an id of its own, or with one that the user has made there. */
const isClient = ({ name }: Field) => ['client_id', 'client_secret'].includes(name)

/** The services that need a client id of the user's own. All others take the one that rclone has for them. */
export function needsOwnClient(form: Provider): boolean {
  return ['drive', 'google photos'].includes(form.type)
}

/** The fields for it, which have a place of their own in the form. */
export function ownClientFields(form: Provider): Field[] {
  return form.fields.filter((field) => isOwnClient(form, field))
}

function isOwnClient(form: Provider, field: Field): boolean {
  return needsOwnClient(form) && isClient(field)
}

/**
 * Whether the secret of a client id of Google is missing. Google mostly refuses that, but only after the sign-in, and there
 * are ids without a secret, so the user decides.
 */
export function lacksClientSecret(form: Provider, values: Draft['values']): boolean {
  return needsOwnClient(form) && Boolean(values['client_id']?.trim()) && !values['client_secret']
}

export const secretIsMissing = 'Google shows a secret with the client id, and mostly wants it too. If yours has none, press the button again.'

/**
 * Whether the provider has a sign-in or questions after the form, as far as anybody can tell before. PikPak signs in with
 * the password and only asks when that is done again.
 */
export function willAsk(form: Provider, values: Draft['values']): boolean {
  return form.type !== 'pikpak' && asks(form.type, (name) => values[name])
}

/** The empty form. Plain FTP is refused, so FTP begins with the TLS that most servers offer. */
export function emptyDraft(form: Provider): Draft {
  return { label: '', root: '', values: form.type === 'ftp' ? { explicit_tls: 'true' } : {} }
}

/** The values after one of them has changed. */
export function withValue(form: Provider, values: Draft['values'], field: Field, value: string): Draft['values'] {
  const next = { ...values, [keyOf(field)]: value }
  if (field === variantField(form)) {
    // The address or region of one service is wrong for another one, and would get its keys.
    const [before, after] = [variantOf(form, values), variantOf(form, next)]
    for (const other of form.fields) {
      const now = next[keyOf(other)]
      const has = (variant: string) => choicesOf(other, variant).some((choice) => choice.value === now)
      if (other !== field && now && has(before) && !has(after)) delete next[keyOf(other)]
    }
  }
  // An FTP server takes one kind of TLS.
  const other = { tls: 'explicit_tls', explicit_tls: 'tls' }[field.name]
  if (form.type === 'ftp' && other && value === 'true') next[other] = 'false'
  return next
}

/** A value as it is sent: spaces around it come from copying, but can belong to a password or a file name. */
function clean(field: Field, value: string): string {
  return isSecret(field) || field.class === 'file' ? value : value.trim()
}

export function isSecret(field: Field): boolean {
  return field.class === 'secret' || field.kind === 'password'
}

/** Whether the user has set something other than the default. */
export function isChanged(field: Field, values: Draft['values']): boolean {
  const value = clean(field, values[keyOf(field)] ?? '')
  return value !== '' && value !== field.default
}

/** The options for the engine: only what belongs to the variant and differs from the default. */
export function optionsOf(form: Provider, values: Draft['values']): Record<string, string> {
  const { main, advanced } = sectionsOf(form, values)
  return Object.fromEntries(
    [...ownClientFields(form), ...main, ...advanced]
      .filter((field) => isChanged(field, values))
      .map((field) => [field.name, clean(field, values[keyOf(field)] ?? '')]),
  )
}

/** The value of the way to a server while the form for the server in between is open. With the space, it is never an id. */
export const anotherServer = ' another'

/**
 * What is missing. Whether a value is good is up to the engine, which reads it like rclone does. With `sharedClient`,
 * the user has chosen the client id of rclone.
 */
export function problemsOf(form: Provider, draft: Draft, sharedClient = false): Problems {
  const problems: Problems = {}
  if (draft.label.trim() === '') problems['label'] = 'Give the connection a name.'
  if (needsOwnClient(form) && !sharedClient && !draft.values['client_id']?.trim() && willAsk(form, draft.values)) {
    problems['client_id'] = 'Enter a client id, or choose the shared one below.'
  }
  const { main, advanced } = sectionsOf(form, draft.values)
  for (const field of [...main, ...advanced]) {
    const value = draft.values[keyOf(field)]
    if (isRequired(form, field) && !clean(field, value ?? '') && !field.default) {
      problems[keyOf(field)] = field.choices ? 'Choose one.' : 'Fill this in.'
    } else if (field.kind === 'multi_choice' && value === '') {
      problems[keyOf(field)] = 'Choose at least one.'
    } else if (isWay(field) && value === anotherServer) {
      problems[keyOf(field)] = 'Add the server in between first, or choose another way.'
    }
  }
  return problems
}

/** The problems without the one of a field that has changed since. */
export function without(problems: Problems, key: string): Problems {
  return Object.fromEntries(Object.entries(problems).filter(([each]) => each !== key))
}

/** The key of the visible field that an error of the engine is about, or null. */
export function placeOf(error: EngineError, form: Provider, values: Draft['values']): string | null {
  const name = error.details?.field
  if (name === undefined) return null
  if (name === 'label' || name === 'root' || name === 'start') return name
  const { main, advanced } = sectionsOf(form, values)
  const field = [...ownClientFields(form), ...main, ...advanced].find((each) => each.name === name)
  return field ? keyOf(field) : null
}

/** Whether an option names the one who signs in. The engine has the same rule (internal/connection). */
function saysWho(type: string, name: string): boolean {
  return ['user', 'username', 'email', 'apple_id'].includes(name) || (type === 'b2' && name === 'account')
}

/**
 * The fields that a saved connection can have new values for: who signs in, and the secrets that it
 * has. The password and the passphrase of its key can also be missing. All others say where it leads, and the engine does
 * not let them change. What a sign-in has given is not among them, because nobody can type it.
 */
export function signInFields(form: Provider, { options }: Pick<Connection, 'options'>): Field[] {
  const typed = (name: string) => !(canSignInAgain({ type: form.type, options }) || isGiven(form.type, name)) || ['pass', 'password'].includes(name)
  const canBeMissing = (name: string) => name === 'pass' || (name === 'key_file_pass' && hasKey({ options }))
  const variant = options['provider']?.value ?? variantOf(form, {})
  const fields = form.fields.filter(
    (field) =>
      matches(field.provider, variant) &&
      (saysWho(form.type, field.name) || (isSecret(field) && typed(field.name) && (options[field.name]?.set === true || canBeMissing(field.name)))),
  )
  // The first secret has the focus. A passphrase in the field for the password would go to the server. The other way round, the
  // engine refuses it, because it does not open the key.
  const rank = ({ name }: Field) => (saysWho(form.type, name) ? 0 : name === 'key_file_pass' ? 1 : 2)
  return hasKey({ options }) ? fields.toSorted((a, b) => rank(a) - rank(b)) : fields
}

/** What a new sign-in in the browser can bring besides itself: another client id. */
export function newClientFields(form: Provider): Field[] {
  return takesClient(form.type) ? form.fields.filter(isClient) : []
}

/**
 * What is wrong with a new client id or secret. A new id can come without a secret, and then the engine drops the old one.
 * With `refused`, the service does not take the old ones any more.
 */
export function newClientProblems(form: Provider, connection: Connection, values: Draft['values'], refused = false): Problems {
  const { client_id: id, client_secret: secret } = changesOf(newClientFields(form), connection, values)
  if (secret && !id && !connection.options['client_id']?.value) return { client_id: 'Enter the client id that belongs to the secret.' }
  if (refused && !secret && !id) return { client_id: 'Enter another client id, or the new secret of this one.' }
  return id && lacksClientSecret(form, values) ? { client_secret: secretIsMissing } : {}
}

/** Whether a form has another client id than the connection, for a service where people sign in. */
export function takesNewID({ type, options }: Pick<Connection, 'type' | 'options'>, values: Draft['values']): boolean {
  return takesClient(type) && (values['client_id'] ?? '').trim() !== (options['client_id']?.value ?? '')
}

/** The new values among those that were entered. */
export function changesOf(fields: readonly Field[], connection: Pick<Connection, 'options'>, values: Draft['values']): Record<string, string> {
  return Object.fromEntries(
    fields
      .map((field) => [field.name, clean(field, values[keyOf(field)] ?? '')] as const)
      .filter(([name, value]) => value !== '' && value !== connection.options[name]?.value),
  )
}

/** The fields whose name or help has every word of a search. */
export function searchFields(fields: readonly Field[], search: string): Field[] {
  const words = search.toLowerCase().split(/\s+/).filter(Boolean)
  return fields.filter((field) => {
    const text = `${field.name} ${labelOf(field.name)} ${helpOf(field).short}`.toLowerCase()
    return words.every((word) => text.includes(word))
  })
}

/** The value for the control of a field. A switch from the file of another program can be "True" or "1", as rclone reads it. */
function asShown({ kind }: Field, value: string): string {
  if (kind !== 'bool' && kind !== 'tristate') return value
  return value === 'unset' ? '' : String(isOn(value))
}

/** What a saved connection has in the fields of its form, without its secrets. */
export function valuesOf(form: Provider, { options }: Pick<Connection, 'options'>): Draft['values'] {
  const variant = options['provider']?.value ?? variantOf(form, {})
  return Object.fromEntries(
    form.fields.flatMap((field) => {
      const value = matches(field.provider, variant) && options[field.name]?.value
      return value ? [[keyOf(field), asShown(field, value)]] : []
    }),
  )
}

/** The options that are new between two states of a form. An empty value takes one away, also one that the new variant does not have. */
export function newOptions(form: Provider, before: Draft['values'], after: Draft['values']): Record<string, string> {
  const [old, now] = [optionsOf(form, before), optionsOf(form, after)]
  return Object.fromEntries(
    Object.keys({ ...old, ...now })
      .filter((name) => old[name] !== now[name])
      .map((name) => [name, now[name] ?? '']),
  )
}

/** The fields that a saved connection shows for a change, as in `sectionsOf`. The way to it stays, and its description is the note. */
export function changeableOf(form: Provider, values: Draft['values']): Pick<Sections, 'main' | 'advanced'> {
  const { main, advanced } = sectionsOf(form, values)
  const canChange = (field: Field) => !isWay(field) && !isGiven(form.type, field.name) && field.name !== 'description'
  return { main: main.filter(canChange), advanced: [...ownClientFields(form), ...advanced].filter(canChange) }
}

/**
 * The form of a connection that is made again with changes. `secrets` are the fields that have
 * to be entered again, because the engine never gives a password back. What the sign-in gives is not among them.
 */
export function draftOf(form: Provider, connection: Pick<Connection, 'type' | 'label' | 'root' | 'options'>): { draft: Draft; secrets: Field[] } {
  const values = valuesOf(form, connection)
  // Google asks for the shared drive after the sign-in, but not if there is one already.
  if (form.type === 'drive') delete values['team_drive']
  const variant = connection.options['provider']?.value ?? variantOf(form, {})
  const secrets = form.fields.filter(
    ({ name, provider }) => connection.options[name]?.set && matches(provider, variant) && !isGiven(form.type, name),
  )
  return { draft: { label: connection.label, root: connection.root, values }, secrets }
}

/** The form that an address has filled in. */
export function draftFrom(form: Provider, { label, root, options }: Address): ReturnType<typeof draftOf> {
  return draftOf(form, { type: form.type, label, root, options: Object.fromEntries(Object.entries(options).map(([name, value]) => [name, { value }])) })
}
