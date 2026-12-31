import { useEffect, useId, useRef, useState } from 'react'
import { stay } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { PasswordField, RadioGroup, TextField } from '../../components/Field'
import { Name } from '../../components/Name'
import { Loading } from '../../components/States'
import { toast } from '../../components/Toast'
import { type EngineError, isAbort, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { baseText } from '../../engine/lens'
import type { Connection, Location, Look } from '../../engine/types'
import { isElsewhere } from '../../lib/focus'
import { visibleText } from '../../lib/text'
import { useRead } from '../connections/read'
import { labelOf, leftText } from '../connections/texts'
import { useSame } from '../files/moved'
import { nameOf } from '../files/place'
import styles from './Encrypted.module.css'
import { foreignText, plainText, unsureOf, unsureText } from './words'

/**
 * Opens a folder that somebody has encrypted before, also with rclone. It shows some of the names first, and changes nothing until the user
 * has seen them.
 */
export function OpenEncrypted({
  at,
  onOpened,
  onNew,
  onVault,
  onClose,
}: {
  at: Location
  /** `isHere` tells whether the user has stayed since the engine was asked. */
  onOpened: (connection: Connection, isHere: () => boolean) => void
  /** Makes a new one in place of this: in the folder itself, if it is empty, or else beside it. */
  onNew: (isItself: boolean) => void
  /** The folder is a vault of Cryptomator, which has a dialog of its own. */
  onVault: () => void
  onClose: () => void
}) {
  const engine = useEngine()
  const { data } = useConnections()
  const [{ data: first, error: unread }, retry] = useRead((client, signal) => client.look({ ...at }, signal))
  const [password, setPassword] = useState('')
  const [second, setSecond] = useState('')
  /** The same passwords once more, if nothing could say whether they are right. */
  const [again, setAgain] = useState('')
  const [secondAgain, setSecondAgain] = useState('')
  /** What the password that stands in the fields has found. */
  const [found, setFound] = useState<Look | null>(null)
  const [answers, setAnswers] = useState<Record<string, string>>({})
  const [label, setLabel] = useState(nameOf(at.path) || (data?.find(({ id }) => id === at.connection)?.label ?? ''))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const field = useRef<HTMLInputElement>(null)
  const result = useRef<HTMLDivElement>(null)
  const mustBeSame = useSame(at.connection)
  // A look can read twenty folders, and nobody waits for it once this is closed.
  const closed = useRef<AbortController | null>(null)
  useEffect(() => {
    const request = new AbortController()
    closed.current = request
    return () => request.abort()
  }, [])

  const isVault = first?.state === 'vault'
  useEffect(() => {
    if (isVault) onVault()
  }, [isVault, onVault])

  const name = nameOf(at.path) || label
  const secrets = { password, ...(second !== '' && { password2: second }) }
  const canAdd = found !== null && isOne(found)
  const questions = canAdd ? unsureOf(found, answers) : []
  const open = questions.filter((each) => !answers[each])
  const isTwice = found?.state !== 'unknown' || (again === password && (second === '' || secondAgain === second))
  const state = found?.state ?? first?.state
  const isForm = state !== undefined && !['missing', 'empty', 'plain', 'vault'].includes(state)

  const attempt = async (action: () => Promise<void>) => {
    if (busy) return
    setBusy(true)
    setError(null)
    const page = field.current
    try {
      mustBeSame()
      await action()
    } catch (err) {
      // Another screen can hide this one, which ends a look too.
      if (isAbort(err)) return setBusy(false)
      if (page && !page.isConnected) toast({ text: leftText({ label: label.trim() }, toEngineError(err), 'new'), tone: 'danger' })
      else setError(toEngineError(err))
      if (isUnsure(toEngineError(err))) engine.refresh()
    }
    setBusy(false)
  }
  const look = () =>
    attempt(async () => {
      const from = document.activeElement
      const seen = await engine.client.look({ ...at, ...secrets }, closed.current?.signal)
      setFound(seen)
      setAnswers({})
      if (isElsewhere(from)) return
      if (isOne(seen)) result.current?.focus()
      else field.current?.focus()
    })
  const add = () =>
    attempt(async () => {
      if (!found) return
      const isHere = stay()
      const options = { ...found.options, ...answers, ...secrets }
      // The password that the answer has is the one that the user has just typed.
      const { recovery: _, ...connection } = await engine.createConnection({ label: label.trim(), type: 'crypt', root: '', options, builds_on: [{ ...at }] })
      onOpened(connection, isHere)
    })
  /** What the look has said is about the folder of that time. */
  const makeNew = (isItself: boolean) => attempt(async () => onNew(isItself))
  const type = (set: (text: string) => void) => (text: string) => {
    set(text)
    setFound(null)
    setError(null)
  }

  return (
    <Dialog
      title={`Open “${visibleText(name)}” as an encrypted folder`}
      onClose={onClose}
      {...(isForm && { onSubmit: () => void (canAdd ? isTwice && open.length === 0 && label.trim() !== '' && add() : password !== '' && look()) })}
      footer={
        <>
          <Button onClick={onClose}>{isForm ? 'Cancel' : 'Close'}</Button>
          {state === 'empty' && (
            <Button variant="primary" onClick={() => void makeNew(true)}>
              Encrypt this folder…
            </Button>
          )}
          {state === 'plain' && (
            <Button variant="primary" onClick={() => void makeNew(false)}>
              New encrypted folder {at.path === '' ? 'in it' : 'beside it'}…
            </Button>
          )}
          {isForm && (
            <Button variant="primary" submit busy={busy} disabled={canAdd ? !isTwice || open.length > 0 || label.trim() === '' : password === ''}>
              {canAdd ? 'Open' : 'Look'}
            </Button>
          )}
        </>
      }
    >
      <div className={styles['part']}>
        <p>Where: {visibleText(baseText(at, data))}</p>
        {unread && <ErrorPanel error={unread} onRetry={retry} />}
        {!first && !unread && <Loading>Looking at the folder…</Loading>}
        {state === 'missing' && <p>This folder does not exist any more.</p>}
        {state === 'empty' && <p>There are no files in it yet, so no password can be tried. You can make it a new encrypted folder.</p>}
        {state === 'plain' && <p>{plainText(found ?? first ?? { entries: 0 }, name)}</p>}
        {isForm && (
          <>
            {first?.state === 'unknown' && found === null && <p>So far, nothing there looks encrypted, but filebridge has not seen everything.</p>}
            {/* It comes after the look, when the dialog has given the focus away already, and that does so again after another screen. */}
            {/* oxlint-disable-next-line jsx-a11y/no-autofocus */}
            <PasswordField ref={field} autoFocus data-autofocus label="Password" value={password} readOnly={busy} onChange={type(setPassword)} />
            <details>
              <summary>More</summary>
              <PasswordField label="Second password" hint="Only if the folder has one. Most have none." value={second} readOnly={busy} onChange={type(setSecond)} />
            </details>
            <div ref={result} role="status" tabIndex={-1} className={styles['part']}>
              {found && <Found look={found} />}
            </div>
            {canAdd && (
              <>
                {found.state === 'unknown' && <PasswordField required label="The same password again" value={again} readOnly={busy} onChange={setAgain} />}
                {found.state === 'unknown' && second !== '' && (
                  <PasswordField required label="The same second password again" value={secondAgain} readOnly={busy} onChange={setSecondAgain} />
                )}
                {questions.map((each) => (
                  <Question key={each} name={each} look={found} value={answers[each]} onChange={(value) => setAnswers({ ...answers, [each]: value })} />
                ))}
                <TextField required label="Name" hint="It stands under this name in your connections." value={label} readOnly={busy} onChange={setLabel} />
              </>
            )}
          </>
        )}
        {error && <ErrorPanel error={error} />}
        {error && canAdd && isUnsure(error) && <p role="alert">It may have been added all the same, so look at your connections before you try again.</p>}
      </div>
    </Dialog>
  )
}

/** Whether a look has found nothing against this folder with this password. */
const isOne = ({ state, inside }: Look) => state === 'unknown' || (state === 'fits' && inside === undefined)

function Found({ look }: { look: Look }) {
  switch (look.state) {
    case 'fits':
      if (look.inside !== undefined) {
        return (
          <p>
            The password is right, but nothing in this folder itself is encrypted with it. The encrypted folder is “{visibleText(look.inside)}”.
            Open that one.
          </p>
        )
      }
      return (
        <>
          <p>It fits. {look.names.length > 0 && 'The names in this folder:'}</p>
          {look.names.length > 0 && (
            <dl className={styles['names']}>
              {look.names.map(({ written, shown }) => (
                <div key={written}>
                  <dt>
                    <Name>{written}</Name>
                  </dt>
                  <dd>
                    <Name>{shown}</Name>
                  </dd>
                </div>
              ))}
            </dl>
          )}
          {foreignText(look) !== null && <p>{foreignText(look)}</p>}
        </>
      )
    case 'unknown':
      return (
        <p>
          Nothing that filebridge could read there shows whether this password is right. If the files are yours and not encrypted, this does not
          encrypt them: make a new encrypted folder, and move them there. If somebody has encrypted the folder, you can open it all the same.
          Then filebridge writes nothing there until the password has opened something.
        </p>
      )
    case 'other_settings':
      return <p>The password is right, but the files were written with settings that filebridge does not find out. Nothing was changed.</p>
    default:
      return <p>This is not its password, or a second password is missing. Nothing was changed.</p>
  }
}

/** Asks for a setting that the folder does not tell. */
function Question({ name, look, value, onChange }: { name: string; look: Look; value: string | undefined; onChange: (value: string) => void }) {
  const id = useId()
  const text = unsureText(name, look)
  if (!text) return <TextField label={labelOf(name)} hint="The folder does not tell this setting of rclone." value={value ?? ''} onChange={onChange} />
  return (
    <div className={styles['part']}>
      <h3 id={id}>{text.question}</h3>
      {text.hint !== undefined && <p className={styles['muted']}>{text.hint}</p>}
      <RadioGroup labelledBy={id} options={text.choices} value={value ?? ''} onChange={onChange} />
    </div>
  )
}
