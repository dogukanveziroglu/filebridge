import { useEffect, useRef, useState } from 'react'
import { navigate, useQuery } from '../../app/router'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { useConnections, useEngine, useJobs, useNewConnections } from '../../engine/hooks'
import type { Job } from '../../engine/types'
import { focusTitle } from '../../lib/focus'
import { JobDialog, RemoveQuestion } from './JobDialog'
import { JobPage } from './JobPage'
import { JobRow } from './JobRow'
import styles from './Jobs.module.css'

/** What is asked about one job. */
export interface Asking {
  job: Job
  what: 'save' | 'change' | 'remove'
}

/**
 * The jobs that compare two folders, and with "id" in the address one of them: what its newest comparison has found, does or has done. With "run", it
 * is an older one.
 */
export function JobsScreen() {
  const query = useQuery('jobs')
  const id = query.get('id')
  const { data: jobs, error } = useJobs()
  const { data: connections } = useConnections()
  const { refresh } = useEngine()
  const box = useRef<HTMLDivElement>(null)
  const [asking, setAsking] = useState<Asking | null>(null)
  useNewConnections(jobs?.flatMap(({ a, b }) => [a.connection, b.connection]))

  // The link that led here is gone with its list, and back in the list the keys go on at the job that was open.
  const last = useRef(id)
  useEffect(() => {
    const before = last.current
    last.current = id
    if (id === before) return
    const row = id === null && box.current?.querySelector<HTMLElement>(`[data-job="${CSS.escape(before ?? '')}"]`)
    if (row) row.focus()
    else focusTitle(box.current)
  }, [id])

  const job = jobs?.find((each) => each.id === id)
  const saved = jobs?.filter(({ name }) => name !== '') ?? []
  const others = jobs?.filter(({ name }) => name === '') ?? []
  const list = (title: string, some: readonly Job[]) => (
    <ul aria-label={title} className={styles['jobs']}>
      {some.map((each) => (
        <JobRow key={each.id} job={each} connections={connections} onAsk={(what) => setAsking({ job: each, what })} />
      ))}
    </ul>
  )
  const isUnknown = jobs === null
  return (
    <div ref={box} className={styles['box']}>
      {job ? (
        <JobPage key={job.id} job={job} connections={connections} runId={query.get('run')} onAsk={(what) => setAsking({ job, what })} />
      ) : (
        <Screen title="Jobs">
          {isUnknown && error?.code === 'bad_request' && <EmptyState title="This engine cannot compare folders" />}
          {isUnknown && error && error.code !== 'bad_request' && <ErrorPanel title="The jobs could not be read" error={error} onRetry={refresh} />}
          {isUnknown && !error && <Loading>Reading the jobs…</Loading>}
          {!isUnknown && error && <ErrorPanel title="This list could not be read again and may be old" error={error} onRetry={refresh} />}
          {!isUnknown && id !== null && (
            <EmptyState title="This comparison is not in the list" action={<Button onClick={() => navigate('jobs', {}, { replace: true })}>Show all jobs</Button>}>
              Somebody has removed it, or nobody has saved it and it was too old. That deletes no file.
            </EmptyState>
          )}
          {!isUnknown && id === null && (
            <>
              {saved.length > 0 && list('Jobs', saved)}
              {others.length > 0 && (
                <>
                  <h2 className={styles['title']}>Comparisons that nobody has saved</h2>
                  <p className={styles['muted']}>Each goes off this list 7 days after its last run.</p>
                  {list('Comparisons that nobody has saved', others)}
                </>
              )}
              {jobs.length === 0 && (
                <EmptyState icon="panes" title="No jobs" action={<Button onClick={() => navigate('files')}>Open Files</Button>}>
                  To back up a folder, or to keep two folders the same, open both in Files and press “Compare…”. The comparison can then be saved as a job.
                </EmptyState>
              )}
            </>
          )}
        </Screen>
      )}
      {asking && asking.what !== 'remove' && <JobDialog job={asking.job} isNew={asking.what === 'save'} onClose={() => setAsking(null)} />}
      {asking?.what === 'remove' && (
        <RemoveQuestion
          job={asking.job}
          onClose={() => setAsking(null)}
          onRemoved={() => {
            if (id !== null) navigate('jobs', {}, { replace: true })
          }}
        />
      )}
    </div>
  )
}
