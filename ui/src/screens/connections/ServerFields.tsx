import { useMemo } from 'react'
import { ErrorPanel } from '../../components/ErrorPanel'
import { TextField } from '../../components/Field'
import { Loading } from '../../components/States'
import type { EngineError } from '../../engine/errors'
import { useConnections } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import type { Connection, Field, Provider } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { Advanced } from './ConnectionForm'
import { FieldControl } from './FieldControl'
import { changeableOf, type Draft, isChanged, isRequired, isSecret, keyOf, type Problems, takesNewID, variantField, variantOf } from './form'
import { oldSecret, rootHint } from './texts'

const hasAddress = ['host', 'url', 'endpoint']

/** Where a saved connection leads and how it signs in, with the fields of its provider. */
export function ServerFields({
  form,
  unread,
  onRetry,
  connection,
  values,
  root,
  problems,
  tries,
  onRoot,
  onChange,
}: {
  form: Provider | null
  unread: EngineError | null
  onRetry: () => void
  connection: Connection
  values: Draft['values']
  root: string
  problems: Problems
  /** Another number whenever there are new problems. */
  tries: number
  onRoot: (root: string) => void
  onChange: (field: Field, value: string) => void
}) {
  const { data } = useConnections()
  const { main, advanced } = useMemo(() => (form ? changeableOf(form, values) : { main: [], advanced: [] }), [form, values])
  const { options } = connection
  const way = data?.find(({ id }) => id === options['jump']?.value)
  const control = (field: Field) => {
    if (!form) return null
    const saved = options[field.name]
    return (
      <FieldControl
        key={keyOf(field)}
        field={field}
        variant={variantOf(form, values)}
        onlyChoices={field === variantField(form)}
        required={isRequired(form, field) && !(isSecret(field) && saved?.set)}
        value={values[keyOf(field)]}
        problem={problems[keyOf(field)]}
        keeps={isSecret(field)}
        note={field.name === 'client_secret' && saved?.set && takesNewID(connection, values) ? oldSecret : savedNote(field, connection)}
        onChange={onChange}
      />
    )
  }
  return (
    <>
      <h2>Server</h2>
      {main.some(({ name }) => hasAddress.includes(name)) && (
        <p>If the same files have a new address, change it here. What waits for this connection goes on there.</p>
      )}
      {way && <p>It is reached through “{visibleText(way.label)}”, and that stays so. For another way, add a new connection.</p>}
      {main.map(control)}
      {!isOnlyAWay(connection) && (
        <TextField label="Folder" hint={rootHint(connection.type)} value={root} error={problems['root']} onChange={onRoot} />
      )}
      {!form && (unread ? <ErrorPanel error={unread} title="The other settings could not be read" onRetry={onRetry} /> : <Loading>Reading the settings…</Loading>)}
      <Advanced
        title="More settings"
        fields={advanced}
        refused={[]}
        changed={advanced.filter((field) => isChanged(field, values)).length}
        problem={advanced.find((field) => problems[keyOf(field)])}
        tries={tries}
        control={control}
      />
    </>
  )
}

/** What a field has to say about a secret that is saved. Nobody can see it, and an empty field keeps it. */
export function savedNote(field: Field, { options }: Pick<Connection, 'options'>): string | undefined {
  const saved = options[field.name]
  if (!saved?.set) return undefined
  if (!isSecret(field)) return 'The password in this address is saved and not shown. If you change the address, it needs the password again.'
  // Whoever has taken the passphrase off a key file cannot leave the field empty, because that changes nothing.
  const isOfFile = field.name === 'key_file_pass' && options['key_file'] && !options['key_pem']
  return `Saved, not shown.${isOfFile ? ' If the key file needs none any more, enter any text here: filebridge then forgets the old one.' : ''}`
}
