import { type ReactNode, useEffect, useRef, useState } from 'react'
import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { MenuButton, type MenuItem } from '../../components/Menu'
import { Name } from '../../components/Name'
import { EmptyState, Loading } from '../../components/States'
import { toast, toastError } from '../../components/Toast'
import { isAbort, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { isAtWork, sideNames } from '../../engine/jobs'
import type { Connection, Job } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { useKeptFocus } from '../../lib/focus'
import { formatMoment } from '../../lib/format'
import { useRead } from '../connections/read'
import type { Asking } from './index'
import styles from './Jobs.module.css'
import { Plan, Sides } from './Plan'
import { RunsDialog } from './RunsDialog'
import { CancelQuestion, GiveUpQuestion, LookView, Report, Waits, WorkView } from './RunView'
import { useCompare } from './useCompare'
import { modeText, type Names, stageText } from './words'

/** One comparison from its beginning to its report. */
export function JobPage({ job, connections, runId, onAsk }: { job: Job; connections: readonly Connection[] | null; runId: string | null; onAsk: (what: Asking['what']) => void }) {
  const names = sideNames(job, connections)
  const engine = useEngine()
  const box = useRef<HTMLDivElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  useKeptFocus(box, () => heading.current)
  // The link in the list, or the button in Files, had the focus and is gone now.
  useEffect(() => heading.current?.focus(), [])
  const { again, swap, getBack, busy } = useCompare(job)
  /** The run that somebody wants to end in the middle. It can come to its end by itself while the question is open. */
  const [ending, setEnding] = useState<string | null>(null)
  const [givingUp, setGivingUp] = useState<string | null>(null)
  const [isAsked, setAsked] = useState(false)
  const [showsRuns, setShowsRuns] = useState(false)

  const isOld = runId !== null && runId !== job.last_run?.id
  const run = isOld ? null : job.last_run
  const isSaved = job.name !== ''
  const state = run?.state
  /** Somebody has ended it, or it was stopped, and it waits for the answer of a server. */
  const isEnding = run !== null && isAtWork(run) && run.unanswered !== null
  const control = (action: 'pause' | 'resume' | 'cancel') => {
    if (!run) return
    setAsked(true)
    engine
      .controlRun(run.id, action)
      .catch((err: unknown) => {
        if (!isAbort(err)) toastError(toEngineError(err))
      })
      .finally(() => setAsked(false))
  }
  const askAgain = () => {
    engine.askAgain(job.id).then(
      () => toast({ text: 'What was left as it is counts as new again. The next comparison asks about it.', tone: 'ok' }),
      (err: unknown) => toastError(toEngineError(err)),
    )
  }
  const items: MenuItem[] = [
    { label: `Get files back from ${names.b}…`, icon: 'putBack', disabled: busy, onSelect: getBack },
    { label: 'Ask me again about what I have left', icon: 'refresh', onSelect: askAgain },
    { label: 'All runs…', icon: 'waiting', onSelect: () => setShowsRuns(true) },
    ...(state === 'ready' ? [{ label: 'Give up this plan', icon: 'close' as const, onSelect: () => control('cancel') }] : []),
    'separator',
    ...(isSaved ? [] : [{ label: 'Change…', icon: 'edit' as const, disabled: run !== null && isAtWork(run), onSelect: () => onAsk('change') }]),
    { label: isSaved ? 'Remove this job…' : 'Remove this comparison…', icon: 'close', disabled: run !== null && isAtWork(run), onSelect: () => onAsk('remove') },
  ]
  return (
    <div ref={box} className={styles['page']}>
      <header>
        <a {...linkTo('jobs', {})} className={styles['back']}>
          <Icon name="left" />
          All jobs
        </a>
        <h1 ref={heading} tabIndex={-1}>
          <Name>{isSaved ? job.name : `${names.a} and ${names.b}`}</Name>
        </h1>
        <div className={styles['actions']}>
          {(state === 'working' || state === 'looking') && !isEnding && (
            <Button icon="pause" busy={isAsked} onClick={() => control('pause')}>
              Pause
            </Button>
          )}
          {state === 'paused' && (
            <Button icon="play" variant="primary" busy={isAsked} onClick={() => control('resume')}>
              Go on
            </Button>
          )}
          {run && isEnding && (
            <Button icon="stop" onClick={() => setGivingUp(run.id)}>
              End it without waiting
            </Button>
          )}
          {run && isAtWork(run) && !isEnding && (
            <Button icon="stop" onClick={() => (run.steps.done > 0 ? setEnding(run.id) : control('cancel'))}>
              {state === 'looking' ? 'Stop comparing' : 'End it'}
            </Button>
          )}
          {(!run || !isAtWork(run)) && (
            <Button icon="refresh" busy={busy} onClick={again}>
              {run ? 'Compare again' : 'Compare'}
            </Button>
          )}
          <Button off={run && isAtWork(run) ? 'It is at work. Wait for the end of that, or end it' : undefined} onClick={() => onAsk(isSaved ? 'change' : 'save')}>
            {isSaved ? 'Change…' : 'Save as a job…'}
          </Button>
          <MenuButton iconOnly label="More" items={items} />
        </div>
      </header>
      <p role="status" className="visually-hidden">
        {stageText(run, job.needs_you)}
      </p>
      {isOld && <OldRun key={runId} id={runId} job={job} names={names} />}
      {!isOld && run === null && (
        <div className={styles['plan']}>
          <EmptyState title="Nobody has compared these two folders yet">{modeText(job.mode, names)}</EmptyState>
        </div>
      )}
      {run && (
        // Another run is another page: nothing that was open or answered counts for it.
        <Body key={run.id}>
          {(run.state !== 'looking' || run.groups.length > 0) && <Sides run={run} names={names} onSwap={isSaved || isAtWork(run) ? undefined : swap} />}
          <Waits job={job} run={run} />
          {(run.state === 'looking' || run.state === 'paused') && run.groups.length === 0 && <LookView run={run} names={names} />}
          {(run.state === 'ready' || (run.state === 'looking' && run.groups.length > 0)) && <Plan job={job} run={run} names={names} onCompare={again} onGetBack={getBack} />}
          {(run.state === 'working' || (run.state === 'paused' && run.groups.length > 0)) && <WorkView run={run} names={names} />}
          {run.state === 'ended' && <Report job={job} run={run} names={names} needsYou={job.needs_you} />}
        </Body>
      )}
      {showsRuns && <RunsDialog job={job} names={names} title={isSaved ? job.name : `${names.a} and ${names.b}`} onClose={() => setShowsRuns(false)} />}
      {run && ending === run.id && isAtWork(run) && !isEnding && <CancelQuestion run={run} onClose={() => setEnding(null)} />}
      {run && givingUp === run.id && isEnding && <GiveUpQuestion run={run} onClose={() => setGivingUp(null)} />}
    </div>
  )
}

function Body({ children }: { children: ReactNode }) {
  return <div className={styles['body']}>{children}</div>
}

/** An older run of the same job, which only shows what it has done. */
function OldRun({ id, job, names }: { id: string; job: Job; names: Names }) {
  const [{ data: run, error }, retry] = useRead((client, signal) => client.run(id, signal))
  if (error) return <ErrorPanel title="This run could not be read" error={error} onRetry={retry} />
  if (!run) return <Loading>Reading the run…</Loading>
  return (
    <Body>
      <p className={styles['muted']}>
        This is an older run, from {formatMoment(run.started_at)}. The list can lack what it has copied, because filebridge keeps only what was deleted, replaced or renamed, or has failed. <a {...linkTo('jobs', { id: job.id })}>Show the newest one</a>
      </p>
      <Report job={job} run={run} names={names} needsYou={null} />
    </Body>
  )
}
