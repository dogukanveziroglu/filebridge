import { type RefObject, useCallback, useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import { toast } from '../../components/Toast'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Connection, ConnectionCopy, Field, Provider } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { type Agreed, type Filled, filledFrom, type Given, movedTo, questionIn, saveChange, saveCopy } from './change'
import { ChangeQuestion } from './ChangeQuestion'
import { FieldControl } from './FieldControl'
import { changesOf, type Draft, keyOf, signInFields, variantOf } from './form'
import { useRead } from './read'
import { savedNote } from './ServerFields'
import { copyName, leftText, movedText, serverOf } from './texts'

/**
 * Takes a new password, another secret or a new user name for a connection that stays the same
 * otherwise. Transfers that wait for it go on by themselves. Some services ask something before they take it, such as the
 * code of a second factor, and the questions need more room than a dialog has.
 */
export function SignInDialog({
  connection,
  onChanged,
  onAsked,
  onCopied,
  onFilled,
  onClose,
}: {
  connection: Connection
  onChanged: () => void
  /** The provider can have a question. `draft` is the id of the draft that was made with these options. */
  onAsked: (draft: string, given: Given) => void
  /** There is a second connection with the new values, and this one is as before. */
  onCopied: (made: ConnectionCopy) => void
  /** The same, but its provider asks something first. */
  onFilled: (filled: Filled) => void
  onClose: () => void
}) {
  const engine = useEngine()
  const [{ data: form, error: unread }, retry] = useRead((client, signal) => client.provider(connection.type, signal))
  const [values, setValues] = useState<Draft['values']>({})
  /** As the user sees it here. It changes only together with what was typed. */
  const [seen, setSeen] = useState(connection)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  /** The error is about a second connection. */
  const [isCopy, setIsCopy] = useState(false)
  /** Another program has led the connection somewhere else, and nobody has tried to save since. */
  const [hasMoved, setHasMoved] = useState(false)
  const [question, setQuestion] = useState<EngineError | null>(null)
  const start = useRef<HTMLParagraphElement>(null)
  const enter = useCallback((field: Field, value: string) => setValues((all) => ({ ...all, [keyOf(field)]: value })), [])

  const server = serverOf(seen)
  const options = form ? changesOf(signInFields(form, seen), seen, values) : {}
  const save = async (agreed: Agreed = {}, asCopy = false) => {
    if (busy || !form || Object.keys(options).length === 0) return
    setBusy(true)
    setError(null)
    setHasMoved(false)
    setQuestion(null)
    setIsCopy(asCopy)
    const page = start.current
    try {
      if (asCopy) {
        const label = copyName(seen.label, (engine.getState().connections.data ?? []).map((each) => each.label))
        const made = await saveCopy(engine, seen, label, { options })
        if (made) onCopied(made)
        else onFilled(filledFrom(form, seen, { label, root: seen.root, values }))
        return
      }
      const asked = await saveChange(engine, seen, { options, ...agreed })
      if (asked === null) onChanged()
      else onAsked(asked, { seen, options, ...agreed })
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      if (!page?.isConnected) toast({ text: leftText(seen, failure, asCopy ? 'copy' : 'change'), tone: 'danger' })
      else if (questionIn(failure)) setQuestion(failure)
      else setError(failure)
      if (isUnsure(failure)) engine.refresh() // a second connection may be there
      const now = await movedTo(engine, seen, failure)
      if (now) {
        setSeen(now)
        setHasMoved(true)
        setValues({}) // it was typed for the server or the user of before
      }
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
        {form && signInFields(form, seen).length === 0
          ? 'filebridge has no password or secret of this connection. If its key is in a file, put the new one there, and then check the connection.'
          : 'What you leave empty stays as it is. Transfers that wait for this connection go on by themselves afterwards.'}
      </p>
      {form ? (
        <Fields form={form} connection={seen} values={values} start={start} onChange={enter} />
      ) : unread ? (
        <ErrorPanel error={unread} onRetry={retry} />
      ) : (
        <Loading>Reading the form…</Loading>
      )}
      {error && <ErrorPanel error={error} />}
      {error && isCopy && isUnsure(error) && <p role="alert">The second connection may be there all the same, so look at the list before you try again.</p>}
      {hasMoved && <p>{movedText(seen)}</p>}
      {question && (
        <ChangeQuestion
          error={question}
          connection={seen}
          onYes={() => void save(questionIn(question) ?? {})}
          onCopy={() => void save({}, true)}
          onClose={() => setQuestion(null)}
        />
      )}
    </Dialog>
  )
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
        note={savedNote(field, connection)}
        onChange={onChange}
      />
    )
  })
}

function wait() {
  // What is on its way to the engine cannot be taken back.
}
