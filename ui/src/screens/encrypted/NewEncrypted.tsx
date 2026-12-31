import { useId, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, PasswordField, RadioGroup, TextField } from '../../components/Field'
import { EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { baseText, isInObjectStore } from '../../engine/lens'
import type { EngineStore } from '../../engine/store'
import type { Connection, Created, Location } from '../../engine/types'
import { sentence, visibleText } from '../../lib/text'
import { useSame } from '../files/moved'
import { nameOf, pathIn } from '../files/place'
import { nameProblem } from '../files/requests'
import styles from './Encrypted.module.css'
import { ask, KeepPassword } from './KeepPassword'
import { leastLetters, passwordProblem } from './words'

type Problem = 'name' | 'password' | 'again'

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
  const [isReadable, setIsReadable] = useState(false)
  const [isOwn, setIsOwn] = useState(false)
  const [password, setPassword] = useState('')
  const [again, setAgain] = useState('')
  const [isLong, setIsLong] = useState(false)
  const [busy, setBusy] = useState(false)
  const [problems, setProblems] = useState<Partial<Record<Problem, string>>>({})
  const [error, setError] = useState<EngineError | null>(null)
  const [made, setMade] = useState<Created | null>(null)
  const form = useRef<HTMLDivElement>(null)
  const question = useId()
  const mustBeSame = useSame(at.connection)
  const canBeLong = !isReadable && !isInObjectStore(at, data ?? [])

  if (made?.recovery) return <KeepPassword key="password" connection={made} recovery={made.recovery} onDone={() => onMade(made)} />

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
    if (busy) return
    setError(null)
    const label = name.trim()
    const wrong = {
      name: labelProblem(label) ?? (isItself ? null : nameProblem(label, new Set())),
      ...(isOwn && { password: passwordProblem(password), again: password === again ? null : 'The two are not the same.' }),
    }
    const found = Object.fromEntries(Object.entries(wrong).flatMap(([field, text]) => (text === null ? [] : [[field, text]])))
    refuse(found)
    if (Object.keys(found).length > 0) return
    setBusy(true)
    // Whoever goes now never sees the password. Once it is there, KeepPassword ends this. It is no effect, because another screen can hide this one.
    window.addEventListener('beforeunload', ask)
    try {
      const path = isItself ? at.path : pathIn(at, label)
      mustBeSame()
      if (!isItself) await makeFolder(engine, { ...at, path }, onFolder)
      mustBeSame()
      const created = await engine.createConnection({
        label,
        type: 'crypt',
        root: '',
        options: { ...(isReadable ? { filename_encryption: 'off' } : canBeLong && isLong && { filename_encoding: 'base32768' }), ...(isOwn && { password }) },
        builds_on: [{ connection: at.connection, path }],
        ...(!isOwn && { make_password: true }),
      })
      setPassword('')
      setAgain('')
      if (created.recovery) setMade(created)
      else throw new EngineError({ code: 'bad_answer', message: 'the engine has not sent the password', retryable: false })
    } catch (err) {
      window.removeEventListener('beforeunload', ask)
      const failure = toEngineError(err)
      const { field = '' } = failure.details ?? {}
      const own = ({ label: 'name', path: 'name', password: 'password' } as const)[field]
      if (own && (own !== 'password' || isOwn)) refuse({ [own]: sentence(failure.message) })
      else setError(failure)
      if (isUnsure(failure)) engine.refresh()
    }
    setBusy(false)
  }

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
          <Button variant="primary" submit busy={busy}>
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
            {isOwn && (
              <>
                <PasswordField
                  data-field="password"
                  label="Password"
                  hint={`At least ${leastLetters} characters.`}
                  value={password}
                  error={problems.password}
                  onChange={(next) => {
                    setPassword(next)
                    forget('password')
                  }}
                />
                <PasswordField
                  data-field="again"
                  label="The same password again"
                  value={again}
                  error={problems.again}
                  onChange={(next) => {
                    setAgain(next)
                    forget('again')
                  }}
                />
              </>
            )}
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
        <p className={styles['muted']}>The server still sees how many files there are, how large they are, and when they change.</p>
        {error && <ErrorPanel error={error} {...(error.code === 'exists' && { title: 'This folder cannot be a new encrypted one' })} />}
        {error && isUnsure(error) && (
          <p role="alert">
            The encrypted folder may be there all the same, so look at your connections before you try again. If it is, this page cannot show its
            password any more. The command line on this computer can: filebridge connections recovery ID
          </p>
        )}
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
