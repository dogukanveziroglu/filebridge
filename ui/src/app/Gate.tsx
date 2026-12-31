import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../components/Button'
import { ErrorPanel } from '../components/ErrorPanel'
import { TextField } from '../components/Field'
import { Loading } from '../components/States'
import type { EngineError } from '../engine/errors'
import { useEngine } from '../engine/hooks'
import { ask } from '../screens/encrypted/KeepPassword'
import styles from './Gate.module.css'

/** Asks for a code when the page is new. After a session it only says what to do. */
export function SignIn({ ended, error }: { ended: boolean; error: EngineError | null }) {
  const store = useEngine()
  const [code, setCode] = useState('')
  // The password for which a page asks before it goes is not on it any more.
  useEffect(() => window.removeEventListener('beforeunload', ask), [])
  if (error?.code === 'not_the_engine') return <Impostor error={error} />
  if (ended) return <Ended />
  return (
    <main className={styles['page']}>
      <form
        className={styles['box']}
        onSubmit={(event) => {
          event.preventDefault()
          // A code works once, so an empty field must not cost a try. The store keeps the
          // error, and this page appears again with it.
          if (code.trim()) store.signIn(code.trim()).catch(() => {})
        }}
      >
        <h1>Sign in to filebridge</h1>
        {error && <ErrorPanel error={error} title="The sign-in did not work" />}
        <p>
          Run this command on the computer where the engine runs. It opens these screens and signs you in, or it shows a
          code for the field below.
        </p>
        <pre>filebridge ui</pre>
        {/* The only thing to do on this page. */}
        {/* oxlint-disable-next-line jsx-a11y/no-autofocus */}
        <TextField label="Code" hint="A code works once and only for a few seconds." value={code} onChange={setCode} autoFocus />
        <div>
          <Button variant="primary" submit>
            Sign in
          </Button>
        </div>
      </form>
    </main>
  )
}

/**
 * There is no field for a code here. Without its session the page cannot tell whether the
 * engine or another program on the same port has answered, and the code would go to that one.
 */
function Ended() {
  return (
    <main className={styles['page']}>
      <div className={styles['box']} role="alert">
        <h1>Your session has ended</h1>
        <p>
          This happens when the engine has stopped or started again, when a sign-in code was used twice, or when this
          page was not used for an hour, for example because the browser had put it to sleep. Transfers do not depend on
          this page, but what you had typed here and not saved is gone.
        </p>
        <p>
          If this page has just shown the password of a new encrypted folder, that is not lost. This command shows it: filebridge connections
          recovery NAME
        </p>
        <p>Close this page, and open the screens again with this command on the computer where the engine runs:</p>
        <pre>filebridge ui</pre>
      </div>
    </main>
  )
}

/** There is no field for a code here, because the other program would get it. */
function Impostor({ error }: { error: EngineError }) {
  return (
    <main className={styles['page']}>
      <div className={styles['box']}>
        <ErrorPanel error={error} />
        <p>
          The engine has probably ended, and something else on this computer uses its address now. It got neither your
          session nor anything that you have typed. Close this page, and open the screens again with this command:
        </p>
        <pre>filebridge ui</pre>
      </div>
    </main>
  )
}

export function Connecting() {
  return (
    <main className={styles['page']}>
      <Loading>Connecting to the engine…</Loading>
    </main>
  )
}

/** Covers everything, because without the engine nothing on the screens is certain any more. */
export function Unreachable() {
  const store = useEngine()
  const [trying, setTrying] = useState(false)
  const [failed, setFailed] = useState<string | null>(null)
  const tryNow = async () => {
    setTrying(true)
    await store.retryNow() // if it works, this page is gone
    setTrying(false)
    setFailed(new Date().toLocaleTimeString('en-GB'))
  }
  return (
    <Cover label="The engine cannot be reached">
      <div className={styles['box']} role="alert">
        <h1>The engine cannot be reached</h1>
        <p>
          This page tries again by itself and goes on where you were. If you use an SSH tunnel to another computer,
          check that it is still open.
        </p>
        <p>If the engine has stopped, start it, and then open the screens again:</p>
        <pre>{'filebridge engine start\nfilebridge ui'}</pre>
        <div>
          <Button icon="refresh" busy={trying} onClick={() => void tryNow()}>
            Try now
          </Button>
        </div>
        <p role="status">{!trying && failed !== null && `Still no answer from the engine at ${failed}.`}</p>
      </div>
    </Cover>
  )
}

/** A dialog over the whole window, also over other dialogs. Only the parent can take it away. */
function Cover({ label, children }: { label: string; children: ReactNode }) {
  const dialog = useRef<HTMLDialogElement>(null)
  useLayoutEffect(() => {
    const element = dialog.current
    if (!element) return
    element.showModal()
    // Browsers close a dialog at the second Escape without asking.
    const reopen = () => {
      if (!element.open) element.showModal()
    }
    element.addEventListener('close', reopen)
    return () => {
      element.removeEventListener('close', reopen)
      element.close()
    }
  }, [])
  return (
    <dialog ref={dialog} aria-label={label} className={styles['cover']} onCancel={(event) => event.preventDefault()}>
      {children}
    </dialog>
  )
}
