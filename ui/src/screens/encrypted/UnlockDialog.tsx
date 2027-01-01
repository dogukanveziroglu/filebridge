import { useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, PasswordField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, errorTitle, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { baseText } from '../../engine/lens'
import type { Connection } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { rememberHint } from './words'

/** Asks for the passphrase of a vault of Cryptomator that is a connection already. */
export function UnlockDialog({ connection, onUnlocked, onClose }: { connection: Connection; onUnlocked: () => void; onClose: () => void }) {
  const engine = useEngine()
  const { data } = useConnections()
  const pending = connection.vault?.pending === true
  const [base] = connection.builds_on
  const [agreed, setAgreed] = useState(false)
  const [passphrase, setPassphrase] = useState('')
  const [remember, setRemember] = useState(connection.vault?.remembered ?? true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const field = useRef<HTMLInputElement>(null)
  const ready = passphrase !== '' && (!pending || agreed)

  const unlock = async () => {
    if (busy || !ready) return
    const page = field.current
    setBusy(true)
    setError(null)
    try {
      await engine.unlock(connection.id, { password: passphrase, remember, ...(pending && { finish_new: true }) })
      setPassphrase('')
      onUnlocked()
    } catch (err) {
      const failure = toEngineError(err)
      if (pending && isUnsure(failure)) engine.refresh()
      if (page?.isConnected) setError(failure)
      else toast({ text: `“${visibleText(connection.label)}” was not unlocked. ${errorTitle(failure)}.`, tone: 'danger' })
      setBusy(false)
      field.current?.focus()
    }
  }
  return (
    <Dialog
      title={`${pending ? 'Finish creating' : 'Unlock'} “${visibleText(connection.label)}”`}
      onClose={() => {
        if (!pending || !busy) onClose()
      }}
      onSubmit={() => void unlock()}
      footer={
        <>
          <Button onClick={onClose} disabled={pending && busy}>Cancel</Button>
          <Button variant="primary" submit busy={busy} disabled={!ready}>
            {pending ? 'Finish' : 'Unlock'}
          </Button>
        </>
      }
    >
      {pending ? (
        <>
          <p>Creation was interrupted. Enter the original passphrase to check the files already there and write any missing vault files.</p>
          {base && <p>Where: {visibleText(baseText(base, data))}</p>}
        </>
      ) : (
        <p>Everything that waits for this vault goes on afterwards.</p>
      )}
      <PasswordField ref={field} data-autofocus label="Passphrase" value={passphrase} readOnly={busy} onChange={setPassphrase} />
      <Checkbox label="Remember the passphrase" hint={rememberHint} checked={remember} disabled={busy} onChange={setRemember} />
      {pending && <Checkbox label="Finish creating this vault" checked={agreed} disabled={busy} onChange={setAgreed} />}
      {error && <ErrorPanel error={error} {...(error.code === 'wrong_password' && { title: 'This is not its passphrase' })} />}
    </Dialog>
  )
}
