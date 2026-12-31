import { navigate } from '../../app/router'
import type { EngineStore } from '../../engine/store'
import type { Job, NewJob } from '../../engine/types'

/** Compares two folders without a name for that, and shows it. Whoever has compared them before has the same comparison again, with its memory. */
export async function compareFolders(engine: EngineStore, asked: NewJob, options: { replace?: boolean } = {}): Promise<void> {
  const { id } = await engine.createJob(asked)
  await engine.compare(id)
  navigate('jobs', { id }, options)
}

/** The same comparison the other way round. How much may be deleted without a question was said about the other folder, so it is not taken over. */
export const swapped = ({ a, b, mode, leave_out, with_system_files, keep_both, schedule, keep }: Job): NewJob => ({
  name: '',
  a: b,
  b: a,
  mode,
  leave_out,
  with_system_files,
  keep_both,
  may_delete: null,
  schedule,
  keep,
})

/** Brings back from the target what the original does not have any more: a comparison in the other direction that deletes nothing. */
export const backwards = (job: Job): NewJob => ({ ...swapped(job), mode: 'copy', schedule: null, keep: null })
