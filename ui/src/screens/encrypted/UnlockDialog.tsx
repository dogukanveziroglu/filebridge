import { useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, PasswordField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, errorTitle, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Connection } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { rememberHint } from './words'

/** Asks for the passphrase of a vault of Cryptomator that is a connection already. */
export function UnlockDialog({ connection, onUnlocked, onClose }: { connection: Connection; onUnlocked: () => void; onClose: () => void }) {
  const engine = useEngine()
  const [passphrase, setPassphrase] = useState('')
  const [remember, setRemember] = useState(connection.vault?.remembered ?? true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const field = useRef<HTMLInputElement>(null)

  const unlock = async () => {
    if (busy || passphrase === '') return
    const page = field.current
    setBusy(true)
    setError(null)
    try {
      await engine.unlock(connection.id, { password: passphrase, remember })
      onUnlocked()
    } catch (err) {
      const failure = toEngineError(err)
      if (page?.isConnected) setError(failure)
      else toast({ text: `“${visibleText(connection.label)}” was not unlocked. ${errorTitle(failure)}.`, tone: 'danger' })
      setBusy(false)
      field.current?.focus()
    }
  }
  return (
    <Dialog
      title={`Unlock “${visibleText(connection.label)}”`}
      onClose={onClose}
      onSubmit={() => void unlock()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy} disabled={passphrase === ''}>
            Unlock
          </Button>
        </>
      }
    >
      <p>Everything that waits for this vault goes on afterwards.</p>
      <PasswordField ref={field} data-autofocus label="Passphrase" value={passphrase} readOnly={busy} onChange={setPassphrase} />
      <Checkbox label="Remember the passphrase" hint={rememberHint} checked={remember} onChange={setRemember} />
      {error && <ErrorPanel error={error} {...(error.code === 'wrong_password' && { title: 'This is not its passphrase' })} />}
    </Dialog>
  )
}
