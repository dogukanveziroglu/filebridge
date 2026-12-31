import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { addressOf, navigate } from '../../app/router'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { PasswordField } from '../../components/Field'
import { Screen } from '../../components/Screen'
import { Loading } from '../../components/States'
import { EngineError, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Connection, Import } from '../../engine/types'
import { formatBytes } from '../../lib/format'
import styles from './Import.module.css'
import { ImportPreview } from './ImportPreview'
import { ImportSources } from './ImportSources'
import { carryOver, type Choices, mostBytes, mostTogether, noChoices, requestFor } from './imports'
import { overText, overTitle, programName } from './importWords'

/** Where a preview comes from: the usual file of a program, or those that the user has picked. */
interface Origin {
  source: string
  /** None for the usual one. */
  files: readonly File[]
  /** The file was open before, and what was typed for it stays. */
  again: boolean
  /** The user has gone on without the master password. */
  without?: boolean
}

/**
 * Connections from the settings of another program: which file, its password if it has one, and then what
 * comes. `id` is the preview in the address, or "" before there is one.
 */
export function ImportPage({
  id,
  nameOf,
  onImported,
  onDone,
  onCancel,
}: {
  id: string
  /** The name of a provider. */
  nameOf: (type: string) => string
  /** At once, also when the user has left the page meanwhile. */
  onImported: (connections: Connection[]) => void
  /** Leaves the page. */
  onDone: () => void
  onCancel: () => void
}) {
  const { client } = useEngine()
  const [preview, setPreview] = useState<Import | null>(null)
  const [choices, setChoices] = useState<Choices>(noChoices)
  const [origin, setOrigin] = useState<Origin | null>(null)
  const [asking, setAsking] = useState<{ origin: Origin; wrong: number; only: string } | null>(null)
  const [opening, setOpening] = useState<string | null>(null)
  const [error, setError] = useState<EngineError | null>(null)
  const [arrived, setArrived] = useState<{ id: string; again: boolean } | null>(null)
  const [unread, setUnread] = useState<{ id: string; error: EngineError } | null>(null)

  const went = useRef(arrived)

  // Whoever leaves a preview ends it, so the engine does not have it any more when they come back to its address.
  // What was typed stays here for the same file.
  const [before, setBefore] = useState(id)
  const [ended, setEnded] = useState('')
  if (before !== id) {
    setBefore(id)
    if (before !== '') setEnded(before)
  }
  // What is being read is only wanted as long as the address stays. Those who look at another screen do not leave it.
  const visits = useRef(0)
  useLayoutEffect(() => {
    const here = addressOf('connections', { import: id })
    return () => {
      // It is a number and no element, so the one of that moment is right.
      // oxlint-disable-next-line react-hooks/exhaustive-deps
      if (addressOf('connections') !== here) visits.current++
    }
  }, [id])

  // The page can be loaded again, and the address then still names the preview.
  const wanted = id !== '' && preview?.id !== id && unread?.id !== id
  useEffect(() => {
    if (!wanted || went.current !== arrived) return
    const attempt = new AbortController()
    const settle = (found: Import) => {
      if (attempt.signal.aborted) return
      setPreview(found)
      setOrigin(found.path === '' ? null : { source: found.source, files: [], again: true })
      setChoices(noChoices)
    }
    client.importPreview(id, attempt.signal).then(settle, (err: unknown) => {
      if (!attempt.signal.aborted) setUnread({ id, error: toEngineError(err) })
    })
    return () => attempt.abort()
  }, [client, id, wanted, arrived])

  // In an effect, because those of a hidden screen wait: a new address would otherwise pull the user back
  // from the screen that they have gone to while the engine was busy.
  useEffect(() => {
    if (arrived === null || went.current === arrived) return
    went.current = arrived
    navigate('connections', { import: arrived.id }, { replace: arrived.again })
  }, [arrived])

  const open = async (from: Origin, password = '', without = from.without === true) => {
    if (opening !== null) return
    setOpening(from.files.length > 0 ? 'file' : from.source)
    setError(null)
    const visit = visits.current
    try {
      const next = await client.newImport(await bodyOf(from, password, without))
      if (visits.current !== visit) {
        await client.deleteImport(next.id)
        return
      }
      setChoices((all) => (from.again && preview ? carryOver(all, preview, next) : noChoices))
      setPreview(next)
      setOrigin({ ...from, without })
      setAsking(null)
      setArrived({ id: next.id, again: from.again })
    } catch (err) {
      if (visits.current !== visit) return
      const failure = toEngineError(err)
      if (failure.code === 'password_required') {
        setAsking((last) => ({ origin: from, wrong: password ? (last?.wrong ?? 0) + 1 : 0, only: failure.details?.source ?? '' }))
      }
      else setError(failure)
    } finally {
      setOpening(null)
    }
  }

  const shown = preview?.id === id && id !== ended ? preview : null
  const isOver = id !== '' && (id === ended || (unread?.id === id && unread.error.code === 'not_found'))
  const program = shown && !asking ? programName(shown.source) : null
  const readAgain = origin ? () => void open({ ...origin, again: true }) : () => navigate('connections', { import: '' })
  return (
    <Screen
      title={program ? `Import connections from ${program}` : 'Import connections'}
      actions={<Button onClick={onCancel}>Cancel</Button>}
    >
      {asking ? (
        <PasswordStep
          program={programName(asking.only || asking.origin.source || 'rclone')}
          wrong={asking.wrong}
          busy={opening !== null}
          error={error}
          onOpen={(password) => void open(asking.origin, password)}
          onWithout={asking.only === '' ? undefined : () => void open(asking.origin, '', true)}
          onBack={() => {
            setAsking(null)
            setError(null)
          }}
        />
      ) : id === '' ? (
        <ImportSources
          opening={opening}
          error={error}
          onOpen={(source, files) => void open({ source, files, again: false })}
        />
      ) : shown ? (
        <ImportPreview
          preview={shown}
          choices={choices}
          onChoices={setChoices}
          nameOf={nameOf}
          reading={opening !== null}
          unread={error}
          onReadAgain={readAgain}
          onSave={() => setError(null)}
          onImported={onImported}
          onDone={onDone}
        />
      ) : isOver ? (
        <>
          <div role="alert" className={styles['notice']}>
            <h2>{overTitle}</h2>
            <p>{overText}</p>
            <Button icon="refresh" busy={opening !== null} onClick={readAgain}>
              {origin ? 'Read the file again' : 'Choose the file again'}
            </Button>
          </div>
          {error && <ErrorPanel error={error} />}
        </>
      ) : unread?.id === id ? (
        <ErrorPanel error={unread.error} onRetry={() => setUnread(null)} />
      ) : (
        <Loading>Reading what can be imported…</Loading>
      )}
    </Screen>
  )
}

const invalid = (message: string) => new EngineError({ code: 'file_invalid', message, retryable: false })

/** Reads the files of the user, if there are any. Its errors are about these files and not about filebridge. */
async function bodyOf({ source, files }: Origin, password: string, without: boolean) {
  const large = files.find(({ size }) => size > mostBytes)
  if (large) throw invalid(`“${large.name}” is larger than ${formatBytes(mostBytes)}, so it cannot be a file with the settings of another program`)
  if (files.reduce((sum, { size }) => sum + size, 0) > mostTogether) throw invalid(`these files are larger than ${formatBytes(mostTogether)} together; choose fewer of them`)
  // Without content, the engine would read the usual file, and the user would take it for this one.
  const [only] = files
  if (files.length === 1 && only?.size === 0) throw invalid(`“${only.name}” is empty`)
  return requestFor(source, files, password, without).catch(() => {
    throw invalid(`the browser could not read ${files.length === 1 ? `“${only?.name ?? ''}”` : 'one of the files'}, perhaps because it has changed; choose it again`)
  })
}

function PasswordStep({
  program,
  wrong,
  busy,
  error,
  onOpen,
  onWithout,
  onBack,
}: {
  program: string
  /** How many passwords did not fit. */
  wrong: number
  busy: boolean
  error: EngineError | null
  onOpen: (password: string) => void
  /** Goes on without it, if only the passwords in the file are locked. */
  onWithout: (() => void) | undefined
  onBack: () => void
}) {
  const [password, setPassword] = useState('')
  const [empty, setEmpty] = useState(false)
  // The last answer is about the password that was sent, and not about what is typed since.
  const [seen, setSeen] = useState(wrong)
  const input = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (wrong > 0) input.current?.select()
  }, [wrong])
  return (
    <form
      className={styles['password']}
      onSubmit={(event) => {
        event.preventDefault()
        if (busy) return
        setEmpty(password === '')
        setSeen(wrong)
        if (password !== '') onOpen(password)
        else input.current?.focus()
      }}
    >
      <p>
        {onWithout
          ? `${program} has locked the passwords in this file with its master password. filebridge needs it once and does not keep it. Without it, you enter the password of each server yourself.`
          : 'This file is protected with a password. filebridge needs it once and does not keep it.'}
      </p>
      <PasswordField
        ref={input}
        // It is the only thing to do on this page.
        // oxlint-disable-next-line jsx-a11y/no-autofocus
        autoFocus
        label={onWithout ? `Master password of ${program}` : `Password of the ${program} configuration`}
        value={password}
        readOnly={busy} // or the answer would be about something else than what stands there
        error={empty ? 'Fill this in.' : wrong > seen ? (onWithout ? 'This is not the master password of this file.' : 'This password does not open the file.') : undefined}
        onChange={(value) => {
          setPassword(value)
          setEmpty(false)
          setSeen(wrong)
        }}
      />
      {error && <ErrorPanel error={error} />}
      <div className={styles['buttons']}>
        <Button variant="primary" submit busy={busy}>
          Open
        </Button>
        {onWithout && (
          <Button onClick={onWithout} disabled={busy}>
            Go on without it
          </Button>
        )}
        <Button onClick={onBack} disabled={busy}>
          Back
        </Button>
      </div>
    </form>
  )
}
