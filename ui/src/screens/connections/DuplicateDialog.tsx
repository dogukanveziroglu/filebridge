import { useLayoutEffect, useRef, useState } from 'react'
import { stay } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { TextField } from '../../components/Field'
import { toast } from '../../components/Toast'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import { isBuilt, isEncrypted } from '../../engine/lens'
import { hasOneHolder } from '../../engine/signin'
import type { Connection, ConnectionCopy } from '../../engine/types'
import { isElsewhere } from '../../lib/focus'
import { sentence, visibleText } from '../../lib/text'
import { copyName, leftText, rootHint } from './texts'

/**
 * Makes a second connection to the same server, with the same sign-in if two can use it. The passwords stay inside of the engine.
 * `root` is what the field for the folder begins with, if that is not the one of the first connection.
 */
export function DuplicateDialog({
  connection,
  root: wanted = connection.root,
  onMade,
  onClose,
}: {
  connection: Connection
  root?: string | undefined
  /** `isHere` tells whether the user has stayed since the engine was asked. */
  onMade: (made: ConnectionCopy, isHere: () => boolean) => void
  onClose: () => void
}) {
  const engine = useEngine()
  const { data } = useConnections()
  const [label, setLabel] = useState(() => copyName(connection.label, (data ?? []).map((each) => each.label)))
  const [root, setRoot] = useState(wanted)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<{ field: string; text: string } | null>(null)
  const [error, setError] = useState<EngineError | null>(null)
  const name = useRef<HTMLInputElement>(null)
  const folder = useRef<HTMLInputElement>(null)
  useLayoutEffect(() => name.current?.select(), [])

  const problemOf = (field: string) => (problem?.field === field ? problem.text : undefined)
  const make = async () => {
    if (busy) return
    const from = document.activeElement
    const page = name.current
    const isHere = stay()
    setBusy(true)
    setProblem(null)
    setError(null)
    try {
      // With the folder also if it is the one of the first connection: another program can have changed that since the list was read.
      onMade(await engine.copyConnection(connection.id, { label, root }), isHere)
    } catch (err) {
      setBusy(false)
      const failure = toEngineError(err)
      const { field } = failure.details ?? {}
      if (!page?.isConnected) toast({ text: leftText(connection, failure, 'copy'), tone: 'danger' })
      else if (field === 'label' || field === 'root') {
        setProblem({ field, text: sentence(failure.message) })
        const at = field === 'label' ? name : folder
        if (!isElsewhere(from)) at.current?.focus()
      } else setError(failure)
      if (failure.code === 'not_found' || isUnsure(failure)) engine.refresh()
    }
  }
  return (
    <Dialog
      title={`Duplicate “${visibleText(connection.label)}”`}
      onClose={busy ? wait : onClose}
      onSubmit={() => void make()}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" submit busy={busy}>
            Duplicate
          </Button>
        </>
      }
    >
      <p>
        {isBuilt(connection)
          ? `The second connection shows the same ${connection.builds_on.length === 1 ? 'folder' : 'folders'}${isEncrypted(connection) ? ', with the same password' : ''}.`
          : hasOneHolder(connection)
            ? 'The second connection has the same settings, but not the sign-in, because only one can use it. Sign in to it afterwards.'
            : 'The second connection has the same server, the same sign-in and the same settings.'}{' '}
        Transfers, the trash and folders of this computer stay with the first one.
      </p>
      <TextField
        ref={name}
        data-autofocus
        required
        label="Name"
        value={label}
        error={problemOf('label')}
        onChange={(value) => {
          setLabel(value)
          setProblem(null)
        }}
      />
      {!isOnlyAWay(connection) && !isBuilt(connection) && (
        <TextField
          ref={folder}
          label="Folder"
          hint={rootHint(connection.type)}
          value={root}
          error={problemOf('root')}
          onChange={(value) => {
            setRoot(value)
            setProblem(null)
          }}
        />
      )}
      {connection.start !== '' && root !== connection.root && (
        <p>It begins at another folder, so it does not have the folder that is shown first, “{visibleText(connection.start)}”.</p>
      )}
      {error && <ErrorPanel error={error} />}
      {error && isUnsure(error) && <p role="alert">The second connection may be there all the same, so look at the list before you try again.</p>}
    </Dialog>
  )
}

function wait() {
  // What is on its way to the engine cannot be taken back.
}
