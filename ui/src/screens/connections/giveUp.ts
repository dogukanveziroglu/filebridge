import { toast } from '../../components/Toast'
import { toEngineError } from '../../engine/errors'
import type { EngineStore } from '../../engine/store'

/** How long the engine has for its answer, and the first and the longest pause before the next try, in milliseconds. */
const patience = 5_000
const pauses = { first: 1_000, most: 5_000 }

/** The drafts that the engine has not heard about yet, and those of them of which the user knows that. One message is for all. */
const open = new Set<string>()
const late = new Set<string>()
let closeWarning = () => {}

/**
 * Deletes a draft that nobody wants any more. A sign-in that ends in another tab would count all the same, so this goes on
 * until the engine has heard it, whatever the user looks at meanwhile, and says that it is not certain yet.
 */
export async function giveUp({ client, refresh }: EngineStore, draft: string): Promise<void> {
  if (open.has(draft)) return
  open.add(draft)
  for (let pause = pauses.first; ; pause = Math.min(2 * pause, pauses.most)) {
    const answer = await client.deleteDraft(draft, AbortSignal.timeout(patience)).then(
      () => 'deleted' as const,
      (err: unknown) => toEngineError(err).code,
    )
    if (answer === 'deleted' || answer === 'changed' || answer === 'not_found') {
      const wasLate = late.delete(draft)
      if (wasLate && late.size === 0) closeWarning()
      if (answer === 'changed') toast({ text: tooLate, tone: 'danger' })
      // One that is gone was given up by an earlier try whose answer was lost, or it was complete before the engine was started again.
      else if (wasLate) toast(answer === 'deleted' ? { text: cancelled, tone: 'ok' } : { text: unknown, tone: 'danger' })
      break
    }
    if (!late.has(draft)) {
      late.add(draft)
      closeWarning = toast({ text: notYet, tone: 'danger' })
    }
    await new Promise((resolve) => setTimeout(resolve, pause))
  }
  open.delete(draft)
  refresh()
}

// Also for somebody who has not cancelled, but begun once more because they did not know that it was complete.
const tooLate = 'The sign-in was complete already, so it counts, and its connection is saved.'
const notYet =
  'The engine does not know yet that you have given up the sign-in. This page tells it as soon as it answers. Do not finish the sign-in in another tab before that.'
const cancelled = 'The sign-in is given up. It does not count any more.'
const unknown =
  'The sign-in is over, but the engine did not answer for a while, so it is not certain whether it was complete before. Look at your connections before you begin again.'
