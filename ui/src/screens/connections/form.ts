import type { EngineError } from '../../engine/errors'
import type { Choice, Connection, Field, Provider } from '../../engine/types'
import { helpOf, labelOf, refusedBecause } from './texts'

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

/** The fields that belong to the chosen variant, in the order of the form. */
export function sectionsOf(form: Provider, values: Draft['values']): Sections {
  const first = variantField(form)
  const variant = variantOf(form, values)
  if (first && !variant) return { main: [first], advanced: [], refused: [] }
  const fitting = form.fields.filter((field) => matches(field.provider, variant))
  const open = fitting.filter((field) => refusedBecause(field) === null)
  const main = open.filter((field) => isRequired(form, field) || !field.advanced)
  return {
    main: main.toSorted((a, b) => rank(a) - rank(b)),
    advanced: open.filter((field) => !main.includes(field)),
    refused: fitting.filter((field) => !open.includes(field)),
  }

  function rank(field: Field): number {
    return field === first ? 0 : field.required ? 1 : 2
  }
}

/** True for providers that build on another connection: the engine refuses every one of them. */
export function needsConnection(form: Provider): boolean {
  return form.fields.some((field) => field.required && field.class === 'reference')
}

/**
 * True if a provider normally asks for a sign-in in the browser. The form does not say it, but
 * only these providers have an address for the sign-in and nothing that must be filled in.
 */
export function wantsSignIn(form: Provider): boolean {
  return form.fields.some((field) => field.name === 'auth_url') && !form.fields.some((field) => field.required)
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
    [...main, ...advanced]
      .filter((field) => isChanged(field, values))
      .map((field) => [field.name, clean(field, values[keyOf(field)] ?? '')]),
  )
}

/**
 * What is missing. Whether a value is good is up to the engine, which reads it like rclone does.
 */
export function problemsOf(form: Provider, draft: Draft): Problems {
  const problems: Problems = {}
  if (draft.label.trim() === '') problems['label'] = 'Give the connection a name.'
  const { main, advanced } = sectionsOf(form, draft.values)
  for (const field of [...main, ...advanced]) {
    const value = draft.values[keyOf(field)]
    if (isRequired(form, field) && !clean(field, value ?? '') && !field.default) {
      problems[keyOf(field)] = field.choices ? 'Choose one.' : 'Fill this in.'
    } else if (field.kind === 'multi_choice' && value === '') {
      problems[keyOf(field)] = 'Choose at least one.'
    }
  }
  return problems
}

/** The key of the visible field that an error of the engine is about, or null. */
export function placeOf(error: EngineError, form: Provider, values: Draft['values']): string | null {
  const name = error.details?.field
  if (name === undefined) return null
  if (name === 'label' || name === 'root') return name
  const { main, advanced } = sectionsOf(form, values)
  const field = [...main, ...advanced].find((each) => each.name === name)
  return field ? keyOf(field) : null
}

/** Whether an option names the one who signs in. The engine has the same rule (internal/connection). */
function saysWho(type: string, name: string): boolean {
  return ['user', 'username', 'email'].includes(name) || (type === 'b2' && name === 'account')
}

/**
 * The fields that a saved connection can have new values for: who signs in, and the secrets that it
 * has. All others say where it leads, and the engine does not let them change.
 */
export function signInFields(form: Provider, { options }: Pick<Connection, 'options'>): Field[] {
  const variant = options['provider']?.value ?? variantOf(form, {})
  return form.fields.filter(
    (field) =>
      matches(field.provider, variant) &&
      (saysWho(form.type, field.name) || (isSecret(field) && (options[field.name]?.set === true || field.name === 'pass'))),
  )
}

/** The new values among those that were entered. */
export function changesOf(form: Provider, connection: Connection, values: Draft['values']): Record<string, string> {
  return Object.fromEntries(
    signInFields(form, connection)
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

/**
 * The form of a connection that is made again with changes. `secrets` are the fields that have
 * to be entered again, because the engine never gives a password back.
 */
export function draftOf(form: Provider, connection: Connection): { draft: Draft; secrets: Field[] } {
  const values: Draft['values'] = {}
  const secrets: Field[] = []
  const variant = connection.options['provider']?.value ?? variantOf(form, {})
  for (const field of form.fields) {
    const option = connection.options[field.name]
    if (!option || !matches(field.provider, variant)) continue
    if (option.value) values[keyOf(field)] = option.value
    if (option.set) secrets.push(field)
  }
  return { draft: { label: connection.label, root: connection.root, values }, secrets }
}
