import { useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { PasswordField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Connection } from '../../engine/types'
import { isElsewhere } from '../../lib/focus'
import { visibleText } from '../../lib/text'
import { movedTo, saveChange } from '../connections/change'
import { leftText } from '../connections/texts'

/**
 * Takes another password for an encrypted folder, in place of one that somebody has typed wrong. The engine tries it first, and keeps one with
 * which something was written.
 */
export function PasswordDialog({ connection, onChanged, onClose }: { connection: Connection; onChanged: () => void; onClose: () => void }) {
  const engine = useEngine()
  const [seen, setSeen] = useState(connection)
  const [password, setPassword] = useState('')
  const [second, setSecond] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const field = useRef<HTMLInputElement>(null)
  const hasSecond = seen.options['password2']?.set === true

  const save = async () => {
    if (busy || password === '') return
    const from = document.activeElement
    const page = field.current
    setBusy(true)
    setError(null)
    try {
      // Both belong together, so an empty second one takes the old one away.
      await saveChange(engine, seen, { options: { password, ...((second !== '' || hasSecond) && { password2: second }) } })
      onChanged()
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      if (page?.isConnected) setError(failure)
      else toast({ text: leftText(seen, failure, 'change'), tone: 'danger' })
      if (isUnsure(failure)) engine.refresh()
      const now = await movedTo(engine, seen, failure)
      if (now) setSeen(now)
      if (!isElsewhere(from)) field.current?.focus()
    }
  }
  return (
    <Dialog
      title={`Another password for “${visibleText(connection.label)}”`}
      onClose={busy ? wait : onClose}
      onSubmit={() => void save()}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" submit busy={busy} disabled={password === ''}>
            Try and save
          </Button>
        </>
      }
    >
      <p>This is for a password that was entered wrong. It is saved only if it opens the files. It does not give the files another password.</p>
      <PasswordField ref={field} data-autofocus label="Password" value={password} onChange={setPassword} />
      <PasswordField
        label="Second password"
        hint={hasSecond ? 'One is saved, and it goes away if you leave this empty.' : 'Only if the folder has one. Most have none.'}
        value={second}
        onChange={setSecond}
      />
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}

function wait() {
  // What is on its way to the engine cannot be taken back.
}
