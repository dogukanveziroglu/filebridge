import { useEffect, useMemo, useState, useSyncExternalStore } from 'react'
import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import { useEngine } from '../../engine/hooks'
import { PagedList } from '../../engine/pages'
import type { Job, Run } from '../../engine/types'
import { formatMoment } from '../../lib/format'
import { visibleText } from '../../lib/text'
import styles from './Jobs.module.css'
import { lastText, type Names } from './words'

/** What each run of a job has done, the newest first. A link leads to its report. */
export function RunsDialog({ job, names, title, onClose }: { job: Job; names: Names; title: string; onClose: () => void }) {
  const { client } = useEngine()
  const [olderGone, setOlderGone] = useState(false)
  const list = useMemo(
    () =>
      new PagedList<Run>([
        async (cursor, signal) => {
          const { runs, next, older_gone: isGone } = await client.runs(job.id, cursor, signal)
          setOlderGone(isGone)
          return { items: runs, next }
        },
      ]),
    [client, job.id],
  )
  const { items, more, error } = useSyncExternalStore(list.subscribe, list.getView)
  useEffect(() => list.open(), [list])
  return (
    <Dialog
      title={`Runs of ${visibleText(title)}`}
      onClose={onClose}
      footer={
        <Button onClick={onClose} data-autofocus>
          Close
        </Button>
      }
    >
      {error && <ErrorPanel title="The runs could not be read" error={error} onRetry={list.retry} />}
      {items === null && !error && <Loading>Reading the runs…</Loading>}
      {items?.length === 0 && <p>Nobody has compared these two folders yet.</p>}
      <ul aria-label="Runs" className={styles['runs']}>
        {items?.map((run) => (
          <li key={run.id}>
            <a {...linkTo('jobs', { id: job.id, ...(run.id !== job.last_run?.id && { run: run.id }) }, onClose)}>{formatMoment(run.started_at)}</a>
            <span className={styles['muted']}>{lastText({ last_run: run }, names)}</span>
          </li>
        ))}
      </ul>
      {more && <Button onClick={list.loadMore}>Show older ones</Button>}
      {items !== null && !more && olderGone && <p className={styles['muted']}>Older runs are not kept, but for those with something in the trash.</p>}
    </Dialog>
  )
}
