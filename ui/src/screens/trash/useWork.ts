import { useState } from 'react'
import { showBlocking } from '../../app/blocked'
import { navigate } from '../../app/router'
import { toast } from '../../components/Toast'
import { failureOf, whenEnded } from '../../engine/ended'
import { type EngineError, errorTitle, isAbort, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { AllTrash, EraseTrash, Transfer, TrashEntry } from '../../engine/types'
import { formatCount, plural } from '../../lib/format'
import { sentence } from '../../lib/text'
import { countOf, wordsFor } from '../transfers/words'

/** The end of a transfer that takes longer is news for the list of transfers only. */
const aWhile = 600_000

/** What was asked for. A list that was asked for later than `since`, the time of the answer, knows it better. */
interface Asked extends Pick<TrashEntry, 'restoring' | 'erasing'> {
  since: number
}

const show = (id: string) => ({ label: 'Show details', onSelect: () => navigate('transfers', { id }) })

/** Says why nothing was done. Without an answer, nobody knows that. */
function tellRefusal(error: EngineError, operation: 'restore' | 'erase'): void {
  const { subject, nothingDone } = wordsFor({ operation, sources: [], target: null, name: '' })
  const why = `${errorTitle(error)}. ${sentence(error.message)}`
  const text = isUnsure(error)
    ? `${why} ${subject} may have started all the same, so look at the transfers before you try again.`
    : `${nothingDone}. ${why}`
  toast({ text, tone: 'danger', ...showBlocking(error) })
}

/**
 * Asks for the way back of some entries, or deletes them for good, and says what comes of it. `readAgain`
 * reads the list of the trash. Until that has come, `present` knows what was asked for: the list would offer
 * it once more.
 */
export function useWork(readAgain: () => void) {
  const engine = useEngine()
  const [asked, setAsked] = useState<ReadonlyMap<string, Asked>>(new Map())
  const hold = (ids: readonly string[], as: Asked) => setAsked((all) => new Map([...all, ...ids.map((id) => [id, as] as const)]))
  /** An entry of a list that the engine was asked for at a certain time. */
  const present = (entry: TrashEntry, time: number): TrashEntry => {
    const { since = 0, ...own } = asked.get(entry.id) ?? {}
    return since > time ? { ...entry, ...own } : entry
  }
  /** After a refusal, the entries can be others than the list has. Without an answer, a new transfer may tell more. */
  const lookAgain = (error: EngineError) => {
    if (isUnsure(error)) engine.refresh()
    else readAgain()
  }

  /** Follows a transfer to its end. `news` says what to tell if nothing has gone wrong. */
  const follow = async (id: string, onWait: () => void, news: (ended: Transfer) => string | null) => {
    const ended = await whenEnded(engine, id, aWhile, onWait)
    if (ended === null) return
    const { files, warnings, state } = ended
    const { subject, done } = wordsFor(ended)
    if (files.failed > 0) {
      // One reason says nothing about the other entries.
      const failure = files.failed === 1 ? await failureOf(engine, id).catch(() => null) : null
      const what = `${subject} has failed for ${countOf(ended, files.failed)}`
      toast({ text: failure ? `${what}: ${sentence(failure.message)}` : `${what}.`, tone: 'danger', action: show(id) })
      return
    }
    const [warning, ...others] = warnings
    const text = state === 'finished' ? news(ended) : null
    if (warning !== undefined) {
      toast({ text: others.length === 0 ? sentence(warning) : `${done}, with ${formatCount(warnings.length)} warnings.`, action: show(id) })
    } else if (text !== null) {
      toast({ text, ...(files.skipped > 0 && { action: show(id) }) })
    }
  }

  const putBack = async (ids: string[]) => {
    if (ids.length === 0) return
    const as = { restoring: true, erasing: false }
    hold(ids, { ...as, since: Infinity })
    try {
      const { id } = await engine.restoreTrash(ids)
      hold(ids, { ...as, since: performance.now() })
      toast({ text: `Putting back ${plural(ids.length, 'entry', 'entries')}`, action: show(id) })
      let hasWaited = false
      const onWait = () => {
        hasWaited = true
        toast({ text: 'Putting back has to wait. It goes on by itself as soon as it can.', action: show(id) })
      }
      await follow(id, onWait, (ended) =>
        hasWaited ? `${countOf(ended, ended.files.done)} ${ended.files.done === 1 ? 'is' : 'are'} back` : null,
      )
    } catch (err) {
      const error = toEngineError(err)
      hold(ids, { ...as, since: 0 })
      lookAgain(error)
      if (!isAbort(err)) tellRefusal(error, 'restore')
    }
  }

  /**
   * Deletes some entries, or everything that matches, for good. It throws if that was refused, so that the
   * question can say why, but not if another transfer is in the way: the message then leads there. If the answer
   * is lost, the question is over too: what it says can be old by now, and a second yes would be to something
   * else. The lines at the bottom show what goes on meanwhile.
   */
  const erase = async (what: Required<Pick<EraseTrash, 'ids' | 'holds' | 'problems'>> | { all: AllTrash }) => {
    const ids = 'ids' in what ? what.ids : []
    try {
      const { id } = await engine.eraseTrash(what)
      hold(ids, { restoring: false, erasing: true, since: performance.now() })
      void follow(id, () => {}, (ended) => {
        const { done, skipped } = ended.files
        return `${countOf(ended, done)} ${wordsFor(ended).counted}${skipped > 0 ? `, ${formatCount(skipped)} skipped` : ''}`
      })
    } catch (err) {
      const error = toEngineError(err)
      lookAgain(error)
      if (error.code !== 'in_use' && !isUnsure(error)) throw error
      tellRefusal(error, 'erase')
    }
  }

  return { present, putBack, erase }
}
