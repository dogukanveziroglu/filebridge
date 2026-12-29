import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { TextField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, errorTitle, isAbort, toEngineError } from '../../engine/errors'
import { sentence } from '../../lib/text'
import { nameProblem, nameTaken } from './requests'

/**
 * Asks for the name of a new folder or for another name. It stays open with what was typed until
 * the name is there, because the most frequent mistake is a name that something else has. Whoever
 * does not want to wait for a slow server closes it, and hears of an error in a message.
 */
export function NameDialog({
  title,
  label,
  confirm,
  name: before = '',
  isFile = false,
  others,
  onSubmit,
  onClose,
}: {
  title: string
  label: string
  confirm: string
  /** The present name, which is no mistake. */
  name?: string
  /** The end of its name says what kind of file it is, and mostly stays. */
  isFile?: boolean
  /** The names that the folder has. */
  others: ReadonlySet<string>
  onSubmit: (name: string) => Promise<void>
  /** `isDone` is true if the name is there and the dialog has waited for it. */
  onClose: (isDone: boolean) => void
}) {
  const field = useRef<HTMLInputElement>(null)
  const [name, setName] = useState(before)
  const [problem, setProblem] = useState<string | null>(null)
  const [error, setError] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)

  const isOpen = useRef(false)
  useEffect(() => {
    isOpen.current = true
    return () => {
      isOpen.current = false
    }
  }, [])

  useLayoutEffect(() => {
    // The field leaves out line breaks, so its text can be shorter than the name.
    const text = field.current?.value ?? ''
    const end = isFile ? text.lastIndexOf('.') : -1
    field.current?.setSelectionRange(0, end > 0 ? end : text.length)
  }, [isFile])

  const submit = async () => {
    if (busy) return
    if (before !== '' && name === before) {
      onClose(false) // nothing to do
      return
    }
    const wrong = nameProblem(name, others)
    setProblem(wrong)
    setError(null)
    if (wrong !== null) {
      field.current?.focus()
      return
    }
    setBusy(true)
    try {
      await onSubmit(name)
      onClose(isOpen.current)
    } catch (err) {
      setBusy(false)
      if (isAbort(err)) {
        // The user has said no to a question. What was typed is still here.
        field.current?.focus()
        return
      }
      const failure = toEngineError(err)
      if (!isOpen.current) {
        toast({ text: `${title}: ${errorTitle(failure)}. ${sentence(failure.message)}`, tone: 'danger' })
        return
      }
      // A server that does not tell "A" from "a" knows more names than the list.
      if (failure.code === 'exists') setProblem(nameTaken)
      else setError(failure)
      field.current?.focus()
    }
  }

  return (
    <Dialog
      title={title}
      onClose={() => onClose(false)}
      onSubmit={() => void submit()}
      footer={
        <>
          {/* What the server has been asked for cannot be taken back. */}
          <Button onClick={() => onClose(false)}>{busy ? 'Do not wait' : 'Cancel'}</Button>
          <Button submit variant="primary" busy={busy}>
            {confirm}
          </Button>
        </>
      }
    >
      <TextField
        ref={field}
        label={label}
        value={name}
        hint={/[\r\n]/.test(before) && 'The old name has a line break. The new one will not have it.'}
        error={problem}
        readOnly={busy}
        data-autofocus
        onChange={(next) => {
          setName(next)
          setProblem(null)
        }}
      />
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}
