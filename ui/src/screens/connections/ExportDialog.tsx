import { useId, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, RadioGroup } from '../../components/Field'
import { type EngineError, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import type { Connection, Export } from '../../engine/types'
import { plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { someOf } from './importWords'

/** Writes connections into a file for another computer or another person. There is no password in it. */
export function ExportDialog({ connection, onClose }: { connection: Connection; onClose: () => void }) {
  const { client } = useEngine()
  const { data } = useConnections()
  const others = (data ?? []).filter(({ built_in: builtIn }) => !builtIn)
  const title = useId()
  const [which, setWhich] = useState<'one' | 'all'>('one')
  const [users, setUsers] = useState(true)
  const [notes, setNotes] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const [saved, setSaved] = useState<{ name: string; done: Export } | null>(null)

  const save = async () => {
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      const done = await client.exportConnections({ connections: which === 'one' ? [connection.id] : others.map(({ id }) => id), users, notes })
      const name = fileNameOf(which === 'one' ? connection.label : '')
      download(name, done.file)
      setSaved({ name, done })
    } catch (err) {
      setError(toEngineError(err))
    } finally {
      setBusy(false)
    }
  }
  if (saved) {
    return (
      <Dialog
        title={`${plural(saved.done.names.length, 'connection')} exported`}
        onClose={onClose}
        footer={
          <Button variant="primary" data-autofocus onClick={onClose}>
            Done
          </Button>
        }
      >
        <Summary name={saved.name} done={saved.done} notes={notes} />
      </Dialog>
    )
  }
  return (
    <Dialog
      title={`Export “${visibleText(connection.label)}”`}
      onClose={onClose}
      onSubmit={() => void save()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy}>
            Save file
          </Button>
        </>
      }
    >
      <p>
        The file is for another computer or another person, who chooses it under “Import”. There is no password, no key and no sign-in in it:
        whoever takes it over enters their own.
      </p>
      {others.length > 1 && <h3 id={title}>Which connections?</h3>}
      {others.length > 1 && (
        <RadioGroup
          labelledBy={title}
          value={which}
          onChange={(value) => setWhich(value === 'all' ? 'all' : 'one')}
          options={[
            { value: 'one', label: 'Only this one', hint: 'And what it needs to work, such as the server that leads to it.' },
            { value: 'all', label: `All ${others.length}` },
          ]}
        />
      )}
      <Checkbox label="With user names" checked={users} onChange={setUsers} />
      <Checkbox label="With notes" hint="Notes can contain passwords, so look at them first." checked={notes} onChange={setNotes} />
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}

/** What is in the file beside what the user has chosen, and what is not. */
function Summary({ name, done, notes }: { name: string; done: Export; notes: boolean }) {
  const about = new Map<string, string[]>()
  for (const { connection, message } of done.left_out) about.set(message, [...new Set([...(about.get(message) ?? []), connection])])
  return (
    <>
      <p>
        The browser saves “{name}” with your downloads. Passwords are not in it{notes && ', except for what people have written into the notes'}.
      </p>
      {done.added.length > 0 && <p>Also in it, because the others lead nowhere without them: {someOf(done.added)}.</p>}
      {about.size > 0 && (
        <>
          <p>Also left out:</p>
          <ul>
            {[...about].map(([message, connections]) => (
              <li key={message}>
                {someOf(connections)}: {visibleText(message)}
              </li>
            ))}
          </ul>
        </>
      )}
      {done.still_named.length > 0 && <p role="alert">The name of the user is still in a folder or an address of {someOf(done.still_named)}.</p>}
    </>
  )
}

/** A name that every system takes. */
export function fileNameOf(label: string): string {
  const name = label.replaceAll(/[\p{Cc}\p{Cf}/\\:*?"<>|]/gu, '-').replace(/^\.+/, '').slice(0, 80).trim()
  return `${name === '' ? 'filebridge connections' : name}.json`
}

function download(name: string, text: string): void {
  const address = URL.createObjectURL(new Blob([text], { type: 'application/json' }))
  const link = document.createElement('a')
  link.href = address
  link.download = name
  link.click()
  // The browser reads it after the click.
  setTimeout(() => URL.revokeObjectURL(address), 60_000)
}
