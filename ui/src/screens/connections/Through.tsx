import { type KeyboardEvent, useCallback, useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Select } from '../../components/Field'
import { Name } from '../../components/Name'
import { Loading } from '../../components/States'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { wayTo } from '../../engine/jump'
import type { Connection, Field, NewConnection } from '../../engine/types'
import { isElsewhere } from '../../lib/focus'
import { sentence, visibleText } from '../../lib/text'
import { FieldControl } from './FieldControl'
import { anotherServer, isRequired, isWay, keyOf, optionsOf, placeOf, type Problems, problemsOf, sectionsOf, withValue } from './form'
import { useRead } from './read'
import { SaveError } from './SaveError'
import { labelOf, serverOf } from './texts'
import styles from './Through.module.css'

interface ThroughProps {
  field: Field
  value: string | undefined
  problem: string | undefined
  /** The address of the server that is reached in this way, as far as it has been typed. */
  host: string | undefined
  /** A connection that will be deleted, so nothing new may depend on it. */
  except: string | undefined
  onChange: (field: Field, value: string) => void
  /** There is a new connection, and nobody knows yet whether it works. */
  onAdded: (id: string) => void
}

/** The choice of the connection through which a server is reached, and a short form for one that is not there yet. */
export function Through({ field, value = '', problem, host, except, onChange, onAdded }: ThroughProps) {
  const engine = useEngine()
  const { data, error: unread } = useConnections()
  const all = data ?? []
  const box = useRef<HTMLDivElement>(null)
  const select = useRef<HTMLSelectElement>(null)
  const servers = all.filter((each) => (field.accepts?.includes(each.type) ?? true) && each.id !== except)
  const chosen = servers.find(({ id }) => id === value)
  const isLost = value !== '' && value !== anotherServer && !chosen
  // How often another way was chosen here.
  const choices = useRef(0)
  const change = (next: string) => {
    choices.current++
    onChange(field, next)
  }
  const choose = (next: string) => {
    change(next)
    if (!isElsewhere(box.current)) select.current?.focus()
  }
  const add = async (connection: NewConnection) => {
    const before = choices.current
    const { id } = await engine.createConnection(connection).catch((err: unknown) => {
      // It can be there all the same, and then the list has it.
      if (isUnsure(toEngineError(err))) engine.refresh()
      throw err
    })
    onAdded(id)
    // Whoever has chosen another way meanwhile keeps it.
    if (choices.current === before) choose(id)
  }
  return (
    <div ref={box} className={styles['through']}>
      <Select
        ref={select}
        label={labelOf(field.name)}
        hint="For a server that you can only reach from another one, as with ProxyJump in SSH."
        error={isLost && data ? 'This connection was deleted meanwhile. Choose another way.' : problem}
        value={value}
        onChange={change}
        options={[
          { value: '', label: 'Directly' },
          ...servers.map((each) => ({ value: each.id, label: visibleText(`${each.label} (${serverOf(each)})`) })),
          { value: anotherServer, label: 'Another server…' },
          // Without it, the first one would be in sight, and this one would be sent.
          ...(isLost ? [{ value, label: 'A connection that is not in the list' }] : []),
        ]}
      />
      {data === null &&
        (unread ? (
          <ErrorPanel error={unread} title="The connections could not be read" onRetry={engine.refresh} />
        ) : (
          <Loading>Reading the connections…</Loading>
        ))}
      {value === anotherServer && (
        <ServerBetween
          except={except}
          onAdd={add}
          onDeeper={onAdded}
          onCancel={() => choose('')}
        />
      )}
      {chosen && <Way way={[...wayTo(chosen, all), chosen]} host={host} />}
    </div>
  )
}

/** The whole way in words, so that nobody has to remember what a choice leads through. */
function Way({ way, host }: { way: readonly Connection[]; host: string | undefined }) {
  const servers = way.map(({ label, options }) => options['host']?.value || label)
  return (
    <ol aria-label="The way to this server" className={styles['way']}>
      {['This computer', ...servers, host?.trim() || 'Your server'].map((place, n) => (
        <li key={n}>
          <Name>{place}</Name>
        </li>
      ))}
    </ol>
  )
}

// What most people need for a server in between. The page for a new connection has all settings.
const asked = ['host', 'port', 'user', 'jump', 'pass', 'key_file', 'key_file_pass', 'key_use_agent']

/** Adds a server that only leads to others, without leaving the form that needs it. */
function ServerBetween({
  except,
  onAdd,
  onDeeper,
  onCancel,
}: {
  except: string | undefined
  /** Saves it and chooses it. It fails with the reason why that did not work. */
  onAdd: (connection: NewConnection) => Promise<void>
  /** A server was added that leads to this one. */
  onDeeper: (id: string) => void
  onCancel: () => void
}) {
  const [{ data: form, error: unread }, retry] = useRead((client, signal) => client.provider('ssh', signal))
  const [values, setValues] = useState<Record<string, string>>({})
  const [problems, setProblems] = useState<Problems>({})
  const [error, setError] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const box = useRef<HTMLDivElement>(null)

  const isThere = form !== null
  useLayoutEffect(() => {
    // The list in which this form was chosen has the focus, and is next to it.
    if (isThere && !isElsewhere(box.current?.parentElement)) box.current?.querySelector('input')?.focus()
  }, [isThere])
  const [tries, setTries] = useState(0)
  useLayoutEffect(() => {
    if (tries > 0 && !isElsewhere(box.current?.parentElement)) box.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  }, [tries])

  const change = useCallback(
    (field: Field, value: string) => {
      if (form) setValues((all) => withValue(form, all, field, value))
      setProblems((all) => Object.fromEntries(Object.entries(all).filter(([key]) => key !== keyOf(field))))
    },
    [form],
  )
  const refuse = (found: Problems) => {
    setProblems(found)
    setTries((n) => n + 1)
  }

  const fields = form ? sectionsOf(form, values).main.filter(({ name }) => asked.includes(name)) : []
  const add = async () => {
    if (!form || busy) return
    setError(null)
    // The address is a good name for a server that nobody looks at.
    const label = values['host']?.trim().slice(0, 100) || 'Server in between'
    const found = problemsOf(form, { label, root: '', values })
    if (Object.keys(found).length > 0) return refuse(found)
    setBusy(true)
    try {
      await onAdd({ label, type: form.type, root: '', options: optionsOf(form, values) })
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      const place = placeOf(failure, form, values)
      if (fields.some((field) => keyOf(field) === place)) refuse({ [place ?? '']: sentence(failure.message) })
      else setError(failure)
    }
  }
  /** It cannot be a form of its own inside of the other one, and Enter would save that one. */
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key !== 'Enter' || !(event.target instanceof HTMLInputElement)) return
    event.preventDefault()
    event.stopPropagation()
    void add()
  }

  return (
    // The handler only watches the fields inside.
    // oxlint-disable-next-line jsx-a11y/no-noninteractive-element-interactions
    <div ref={box} role="group" aria-label="Server in between" className={styles['between']} onKeyDown={onKeyDown}>
      <h2>Server in between</h2>
      <p>
        filebridge signs in there and goes on to your server from there. It needs no files there. It is saved as a connection of
        its own, so other servers can use it too.
      </p>
      {form ? (
        fields.map((field) =>
          isWay(field) ? (
            <Through
              key={keyOf(field)}
              field={field}
              value={values[keyOf(field)]}
              problem={problems[keyOf(field)]}
              host={values['host']}
              except={except}
              onChange={change}
              onAdded={onDeeper}
            />
          ) : (
            <FieldControl
              key={keyOf(field)}
              field={field}
              variant=""
              required={isRequired(form, field)}
              value={values[keyOf(field)]}
              problem={problems[keyOf(field)]}
              onChange={change}
            />
          ),
        )
      ) : unread ? (
        <ErrorPanel error={unread} onRetry={retry} />
      ) : (
        <Loading>Reading the form…</Loading>
      )}
      {error && <SaveError error={error} />}
      <div className={styles['buttons']}>
        <Button icon="plus" busy={busy} disabled={!form} onClick={() => void add()}>
          Add this server
        </Button>
        <Button onClick={onCancel} disabled={busy}>
          Do without it
        </Button>
      </div>
    </div>
  )
}
