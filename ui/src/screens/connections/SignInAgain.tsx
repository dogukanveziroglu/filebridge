import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import { type EngineError, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { hasPassword, lacksSignIn, takesClient, usesBrowser } from '../../engine/signin'
import type { Connection, Draft, Field, Provider } from '../../engine/types'
import { FieldControl } from './FieldControl'
import { changesOf, isSecret, keyOf, newClientFields, newClientProblems, type Problems, secretIsMissing } from './form'
import { useRead } from './read'
import { SignInSteps } from './SignInSteps'
import styles from './SignInSteps.module.css'
import { type DraftKeeper, unseen } from './useDraftKeeper'

/** A new sign-in for a connection that exists. Everything else about it stays, and so do the transfers that wait for it. */
export function SignInAgain({
  connection,
  name,
  typed,
  refused,
  drafts,
  onSaved,
  onPassword,
  onCancel,
  onList,
}: {
  connection: Connection
  /** The name of its provider. */
  name: string
  /** What was entered for the draft in the address before this page has opened, such as a new password. */
  typed: Record<string, string> | undefined
  /** The service does not take the client id any more, or its secret, so another one is needed. */
  refused: boolean
  drafts: DraftKeeper
  onSaved: () => void
  /** Leads to the dialog for a new password. */
  onPassword: () => void
  /** Goes back to where the user has come from. */
  onCancel: () => void
  onList: () => void
}) {
  const engine = useEngine()
  const needsClient = refused && takesClient(connection.type)
  const usesPassword = !usesBrowser(connection.type) && hasPassword(connection)
  const [{ data: form, error: unread }, readForm] = useRead((client, signal) => client.provider(connection.type, signal))
  /** With what the open draft was made, or null if this page does not know it. */
  const [options, setOptions] = useState(typed ?? null)
  const [first, setFirst] = useState<Draft | null>(null)
  const [values, setValues] = useState<Record<string, string>>({})
  const [problems, setProblems] = useState<Problems>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)

  const begin = async (given: Record<string, string>) => {
    const draft = await engine.client.createDraft({ connection: connection.id, ...(Object.keys(given).length > 0 && { options: given }) })
    setFirst(draft)
    setOptions(given)
    // The back button leads to where the user has come from, and never to a sign-in that is over.
    drafts.opened(draft.id, true)
  }
  const start = async () => {
    if (busy) return
    const found = form ? newClientProblems(form, connection, values, needsClient) : {}
    // This one is only a warning, and the user has read it.
    const told = found['client_secret'] === secretIsMissing && problems['client_secret'] === secretIsMissing
    if (Object.keys(found).length > 0 && !told) {
      setProblems(found)
      return
    }
    setBusy(true)
    setError(null)
    try {
      await begin(form ? changesOf(newClientFields(form), connection, values) : {})
    } catch (err) {
      setError(toEngineError(err))
    } finally {
      setBusy(false)
    }
  }
  const change = useCallback((field: Field, value: string) => {
    setValues((all) => ({ ...all, [keyOf(field)]: value }))
    setProblems({})
  }, [])

  if (drafts.id !== null) {
    return (
      <SignInSteps
        first={first?.id === drafts.id ? first : unseen(drafts.id, connection.type)}
        name={name}
        onAgain={async () => {
          // With the old password in place of the new one, it would only fail.
          if (options) await begin(options)
          else drafts.leave()
        }}
        onClient={takesClient(connection.type) ? drafts.changeClient : undefined}
        onPassword={usesPassword ? onPassword : undefined}
        onCancel={onCancel}
        onList={onList}
        onSaved={(id) => {
          drafts.closed()
          // The first sign-in changes what the list says about it.
          void engine.draftSaved(id).catch(engine.refresh).then(onSaved)
        }}
      />
    )
  }
  return (
    <form
      noValidate
      className={styles['steps']}
      onSubmit={(event) => {
        event.preventDefault()
        void start()
      }}
    >
      {lacksSignIn(connection) ? (
        <p id="same-account">Nobody has signed in to this connection yet. Use the account that has the files you want to see.</p>
      ) : (
        <p id="same-account">
          <strong>Use the same account as before.</strong>{' '}
          {usesPassword
            ? 'filebridge signs in with the user name and the password that it has saved. If the password has changed, enter the new one in the list of connections instead.'
            : 'filebridge cannot see which one it is, and waiting transfers go to the one that you choose.'}
        </p>
      )}
      <p>Everything else about this connection stays as it is. Transfers that wait for it go on by themselves afterwards.</p>
      {form && newClientFields(form).length > 0 && (
        <NewClient form={form} connection={connection} values={values} problems={problems} refused={needsClient} onChange={change} />
      )}
      {!form && takesClient(connection.type) && (unread ? <ErrorPanel error={unread} onRetry={readForm} /> : needsClient && <Loading>Reading the form…</Loading>)}
      {error && <ErrorPanel error={error} title={error.code === 'in_use' ? 'The sign-in cannot begin' : undefined} />}
      <div className={styles['buttons']}>
        <Button
          variant="primary"
          submit
          busy={busy}
          // With the old client id, the service would only refuse it again.
          disabled={needsClient && !form}
          aria-describedby="same-account"
          // The user has just asked for this page, and this is what it is for, unless something has to be entered first.
          // oxlint-disable-next-line jsx-a11y/no-autofocus
          autoFocus={!needsClient}
        >
          Continue
        </Button>
        <Button onClick={onCancel}>Cancel</Button>
      </div>
    </form>
  )
}

/** Another client id for the same connection. Without it, somebody whose id has stopped working would have to begin anew. */
function NewClient({
  form,
  connection: { options },
  values,
  problems,
  refused,
  onChange,
}: {
  form: Provider
  connection: Connection
  values: Record<string, string>
  problems: Problems
  refused: boolean
  onChange: (field: Field, value: string) => void
}) {
  const box = useRef<HTMLDetailsElement>(null)
  useLayoutEffect(() => {
    // The form had to be read first, and the user can have gone elsewhere meanwhile.
    if (refused && ['BODY', 'H1'].includes(document.activeElement?.tagName ?? 'BODY')) box.current?.querySelector('input')?.focus()
  }, [refused])
  useLayoutEffect(() => {
    if (Object.keys(problems).length === 0 || !box.current) return
    box.current.open = true // the user can have closed it, and would not see why nothing happens
    box.current.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  }, [problems])
  const changesID = changesOf(newClientFields(form), { options }, values)['client_id'] !== undefined
  return (
    <details ref={box} open={refused || undefined} className={styles['elsewhere']}>
      <summary>Sign in with another client id or secret</summary>
      <div className={styles['fields']}>
        <p>
          {refused ? 'The service does not accept the old one any more, or its secret.' : 'For example if the service does not accept the old one any more.'}{' '}
          What you leave empty stays as it is.
        </p>
        {newClientFields(form).map((field) => {
          const old = options[field.name]
          const saved = isSecret(field) && old?.set === true
          return (
            <FieldControl
              key={keyOf(field)}
              field={field}
              variant=""
              required={false}
              value={values[keyOf(field)] ?? old?.value}
              problem={problems[keyOf(field)]}
              keeps
              note={!saved ? undefined : changesID ? 'The saved one belongs to the old client id and is not used with this one.' : 'Saved, not shown.'}
              onChange={onChange}
            />
          )
        })}
      </div>
    </details>
  )
}
