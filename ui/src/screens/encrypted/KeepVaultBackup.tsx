import { useEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import type { Connection } from '../../engine/types'
import { visibleText } from '../../lib/text'
import styles from './Encrypted.module.css'
import { ofFolder } from './KeepPassword'

/** The key files come only with the creation response. Never request them again from a web page. */
export function KeepVaultBackup({ connection, backup, onDone }: {
  connection: Connection
  backup?: string
  onDone: () => void
}) {
  const address = useRef<string | null>(null)
  const [failed, setFailed] = useState(false)
  useEffect(() => () => {
    if (address.current) URL.revokeObjectURL(address.current)
    address.current = null
  }, [])

  const save = () => {
    if (!backup) return
    try {
      if (!address.current) {
        const data = atob(backup)
        if (!data.startsWith('PK\x03\x04')) throw new Error('Invalid ZIP')
        const bytes = Uint8Array.from(data, (char) => char.charCodeAt(0))
        address.current = URL.createObjectURL(new Blob([bytes], { type: 'application/zip' }))
      }
      const link = document.createElement('a')
      link.href = address.current
      link.download = `Vault keys${ofFolder(connection.label)}.zip`
      link.click()
    } catch {
      setFailed(true)
    }
  }
  return (
    <Dialog title="Back up the vault keys" onClose={onDone} footer={<Button variant="primary" onClick={onDone}>Done</Button>}>
      <p tabIndex={-1} data-autofocus>
        Your vault “{visibleText(connection.label)}” is ready. Keep a copy of its keys somewhere safe, separate from the vault.
      </p>
      <p>
        The ZIP contains only the protected master key and vault configuration. Back up your files and passphrase separately.
        Anyone with this ZIP and today’s passphrase can read a copy of the vault.
      </p>
      {backup && !failed ? (
        <Button onClick={save}>Download key backup</Button>
      ) : (
        <p role="alert">The key backup is unavailable on this page.</p>
      )}
      <p>To save another copy later, run this command on this computer in a safe folder outside the vault.</p>
      <code className={styles['command']}>filebridge connections recovery {connection.id} <span>--backup keys.zip</span></code>
    </Dialog>
  )
}
