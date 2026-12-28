import { EngineError, fromPayload, toEngineError } from '../../engine/errors'
import { isBuilt } from '../../engine/lens'
import type { EngineStore } from '../../engine/store'
import type { Connection, ConnectionChange, ConnectionCopy, Draft as SignInDraft, Field, Provider } from '../../engine/types'
import { type Draft, draftOf } from './form'

/** What a person has said yes to, for this one change. */
export interface Agreed {
  same_files?: true
  make_public?: true
}

/** The question behind a refusal, as what to agree to, or null if it is no question. */
export function questionIn({ details }: EngineError): Agreed | null {
  return details?.make_public ? { make_public: true } : details?.same_files ? { same_files: true } : null
}

/** Options for a sign-in, and for which connection somebody has typed them. */
export interface Given extends Agreed {
  seen: Connection
  options: Record<string, string>
}

/** The form of a new connection, filled in from one that is there. */
export interface Filled {
  draft: Draft
  /** What the engine never gives back and nobody has typed. */
  secrets: Field[]
  /** What a person has chosen beside the form. */
  kept: Pick<Connection, 'note' | 'groups' | 'start' | 'download_to'>
}

/**
 * Saves a change of a connection that looked like `seen` when somebody typed it. If its provider asks something first, the
 * result is the id of the draft for that, which then has the options. All else is saved by then.
 */
export async function saveChange(engine: EngineStore, seen: Connection, change: ConnectionChange): Promise<string | null> {
  try {
    await withWhere(engine, seen, change.options, (where) => engine.changeConnection(seen.id, { ...change, ...where }))
    return null
  } catch (err) {
    if (toEngineError(err).code !== 'setup_required' || !change.options) throw err
  }
  const { root, options, same_files, make_public, ...words } = change
  // One save cannot have both, and transfers would go on in the folder of one place with the server of another.
  if (root !== undefined) {
    const message = 'This needs a new sign-in, and the folder cannot change with it. Put the old folder back, sign in, and then change the folder'
    throw new EngineError({ code: 'option_invalid', message, retryable: false, details: { field: 'root' } })
  }
  if (Object.keys(words).length > 0) await engine.changeConnection(seen.id, words)
  const draft = await signInWith(engine, { seen, options, ...(same_files && { same_files: true }), ...(make_public && { make_public: true }) })
  if (draft.state === 'failed' && draft.error) {
    engine.client.deleteDraft(draft.id).catch(() => {})
    throw fromPayload(draft.error)
  }
  return draft.id
}

/**
 * How a connection is by now, if a refusal says that it leads somewhere else than when the user began to type, and otherwise
 * null. No event says that another program has changed it, so the list is read again too.
 */
export async function movedTo(engine: EngineStore, { id }: Connection, { code }: EngineError): Promise<Connection | null> {
  if (code !== 'changed') return null
  engine.refresh()
  return engine.client.connection(id).catch(() => null)
}

/** Begins a new sign-in, perhaps with other options. */
export function signInWith(engine: EngineStore, { seen, options, ...agreed }: Given): Promise<SignInDraft> {
  if (Object.keys(options).length === 0) return engine.client.createDraft({ connection: seen.id })
  return withWhere(engine, seen, options, (where) => engine.client.createDraft({ connection: seen.id, options, ...agreed, ...where }))
}

/**
 * Makes a second connection with a change in place of changing this one. The result is null if its provider asks something first. It
 * begins at the folder that the user has seen: another program can have changed that since the list was read.
 */
export async function saveCopy(engine: EngineStore, seen: Connection, label: string, change: ConnectionChange): Promise<ConnectionCopy | null> {
  try {
    return await withWhere(engine, seen, change.options, (where) => engine.copyConnection(seen.id, { root: seen.root, ...change, ...where, label }))
  } catch (err) {
    if (toEngineError(err).code === 'setup_required') return null
    throw err
  }
}

/** For the form of a new connection: how one looks after a change, with what was typed for it. */
export function filledFrom(form: Provider, seen: Connection, typed: Draft, { note, groups, start, download_to: downloadTo }: ConnectionChange = {}): Filled {
  const { draft, secrets } = draftOf(form, seen)
  const kept = {
    note: note ?? seen.note,
    groups: groups ?? seen.groups,
    start: start ?? (typed.root === seen.root ? seen.start : ''), // it is one below the root
    download_to: downloadTo ?? seen.download_to,
  }
  return { draft: { ...typed, values: { ...draft.values, ...typed.values } }, secrets, kept }
}

/**
 * Sends new options with the place for which they were typed, so that no password gets to another server. After a new start of
 * the engine the same place has another mark, and after an answer that was lost, the connection leads to the new one already.
 * So before anybody is alarmed, it looks whether the result is still the one that the user has seen. For one that is built on
 * others, nobody here can tell: they can lead somewhere else, and look like that already in the list that this page has.
 */
async function withWhere<T>(
  engine: EngineStore,
  seen: Connection,
  options: Record<string, string> | undefined,
  send: (where: { where?: string }) => Promise<T>,
): Promise<T> {
  if (!options) return send({})
  try {
    return await send({ where: seen.where })
  } catch (err) {
    if (toEngineError(err).code !== 'changed' || isBuilt(seen)) throw err
    const now = await engine.client.connection(seen.id)
    if (now.where === seen.where || !isSamePlace(seen, now, options)) throw err
    return send({ where: now.where })
  }
}

/** The secrets in which the address of a server can be. Nobody sees whether they are other ones. */
const withServer = ['sas_url', 'connection_string', 'access_grant']

function isSamePlace(seen: Connection, now: Connection, typed: Record<string, string>): boolean {
  const names = new Set([...Object.keys(seen.options), ...Object.keys(now.options)])
  return [...names].every(
    (name) => typed[name] !== undefined || (seen.options[name]?.value === now.options[name]?.value && !withServer.includes(name)),
  )
}
