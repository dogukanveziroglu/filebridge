import { useRef, useState } from 'react'
import { stay } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, PasswordField, TextField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { baseText } from '../../engine/lens'
import type { Connection, Location } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { leftText } from '../connections/texts'
import { nameOf } from '../files/place'
import styles from './Encrypted.module.css'
import { rememberHint } from './words'

/** Opens a vault of Cryptomator that is in a folder. A wrong passphrase opens nothing and changes nothing, so there is no look before. */
export function OpenVault({
  at,
  onOpened,
  onClose,
}: {
  at: Location
  /** `isHere` tells whether the user has stayed since the engine was asked. */
  onOpened: (connection: Connection, isHere: () => boolean) => void
  onClose: () => void
}) {
  const engine = useEngine()
  const { data } = useConnections()
  const [passphrase, setPassphrase] = useState('')
  const [remember, setRemember] = useState(true)
  const [label, setLabel] = useState(nameOf(at.path) || (data?.find(({ id }) => id === at.connection)?.label ?? ''))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const field = useRef<HTMLInputElement>(null)

  const open = async () => {
    if (busy || passphrase === '' || label.trim() === '') return
    const page = field.current
    const isHere = stay()
    setBusy(true)
    setError(null)
    try {
      const { recovery: _, ...made } = await engine.createConnection({
        label: label.trim(),
        type: 'cryptomator',
        root: '',
        options: { password: passphrase },
        remember,
        builds_on: [{ ...at }],
      })
      onOpened(made, isHere)
    } catch (err) {
      const failure = toEngineError(err)
      if (page?.isConnected) setError(failure)
      else toast({ text: leftText({ label: label.trim() }, failure, 'new'), tone: 'danger' })
      if (isUnsure(failure)) engine.refresh()
      setBusy(false)
      field.current?.focus()
    }
  }
  return (
    <Dialog
      title={`Open the vault “${visibleText(nameOf(at.path) || label)}”`}
      onClose={onClose}
      onSubmit={() => void open()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy} disabled={passphrase === '' || label.trim() === ''}>
            Open
          </Button>
        </>
      }
    >
      <div className={styles['part']}>
        <p>Where: {visibleText(baseText(at, data))}</p>
        <p>This is a vault of Cryptomator. After you open it, filebridge tells you whether you can save files there.</p>
        <PasswordField ref={field} data-autofocus label="Passphrase" value={passphrase} readOnly={busy} onChange={setPassphrase} />
        <Checkbox label="Remember the passphrase" hint={rememberHint} checked={remember} onChange={setRemember} />
        <TextField required label="Name" hint="It stands under this name in your connections." value={label} readOnly={busy} onChange={setLabel} />
        {error && <ErrorPanel error={error} {...(error.code === 'wrong_password' && { title: 'This is not its passphrase' })} />}
        {error && isUnsure(error) && <p role="alert">It may have been added all the same, so look at your connections before you try again.</p>}
      </div>
    </Dialog>
  )
}
