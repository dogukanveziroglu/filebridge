import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import { type EngineError, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { hasPassword, lacksSignIn, takesClient, usesBrowser } from '../../engine/signin'
import type { Connection, Draft, Field, Provider } from '../../engine/types'
import { type Given, movedTo, signInWith } from './change'
import { FieldControl } from './FieldControl'
import { changesOf, isSecret, keyOf, newClientFields, newClientProblems, type Problems, secretIsMissing } from './form'
import { useRead } from './read'
import { SignInSteps } from './SignInSteps'
import styles from './SignInSteps.module.css'
import { movedText, oldSecret } from './texts'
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
  typed: Given | undefined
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
  const [given, setGiven] = useState(typed ?? null)
  const [first, setFirst] = useState<Draft | null>(null)
  const [values, setValues] = useState<Record<string, string>>({})
  const [problems, setProblems] = useState<Problems>({})
  /** As it was when the user began to type, and why that is not from the beginning. */
  const [{ seen, hasMoved }, setSeen] = useState({ seen: connection, hasMoved: false })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)

  const begin = async (wanted: Given) => {
    const draft = await signInWith(engine, wanted)
    setFirst(draft)
    setGiven(wanted)
    // The back button leads to where the user has come from, and never to a sign-in that is over.
    drafts.opened(draft.id, true)
  }
  /** Goes on from where another program has led the connection, if that is why a sign-in cannot begin. */
  const lookAgain = async (failure: EngineError, before: Connection): Promise<boolean> => {
    const now = await movedTo(engine, before, failure)
    if (!now) return false
    setSeen({ seen: now, hasMoved: true })
    setValues({}) // the secret was typed for the server of before
    setGiven(null)
    setError(failure)
    return true
  }
  const start = async () => {
    if (busy) return
    const found = form ? newClientProblems(form, seen, values, needsClient) : {}
    // This one is only a warning, and the user has read it.
    const told = found['client_secret'] === secretIsMissing && problems['client_secret'] === secretIsMissing
    if (Object.keys(found).length > 0 && !told) {
      setProblems(found)
      return
    }
    setBusy(true)
    setError(null)
    setSeen({ seen, hasMoved: false })
    try {
      await begin({ seen, options: form ? changesOf(newClientFields(form), seen, values) : {} })
    } catch (err) {
      const failure = toEngineError(err)
      if (!(await lookAgain(failure, seen))) setError(failure)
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
          if (!given) {
            drafts.leave()
            return
          }
          try {
            await begin(given)
          } catch (err) {
            if (!(await lookAgain(toEngineError(err), given.seen))) throw err
            drafts.leave()
          }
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
        <NewClient form={form} connection={seen} values={values} problems={problems} refused={needsClient} onChange={change} />
      )}
      {!form && takesClient(connection.type) && (unread ? <ErrorPanel error={unread} onRetry={readForm} /> : needsClient && <Loading>Reading the form…</Loading>)}
      {error && <ErrorPanel error={error} title={error.code === 'in_use' ? 'The sign-in cannot begin' : undefined} />}
      {hasMoved && <p>{movedText(seen)}</p>}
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
              note={!saved ? undefined : changesID ? oldSecret : 'Saved, not shown.'}
              onChange={onChange}
            />
          )
        })}
      </div>
    </details>
  )
}
