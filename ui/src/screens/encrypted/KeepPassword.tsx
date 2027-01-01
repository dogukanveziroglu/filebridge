import { useEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { Checkbox } from '../../components/Field'
import type { Connection, Recovery } from '../../engine/types'
import { visibleText } from '../../lib/text'
import styles from './Encrypted.module.css'

/**
 * Shows the password of a new encrypted folder, once. It is only in the memory of this page, so the dialog stays until the user says that
 * it is somewhere else too.
 */
export function KeepPassword({ connection: { label }, recovery, onDone }: { connection: Pick<Connection, 'label'>; recovery: Recovery; onDone: () => void }) {
  const [isKept, setIsKept] = useState(false)
  const [isAsked, setIsAsked] = useState(false)

  // A page that is closed or loaded again has the password no more. The browser goes on asking when another screen hides this one, which ends its
  // effects: the password is as little saved as before.
  useEffect(() => {
    if (isKept) window.removeEventListener('beforeunload', ask)
    else window.addEventListener('beforeunload', ask)
  }, [isKept])

  return (
    <Dialog
      title="This is the only key to this folder"
      onClose={() => (isKept ? onDone() : setIsAsked(true))}
      footer={
        <Button variant="primary" disabled={!isKept} onClick={onDone}>
          Done
        </Button>
      }
    >
      <div className={styles['part']}>
        <p>
          filebridge has encrypted “{visibleText(label)}” with this password. Write it down, or save it in your password manager now. If you
          lose it, the files are lost. Later only a command on this computer can show it: <code>filebridge connections recovery</code>
        </p>
        {/* It has the focus, and not a button: the key that has made the folder can still be down. */}
        <PasswordToKeep name="Password" password={recovery.password} second={recovery.password2} sheet={recovery.sheet} label={label} />
        <Checkbox label="I have saved it in a safe place" checked={isKept} onChange={setIsKept} />
        {isAsked && !isKept && <p role="alert">Save the password first, and then say so here. Nobody can show it on this page again.</p>}
      </div>
    </Dialog>
  )
}

/** The browser can make a vault passphrase before creation, but only rclone has a recovery sheet. */
export function PasswordToKeep({ name, password, second, sheet, label }: {
  name: 'Password' | 'Passphrase'
  password: string
  second?: string
  sheet?: string
  label?: string
}) {
  const [said, setSaid] = useState('')
  const box = useRef<HTMLDivElement>(null)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(password)
      setSaid(`The ${name.toLowerCase()} was copied. Paste it into your password manager.`)
    } catch {
      const shown = box.current?.querySelector('[data-password]')
      if (shown) getSelection()?.selectAllChildren(shown)
      setSaid('The browser does not let filebridge copy it. It is selected now, so copy it yourself.')
    }
  }
  const save = () => {
    if (!sheet || !label) return
    const address = URL.createObjectURL(new Blob([sheet], { type: 'text/plain;charset=utf-8' }))
    const link = document.createElement('a')
    link.href = address
    link.download = sheetName(label)
    link.click()
    // The browser reads it after the click.
    setTimeout(() => URL.revokeObjectURL(address), 60_000)
    setSaid('The browser saves the recovery sheet with your downloads. Whoever has it and the files can read them, so put it in a safe place.')
  }
  return (
    <div ref={box} className={styles['part']}>
      <Shown name={name} text={password} isFirst />
      {second !== undefined && <Shown name="Second password" text={second} />}
      <div className={styles['buttons']}>
        <Button icon="copy" onClick={() => void copy()}>
          Copy
        </Button>
        {sheet && <Button onClick={save}>Save the recovery sheet</Button>}
      </div>
      <div role="status">{said}</div>
    </div>
  )
}

/** Whoever makes the folder has to ask already while the password is on its way here. */
export const ask = (event: BeforeUnloadEvent) => event.preventDefault()

/** The hyphens belong to it, so what is on the screen is exactly what every program wants. */
function Shown({ name, text, isFirst = false }: { name: string; text: string; isFirst?: boolean }) {
  const groups = text.split(/(?<=-)/)
  return (
    <div role="group" aria-label={name} tabIndex={-1} data-autofocus={isFirst || undefined} data-password={isFirst || undefined} className={styles['password']}>
      {groups.map((group, n) => (
        // The same group can be there twice.
        <span key={n}>{group}</span>
      ))}
    </div>
  )
}

/** A name for the file that every system takes. */
export function sheetName(label: string): string {
  return `Recovery sheet${ofFolder(label)}.txt`
}

export function ofFolder(label: string): string {
  const name = label.replaceAll(/[\p{Cc}\p{Cf}/\\:*?"<>|]/gu, '-').replace(/^\.+/, '').slice(0, 80).trim()
  return name === '' ? '' : ` of ${name}`
}
