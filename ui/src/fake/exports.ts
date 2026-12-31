import type { Connection, Export, NewExport } from '../engine/types'
import { Failure } from './fail'

const names = new Set(['user', 'username', 'email', 'account'])

/** A file with connections, and with those that they need. As in the engine, no secret is in it. */
export function exportOf({ connections: chosen, users, notes }: NewExport, all: readonly Connection[]): Export {
  if (chosen.length === 0) throw new Failure('bad_request', 'nothing is chosen', { field: 'connections' })
  const ids = [...chosen]
  // What the chosen ones need comes behind them. The list grows here.
  for (const id of ids) {
    const connection = all.find((each) => each.id === id)
    if (!connection || connection.built_in) throw new Failure('not_found', `there is no connection "${id}"`)
    const needs = [connection.options['jump']?.value ?? '', ...connection.builds_on.map((base) => base.connection)]
    ids.push(...needs.filter((each) => each !== '' && each !== 'local' && !ids.includes(each)))
  }
  const found = ids.map((id) => all.find((each) => each.id === id)).filter((each) => each !== undefined)
  const written = found.map(({ label, type, root, groups, note, options }) => ({
    key: label,
    label,
    type,
    root,
    groups,
    ...(notes && note !== '' && { note }),
    options: Object.fromEntries(
      Object.entries(options)
        .filter(([name, { value }]) => value !== undefined && name !== 'jump' && (users || !names.has(name)))
        .map(([name, { value }]) => [name, value]),
    ),
  }))
  return {
    file: `${JSON.stringify({ filebridge: 'connections', version: 1, connections: written }, null, 2)}\n`,
    names: found.map(({ label }) => label),
    added: found.slice(chosen.length).map(({ label }) => label),
    left_out: [
      ...found.filter(({ note }) => note !== '' && !notes).map(({ label }) => ({ connection: label, field: '', message: 'the note' })),
      ...found.filter(({ options }) => options['token']?.set).map(({ label }) => ({ connection: label, field: 'token', message: 'the sign-in' })),
    ],
    still_named: users
      ? []
      : found.filter(({ root, options }) => [...names].some((name) => options[name]?.value && root.includes(options[name].value))).map(({ label }) => label),
  }
}
