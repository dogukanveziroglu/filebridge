import { useCallback, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import { type EngineError, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Connection, Field, Provider } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { FieldControl } from './FieldControl'
import { changesOf, type Draft, isSecret, keyOf, signInFields, variantOf } from './form'
import { useRead } from './read'

/**
 * Takes a new password, another secret or a new user name for a connection that stays the same
 * otherwise. Transfers that wait for it go on by themselves.
 */
export function SignInDialog({
  connection,
  onChanged,
  onClose,
}: {
  connection: Connection
  onChanged: () => void
  onClose: () => void
}) {
  const engine = useEngine()
  const [{ data: form, error: unread }, retry] = useRead((client, signal) => client.provider(connection.type, signal))
  const [values, setValues] = useState<Draft['values']>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const change = useCallback((field: Field, value: string) => setValues((all) => ({ ...all, [keyOf(field)]: value })), [])

  const options = form ? changesOf(form, connection, values) : {}
  const save = async () => {
    if (busy || Object.keys(options).length === 0) return
    setBusy(true)
    setError(null)
    try {
      await engine.changeConnection(connection.id, { options })
    } catch (err) {
      setBusy(false)
      setError(toEngineError(err))
      return
    }
    onChanged()
  }
  return (
    <Dialog
      title={`Change the sign-in of “${visibleText(connection.label)}”`}
      onClose={busy ? wait : onClose}
      onSubmit={() => void save()}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" submit busy={busy} disabled={Object.keys(options).length === 0}>
            Save and check
          </Button>
        </>
      }
    >
      <p>What you leave empty stays as it is. Transfers that wait for this connection go on by themselves afterwards.</p>
      {form ? (
        <Fields form={form} connection={connection} values={values} onChange={change} />
      ) : unread ? (
        <ErrorPanel error={unread} onRetry={retry} />
      ) : (
        <Loading>Reading the form…</Loading>
      )}
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}

function Fields({
  form,
  connection,
  values,
  onChange,
}: {
  form: Provider
  connection: Connection
  values: Draft['values']
  onChange: (field: Field, value: string) => void
}) {
  const variant = connection.options['provider']?.value ?? variantOf(form, {})
  return signInFields(form, connection).map((field) => {
    const old = connection.options[field.name]
    return (
      <FieldControl
        key={keyOf(field)}
        field={field}
        variant={variant}
        required={false}
        value={values[keyOf(field)] ?? old?.value}
        problem={undefined}
        note={isSecret(field) && old?.set ? 'Saved, not shown.' : undefined}
        onChange={onChange}
      />
    )
  })
}

function wait() {
  // What is on its way to the engine cannot be taken back.
}
