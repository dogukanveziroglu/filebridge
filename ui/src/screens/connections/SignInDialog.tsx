import { type RefObject, useCallback, useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import { type EngineError, fromPayload, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { EngineStore } from '../../engine/store'
import type { Connection, Field, Provider } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { FieldControl } from './FieldControl'
import { changesOf, type Draft, isSecret, keyOf, signInFields, variantOf } from './form'
import { useRead } from './read'
import { serverOf } from './texts'

/**
 * Takes a new password, another secret or a new user name for a connection that stays the same
 * otherwise. Transfers that wait for it go on by themselves. Some services ask something before they take it, such as the
 * code of a second factor, and the questions need more room than a dialog has.
 */
export function SignInDialog({
  connection,
  onChanged,
  onAsked,
  onClose,
}: {
  connection: Connection
  onChanged: () => void
  /** The provider can have a question. `draft` is the id of the draft that was made with these options. */
  onAsked: (draft: string, options: Record<string, string>) => void
  onClose: () => void
}) {
  const engine = useEngine()
  const [{ data: form, error: unread }, retry] = useRead((client, signal) => client.provider(connection.type, signal))
  const [values, setValues] = useState<Draft['values']>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const start = useRef<HTMLParagraphElement>(null)
  const enter = useCallback((field: Field, value: string) => setValues((all) => ({ ...all, [keyOf(field)]: value })), [])

  const server = serverOf(connection)
  const options = form ? changesOf(signInFields(form, connection), connection, values) : {}
  const save = async () => {
    if (busy || Object.keys(options).length === 0) return
    setBusy(true)
    setError(null)
    try {
      const asked = await change(engine, connection.id, options)
      if (asked === null) onChanged()
      else onAsked(asked, options)
    } catch (err) {
      setBusy(false)
      setError(toEngineError(err))
    }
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
      {/* It has the focus until the fields are there. On a button, whoever types at once and presses Enter would close the dialog. */}
      <p ref={start} tabIndex={-1} data-autofocus>
        {/* Two connections can have the same name, and a password must not go to the wrong server. */}
        {server && `This is about ${visibleText(server)}. `}
        {form && signInFields(form, connection).length === 0
          ? 'filebridge has no password or secret of this connection. If its key is in a file, put the new one there, and then check the connection.'
          : 'What you leave empty stays as it is. Transfers that wait for this connection go on by themselves afterwards.'}
      </p>
      {form ? (
        <Fields form={form} connection={connection} values={values} start={start} onChange={enter} />
      ) : unread ? (
        <ErrorPanel error={unread} onRetry={retry} />
      ) : (
        <Loading>Reading the form…</Loading>
      )}
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}

/** Saves the new values. If the provider can have a question first, the result is the id of a draft with them. */
async function change(engine: EngineStore, id: string, options: Record<string, string>): Promise<string | null> {
  try {
    await engine.changeConnection(id, { options })
    return null
  } catch (err) {
    if (toEngineError(err).code !== 'setup_required') throw err
  }
  const draft = await engine.client.createDraft({ connection: id, options })
  if (draft.state === 'failed' && draft.error) {
    engine.client.deleteDraft(draft.id).catch(() => {})
    throw fromPayload(draft.error)
  }
  return draft.id
}

function Fields({
  form,
  connection,
  values,
  start,
  onChange,
}: {
  form: Provider
  connection: Connection
  values: Draft['values']
  /** What has the focus before the fields are there. */
  start: RefObject<HTMLElement | null>
  onChange: (field: Field, value: string) => void
}) {
  const variant = connection.options['provider']?.value ?? variantOf(form, {})
  useLayoutEffect(() => {
    // The user can have gone elsewhere meanwhile. After "Try again", nothing has the focus.
    if (document.activeElement !== start.current && document.activeElement !== document.body) return
    const inputs = [...(start.current?.closest('dialog')?.querySelectorAll('input') ?? [])]
    const first = inputs.find(({ type, value }) => type === 'password' && value === '') ?? inputs[0]
    first?.focus()
  }, [start])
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
        keeps
        note={isSecret(field) && old?.set ? `Saved, not shown.${loses(field, connection)}` : undefined}
        onChange={onChange}
      />
    )
  })
}

/** Whoever has taken the passphrase off a key file cannot leave the field empty, because that changes nothing. */
function loses({ name }: Field, { options }: Connection): string {
  const isOfFile = name === 'key_file_pass' && options['key_file'] && !options['key_pem']
  return isOfFile ? ' If the key file needs none any more, enter any text here: filebridge then forgets the old one.' : ''
}

function wait() {
  // What is on its way to the engine cannot be taken back.
}
