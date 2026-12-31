import { useLayoutEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { TextField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { baseText } from '../../engine/lens'
import type { Connection, Location } from '../../engine/types'
import { isElsewhere } from '../../lib/focus'
import { sentence, visibleText } from '../../lib/text'
import { copyName, leftText } from '../connections/texts'
import { useSame } from '../files/moved'
import { nameOf } from '../files/place'

/** Gives a folder that somebody needs often a name of its own in the list of connections. Nothing is asked for again: it uses the one below. */
export function AddFolder({ at, onAdded, onClose }: { at: Location; onAdded: (connection: Connection) => void; onClose: () => void }) {
  const engine = useEngine()
  const { data } = useConnections()
  const below = data?.find(({ id }) => id === at.connection)?.label ?? ''
  const [label, setLabel] = useState(() => {
    const taken = (data ?? []).map((each) => each.label)
    const name = nameOf(at.path) || below
    return taken.includes(name) ? copyName(name, taken) : name
  })
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string | null>(null)
  const [error, setError] = useState<EngineError | null>(null)
  const field = useRef<HTMLInputElement>(null)
  const mustBeSame = useSame(at.connection)
  useLayoutEffect(() => field.current?.select(), [])

  const add = async () => {
    if (busy) return
    const from = document.activeElement
    const page = field.current
    setBusy(true)
    setProblem(null)
    setError(null)
    try {
      mustBeSame()
      onAdded(await engine.createConnection({ label: label.trim(), type: 'alias', root: '', options: {}, builds_on: [{ ...at }] }))
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      if (!page?.isConnected) toast({ text: leftText({ label: label.trim() }, failure, 'new'), tone: 'danger' })
      else if (failure.details?.field === 'label') {
        setProblem(sentence(failure.message))
        if (!isElsewhere(from)) field.current?.focus()
      } else setError(failure)
      if (isUnsure(failure)) engine.refresh()
    }
  }
  return (
    <Dialog
      title="Add a folder as a connection"
      onClose={onClose}
      onSubmit={() => void add()}
      footer={
        <>
          <Button onClick={onClose}>{busy ? 'Do not wait' : 'Cancel'}</Button>
          <Button variant="primary" submit busy={busy}>
            Add
          </Button>
        </>
      }
    >
      <TextField
        ref={field}
        data-autofocus
        required
        label="Name"
        value={label}
        error={problem}
        onChange={(next) => {
          setLabel(next)
          setProblem(null)
        }}
      />
      <p>Where: {visibleText(baseText(at, data))}</p>
      <p>It shows this folder and what is in it, with the sign-in and the trash of “{visibleText(below)}”. The files stay where they are.</p>
      {error && <ErrorPanel error={error} />}
      {error && isUnsure(error) && <p role="alert">It may have been added all the same, so look at your connections before you try again.</p>}
    </Dialog>
  )
}
