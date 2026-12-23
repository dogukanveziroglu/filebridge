import { useState } from 'react'
import { ProgressBar } from '../components/Progress'
import { useEngineState, useTransfers } from '../engine/hooks'
import { Icon } from '../icons/Icon'
import { formatPercent, formatSpeed, plural } from '../lib/format'
import { type Activity, summarise } from './activity'
import { linkTo } from './router'
import styles from './StatusBar.module.css'
import { type EngineWarnings, WarningDialog } from './Warnings'

/** The line at the bottom: what the transfers do, how many warnings there are, the version. */
export function StatusBar({ warnings }: { warnings: EngineWarnings }) {
  const version = useEngineState((state) => state.engine.data?.engine_version)
  const rclone = useEngineState((state) => state.engine.data?.rclone_version)
  const [open, setOpen] = useState(false)
  return (
    <footer className={styles['bar']}>
      <TransferIndicator />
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
          ...sentences(activity),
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
              activity.failed > 0 && `${plural(activity.failed, 'file')} failed`,
            ]
              .filter(Boolean)
              .join(' · ')}
          </span>
        </span>
      )}
    </a>
  )
}

function sentences({ active, waiting, paused, incomplete }: Activity): string[] {
  const parts = [
    active > 0 && `${active} running`,
    waiting > 0 && `${waiting} waiting`,
    paused > 0 && `${paused} paused`,
  ].filter((part) => part !== false)
  if (parts.length === 0) parts.push('No transfers running')
  if (incomplete > 0) parts.push(`${incomplete} may be incomplete`)
  return parts
}
