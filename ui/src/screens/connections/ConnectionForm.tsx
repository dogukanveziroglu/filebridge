import { useCallback, useEffect, useEffectEvent, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Checkbox, TextField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, errorTitle, fromPayload, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import { takesClient, usesBrowser } from '../../engine/signin'
import type { Address, Connection, Draft, Field, NewDraft, Provider } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { isElsewhere } from '../../lib/focus'
import { plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { type Agreed, type Filled, questionIn } from './change'
import { ChangeQuestion } from './ChangeQuestion'
import styles from './ConnectionForm.module.css'
import { FieldControl } from './FieldControl'
import {
  draftFrom,
  draftOf,
  emptyDraft,
  isChanged,
  isRequired,
  isWay,
  keyOf,
  lacksClientSecret,
  needsConnection,
  needsOwnClient,
  optionsOf,
  ownClientFields,
  placeOf,
  type Problems,
  problemsOf,
  searchFields,
  secretIsMissing,
  sectionsOf,
  variantField,
  variantOf,
  willAsk,
  without,
  withValue,
} from './form'
import { SaveError } from './SaveError'
import { SignInSteps } from './SignInSteps'
import { labelOf, leftText, refusedBecause, rootHint, shortName } from './texts'
import { Through } from './Through'
import { type DraftKeeper, unseen } from './useDraftKeeper'

const stillThere = (label: string) =>
  `The new connection was saved, and the old “${label}” is still there. Delete it if you do not need it any more.`

/**
 * The second step of a new connection: the form that the engine describes for the provider, and then what the provider
 * itself wants to know. The engine saves the connection when nothing is open any more.
 */
export function ConnectionForm({
  form,
  name,
  replaces,
  replaced,
  filled,
  begun,
  drafts,
  onCreated,
  onAdded,
  onDone,
  onCancel,
}: {
  form: Provider
  name: string
  /** A connection that never worked and is entered again. It is deleted once the new one is saved. */
  replaces: Connection | undefined
  /** The id of the connection that the address wants to replace. It says nothing about whether that one has worked. */
  replaced: string | null
  /** What was typed for another connection, which stays as it is. */
  filled: Filled | null
  /** The address that the user has entered in place of all this. */
  begun?: Address | undefined
  drafts: DraftKeeper
  /** At once, also when the user has left the page meanwhile. */
  onCreated: (id: string) => void
  /** A server on the way to this one was saved. The page stays. */
  onAdded: (id: string) => void
  /** Leaves the page, for the new connection in the list. */
  onDone: (id: string) => void
  onCancel: () => void
}) {
  const engine = useEngine()
  const [{ draft: start, secrets }] = useState(() =>
    replaces ? draftOf(form, replaces) : (filled ?? (begun ? draftFrom(form, begun) : { draft: emptyDraft(form), secrets: [] })),
  )
  const [label, setLabel] = useState(start.label)
  const [root, setRoot] = useState(start.root)
  const [first, setFirst] = useState(begun?.start ?? '')
  const [values, setValues] = useState(start.values)
  const [problems, setProblems] = useState<Problems>({})
  const [error, setError] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState<string | null>(null)
  /** The provider has questions. While the address has this draft, or one from before, the steps take the place of the form. */
  const [asked, setAsked] = useState<Draft | null>(null)
  /** To what the user has said yes for it. */
  const [agreed, setAgreed] = useState<Agreed>({})
  const [question, setQuestion] = useState<EngineError | null>(null)
  const ownClient = needsOwnClient(form)
  const [shared, setShared] = useState((replaces !== undefined || filled !== null) && ownClient && !start.values['client_id'])
  const element = useRef<HTMLFormElement>(null)

  const variant = variantOf(form, values)
  const { main, advanced, refused } = useMemo(() => sectionsOf(form, values), [form, values])

  const change = useCallback(
    (field: Field, value: string) => {
      setValues((all) => withValue(form, all, field, value))
      setProblems((all) => without(all, keyOf(field)))
    },
    [form],
  )

  // In an effect, because those of a hidden screen wait: leaving the page would otherwise pull
  // the user back from the screen that they have gone to while the engine was busy.
  const done = useEffectEvent(onDone)
  useEffect(() => {
    if (saved !== null) done(saved)
  }, [saved])

  // Not after every change of a field, so only when there are new problems from a try to save.
  const [tries, setTries] = useState(0)
  const mayMove = useRef(true)
  useLayoutEffect(() => {
    if (tries > 0 && mayMove.current) element.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  }, [tries])

  /** What had the focus when the engine was asked. */
  const asker = useRef<Element | null>(null)
  /** Leads to the first problem. After an answer, `from` is that. */
  const refuse = (found: Problems, from = document.activeElement) => {
    mayMove.current = !isElsewhere(from)
    setProblems(found)
    setTries((n) => n + 1)
  }

  const begin = (yes: Agreed): Promise<Draft> => {
    const options = optionsOf(form, values)
    if (shared) for (const field of ownClientFields(form)) delete options[field.name]
    return engine.client.createDraft({ label, type: form.type, root, ...(first !== '' && { start: first }), options, ...yes } satisfies NewDraft)
  }

  /** The form has a field for a note too, and what is in there stays. If nobody can read it, nothing may take its place. */
  const withNote = async (id: string, created: Connection | void, before: string) =>
    [(created ?? (await engine.client.connection(id))).note, before].filter(Boolean).join('\n')
  /** Gives the new connection what a person has chosen for the one from which its form was filled in. */
  const addWords = async (id: string, created: Connection | void) => {
    if (!filled) return
    const { note, start: folder, ...kept } = filled.kept
    try {
      // The first folder is one below the root of before.
      const whole = note === '' ? {} : { note: await withNote(id, created, note) }
      await engine.changeConnection(id, { ...kept, ...whole, start: root === start.root ? folder : '' })
    } catch {
      toast({ text: 'The new connection was saved, but without its note, its groups and the two folders for Files.', tone: 'danger' })
    }
  }

  /**
   * Does what is left to do for the new connection, and for the one in whose place it comes. If that was only found by its name, it can be
   * another one that somebody has added meanwhile, and nothing is deleted for it.
   */
  const complete = async (id: string, note: string, isFound = false) => {
    // The list says itself if it cannot be read.
    const created = await engine.draftSaved(id).catch(() => engine.refresh())
    onCreated(id)
    // For example that there is no shared drive, so that the connection leads to another place than the user wanted.
    if (note) {
      const what = created ? `“${created.label}”` : 'The connection'
      toast({ text: `${what} was saved, but ${shortName(name)} says: ${sentence(note)}`, tone: 'danger' })
    }
    await addWords(id, created)
    if (replaces) {
      try {
        // What a person has written about the old one goes along, or it would be gone for good. The list can be older than that.
        const old = await engine.client.connection(replaces.id)
        const kept = {
          ...(old.note !== '' && { note: await withNote(id, created, old.note) }),
          ...(old.groups.length > 0 && { groups: old.groups }),
          ...(old.start !== '' && old.root === root && { start: old.start }), // it is one below the root
          ...(old.download_to !== '' && { download_to: old.download_to }),
        }
        if (Object.keys(kept).length > 0) await engine.changeConnection(id, kept)
        if (isFound) toast({ text: stillThere(old.label), tone: 'danger' })
        else await engine.deleteConnection(replaces.id)
      } catch (err) {
        const failure = toEngineError(err)
        if (failure.code !== 'not_found') {
          const text = `The new connection was saved, but the old “${replaces.label}” is still there. ${errorTitle(failure)}.`
          toast({ text, tone: 'danger' })
        }
      }
    } else {
      // The page was loaded again, so nobody knows here that the old one has never worked.
      const old = engine.getState().connections.data?.find((each) => each.id === replaced)
      if (old) toast({ text: stillThere(old.label), tone: 'danger' })
    }
  }
  const finish = async (id: string, note: string) => {
    await complete(id, note)
    setSaved(id) // nothing may lead back to the form
  }

  const save = async (yes: Agreed = {}) => {
    if (busy) return
    if (question === null) asker.current = document.activeElement // which gets the focus back after a question
    setError(null)
    setQuestion(null)
    const found = problemsOf(form, { label, root, values }, shared)
    const told = problems['client_secret'] === secretIsMissing
    if (willAsk(form, values) && !shared && lacksClientSecret(form, values) && !(told && Object.keys(found).length === 0)) {
      found['client_secret'] = secretIsMissing
    }
    if (Object.keys(found).length > 0) {
      refuse(found)
      return
    }
    setBusy(true)
    const page = element.current
    let draft: Draft
    try {
      draft = await begin(yes)
      // Before the first question, so it is about what stands in the form.
      if (draft.state === 'failed' && draft.error) {
        engine.client.deleteDraft(draft.id).catch(() => {})
        throw fromPayload(draft.error)
      }
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      if (!page?.isConnected) {
        toast({ text: leftText({ label }, failure, 'new'), tone: 'danger' })
        if (isUnsure(failure)) engine.refresh() // it may be there
        return
      }
      const place = placeOf(failure, form, values)
      if (questionIn(failure)) setQuestion(failure)
      else if (place === null) setError(failure)
      else refuse({ [place]: problemText(failure) }, asker.current)
      return
    }
    if (draft.state === 'done' && draft.connection !== null) {
      await finish(draft.connection, draft.note)
      return
    }
    setBusy(false)
    setAgreed(yes)
    setAsked(draft)
    drafts.opened(draft.id)
  }

  if (needsConnection(form)) {
    return (
      <Notice title={`${name} needs another connection`}>
        It works on top of a connection that you have already, which filebridge does not support yet. Nothing that you
        could enter here would work.
      </Notice>
    )
  }

  if (drafts.id !== null) {
    const again = async () => {
      const draft = await begin(agreed)
      setAsked(draft)
      drafts.opened(draft.id, true)
    }
    return (
      <SignInSteps
        first={asked?.id === drafts.id ? asked : unseen(drafts.id, form.type)}
        name={shortName(name)}
        {...(shared && { answers: takesShared })}
        // After the page was loaded again, the form is empty.
        onAgain={label.trim() === '' ? undefined : again}
        onBack={drafts.leave}
        // To the field, which can be among the advanced settings.
        onClient={
          takesClient(form.type)
            ? () => {
                setShared(false)
                refuse({ client_id: 'The service did not accept the client id, or its secret.' })
                drafts.leave()
              }
            : undefined
        }
        onCancel={onCancel}
        onFound={(id) => void complete(id, '', true)}
        onSaved={(id, note) => {
          drafts.closed()
          void finish(id, note)
        }}
      />
    )
  }

  const toEnter = new Set(secrets.map(keyOf)) // a form that was read twice has other objects
  const control = (field: Field) => {
    const common = { field, value: values[keyOf(field)], problem: problems[keyOf(field)], onChange: change }
    if (isWay(field)) {
      return <Through key={keyOf(field)} {...common} host={values['host']} except={replaces?.id} onAdded={onAdded} />
    }
    return (
      <FieldControl
        key={keyOf(field)}
        {...common}
        variant={variant}
        onlyChoices={field === variantField(form)}
        required={isRequired(form, field)}
        note={toEnter.has(keyOf(field)) && !values[keyOf(field)] ? 'Enter it again.' : undefined}
      />
    )
  }
  const onlyAWay = isOnlyAWay(form)
  const asks = willAsk(form, values)
  return (
    <form
      ref={element}
      noValidate
      className={styles['form']}
      onSubmit={(event) => {
        event.preventDefault()
        void save()
      }}
    >
      {form.type === 'google photos' && (
        <Notice title="Google Photos only gives back what filebridge has put there">
          Google does not let other programs read the rest of your photos. What you upload is kept in full size and counts
          towards the storage of your Google account.
        </Notice>
      )}
      {onlyAWay && (
        <Notice title="This server only leads to others">
          filebridge signs in there and goes on to your other servers from there. To see the files of the server itself, add it as SFTP:
          that can lead to others too.
        </Notice>
      )}
      {replaces && (
        <Notice title={`Saving replaces “${visibleText(replaces.label)}”`}>
          The connection that did not work is deleted once the new one is saved.
          {secrets.length > 0 &&
            ` Passwords are never shown again, so enter these again: ${secrets.map((field) => labelOf(field.name)).join(', ')}.`}
        </Notice>
      )}
      {begun && (
        <Notice title="Filled in from the address">
          {[
            'No server was asked yet, and nothing is saved.',
            ...begun.left_out.map(
              (what) => `The ${what !== 'password' ? 'key id' : form.type === 's3' ? 'secret access key' : 'password'} in the address was not taken over. Enter it below.`,
            ),
            ...begun.notes.map(({ message }) => sentence(message)),
          ].join(' ')}
        </Notice>
      )}
      <TextField
        // The user has just asked for this form, and this is its first field.
        // oxlint-disable-next-line jsx-a11y/no-autofocus
        autoFocus
        required
        label="Name"
        hint="What this connection is called in filebridge."
        value={label}
        error={problems['label']}
        onChange={(value) => {
          setLabel(value)
          setProblems((all) => without(all, 'label'))
        }}
      />
      {ownClient && <OwnClient form={form} shared={shared} onShared={setShared} control={control} />}
      {main.map(control)}
      {!onlyAWay && (
        <TextField
          label="Folder"
          hint={rootHint(form.type)}
          value={root}
          error={problems['root']}
          onChange={(value) => {
            setRoot(value)
            setProblems((all) => without(all, 'root'))
          }}
        />
      )}
      {begun && begun.start !== '' && (
        <TextField
          label="Folder that is shown first"
          hint="A folder below that one, without a slash at the start."
          value={first}
          error={problems['start']}
          onChange={(value) => {
            setFirst(value)
            setProblems((all) => without(all, 'start'))
          }}
        />
      )}
      <Advanced
        fields={advanced}
        refused={refused}
        changed={advanced.filter((field) => isChanged(field, values)).length}
        // A field with a problem must be visible, whatever the user has folded or filtered.
        problem={advanced.find((field) => problems[keyOf(field)])}
        tries={tries}
        control={control}
      />
      {error && <SaveError error={error} />}
      {question && <ChangeQuestion error={question} onYes={() => void save(questionIn(question) ?? {})} onClose={() => setQuestion(null)} />}
      {asks && <p className={styles['muted']}>{next(form.type, shortName(name))}</p>}
      <div className={styles['buttons']}>
        <Button variant="primary" submit busy={busy}>
          {busy ? (asks ? 'One moment…' : 'Saving…') : asks ? 'Continue' : 'Save and check'}
        </Button>
        {/* What is on its way to the engine cannot be taken back. */}
        <Button onClick={onCancel} disabled={busy}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

/** What the user has answered in the form already. */
const takesShared = { config_shared_client_id: 'true' }

// Jottacloud first asks how, and its usual way is a login token.
const next = (type: string, name: string) =>
  usesBrowser(type) && type !== 'jottacloud'
    ? `Next, you sign in to ${name} in your browser. Nothing is saved before that.`
    : `Next, ${name} asks for what it needs to let you in. Nothing is saved before that.`

/** Google gives an id of its own to every program, and that of rclone is on its way out. */
function OwnClient({
  form,
  shared,
  onShared,
  control,
}: {
  form: Provider
  shared: boolean
  onShared: (shared: boolean) => void
  control: (field: Field) => React.ReactNode
}) {
  const fields = useMemo(
    () => ownClientFields(form).map((field) => ({ ...field, help: ownClientHelp[field.name] ?? field.help })),
    [form],
  )
  const steps = `https://rclone.org/${form.type === 'drive' ? 'drive' : 'googlephotos'}/#making-your-own-client-id`
  return (
    <section className={styles['own']} aria-labelledby="own-client">
      <h2 id="own-client">Google needs a client id of your own</h2>
      <p>
        rclone’s shared one is being switched off. Making your own takes about ten minutes:{' '}
        <a href={steps} target="_blank" rel="noopener noreferrer">
          how to make a client id
        </a>
        . Publish the app at the end, or Google ends your sign-in after a week.
      </p>
      <p>When you sign in, Google warns that it has not checked the app. The app is your own, so you can go on.</p>
      {!shared && fields.map(control)}
      <Checkbox
        label="Use the shared one as long as it works"
        hint="It can be slow. When Google switches it off, you need one of your own."
        checked={shared}
        onChange={onShared}
      />
    </section>
  )
}

const ownClientHelp: Record<string, string> = {
  client_id: 'It ends with .apps.googleusercontent.com.',
  client_secret: 'Google shows it once, when you make the client id.',
}

/** The rarely used settings, folded, with a filter because some providers have more than 60. */
export function Advanced({
  title = 'Advanced settings',
  fields,
  refused,
  changed,
  problem,
  tries,
  control,
}: {
  title?: string
  fields: Field[]
  refused: Field[]
  changed: number
  problem: Field | undefined
  tries: number
  control: (field: Field) => React.ReactNode
}) {
  const [open, setOpen] = useState(problem !== undefined)
  const [search, setSearch] = useState('')
  const [seen, setSeen] = useState(tries)
  if (tries !== seen) {
    // Before anything is drawn, so that the form can put the focus into the field.
    setSeen(tries)
    if (problem) {
      setOpen(true)
      if (!searchFields([problem], search).length) setSearch('')
    }
  }
  if (fields.length + refused.length === 0) return null
  const found = searchFields(fields, search)
  const closed = searchFields(refused, search)
  return (
    <section className={styles['advanced']}>
      <h2>
        <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}>
          <Icon name={open ? 'chevronDown' : 'chevronRight'} />
          {title}
          <span className={styles['count']}>{changed > 0 ? `${changed} of ${fields.length} changed` : fields.length}</span>
        </button>
      </h2>
      {open && (
        <div className={styles['inside']}>
          <TextField
            label="Filter"
            type="search"
            value={search}
            onChange={setSearch}
            // Enter would save the whole form.
            onKeyDown={(event) => {
              if (event.key === 'Enter') event.preventDefault()
            }}
          />
          <p role="status" className={styles['muted']}>
            {search.trim() !== '' &&
              (found.length + closed.length === 0
                ? 'No setting has that in its name or help.'
                : `${plural(found.length + closed.length, 'setting')} found`)}
          </p>
          {found.map(control)}
          {closed.length > 0 && (
            <div className={styles['refused']}>
              <h3>Not available</h3>
              <p className={styles['muted']}>filebridge does not take these settings of the provider.</p>
              <dl>
                {closed.map((field) => (
                  <div key={keyOf(field)}>
                    <dt>{labelOf(field.name)}</dt>
                    <dd>{refusedBecause(field)}</dd>
                  </div>
                ))}
              </dl>
            </div>
          )}
        </div>
      )}
    </section>
  )
}

function problemText(error: EngineError): string {
  const text = sentence(error.message)
  return error.code === 'option_denied' ? `${text} Nothing was saved.` : text
}

function Notice({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className={styles['notice']}>
      <Icon name="info" />
      <div>
        <h2>{title}</h2>
        <p>{children}</p>
      </div>
    </div>
  )
}
