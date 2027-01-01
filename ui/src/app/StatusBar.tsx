import { useRef, useState } from 'react'
import { ProgressBar } from '../components/Progress'
import { useChanges, useConnections, useEdits, useEngineState, useJobs, useTransfers } from '../engine/hooks'
import { isAtWork, sideNames, waitsForUser } from '../engine/jobs'
import { Icon } from '../icons/Icon'
import { useKeptFocus } from '../lib/focus'
import { formatCount, formatPercent, formatSpeed, plural } from '../lib/format'
import { visibleText } from '../lib/text'
import { progressText } from '../screens/jobs/words'
import { isUnsentEdit } from '../screens/files/editWords'
import { isUnsent, needsYou } from '../screens/unsent/words'
import { type Activity, summarise } from './activity'
import { PauseButton } from './Pause'
import { linkTo } from './router'
import styles from './StatusBar.module.css'
import { type EngineWarnings, WarningDialog } from './Warnings'

/** The line at the bottom: what the transfers do, how many files are not sent yet, how many warnings there are, the version. */
export function StatusBar({ warnings }: { warnings: EngineWarnings }) {
  const version = useEngineState((state) => state.engine.data?.engine_version)
  const rclone = useEngineState((state) => state.engine.data?.rclone_version)
  const [open, setOpen] = useState(false)
  const bar = useRef<HTMLElement>(null)
  useKeptFocus(bar, () => bar.current?.querySelector('a')) // the first one is always there
  return (
    <footer ref={bar} className={styles['bar']}>
      <TransferIndicator />
      <JobsIndicator />
      <EditsIndicator />
      <UnsentIndicator />
      <PauseButton />
      {warnings.all.length > 0 && (
        <button type="button" className={styles['item']} onClick={() => setOpen(true)}>
          <span className={styles['warn']}>
            <Icon name="warning" />
          </span>
          {plural(warnings.all.length, 'warning')}
        </button>
      )}
      <span className={styles['version']} data-tip={rclone && `With rclone ${rclone}`}>
        {version ?? 'version unknown'}
      </span>
      {open && <WarningDialog warnings={warnings.all} onClose={() => setOpen(false)} />}
    </footer>
  )
}

/** Its link leads to the list, and not to the transfer that was open last. */
function TransferIndicator() {
  const { data, error } = useTransfers()
  const { data: jobs } = useJobs()
  if (data === null) {
    return (
      <a {...linkTo('transfers', {})} className={styles['item']}>
        <Icon name="transfers" />
        {error ? 'Transfers could not be read' : 'Reading transfers…'}
      </a>
    )
  }
  const activity = summarise(data)
  const { active, progress, speed } = activity
  return (
    <a {...linkTo('transfers', {})} className={styles['item']}>
      <Icon name="transfers" />
      {active > 0 && (
        <span className={styles['progress']}>
          <ProgressBar label="Running transfers" value={progress} />
        </span>
      )}
      <span className={styles['text']}>
        {[
          ...sentences(activity, (jobs ?? []).some(({ last_run: run }) => run !== null && isAtWork(run))),
          progress !== null && formatPercent(progress),
          active > 0 && speed > 0 && formatSpeed(speed),
        ]
          .filter(Boolean)
          .join(' · ')}
      </span>
      {(activity.stuck > 0 || activity.failed > 0) && (
        <span className={styles['danger']}>
          <Icon name="error" />
          <span className={styles['text']}>
            {[
              activity.stuck > 0 && `${activity.stuck} ${activity.stuck === 1 ? 'needs' : 'need'} you`,
              activity.failed > 0 && `${formatCount(activity.failed)} failed`,
            ]
              .filter(Boolean)
              .join(' · ')}
          </span>
        </span>
      )}
    </a>
  )
}

/** The runs of jobs that are at work. What they copy and delete is in no other list. */
function JobsIndicator() {
  const { data } = useJobs()
  const { data: connections } = useConnections()
  const busy = (data ?? []).filter(({ last_run: run }) => run !== null && isAtWork(run))
  const [job] = busy
  const run = job?.last_run
  if (!job || !run) return null
  const names = sideNames(job, connections)
  const name = job.name === '' ? `${names.a} and ${names.b}` : visibleText(job.name)
  const doing = run.state === 'paused' ? 'paused' : waitsForUser(run) ? 'needs you' : run.reason ? 'waiting' : run.state === 'looking' ? 'comparing' : progressText(run)
  const text = busy.length === 1 ? `${name}: ${doing}` : `${busy.length} comparisons at work`
  return (
    <a {...linkTo('jobs', busy.length === 1 ? { id: job.id } : {})} className={styles['item']}>
      <Icon name="panes" />
      <span className={styles['text']}>{text}</span>
    </a>
  )
}

/** The files of servers that are open in programs. What was saved there and is not at the server stands first. */
function EditsIndicator() {
  const { data } = useEdits()
  const all = data ?? []
  if (all.length === 0) return null
  const unsent = all.filter(isUnsentEdit).length
  const asks = all.some(({ question }) => question !== '')
  const text = unsent > 0 ? `${plural(unsent, 'save')} ${unsent === 1 ? 'is' : 'are'} not at the server` : `${plural(all.length, 'file')} ${all.length === 1 ? 'is' : 'are'} open`
  return (
    <a {...linkTo('files', {})} className={styles['item']}>
      <span className={unsent > 0 || asks ? styles['danger'] : undefined}>
        <Icon name={unsent > 0 || asks ? 'error' : 'edit'} />
        <span className={styles['text']}>{text}</span>
      </span>
    </a>
  )
}

/** What programs have saved here and no server has. Nobody may shut down a computer without knowing that. */
function UnsentIndicator() {
  const { data, error } = useChanges()
  const link = { ...linkTo('unsent', {}), className: styles['item'] }
  if (data === null) {
    return error ? <a {...link}>Unsent files could not be read</a> : null
  }
  const unsent = data.filter((each) => isUnsent(each) && !each.edit) // those of an edit are counted there
  if (unsent.length === 0) return null
  const yours = unsent.filter(needsYou).length
  const [all, some] = [`${plural(unsent.length, 'file')} not sent yet`, `${formatCount(yours)} ${yours === 1 ? 'needs' : 'need'} you`]
  return (
    // A narrow window has room for only one of them.
    <a {...link} aria-label={yours > 0 ? `${all}, ${some}` : all}>
      <Icon name="up" />
      <span className={styles['text']}>{all}</span>
      {yours > 0 && (
        <span className={styles['danger']}>
          <Icon name="error" />
          <span className={styles['text']}>{some}</span>
        </span>
      )}
    </a>
  )
}

/** What a run of a job copies is in no list of the transfers, and beside its line "No transfers running" would not be true. */
function sentences({ active, waiting, paused, warned }: Activity, isJobAtWork: boolean): string[] {
  const parts = [
    active > 0 && `${active} running`,
    waiting > 0 && `${waiting} waiting`,
    paused > 0 && `${paused} paused`,
  ].filter((part) => part !== false)
  if (parts.length === 0) parts.push(isJobAtWork ? 'No other transfers' : 'No transfers running')
  if (warned > 0) parts.push(`${warned} with warnings`)
  return parts
}
