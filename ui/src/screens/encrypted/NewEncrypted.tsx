import { useId, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, PasswordField, RadioGroup, TextField } from '../../components/Field'
import { EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { baseText, canCreateVault, isInObjectStore } from '../../engine/lens'
import { newPassword } from '../../engine/passphrase'
import type { EngineStore } from '../../engine/store'
import type { Connection, Location, Recovery } from '../../engine/types'
import { sentence, visibleText } from '../../lib/text'
import { useSame } from '../files/moved'
import { nameOf, pathIn } from '../files/place'
import { nameProblem } from '../files/requests'
import styles from './Encrypted.module.css'
import { ask, KeepPassword, PasswordToKeep } from './KeepPassword'
import { KeepVaultBackup } from './KeepVaultBackup'
import { leastLetters, passwordProblem, rememberHint } from './words'

type Problem = 'name' | 'password' | 'again'
type Made = { connection: Connection } & ({ sheet: Recovery } | { backup?: string })

/**
 * Makes an encrypted folder and shows its password. The new folder is in the one at `at`, or with `isItself` that one, because it is empty.
 * What somebody types here is only in the memory of this page.
 */
export function NewEncrypted({
  at,
  isItself = false,
  onFolder,
  onMade,
  onClose,
}: {
  at: Location
  isItself?: boolean
  /** There is a new folder at the server, although it can have no password yet. */
  onFolder: () => void
  /** The user has the password. */
  onMade: (connection: Connection) => void
  onClose: () => void
}) {
  const engine = useEngine()
  const { data } = useConnections()
  const [name, setName] = useState(isItself ? nameOf(at.path) : '')
  const [vault, setVault] = useState(false)
  const [remember, setRemember] = useState(true)
  const [generated, setGenerated] = useState(false)
  const [kept, setKept] = useState(false)
  const [isReadable, setIsReadable] = useState(false)
  const [isOwn, setIsOwn] = useState(false)
  const [password, setPassword] = useState('')
  const [again, setAgain] = useState('')
  const [isLong, setIsLong] = useState(false)
  const [busy, setBusy] = useState(false)
  const [problems, setProblems] = useState<Partial<Record<Problem, string>>>({})
  const [error, setError] = useState<EngineError | null>(null)
  const [made, setMade] = useState<Made | null>(null)
  const form = useRef<HTMLDivElement>(null)
  const programs = useId()
  const question = useId()
  const mustBeSame = useSame(at.connection)
  const canBeLong = !isReadable && !isInObjectStore(at, data ?? [])
  const canBeVault = canCreateVault(at, data ?? [])
  const typed = vault ? !generated : isOwn
  const blocked = vault && (!canBeVault || (generated && !kept))

  if (made) {
    const done = () => {
      setMade(null)
      onMade(made.connection)
    }
    return 'sheet' in made
      ? <KeepPassword connection={made.connection} recovery={made.sheet} onDone={done} />
      : <KeepVaultBackup connection={made.connection} backup={made.backup} onDone={done} />
  }

  const resetPassword = (generate: boolean) => {
    setPassword(generate ? newPassword() : '')
    setAgain('')
    setKept(false)
    setGenerated(generate)
    setProblems({})
    setError(null)
  }

  const refuse = (found: Partial<Record<Problem, string>>) => {
    setProblems(found)
    const [first] = Object.keys(found)
    const field = form.current?.querySelector<HTMLElement>(`[data-field="${first}"]`)
    const more = field?.closest('details')
    if (more) more.open = true // the user can have closed it, and would not see why nothing happens
    field?.focus()
  }
  const forget = (field: Problem) => setProblems((now) => Object.fromEntries(Object.entries(now).filter(([each]) => each !== field)))
  const make = async () => {
    if (busy || blocked) return
    setError(null)
    const label = name.trim()
    const wrong = {
      name: labelProblem(label) ?? (isItself ? null : nameProblem(label, new Set())),
      ...(typed && { password: passwordProblem(password), again: password === again ? null : 'The two are not the same.' }),
    }
    const found = Object.fromEntries(Object.entries(wrong).flatMap(([field, text]) => (text === null ? [] : [[field, text]])))
    refuse(found)
    if (Object.keys(found).length > 0) return
    setBusy(true)
    // Whoever goes now never sees the password. Once it is there, KeepPassword ends this. It is no effect, because another screen can hide this one.
    if (!vault) window.addEventListener('beforeunload', ask)
    try {
      const path = isItself ? at.path : pathIn(at, label)
      mustBeSame()
      if (!isItself) await makeFolder(engine, { ...at, path }, onFolder)
      mustBeSame()
      const { recovery, ...connection } = await engine.createConnection({
        label,
        root: '',
        builds_on: [{ connection: at.connection, path }],
        ...(vault ? { type: 'cryptomator', new_vault: true, remember, options: { password } } : {
          type: 'crypt',
          options: { ...(isReadable ? { filename_encryption: 'off' } : canBeLong && isLong && { filename_encoding: 'base32768' }), ...(isOwn && { password }) },
          ...(!isOwn && { make_password: true }),
        }),
      })
      resetPassword(false)
      if (vault) setMade({ connection, backup: recovery?.vault_backup })
      else if (recovery) setMade({ connection, sheet: recovery })
      else throw new EngineError({ code: 'bad_answer', message: 'the engine has not sent the password', retryable: false })
    } catch (err) {
      if (!vault) window.removeEventListener('beforeunload', ask)
      const failure = toEngineError(err)
      const { field = '' } = failure.details ?? {}
      const own = ({ label: 'name', path: 'name', password: 'password' } as const)[field]
      if (own && (own !== 'password' || typed)) refuse({ [own]: sentence(failure.message) })
      else setError(failure)
      if (isUnsure(failure) || (vault && failure.details?.connection)) engine.refresh()
    }
    setBusy(false)
  }

  const pair = (
    <>
      <PasswordField
        data-field="password"
        label={vault ? 'Passphrase' : 'Password'}
        hint={`At least ${leastLetters} characters.`}
        value={password}
        error={problems.password}
        readOnly={busy}
        onChange={(next) => {
          setPassword(next)
          forget('password')
        }}
      />
      <PasswordField
        data-field="again"
        label={vault ? 'Repeat the passphrase' : 'The same password again'}
        value={again}
        error={problems.again}
        readOnly={busy}
        onChange={(next) => {
          setAgain(next)
          forget('again')
        }}
      />
    </>
  )
  return (
    <Dialog
      key="form"
      title="New encrypted folder"
      onClose={busy ? wait : onClose}
      onSubmit={() => void make()}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" submit busy={busy} disabled={blocked}>
            Create
          </Button>
        </>
      }
    >
      <div ref={form} className={styles['part']}>
        <TextField
          data-autofocus
          data-field="name"
          required
          label="Name"
          value={name}
          error={problems.name}
          readOnly={busy}
          onChange={(next) => {
            setName(next)
            forget('name')
          }}
        />
        <p>
          Where: {visibleText(baseText(at, data))}
          {isItself && ', which is empty'}
        </p>
        {(canBeVault || vault) && (
          <>
            <h3 id={programs}>Which programs should open it?</h3>
            <RadioGroup
              labelledBy={programs}
              options={[
                { value: 'crypt', label: 'filebridge and rclone' },
                { value: 'cryptomator', label: 'Cryptomator, also on a phone', hint: 'Opening folders may take longer.' },
              ]}
              value={vault ? 'cryptomator' : 'crypt'}
              onChange={(next) => {
                if (busy) return
                resetPassword(false)
                setVault(next === 'cryptomator')
              }}
            />
          </>
        )}
        {!canBeVault && <p className={styles['muted']}>This location does not support new Cryptomator vaults.</p>}
        {vault ? (
          <>
            <p><strong>If you lose the passphrase, you lose access to your files.</strong> Save it in a password manager.</p>
            <Checkbox
              label="Generate a passphrase"
              checked={generated}
              disabled={busy}
              onChange={resetPassword}
            />
            {generated ? (
              <>
                <PasswordToKeep name="Passphrase" password={password} />
                <Checkbox label="I have saved the passphrase" checked={kept} onChange={setKept} disabled={busy} />
              </>
            ) : pair}
            <Checkbox label="Remember the passphrase" hint={rememberHint} checked={remember} disabled={busy} onChange={setRemember} />
          </>
        ) : (
          <>
            <h3 id={question}>Names</h3>
            <RadioGroup
              labelledBy={question}
              options={[
                { value: 'hidden', label: 'Hide the names too (recommended)' },
                { value: 'readable', label: 'Keep the names readable', hint: 'The server sees them, and long names fit.' },
              ]}
              value={isReadable ? 'readable' : 'hidden'}
              onChange={(next) => setIsReadable(next === 'readable')}
            />
            <details>
              <summary>More</summary>
              <div className={styles['part']}>
                <Checkbox
                  label="I choose the password myself"
                  hint="Whoever has the files can try passwords as long as they like. A short or common one will be found."
                  checked={isOwn}
                  onChange={setIsOwn}
                />
                {isOwn && pair}
                {canBeLong && (
                  <Checkbox
                    label="Long names"
                    hint="For OneDrive, Dropbox and Box, which count characters. On other servers, less fits with it."
                    checked={isLong}
                    onChange={setIsLong}
                  />
                )}
              </div>
            </details>
          </>
        )}
        <p className={styles['muted']}>{vault
          ? 'The server can still see file counts, sizes and change times.'
          : 'The server still sees how many files there are, how large they are, and when they change.'}</p>
        {error && <ErrorPanel error={error} {...(error.code === 'exists' && { title: 'This folder cannot be a new encrypted one' })} />}
        {error && isUnsure(error) && (vault ? (
          <p role="alert">Check Connections before trying again. If creation was interrupted, use the same passphrase to finish it there.</p>
        ) : (
          <p role="alert">
            The encrypted folder may be there all the same, so look at your connections before you try again. If it is, this page cannot show its
            password any more. The command line on this computer can: filebridge connections recovery ID
          </p>
        ))}
      </div>
    </Dialog>
  )
}

/** Why the connection cannot have this name. The folder is made before it, and would stay at the server alone. */
function labelProblem(label: string): string | null {
  if (label === '') return 'Type a name.'
  if (Array.from(label).length > 100) return 'It can have 100 characters, because the connection gets the same name.'
  if (/\p{Cc}/u.test(label)) return 'There is a character in it that nobody can see. Type it again.'
  return /[\uFFFD\p{Cs}]/u.test(label) ? 'There is a character in it that is damaged. Type it again.' : null
}

/** Makes the folder at the server. One that is there already can be from a first try, and the engine looks whether it is empty. */
async function makeFolder(engine: EngineStore, { connection, path }: Location, onFolder: () => void): Promise<void> {
  try {
    await engine.client.createFolder(connection, { path })
    onFolder()
  } catch (err) {
    if (toEngineError(err).code !== 'exists') throw err
  }
}

function wait() {
  // What the engine has been asked for cannot be taken back, and nobody else could show the password.
}
