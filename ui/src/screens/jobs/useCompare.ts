import { useState } from 'react'
import { navigate } from '../../app/router'
import { toastError } from '../../components/Toast'
import { isAbort, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Job } from '../../engine/types'
import { backwards, compareFolders, swapped } from './begin'

/** The ways to compare that begin at a job, with one of them at a time. */
export function useCompare(job: Job) {
  const engine = useEngine()
  const [busy, setBusy] = useState(false)
  const begin = (what: () => Promise<void>) => {
    if (busy) return
    setBusy(true)
    what()
      .catch((err: unknown) => {
        if (!isAbort(err)) toastError(toEngineError(err))
      })
      .finally(() => setBusy(false))
  }
  return {
    busy,
    again: () =>
      begin(async () => {
        await engine.compare(job.id)
        navigate('jobs', { id: job.id })
      }),
    /** The other folder becomes the original. */
    swap: () => begin(() => compareFolders(engine, swapped(job), { replace: true })),
    /** What the original does not have any more comes back from the target. */
    getBack: () => begin(() => compareFolders(engine, backwards(job))),
  }
}
