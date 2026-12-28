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
import { baseName, countOf, wordsFor } from '../transfers/words'
import { isAboutName } from './words'

/** The end of a transfer that takes longer is news for the list of transfers only. */
const aWhile = 600_000

/** What was asked for. A list that was asked for later than `since`, the time of the answer, knows it better. */
interface Asked extends Pick<TrashEntry, 'restoring' | 'erasing'> {
  since: number
}

const show = (id: string) => ({ label: 'Show details', to: id, onSelect: () => navigate('transfers', { id }) })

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

  /**
   * Follows a transfer to its end. `news` says what to tell if nothing has gone wrong. A warning that is `expected`
   * is left to it, and every other one is shown.
   */
  const follow = async (
    id: string,
    onWait: () => void,
    news: (ended: Transfer) => string | null | Promise<string | null>,
    expected: (warning: string) => boolean = () => false,
  ) => {
    const ended = await whenEnded(engine, id, aWhile, onWait)
    if (ended === null) return
    const { files, state } = ended
    const warnings = ended.warnings.filter((warning) => !expected(warning))
    const { subject, done } = wordsFor(ended)
    if (files.failed > 0) {
      // One reason says nothing about the other entries.
      const failure = files.failed === 1 ? await failureOf(engine, id).catch(() => null) : null
      const what = `${subject} has failed for ${countOf(ended, files.failed)}`
      toast({ text: failure ? `${what}: ${sentence(failure.message)}` : `${what}.`, tone: 'danger', action: show(id) })
      return
    }
    const [warning, ...others] = warnings
    if (warning !== undefined) {
      toast({ text: others.length === 0 ? sentence(warning) : `${done}, with ${formatCount(warnings.length)} warnings.`, action: show(id) })
      return
    }
    const text = state === 'finished' ? await news(ended) : null
    const hasMore = files.skipped > 0 || ended.warnings.length > 0
    if (text !== null) toast({ text, ...(hasMore && { action: show(id) }) })
  }

  /**
   * What the warnings about new names mean for old versions, for which they are expected: the new files have the
   * old names. For everything else such a warning is shown.
   */
  const newNames = async ({ id, files, warnings }: Transfer): Promise<string | null> => {
    if (files.done === 0 || !warnings.some(isAboutName)) return null
    if (files.done > 1) return `${plural(files.done, 'old version')} are back. Where a name was taken, the old version has got another one.`
    const { items } = await engine.client.transferItems(id, { state: 'done' }).catch(() => ({ items: [] }))
    const target = items[0]?.target
    return `Put back${target ? ` as "${baseName(target.path)}"` : ' under another name'}, because its old name is taken.`
  }

  const putBack = async (entries: readonly TrashEntry[]) => {
    const ids = entries.map(({ id }) => id)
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
      const news = async (ended: Transfer) => {
        const { done } = ended.files
        return (await newNames(ended)) ?? (hasWaited ? `${countOf(ended, done)} ${done === 1 ? 'is' : 'are'} back` : null)
      }
      const areOld = entries.every(({ replaced }) => replaced)
      await follow(id, onWait, news, areOld ? isAboutName : undefined)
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
  const erase = async (what: Required<Pick<EraseTrash, 'ids' | 'holds' | 'marks'>> | { all: AllTrash }) => {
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
