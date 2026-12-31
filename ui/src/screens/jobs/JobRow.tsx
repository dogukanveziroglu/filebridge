import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { MenuButton } from '../../components/Menu'
import { Name } from '../../components/Name'
import { isAtWork, sideNames } from '../../engine/jobs'
import type { Connection, Job } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { visibleText } from '../../lib/text'
import { connectionName } from '../transfers/words'
import type { Asking } from './index'
import styles from './Jobs.module.css'
import { useCompare } from './useCompare'
import { lastText, modeText, needsOf } from './words'

/** One job in the list: its folders, how its last run has ended, and what it needs. */
export function JobRow({ job, connections, onAsk }: { job: Job; connections: readonly Connection[] | null; onAsk: (what: Asking['what']) => void }) {
  const names = sideNames(job, connections)
  const { again, getBack, busy } = useCompare(job)
  const run = job.last_run
  const isBusy = run !== null && isAtWork(run)
  const needs = needsOf(job, names, waitedFor(job, connections))
  const isSaved = job.name !== ''
  return (
    <li className={styles['job']}>
      <div className={styles['about']}>
        <a {...linkTo('jobs', { id: job.id })} data-job={job.id}>
          <Name>{isSaved ? job.name : `${names.a} and ${names.b}`}</Name>
        </a>
        {isSaved && (
          <span className={styles['way']}>
            <Name>{names.a}</Name>
            <Icon name="right" />
            <span className="visually-hidden">to</span>
            <Name>{names.b}</Name>
          </span>
        )}
        <p className={styles['muted']}>{modeText(job.mode, names)}</p>
        <p>
          {lastText(job, names)}.{!isBusy && run?.state !== 'ready' && ' It runs only when you begin it.'}
        </p>
        {needs !== null && (
          <p className={cx(styles['needs'])}>
            <Icon name={job.needs === 'entries' ? 'warning' : 'error'} />
            {visibleText(needs)}
          </p>
        )}
      </div>
      <div className={styles['actions']}>
        <Button icon="refresh" busy={busy} off={isBusy ? 'It is at work already' : undefined} onClick={again}>
          Compare
        </Button>
        <Button off={isBusy ? 'It is at work. Wait for the end of that, or end it' : undefined} onClick={() => onAsk(isSaved ? 'change' : 'save')}>{isSaved ? 'Change…' : 'Save as a job…'}</Button>
        <MenuButton
          iconOnly
          label={`More about ${isSaved ? visibleText(job.name) : `${names.a} and ${names.b}`}`}
          items={[
            { label: `Get files back from ${names.b}…`, icon: 'putBack', onSelect: getBack },
            'separator',
            { label: isSaved ? 'Remove this job…' : 'Remove this comparison…', icon: 'close', disabled: isBusy, onSelect: () => onAsk('remove') },
          ]}
        />
      </div>
    </li>
  )
}

/** The connection that a run waits for, if the engine says which one, or if only one of the two is no folder of this computer. */
export function waitedFor({ a, b, last_run: run }: Job, connections: readonly Connection[] | null): string | null {
  const { connection, sign_in: server } = run?.reason?.details ?? {}
  const between = connection ?? server
  if (between !== undefined) return visibleText(connectionName(between, connections))
  const [only, other] = [...new Set([a.connection, b.connection])].filter((id) => id !== 'local')
  if (only === undefined) return null
  const name = visibleText(connectionName(only, connections))
  return other === undefined ? name : `${name} or ${visibleText(connectionName(other, connections))}`
}
