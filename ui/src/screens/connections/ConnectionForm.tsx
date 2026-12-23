import { useCallback, useEffect, useEffectEvent, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { TextField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, errorTitle, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Connection, Field, Provider } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import styles from './ConnectionForm.module.css'
import { FieldControl } from './FieldControl'
import {
  draftOf,
  emptyDraft,
  isChanged,
  isRequired,
  keyOf,
  needsConnection,
  optionsOf,
  placeOf,
  type Problems,
  problemsOf,
  searchFields,
  sectionsOf,
  variantField,
  variantOf,
  wantsSignIn,
  withValue,
} from './form'
import { labelOf, refusedBecause } from './texts'

// What an empty "Folder" means differs, and a wrong guess ends in a confusing error.
const rootHints: Record<string, string> = {
  sftp: 'Empty for your home folder. A path with / at the start begins at the top of the server.',
  s3: 'A bucket, or a bucket and a folder, such as photos/2026. Empty for all buckets.',
  smb: 'A share, or a share and a folder, such as public/scans. Empty for all shares.',
  local: 'Empty for your home folder.',
}

/** The second step of a new connection: the form that the engine describes for the provider. */
export function ConnectionForm({
  form,
  name,
  replaces,
  onCreated,
  onDone,
  onCancel,
}: {
  form: Provider
  name: string
  /** A connection that never worked and is entered again. It is deleted once the new one is saved. */
  replaces: Connection | undefined
  /** At once, also when the user has left the page meanwhile. */
  onCreated: (connection: Connection) => void
  /** Leaves the page. */
  onDone: () => void
  onCancel: () => void
}) {
  const engine = useEngine()
  const [{ draft: start, secrets }] = useState(() =>
    replaces ? draftOf(form, replaces) : { draft: emptyDraft(form), secrets: [] },
  )
  const [label, setLabel] = useState(start.label)
  const [root, setRoot] = useState(start.root)
  const [values, setValues] = useState(start.values)
  const [problems, setProblems] = useState<Problems>({})
  const [error, setError] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState(false)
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
    if (saved) done()
  }, [saved])

  // Not after every change of a field, so only when there are new problems from a try to save.
  const [tries, setTries] = useState(0)
  useLayoutEffect(() => {
    if (tries > 0) element.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  }, [tries])

  const refuse = (found: Problems) => {
    setProblems(found)
    setTries((n) => n + 1)
  }

  const save = async () => {
    if (busy) return
    setError(null)
    const found = problemsOf(form, { label, root, values })
    if (Object.keys(found).length > 0) {
      refuse(found)
      return
    }
    setBusy(true)
    let created: Connection
    try {
      created = await engine.createConnection({ label, type: form.type, root, options: optionsOf(form, values) })
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      const place = placeOf(failure, form, values)
      if (place === null) setError(failure)
      else refuse({ [place]: problemText(failure) })
      return
    }
    onCreated(created)
    if (replaces) {
      try {
        await engine.deleteConnection(replaces.id)
      } catch (err) {
        const failure = toEngineError(err)
        if (failure.code !== 'not_found') {
          const text = `The new connection was saved, but the old “${replaces.label}” is still there. ${errorTitle(failure)}.`
          toast({ text, tone: 'danger' })
        }
      }
    }
    setSaved(true)
  }

  if (needsConnection(form)) {
    return (
      <Notice title={`${name} needs another connection`}>
        It works on top of a connection that you have already, which filebridge does not support yet. Nothing that you
        could enter here would work.
      </Notice>
    )
  }

  const control = (field: Field) => (
    <FieldControl
      key={keyOf(field)}
      field={field}
      variant={variant}
      onlyChoices={field === variantField(form)}
      required={isRequired(form, field)}
      value={values[keyOf(field)]}
      problem={problems[keyOf(field)]}
      note={secrets.includes(field) && !values[keyOf(field)] ? 'Enter it again.' : undefined}
      onChange={change}
    />
  )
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
      {wantsSignIn(form) && (
        <Notice title={`${name} normally signs you in through the browser`}>
          filebridge cannot do that yet. Saving only works if one of the settings below takes the place of that sign-in,
          such as the key file of a service account.
        </Notice>
      )}
      {replaces && (
        <Notice title={`Saving replaces “${visibleText(replaces.label)}”`}>
          The connection that did not work is deleted once the new one is saved.
          {secrets.length > 0 &&
            ` Passwords are never shown again, so enter these again: ${secrets.map((field) => labelOf(field.name)).join(', ')}.`}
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
      {main.map(control)}
      <TextField
        label="Folder"
        hint={rootHints[form.type] ?? 'Where the connection begins. Empty for the start that the provider sets.'}
        value={root}
        error={problems['root']}
        onChange={(value) => {
          setRoot(value)
          setProblems((all) => without(all, 'root'))
        }}
      />
      <Advanced
        fields={advanced}
        refused={refused}
        changed={advanced.filter((field) => isChanged(field, values)).length}
        // A field with a problem must be visible, whatever the user has folded or filtered.
        problem={advanced.find((field) => problems[keyOf(field)])}
        tries={tries}
        control={control}
      />
      {error && <SaveError error={error} name={name} />}
      <div className={styles['buttons']}>
        <Button variant="primary" submit busy={busy}>
          {busy ? 'Saving…' : 'Save and check'}
        </Button>
        {/* What is on its way to the engine cannot be taken back. */}
        <Button onClick={onCancel} disabled={busy}>
          Cancel
        </Button>
      </div>
    </form>
  )
}

/** The rarely used settings, folded, with a filter because some providers have more than 60. */
function Advanced({
  fields,
  refused,
  changed,
  problem,
  tries,
  control,
}: {
  fields: Field[]
  refused: Field[]
  changed: number
  problem: Field | undefined
  tries: number
  control: (field: Field) => React.ReactNode
}) {
  const [open, setOpen] = useState(false)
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
          Advanced settings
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

function without(problems: Problems, key: string): Problems {
  return Object.fromEntries(Object.entries(problems).filter(([each]) => each !== key))
}

function problemText(error: EngineError): string {
  const text = sentence(error.message)
  return error.code === 'option_denied' ? `${text} Nothing was saved.` : text
}

function SaveError({ error, name }: { error: EngineError; name: string }) {
  return (
    <div ref={show} className={styles['failure']}>
      <ErrorPanel error={error} title={error.code === 'setup_required' ? `${name} needs a sign-in` : undefined} />
      <p className={styles['muted']}>
        {error.code === 'setup_required'
          ? 'Nothing was saved. The provider wants to ask you something in the browser, which filebridge cannot do yet. Another way to sign in, such as an API key or a service account, works if this form has a field for it.'
          : error.code === 'engine_unreachable' || error.code === 'bad_answer'
            ? 'It is not certain whether the connection was saved. Look at the list before you try again.'
            : 'Nothing was saved, and what you have entered is still here.'}
      </p>
    </div>
  )
}

/** A long form can be scrolled so far that the answer to the button would be out of sight. */
function show(element: HTMLElement | null) {
  element?.scrollIntoView({ block: 'nearest' })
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
