import { useState } from 'react'
import { Button, IconButton } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { ProgressBar } from '../../components/Progress'
import { toast, toastError } from '../../components/Toast'
import { type EngineError, toEngineError } from '../../engine/errors'
import { useConnections, useEdits, useEngine } from '../../engine/hooks'
import type { Connection, Edit, EditChoice, EndedEdit } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { sentence, visibleText } from '../../lib/text'
import { useChoice } from '../unsent/dialogs'
import { connectionName } from '../transfers/words'
import { choiceLabel, choiceTip, editText, isUnsentEdit, nameOfEdit, questionText, spokenText } from './editWords'
import styles from './Files.module.css'

/** A line for each file of a server that is open in a program. Those that ask something come first, because nothing of them is sent before the answer. */
export function EditLines() {
  const { data } = useEdits()
  const { data: connections } = useConnections()
  const [ending, setEnding] = useState<Edit | null>(null)
  const edits = (data ?? []).toSorted((a, b) => Number(b.question !== '') - Number(a.question !== ''))
  return (
    <>
      {/* Always there, because screen readers only follow a region that they know already. */}
      <p role="status" className="visually-hidden">
        {edits.map((edit) => (
          <span key={edit.id}>{edit.question === '' ? `${nameOfEdit(edit)}: ${spokenText(edit, connections ?? [])}` : questionText(edit, connections ?? [])}</span>
        ))}
      </p>
      {edits.map((edit) => (
        <EditLine key={edit.id} edit={edit} connections={connections ?? []} onKeep={() => setEnding(edit)} />
      ))}
      {ending && <KeepDialog edit={data?.find(({ id }) => id === ending.id) ?? ending} connections={connections ?? []} onClose={() => setEnding(null)} />}
    </>
  )
}

function EditLine({ edit, connections, onKeep }: { edit: Edit; connections: readonly Connection[]; onKeep: () => void }) {
  const engine = useEngine()
  const [busy, setBusy] = useState<string | null>(null)
  const { id, question, choices, state, reason, file, bytes } = edit
  const name = nameOfEdit(edit)
  const isUnsent = isUnsentEdit(edit)

  const run = async (what: string, action: () => Promise<unknown>) => {
    if (busy !== null) return
    setBusy(what)
    try {
      await action()
    } catch (err) {
      toastError(toEngineError(err))
    }
    setBusy(null)
  }
  const stop = () =>
    run('stop', async () => {
      try {
        tellEnd(name, await engine.endEdit(id))
      } catch (err) {
        if (toEngineError(err).code !== 'changed') throw err
        onKeep() // the last save is not at the server, and only its copy has it
      }
    })
  const choose = (choice: EditChoice) => {
    if (choice === 'keep') onKeep()
    else if (choice === 'stop') void stop()
    else if (question !== '') void run(choice, () => engine.answerEdit(id, { question, choice, ...(edit.theirs && { seen: edit.theirs }) }))
  }

  const tone = question !== '' ? 'danger' : isUnsent ? 'warn' : 'ok'
  return (
    <>
      <div role="group" aria-label={`Open file ${name}`} className={cx(styles['last'], question !== '' && styles['roomy'])}>
        <span className={styles['what']}>
          <span className={styles[tone]}>
            <Icon name={question !== '' ? 'error' : isUnsent ? 'waiting' : 'edit'} />
          </span>
          {state === 'fetching' && bytes.total > 0 && (
            <span className={styles['progress']}>
              <ProgressBar label="Progress" value={bytes.done / bytes.total} tone="accent" />
            </span>
          )}
          <span className={styles['lastText']}>
            {question === '' ? `“${name}” from ${visibleText(connectionName(edit.connection, connections))} is ${editText(edit, connections)}` : questionText(edit, connections)}
          </span>
        </span>
        {question !== '' && (
          <span className={styles['answers']}>
            {choices.map((choice, index) => (
              <Button key={choice} {...(index === 0 && { variant: 'primary' as const })} busy={busy === choice} data-tip={choiceTip(question, choice)} onClick={() => choose(choice)}>
                {choiceLabel(question, choice)}
              </Button>
            ))}
          </span>
        )}
        {question === '' && file !== '' && (
          <>
            <Button variant="quiet" busy={busy === 'open'} onClick={() => void run('open', () => engine.client.openEdit(id, {}))}>
              Open
            </Button>
            <Button variant="quiet" busy={busy === 'folder'} onClick={() => void run('folder', () => engine.client.openEdit(id, { folder: true }))}>
              Show in folder
            </Button>
          </>
        )}
        {question === '' && (
          <IconButton icon="close" label={`Stop editing ${name}`} data-tip="Stop editing. The copy on this computer goes away." onClick={() => void stop()} />
        )}
      </div>
      {question === '' && state !== 'waiting' && reason && (
        <p className={styles['leftOut']}>
          <Icon name="warning" />
          {sentence(visibleText(reason.message))}
        </p>
      )}
      {edit.is_encrypted && file !== '' && question === '' && (
        <p className={styles['below']}>
          <Icon name="info" />
          The server has this file only in an encrypted form. A copy that can be read is on this computer until you stop editing.
        </p>
      )}
    </>
  )
}

function tellEnd(name: string, { file, copy, stays }: EndedEdit) {
  const rest = stays.length > 0 ? ` Other files that were saved beside it stay there: ${stays.map(visibleText).join(', ')}.` : ''
  const left = `The copy that was open could not be deleted yet: ${visibleText(copy)}. filebridge tries it again every minute.`
  if (file !== '') toast({ text: `“${name}” is only on this computer now: ${visibleText(file)}.${copy === '' ? '' : ` ${left}`}${rest}`, tone: 'ok' })
  else if (copy !== '') toast({ text: `“${name}” is not open any more. ${left}${rest}` })
  else toast({ text: `“${name}” is not open any more, and its copy on this computer is deleted.${rest}`, tone: 'ok' })
}

/** For a save that is not at the server: it stays here in a folder that somebody chooses, or the edit goes on. */
function KeepDialog({ edit, connections, onClose }: { edit: Edit; connections: readonly Connection[]; onClose: () => void }) {
  const here = connections.find((each) => each.built_in)
  return here ? <KeepForm edit={edit} here={here} from={connections.find(({ id }) => id === edit.connection)} onClose={onClose} /> : null
}

function KeepForm({ edit, here, from, onClose }: { edit: Edit; here: Connection; from: Connection | undefined; onClose: () => void }) {
  const engine = useEngine()
  const name = nameOfEdit(edit)
  // The folder for downloads of this connection, and not the top of this computer if it has none.
  const folder = useChoice(here, from?.download_to ? from.download_to.slice(1) : (here.home ?? ''))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const keep = async () => {
    if (busy || !folder.check()) return
    setBusy(true)
    setError(null)
    try {
      tellEnd(name, await engine.endEdit(edit.id, { connection: here.id, path: folder.path }))
      onClose()
    } catch (err) {
      setError(toEngineError(err))
      setBusy(false)
    }
  }
  const isUnsent = isUnsentEdit(edit)
  return (
    <Dialog
      title={`Keep “${name}” only on this computer`}
      onClose={onClose}
      onSubmit={() => void keep()}
      footer={
        <>
          <Button onClick={onClose}>Go on editing</Button>
          <Button variant="primary" submit busy={busy}>
            Keep it only here
          </Button>
        </>
      }
    >
      <p>
        {isUnsent
          ? `The last save is not at the server. If you keep it only here, it is not sent any more.${edit.question === '' && from ? ' Otherwise it goes there as soon as it can.' : ''}`
          : 'The server has the last save by now. This puts a copy of it here, too.'}{' '}
        Choose a folder. Nothing there is replaced.
      </p>
      {folder.choice}
      {error && <ErrorPanel error={error} />}
    </Dialog>
  )
}
