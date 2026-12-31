import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { RadioGroup, TextArea } from '../../components/Field'
import { useOwnClick } from '../../components/ownClick'
import { Loading } from '../../components/States'
import { type EngineError, fromPayload, isAbort, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { linkTerms, untilText } from '../../engine/links'
import type { Location, SharedLink } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatDuration, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { useRead } from '../connections/read'
import styles from './Files.module.css'
import { movedError, useMoved } from './moved'
import { nameOf } from './place'

/** How long a link can work, in seconds. */
const lengths: ReadonlyMap<number, string> = new Map([
  [3_600, '1 hour'],
  [86_400, '1 day'],
  [604_800, '7 days'],
])
/** What is chosen at first. Shorter is safer, because nobody can take a link to S3 back. */
const usual = 86_400

/**
 * Makes a link with which others can open a file. It says first who can open it and until when, because nobody can take
 * a link to S3 back. The address is only here: the engine does not keep it. So the dialog stays until the user closes it.
 */
export function ShareDialog({ at, onClose }: { at: Location; onClose: () => void }) {
  const { client } = useEngine()
  const { connection, path } = at
  const [{ data, error }, retry] = useRead(async (engine, signal) => {
    const found = await engine.linksAt(connection, { path, kind: 'file' }, signal)
    return { ...found, since: Date.now() }
  })
  // The file with this name at another place is not the one that somebody wants to share.
  const [isElsewhere, setElsewhere] = useState(false)
  useMoved([connection], () => setElsewhere(true))
  const refused = data?.offer.refused
  const offer = refused ? undefined : data?.offer
  const now = useNow()
  const working = data?.links.filter(({ ends }) => ends === null || Date.parse(ends) > now) ?? []
  const [chosen, setChosen] = useState(usual)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<EngineError | null>(null)
  const [made, setMade] = useState<SharedLink | null>(null)
  const [copied, setCopied] = useState<boolean | null>(null)
  const request = useRef<AbortController | null>(null)
  const box = useRef<HTMLDivElement>(null)
  const [terms, question] = [useId(), useId()]
  const isOwnClick = useOwnClick(offer !== undefined && !busy)

  // The keys begin at the choice and not at the button: a key that is still down from the menu must not share anything.
  const isReady = offer !== undefined
  useLayoutEffect(() => {
    if (isReady) box.current?.querySelector<HTMLElement>('input:checked')?.focus()
  }, [isReady])

  // A temporary key can end before all of these.
  const longest = offer?.longest || Infinity
  const possible = [...new Set([...lengths.keys()].map((length) => Math.min(length, longest)))]
  const length = Math.min(chosen, longest)
  const ends = new Date(Math.min(now + length * 1000, (data?.since ?? now) + longest * 1000)).toISOString()

  const make = async () => {
    if (isElsewhere) {
      setProblem(movedError)
      return
    }
    const attempt = new AbortController()
    request.current = attempt
    setBusy(true)
    setProblem(null)
    try {
      setMade(await client.makeLink(connection, { path, kind: 'file', opens: 'anyone', ends }, attempt.signal))
    } catch (err) {
      if (!isAbort(err)) setProblem(toEngineError(err))
    }
    setBusy(false)
  }
  const copy = async (address: string) => {
    try {
      await navigator.clipboard.writeText(address)
      setCopied(true)
    } catch {
      box.current?.querySelector('textarea')?.select()
      setCopied(false)
    }
  }
  /** The engine gives a link up if nobody waits for it any more. */
  const close = () => {
    request.current?.abort()
    onClose()
  }

  return (
    <Dialog
      title={`Share "${visibleText(nameOf(path))}"`}
      onClose={close}
      footer={
        <>
          <Button onClick={close}>{offer && !made ? 'Cancel' : 'Close'}</Button>
          {/* One button, which keeps the focus. */}
          {offer && (
            <Button
              variant="primary"
              busy={busy}
              aria-describedby={terms}
              onClick={(event) => {
                if (made) void copy(made.address)
                else if (isOwnClick(event)) void make()
              }}
            >
              {made ? 'Copy link' : 'Make link'}
            </Button>
          )}
        </>
      }
    >
      {error && <ErrorPanel error={error} onRetry={retry} />}
      {!data && !error && <Loading>Asking the service…</Loading>}
      {refused && <ErrorPanel title="This cannot be shared" error={fromPayload(refused)} />}
      {offer && (
        <div ref={box} className={styles['share']}>
          {made && (
            <TextArea
              label="Link"
              hint="Copy it now. filebridge does not keep it, so nobody can show it again."
              readOnly
              value={made.address}
              onFocus={(event) => event.target.select()}
              onChange={() => {}}
            />
          )}
          <div id={terms} className={styles['share']}>
            {linkTerms(offer, made?.ends ?? ends).map((term) => (
              <p key={term}>{term}</p>
            ))}
          </div>
          {made ? (
            <>
              {made.warnings.map((warning) => (
                <p key={warning} className={styles['shareNote']}>
                  <Icon name="warning" />
                  <span className="server-text">{sentence(warning)}</span>
                </p>
              ))}
              <p>The link stays as it is when you close this. It is in the list “Shared” until its end.</p>
            </>
          ) : (
            <>
              {working.length > 0 && (
                <p>
                  {working.length === 1 ? 'A link to this file works' : `${plural(working.length, 'link')} to this file work`} already,{' '}
                  {working.length > 1 && 'the last one '}
                  {untilText(working)}. Nobody can show {working.length === 1 ? 'its address' : 'their addresses'} again.
                </p>
              )}
              <h3 id={question}>Works for</h3>
              <RadioGroup
                labelledBy={question}
                options={possible.map((each) => ({
                  value: String(each),
                  label: lengths.get(each) ?? `${formatDuration(each)}, for as long as the key of this connection works`,
                }))}
                value={String(length)}
                onChange={(next) => {
                  if (!busy) setChosen(Number(next)) // or the sentence would not be about the link that is on its way
                }}
              />
            </>
          )}
          <div role="status">
            {made && copied === null && 'The link is ready.'}
            {copied === true && 'The link was copied.'}
            {copied === false && 'The browser does not let filebridge copy it. It is selected now, so copy it yourself.'}
          </div>
          {problem && <ErrorPanel error={problem} />}
          {problem && isUnsure(problem) && (
            <p role="alert">Perhaps the link was made all the same. Then nobody has got its address, and it is in the list “Shared” until its end.</p>
          )}
        </div>
      )}
    </Dialog>
  )
}

/** The time, so that nobody says yes to an end that has moved on while the dialog was open. */
function useNow(): number {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const look = () => setNow(Date.now())
    const clock = setInterval(look, 5_000)
    look()
    return () => clearInterval(clock)
  }, [])
  return now
}
