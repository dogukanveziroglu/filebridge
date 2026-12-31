import { type Dispatch, memo, type SetStateAction, useId, useState } from 'react'
import { showBlocking } from '../../app/blocked'
import { linkTo, stay } from '../../app/router'
import { Badge } from '../../components/Badge'
import { Button } from '../../components/Button'
import { Name } from '../../components/Name'
import { toastError } from '../../components/Toast'
import { toEngineError } from '../../engine/errors'
import { useEngine, useEngineState } from '../../engine/hooks'
import { isAtWork } from '../../engine/jobs'
import type { Change, Connection } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatBytes, formatTime } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { baseName, parentOf, placeName } from '../transfers/words'
import styles from './Unsent.module.css'
import { canBePart, explain, hasNoFolder, isAboutConnection, statusOf } from './words'

/** What the user can be asked about a file. */
type Question = 'part' | 'folder' | 'elsewhere' | 'save' | 'giveUp'

/** An open question. The file can go away meanwhile, and then its name is needed all the same. */
export interface Asked {
  id: string
  name: string
  question: Question
  /** Whether a program had deleted it before somebody asked. Then a yes puts it back, as they want it. */
  isDeleted: boolean
}

/** One file: where it belongs, why it is not there, and what the user can do. */
export const Line = memo(function Line({
  change,
  connections,
  onAsk,
}: {
  change: Change
  connections: readonly Connection[]
  onAsk: Dispatch<SetStateAction<Asked | null>>
}) {
  const engine = useEngine()
  const file = useId()
  const [busy, setBusy] = useState<'retry' | 'send' | null>(null)
  const { id, path, connection, state, size, since, reason, is_written: isWritten } = change
  const name = baseName(path)
  const place = placeName({ connection, path: parentOf(path) }, connections)
  const { tone, icon, text } = statusOf(change, connections)
  const isDeleted = state === 'deleted'
  const isStuck = state === 'failed' || canBePart(change)
  const canChoose = (isStuck || isDeleted || hasNoFolder(change)) && connections.some((each) => each.id === connection)
  const blocking = state === 'queued' || state === 'settling' ? reason?.details?.transfer : undefined
  // A part of a run of a job is in no list of transfers, so that would say that it is gone.
  const isInRun = useEngineState(
    ({ transfers, jobs }) =>
      blocking !== undefined && (transfers.data?.every((each) => each.id !== blocking) ?? false) && (jobs.data?.some(({ last_run: run }) => run !== null && isAtWork(run)) ?? false),
  )

  const about = (question: Question): Asked => ({ id, name: visibleText(name), question, isDeleted })
  const ask = (question: Question) => onAsk(about(question))
  const run = async (what: 'retry' | 'send', action: () => Promise<unknown>) => {
    setBusy(what)
    const isHere = stay()
    try {
      await action()
    } catch (err) {
      const error = toEngineError(err)
      if (error.code === 'not_found') return engine.refresh() // it was sent meanwhile
      // Another file has its place by now. But the user can be at another question already, or on another screen.
      if (error.code === 'exists' && canChoose && isHere()) onAsk((now) => now ?? about('elsewhere'))
      toastError(error, showBlocking(error))
    } finally {
      setBusy(null)
    }
  }
  const common = { 'aria-describedby': file }
  return (
    <li tabIndex={-1} aria-label={visibleText(name)} className={styles['line']}>
      <Icon name="file" />
      <div className={styles['what']}>
        <h3 id={file}>
          <Name>{name}</Name>
        </h3>
        <div className={styles['where']}>
          <Name>{place}</Name>
          <span>{formatBytes(size)}</span>
          <span>since {formatTime(since)}</span>
        </div>
      </div>
      <div className={styles['state']} aria-live="polite">
        <Badge tone={tone} icon={icon}>
          {text}
        </Badge>
      </div>
      <div className={styles['more']}>
        {explain(change).map((each) => (
          <p key={each} className="server-text">
            {each}
          </p>
        ))}
        {isAboutConnection(change) && (
          <p>
            <a {...linkTo('connections', { at: reason?.details?.connection ?? connection })}>Go to the connections</a> to solve this. The file is sent afterwards.
          </p>
        )}
        {blocking !== undefined && (
          <p>
            <a {...(isInRun ? linkTo('jobs', {}) : linkTo('transfers', { id: blocking }))}>{isInRun ? 'Show the jobs' : 'Show the transfer'}</a>
          </p>
        )}
      </div>
      <div className={styles['actions']}>
        {(isStuck || isDeleted) && (
          <Button
            {...common}
            icon={isDeleted ? 'putBack' : 'refresh'}
            busy={busy === 'retry'}
            onClick={() => (canBePart(change) ? ask('part') : void run('retry', () => engine.retryChange(id)))}
          >
            {isDeleted ? 'Put back' : 'Try again'}
          </Button>
        )}
        {hasNoFolder(change) && (
          <Button {...common} onClick={() => ask('folder')}>
            Send it all the same…
          </Button>
        )}
        {state === 'open' && (
          <Button {...common} busy={busy === 'send'} data-tip="The server gets a copy of what is written now" onClick={() => void run('send', () => engine.sendChange(id))}>
            Send now
          </Button>
        )}
        {canChoose && (
          <Button {...common} onClick={() => ask('elsewhere')}>
            Another place…
          </Button>
        )}
        <Button
          {...common}
          off={connections.some((each) => each.built_in) ? undefined : 'The connections could not be read, and with them the folders of this computer.'}
          onClick={() => ask('save')}
        >
          Save a copy…
        </Button>
        <Button {...common} off={isWritten ? 'A program is writing to it. Close it there first.' : undefined} onClick={() => ask('giveUp')}>
          Give up…
        </Button>
      </div>
    </li>
  )
})
