import { useEffect, useEffectEvent, useState } from 'react'
import { Button } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Checkbox, RadioGroup, TextArea, TextField } from '../../components/Field'
import { toast, toastError } from '../../components/Toast'
import { EngineError, isAbort, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { sideNames } from '../../engine/jobs'
import type { Job, JobChange, Mode, NewJob } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatCount } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import styles from './Jobs.module.css'
import { modeText } from './words'

const linesOf = (text: string) => text.split('\n').filter((line) => line.trim() !== '')

/** The name and the rules of a job. The two folders are what it is, so they do not change. */
export function JobDialog({ job, isNew, onClose }: { job: Job; isNew: boolean; onClose: () => void }) {
  const engine = useEngine()
  const { data: connections } = useConnections()
  const names = sideNames(job, connections)
  const [name, setName] = useState(isNew ? '' : job.name)
  const [mode, setMode] = useState<Mode>(job.mode)
  const [patterns, setPatterns] = useState(job.leave_out.join('\n'))
  const [limit, setLimit] = useState(job.may_delete === null ? '' : String(job.may_delete))
  const [systemFiles, setSystemFiles] = useState(job.with_system_files)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const warnings = useWarnings({ ...asNew(job), mode })
  const field = error?.details?.field
  const why = (...fields: string[]) => (error && field !== undefined && fields.includes(field) ? sentence(error.message) : undefined)
  const needsName = isNew || job.name !== ''
  const wanted: JobChange = {
    ...(name !== job.name && { name: name.trim() }),
    ...(mode !== job.mode && { mode }),
    ...(patterns !== job.leave_out.join('\n') && { leave_out: linesOf(patterns) }),
    ...(limitOf(limit) !== job.may_delete && { may_delete: limitOf(limit) }),
    ...(systemFiles !== job.with_system_files && { with_system_files: systemFiles }),
  }
  // The plan that is open was made with the old rules. With new ones, it would say something that is not true any more.
  const isPlanOld = job.last_run?.state === 'ready' && Object.keys(wanted).some((key) => key !== 'name')
  // Only a mode that deletes has the field. In the other one, nobody could see what is wrong with it.
  const wrongLimit = mode === 'mirror' && limit.trim() !== '' && !/^[1-9]\d{0,14}$/.test(limit.trim()) ? 'Type a number of files, from 1 on, or leave it empty.' : undefined

  const save = async () => {
    if (busy || wrongLimit !== undefined) return
    if (needsName && name.trim() === '') {
      setError(refusal('name', 'a job needs a name'))
      return
    }
    setBusy(true)
    setError(null)
    try {
      if (Object.keys(wanted).length > 0) await engine.changeJob(job.id, wanted)
      // The job is saved already, so this is about something else.
      if (isPlanOld) await engine.compare(job.id).catch((err: unknown) => toastError(toEngineError(err)))
      if (isNew) toast({ text: `“${visibleText(name.trim())}” is a job now. You find it under “Jobs”.`, tone: 'ok' })
      onClose()
    } catch (err) {
      setBusy(false)
      if (!isAbort(err)) setError(toEngineError(err))
    }
  }
  const known = job.last_run?.look.left_out.filter(({ pattern }) => linesOf(patterns).includes(pattern)) ?? []
  const isInField = field !== undefined && ['name', 'mode', 'leave_out', 'may_delete'].includes(field)
  return (
    <Dialog
      title={isNew ? 'Save as a job' : job.name === '' ? `Change ${names.a} and ${names.b}` : `Change “${visibleText(job.name)}”`}
      onClose={onClose}
      onSubmit={() => void save()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy}>
            {isPlanOld ? 'Save and compare again' : 'Save'}
          </Button>
        </>
      }
    >
      {needsName && <TextField label="Name" required value={name} onChange={setName} error={why('name')} />}
      <fieldset className={styles['question']}>
        <legend id="job-mode">What shall happen?</legend>
        <RadioGroup
          labelledBy="job-mode"
          options={(['copy', 'mirror'] as const).map((value) => ({ value, label: modeText(value, names) }))}
          value={mode}
          onChange={(next) => setMode(next === 'mirror' ? 'mirror' : 'copy')}
        />
      </fieldset>
      <TextArea
        label="What is left out"
        hint="One pattern in each line, such as *.tmp for files, cache/ for folders, or /docs/drafts for one place. What is left out is neither copied nor deleted."
        value={patterns}
        onChange={setPatterns}
        error={why('leave_out')}
      />
      {known.length > 0 && (
        <dl aria-label="What each pattern has left out in the last comparison" className={styles['counts']}>
          {known.map(({ pattern, names: n }) => (
            <div key={pattern}>
              <dt>
                <code>{visibleText(pattern)}</code>
              </dt>
              <dd>{n === 0 ? 'has left out nothing' : `has left out ${formatCount(n)}`}</dd>
            </div>
          ))}
        </dl>
      )}
      <details className={styles['more']} open={job.may_delete !== null || job.with_system_files || wrongLimit !== undefined || undefined}>
        <summary>More</summary>
        <div>
          {mode === 'mirror' && (
            <TextField
              label="Stop if more than so many files would be deleted"
              hint="Without a number, filebridge asks if more than 1,000 files, or an unusual share of them, would be deleted."
              inputMode="numeric"
              value={limit}
              onChange={setLimit}
              error={wrongLimit ?? why('may_delete')}
            />
          )}
          <Checkbox
            label="Also files that computers make by themselves"
            hint="Such as .DS_Store and Thumbs.db."
            checked={systemFiles}
            onChange={setSystemFiles}
          />
        </div>
      </details>
      {warnings.length > 0 && (
        <ul aria-label="What you should know" className={styles['notes']}>
          {warnings.map((text) => (
            <li key={text}>
              <Icon name="info" />
              <span>{visibleText(text)}</span>
            </li>
          ))}
        </ul>
      )}
      {error && !isInField && <ErrorPanel title="It was not saved" error={error} />}
    </Dialog>
  )
}

const limitOf = (text: string) => (/^[1-9]\d*$/.test(text.trim()) ? Number(text.trim()) : null)

const refusal = (field: string, message: string) => new EngineError({ code: 'bad_request', message, retryable: false, details: { field } })

const asNew = ({ name, a, b, leave_out, with_system_files, keep_both, may_delete, schedule, keep, mode }: Job): NewJob => ({ name, a, b, mode, leave_out, with_system_files, keep_both, may_delete, schedule, keep })

/**
 * What the engine warns about before a job is saved. It asks both servers, and if one is away, the warnings are missing and nothing else. The name is
 * the one that the job has: with another one, the engine would take the job itself for a second one that changes the same folder.
 */
function useWarnings(asked: NewJob): readonly string[] {
  const { client } = useEngine()
  const about = JSON.stringify(asked)
  const ask = useEffectEvent((signal: AbortSignal) => client.checkJob(asked, signal))
  const [found, setFound] = useState<{ about: string; warnings: readonly string[] }>({ about: '', warnings: [] })
  useEffect(() => {
    const attempt = new AbortController()
    ask(attempt.signal).then(
      ({ warnings }) => setFound({ about, warnings }),
      () => {},
    )
    return () => attempt.abort()
  }, [about])
  return found.about === about ? found.warnings : []
}

/** Asks before a job goes. No file goes with it. */
export function RemoveQuestion({ job, onClose, onRemoved }: { job: Job; onClose: () => void; onRemoved: () => void }) {
  const engine = useEngine()
  const { data: connections } = useConnections()
  const names = sideNames(job, connections)
  const isSaved = job.name !== ''
  return (
    <ConfirmDialog
      danger
      title={isSaved ? `Remove “${visibleText(job.name)}”?` : `Remove the comparison of ${names.a} and ${names.b}?`}
      confirm={isSaved ? 'Remove the job' : 'Remove the comparison'}
      onConfirm={async () => {
        try {
          await engine.removeJob(job.id)
        } catch (err) {
          if (toEngineError(err).code !== 'not_found') throw err // another window can have been faster
          engine.refresh()
        }
        onRemoved()
      }}
      onClose={onClose}
    >
      <p>No file is deleted or changed. filebridge forgets what both folders had at the last run, so the next comparison of them asks like the first one.</p>
      <p>What its runs have put into the trash stays there.</p>
    </ConfirmDialog>
  )
}
