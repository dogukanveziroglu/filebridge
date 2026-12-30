import { type ReactNode, type RefObject, useEffect, useEffectEvent, useId, useLayoutEffect, useRef, useState } from 'react'
import { Button, LinkButton, Spinner } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { PasswordField, RadioGroup, TextField } from '../../components/Field'
import { Loading } from '../../components/States'
import { type EngineError, errorTitle, fromPayload, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { refusesClient } from '../../engine/signin'
import type { Connection, Draft, Question, SignIn } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { sentence, visibleText } from '../../lib/text'
import { labelledChoices, wordsFor } from './questions'
import { useRead } from './read'
import styles from './SignInSteps.module.css'
import { type Steps, useDraft, wasAway } from './useDraft'

/** After this time, in milliseconds, the page of the service has probably shown an error. */
const late = 60_000

interface SignInStepsProps {
  first: Draft
  /** The name of the service. */
  name: string
  /** What the user has answered already, by the name of the question. */
  answers?: Readonly<Record<string, string>>
  /** Begins once more when the draft is over. It is missing if nobody knows any more what was entered. */
  onAgain?: (() => Promise<void>) | undefined
  /** Gives the draft up and goes back to what was entered. Only for a new connection. */
  onBack?: (() => void) | undefined
  /** Leads to the fields for another client id. It is missing if the service takes none. */
  onClient?: (() => void) | undefined
  /** Leads to the field for a new password. Only if the sign-in uses the saved one. */
  onPassword?: (() => void) | undefined
  onCancel: () => void
  /** Goes to the list of the connections, where `onCancel` does not. */
  onList?: (() => void) | undefined
  /** The draft is forgotten, and this is the connection that it has saved before. It comes in place of `onSaved`, and the page stays. */
  onFound?: ((id: string) => void) | undefined
  /** The connection is saved. `note` is what the service has said at the end, or "". */
  onSaved: (id: string, note: string) => void
}

/** Everything between the form and the saved connection: the sign-in in the browser, and questions, one at a time. */
export function SignInSteps(props: SignInStepsProps) {
  // Another draft has nothing to do with the one before.
  return <DraftSteps key={props.first.id} {...props} />
}

const nothing = {}

function DraftSteps({ first, name, answers = nothing, onAgain, onBack, onClient, onPassword, onCancel, onList = onCancel, onFound, onSaved }: SignInStepsProps) {
  const engine = useEngine()
  /** The connections that were there before this one, if somebody knows them. */
  const [before] = useState(() => engine.getState().connections.data)
  const steps = useDraft(first, answers)
  const { shown, gone, error } = steps
  const { state, step, question, sign_in: signIn, note, connection } = shown

  const saved = useEffectEvent(onSaved)
  const told = useRef(false)
  useEffect(() => {
    if (state !== 'done' || connection === null || told.current) return
    told.current = true
    saved(connection, note)
  }, [state, connection, note])

  const buttons = (main: ReactNode) => (
    <div className={styles['buttons']}>
      {main}
      {onBack && <Button onClick={onBack}>Back to the settings</Button>}
      <Button onClick={onCancel}>Cancel</Button>
    </div>
  )
  if (gone) return <Gone draft={shown} before={before} onAgain={onAgain} onBack={onBack} onLeave={onList} onFound={onFound} />
  if (state === 'question' && question) {
    return <QuestionStep key={step} type={shown.type} question={question} note={note} steps={steps} buttons={buttons} />
  }
  if (state === 'sign_in' && signIn) {
    return (
      <SignInStep
        key={step}
        type={shown.type}
        name={name}
        signIn={signIn}
        isNew={onBack !== undefined}
        steps={steps}
        buttons={buttons}
      />
    )
  }
  if (state === 'failed' && shown.error) {
    const ways = { onClient, onPassword, buttons }
    return <FailedStep key={step} name={name} draft={shown} steps={steps} isNew={onBack !== undefined} {...ways} />
  }
  return (
    <div className={styles['steps']}>
      {/* Also while a saved connection is read, which takes a moment. */}
      <Loading>{state === 'done' ? 'Saving…' : 'One moment…'}</Loading>
      {error && <Trouble error={error} />}
      {state !== 'done' && buttons(null)}
    </div>
  )
}

type Buttons = (main: ReactNode) => ReactNode

function SignInStep({
  type,
  name,
  signIn: { url, host, returns_to: returnsTo, own_servers: ownServers },
  isNew,
  steps: { busy, error, paste },
  buttons,
}: {
  type: string
  name: string
  signIn: SignIn
  isNew: boolean
  steps: Steps
  buttons: Buttons
}) {
  const id = useId()
  const box = useRef<HTMLDivElement>(null)
  const [known, setKnown] = useState(ownServers.length === 0)
  const [slow, setSlow] = useState(false)
  useFirstFocus(box, known ? 'page' : 'server')
  useEffect(() => {
    const timer = setTimeout(() => setSlow(true), late)
    return () => clearTimeout(timer)
  }, [])

  const server = visibleText(host)
  const several = ownServers.length > 1
  return (
    <div ref={box} className={styles['steps']}>
      <h2>Sign in to {name}</h2>
      {!known ? (
        // It has the focus and not its button, or a second Enter from the form would agree before anybody has read it.
        <Notice first title="This connection brings its own sign-in server">
          <p>The settings of this connection send the sign-in, or what it gives, to:</p>
          <ul>
            {ownServers.map((each) => (
              <li key={each}>
                <strong>{visibleText(each)}</strong>
              </li>
            ))}
          </ul>
          {/* It can be another one than those above. */}
          <p>The page of the sign-in is at {server}.</p>
          <p>
            Whoever runs {several ? 'one of these servers' : 'that server'} can get into your files. Only go on if you know{' '}
            {several ? 'all of them' : 'it'}.
          </p>
          <Button onClick={() => setKnown(true)}>{several ? 'I know these servers' : 'I know this server'}</Button>
        </Notice>
      ) : !isSafe(url) ? (
        <Notice title="This sign-in page cannot be opened">
          <p>Its address is not encrypted, or it is not the address of a page.</p>
        </Notice>
      ) : (
        <>
          <p id={`${id}-text`}>
            The page of <strong>{server}</strong> opens in a new tab. Come back here when it says that you can close it.
          </p>
          {type === 'sharefile' && (
            <p>
              On the way back, your browser goes over oauth.rclone.org, a server of the rclone project. It sees the code of
              this sign-in, but not your password.
            </p>
          )}
          <div>
            <LinkButton href={url} aria-describedby={`${id}-text`} data-first>
              Open the sign-in page
            </LinkButton>
          </div>
          <p role="status" className={styles['waiting']}>
            <Spinner />
            {busy ? 'Signing in…' : 'Waiting for your answer there…'}
          </p>
          {error && error.details?.field !== 'address' && <Trouble error={error} />}
          <Elsewhere url={url} returnsTo={returnsTo} busy={busy} error={error} onPaste={paste} />
          {slow && (
            <p role="status" className={styles['muted']}>
              {/* It can be that of the user as well as that of filebridge. */}
              Does the page of the service show an error? Then it probably refuses the client id.{' '}
              {isNew
                ? 'Go back to the settings to check the one that you have entered, or to enter one of your own.'
                : 'Cancel, and sign in again with another one.'}
            </p>
          )}
        </>
      )}
      {buttons(null)}
    </div>
  )
}

/** For a browser on another computer: it cannot come back to filebridge, so the user carries the last address over. */
function Elsewhere({
  url,
  returnsTo,
  busy,
  error,
  onPaste,
}: {
  url: string
  returnsTo: string
  busy: boolean
  error: EngineError | null
  onPaste: (address: string) => void
}) {
  const [address, setAddress] = useState('')
  const [problem, setProblem] = useState<string | null>(null)
  const refused = error?.details?.field === 'address' ? sentence(error.message) : undefined
  const begin = visibleText(returnsTo)
  const form = useRef<HTMLFormElement>(null)
  useWrongField(form, problem ?? refused)
  return (
    <details className={styles['elsewhere']}>
      <summary>The browser is on another computer than filebridge</summary>
      <form
        ref={form}
        noValidate
        onSubmit={(event) => {
          event.preventDefault()
          const text = address.trim()
          const wrong = whatIsWrong(text, url, begin)
          setProblem(wrong)
          if (wrong === null && !busy) onPaste(text)
        }}
      >
        <p>
          Sign in there as well. At the end the browser says that it cannot open a page. That is right. Copy its address, which
          begins with <code>{begin}</code>, and paste it here.
        </p>
        <TextField
          label="Address"
          inputMode="url"
          value={address}
          error={problem ?? refused}
          onChange={(value) => {
            setAddress(value)
            setProblem(null)
          }}
        />
        <Button submit busy={busy}>
          Go on
        </Button>
      </form>
    </details>
  )
}

/** The two mistakes that are easy to make. Everything else is for the engine to see. */
function whatIsWrong(address: string, page: string, begin: string): string | null {
  if (address === '') return 'Paste the address here.'
  const given = URL.parse(address)
  if (given && given.origin === URL.parse(page)?.origin && given.origin !== URL.parse(begin)?.origin) {
    return 'This is the address of the sign-in page. Sign in there first, and copy the address at the end.'
  }
  return null
}

const own = ' own' // a leading space, so that it can never be a real choice

function QuestionStep({
  type,
  question,
  note,
  steps: { busy, error, answer },
  buttons,
}: {
  type: string
  question: Question
  note: string
  steps: Steps
  buttons: Buttons
}) {
  const id = useId()
  const form = useRef<HTMLFormElement>(null)
  const words = wordsFor(type, question)
  const choices = labelledChoices(question, words)
  const listed = choices.length > 0
  const [picked, setPicked] = useState(() =>
    choices.some(({ value }) => value === question.default) ? question.default : listed && question.default && !question.only_choices ? own : '',
  )
  const [typed, setTyped] = useState(listed && picked !== own ? '' : question.default)
  const [problem, setProblem] = useState<string | null>(null)
  useFirstFocus(form)

  const writes = !listed || picked === own
  const change = (value: string) => {
    setTyped(value)
    setProblem(null)
  }
  const send = () => {
    if (busy) return
    // Spaces around a value come from copying, but can belong to a password.
    const value = !writes ? picked : question.secret && !words.code ? typed : typed.trim()
    // rclone gets lost after an empty answer to some of its questions.
    if (value === '' && (question.required || question.secret || listed)) {
      setProblem(listed && !writes ? 'Choose one.' : 'Fill this in.')
      return
    }
    answer(value)
  }
  const refused = error?.details?.field === 'answer' ? sentence(error.message) : undefined
  const wrong = problem ?? refused
  useWrongField(form, wrong)
  const line = {
    label: words.field,
    // At the field, so that a screen reader says it there. With choices it belongs to all of them.
    hint: !listed && words.help && <span className={styles['help']}>{words.help}</span>,
    value: typed,
    onChange: change,
    error: writes ? wrong : undefined,
    required: question.required,
  }
  return (
    <form
      ref={form}
      noValidate
      aria-labelledby={`${id}-title`}
      className={styles['steps']}
      onSubmit={(event) => {
        event.preventDefault()
        send()
      }}
    >
      {note && (
        <div role="alert" className={styles['note']}>
          <Icon name="warning" />
          <p className="server-text">{sentence(note)}</p>
        </div>
      )}
      <h2 id={`${id}-title`}>{words.title}</h2>
      {listed && words.help && (
        <p id={`${id}-help`} className={styles['help']}>
          {words.help}
        </p>
      )}
      {listed && (
        <RadioGroup
          labelledBy={`${id}-title`}
          describedBy={words.help ? `${id}-help` : undefined}
          required
          value={picked}
          onChange={(value) => {
            setPicked(value)
            setProblem(null)
          }}
          options={[
            ...choices.map(({ value, label, help }) => ({ value, label, hint: help })),
            ...(question.only_choices || question.kind === 'yes_no' ? [] : [{ value: own, label: 'Something else' }]),
          ]}
        />
      )}
      {listed && !writes && wrong && (
        <p role="alert" className={styles['problem']}>
          <Icon name="error" />
          {wrong}
        </p>
      )}
      {writes && (question.secret && !words.code ? <PasswordField {...line} /> : <TextField {...line} />)}
      {error && error.details?.field !== 'answer' && <Trouble error={error} />}
      {buttons(
        <Button variant="primary" submit busy={busy}>
          Continue
        </Button>,
      )}
    </form>
  )
}

function FailedStep({
  name,
  draft,
  isNew,
  steps: { busy, error, retry },
  onClient,
  onPassword,
  buttons,
}: {
  name: string
  draft: Draft
  isNew: boolean
  steps: Steps
  onClient: (() => void) | undefined
  onPassword: (() => void) | undefined
  buttons: Buttons
}) {
  const box = useRef<HTMLDivElement>(null)
  useFirstFocus(box)
  if (!draft.error) return null
  const failure = fromPayload(draft.error)
  // Before the first question, a service has only got what was entered before.
  const wrongPassword = draft.step === 0 && failure.code === 'remote_auth_failed'
  return (
    <div ref={box} className={styles['steps']}>
      <ErrorPanel error={failure} title={failedTitle(failure, name)} />
      <p>{unchanged(isNew)}</p>
      {error && <Trouble error={error} />}
      {buttons(
        // The same one would only be refused again.
        onClient && refusesClient(failure) ? (
          <Button variant="primary" icon="key" onClick={onClient} data-first>
            Enter another client id
          </Button>
        ) : onPassword && wrongPassword ? (
          <>
            <Button variant="primary" icon="edit" onClick={onPassword} data-first>
              Enter a new password
            </Button>
            <Button icon="refresh" busy={busy} onClick={retry}>
              Try again
            </Button>
          </>
        ) : (
          <Button variant="primary" icon="refresh" busy={busy} onClick={retry} data-first>
            Try again
          </Button>
        ),
      )}
    </div>
  )
}

function failedTitle(error: EngineError, name: string): string {
  if (refusesClient(error)) return errorTitle(error)
  if (error.code === 'remote_auth_failed') return `${name} did not let you in`
  // Also if the service has answered that it is too busy.
  if (error.code === 'remote_unreachable') return `${name} cannot sign you in right now`
  // The normal title is about a connection or a file that is in use, and here too if the sign-in has ended and cannot be saved.
  if (error.code === 'in_use' && !error.details?.same_files) return 'The sign-in cannot begin'
  return errorTitle(error)
}

const unchanged = (isNew: boolean) => (isNew ? 'Nothing was saved.' : 'The sign-in is as it was before.')

/** The engine has forgotten the draft. It can have saved the connection before that, so this only says what is known. */
function Gone({
  draft: { type, label },
  before,
  onAgain,
  onBack,
  onLeave,
  onFound,
}: {
  /** As it was last seen. */
  draft: Draft
  /** The connections of that time. */
  before: readonly Connection[] | null
  onAgain: (() => Promise<void>) | undefined
  onBack: (() => void) | undefined
  onLeave: () => void
  onFound: ((id: string) => void) | undefined
}) {
  const engine = useEngine()
  const box = useRef<HTMLDivElement>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const [{ data: now, error: unread }] = useRead((client, signal) => client.connections(signal))
  const isRead = now !== null || unread !== null
  useEffect(() => engine.refresh(), [engine])
  useFirstFocus(box, isRead ? 'notice' : '')
  // A label is not unique, so only a connection that has come since then can be this one.
  const saved = before && now?.find((each) => each.type === type && each.label === label && !before.some(({ id }) => id === each.id))?.id
  const told = useRef(false) // an effect begins again with each visit to this screen
  const found = useEffectEvent((id: string) => onFound?.(id))
  useEffect(() => {
    if (!saved || told.current) return
    told.current = true
    found(saved)
  }, [saved])
  const again = async () => {
    if (busy || !onAgain) return
    setBusy(true)
    setError(null)
    try {
      await onAgain()
    } catch (err) {
      setBusy(false)
      setError(toEngineError(err))
    }
  }
  if (!isRead) return <Loading>Reading the connections…</Loading>
  return (
    <div ref={box} className={styles['steps']}>
      <Notice first title="This sign-in is over">
        {saved ? (
          <p>“{visibleText(label)}” is saved. You find it in the list of your connections.</p>
        ) : (
          <>
            <p>filebridge does not know it any more. It was given up, it took too long, it was ended in another window, or filebridge was started again.</p>
            <p>
              {onBack
                ? 'If you have signed in at the service, the connection can be in the list. Look there before you start again.'
                : 'If you have signed in at the service, the connection can have the new sign-in. Check it before you start again.'}
            </p>
          </>
        )}
      </Notice>
      {error && <Trouble error={error} />}
      <div className={styles['buttons']}>
        <Button onClick={onLeave}>All connections</Button>
        {!saved && onAgain && (
          <Button icon="refresh" busy={busy} onClick={() => void again()}>
            Start again
          </Button>
        )}
        {!saved && onBack && <Button onClick={onBack}>Back to the settings</Button>}
      </div>
    </div>
  )
}

/** Something went wrong with a request. The step is still there. */
function Trouble({ error }: { error: EngineError }) {
  if (error.code === 'changed') {
    return (
      <Notice title="This step is over already">
        <p>It was answered before, for example in another window. This is what comes next.</p>
      </Notice>
    )
  }
  const title = error === wasAway ? 'The engine was away for a moment' : error.code === 'in_use' ? 'The sign-in cannot begin' : undefined
  return <ErrorPanel error={error} title={title} />
}

function Notice({ title, first = false, children }: { title: string; first?: boolean; children: ReactNode }) {
  return (
    <div role="alert" className={styles['notice']} {...(first && { 'data-first': true, tabIndex: -1 })}>
      <Icon name="warning" />
      <div>
        <h3>{title}</h3>
        {children}
      </div>
    </div>
  )
}

/**
 * Whether the browser may go there. The engine has looked at the address too, but parts of it can come from the network,
 * and a click must never run a script of somebody else in this page.
 */
function isSafe(address: string): boolean {
  const url = URL.parse(address)
  return url?.protocol === 'https:' || (url?.protocol === 'http:' && ['127.0.0.1', '[::1]', 'localhost'].includes(url.hostname))
}

/** Leads to the field that is wrong, so that a screen reader says why. */
function useWrongField(form: RefObject<HTMLElement | null>, problem: string | undefined) {
  useLayoutEffect(() => {
    if (problem !== undefined) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  }, [form, problem])
}

/**
 * Gives a new step the focus: what is chosen, the first field, or what has `data-first`. Only once for each `part` of the
 * step, because the effects of a screen begin again when the user comes back to it.
 */
function useFirstFocus(box: RefObject<HTMLElement | null>, part = '') {
  const done = useRef<string | null>(null)
  useLayoutEffect(() => {
    if (done.current === part) return
    done.current = part
    const first = box.current?.querySelector<HTMLElement>('[data-first], input:checked') ?? box.current?.querySelector<HTMLElement>('input')
    first?.focus()
  }, [box, part])
}
