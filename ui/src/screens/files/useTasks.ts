import { useRef, useState } from 'react'
import { showBlocking } from '../../app/blocked'
import { navigate } from '../../app/router'
import { toast } from '../../components/Toast'
import { failureOf, whenEnded } from '../../engine/ended'
import { type EngineError, errorTitle, fromPayload, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Entry, Location, Transfer } from '../../engine/types'
import { formatCount } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { hasEnded, isReplacing, oldVersionsOf } from '../transfers/words'
import { pathIn, placeText } from './place'
import { leftOutText, type Picked, refusal, requestsFor, sourceOf, type Task, verbs } from './requests'
import type { Row } from './rows'

/** What has become of one wish of the user: its transfers, and what is in none of them, in words. */
export interface Started {
  started: readonly Transfer[]
  leftOut: string
}

/**
 * Something that the key for undoing is about: a deletion, or a copy that can have replaced files, of which it
 * only says why it cannot be undone. It is there from the click on: whoever sees a slip at once is faster than
 * the engine.
 */
interface Undoable {
  operation: 'delete' | 'copy'
  /** Its transfers. More of them can come until `asked` has settled. */
  started: readonly Transfer[]
  asked: Promise<void>
  /** An answer has not arrived, so there can be a transfer that is not in `started`. */
  lost: boolean
  undoing: boolean
}

/** Longer than a server needs for a new name, and shorter than the patience in front of a dialog. */
const patience = 3_000
/** Later than that, nobody waits for a row with a new name any more. */
const aWhile = 60_000

const idsOf = (transfers: readonly Transfer[]) => transfers.map(({ id }) => id)

/** The same wish has the same text: what to do, with which rows, and where they go. */
const wishFor = ({ from, rows }: Picked, { operation, target }: { operation: string; target?: Location | null }): string =>
  [operation, placeText(from), target ? placeText(target) : '', ...rows.map(({ key }) => key)].join('\0')
const wishBack = (ids: readonly string[]) => `restore ${ids.join()}`

/**
 * Everything that the Files screen can start, and the lines that tell of it. Nothing here asks a
 * question, and all of it says what it could not do.
 */
export function useTasks() {
  const engine = useEngine()
  const [lines, setLines] = useState<readonly Started[]>([])
  // The wishes that have no answer yet. The keys need to know at once, the buttons when they are drawn.
  const asked = useRef(new Set<string>())
  const [wishes, setWishes] = useState<ReadonlySet<string>>(new Set())
  const queue = useRef<Promise<unknown>>(Promise.resolve())
  /** The last one is at the end. */
  const undoable = useRef<readonly Undoable[]>([])

  /** Those of some transfers that are still in the list, as they are now. */
  const known = (ids: readonly string[]): Transfer[] =>
    engine.getState().transfers.data?.filter(({ id }) => ids.includes(id)) ?? []
  const isRunning = ({ started }: Started) => known(idsOf(started)).some((transfer) => !hasEnded(transfer))

  /** The new line comes first, where there is always room for it. Of the others, those stay that have not ended. */
  const addLine = (line: Started) => setLines((all) => [line, ...all.filter(isRunning)])
  const hide = (line: Started) => setLines((all) => all.filter((each) => each !== line))

  /**
   * Does one thing after the other, in the order of the user. Null if the same wish has no answer
   * yet: that is a double click, and would do everything twice.
   */
  const inTurn = <T>(wish: string, action: () => Promise<T>): Promise<T> | null => {
    if (asked.current.has(wish)) return null
    asked.current.add(wish)
    setWishes(new Set(asked.current))
    const turn = queue.current.then(action).finally(() => {
      asked.current.delete(wish)
      setWishes(new Set(asked.current))
    })
    queue.current = turn.catch(() => {})
    return turn
  }

  /** Starts a copy, a move or a delete. The result is true if all of it has started. */
  const run = async (picked: Picked, task: Task): Promise<boolean> => {
    const refused = refusal(picked, task)
    if (refused !== null) {
      toast({ text: refused, tone: 'danger' })
      return false
    }
    const started: Transfer[] = []
    const turn = inTurn(wishFor(picked, task), () => start(picked, task, started))
    if (turn === null) return false
    if (task.operation === 'delete') remember('delete', started, turn)
    else if (isReplacing({ operation: task.operation, on_conflict: task.onConflict })) remember('copy', started, turn)
    return (await turn) === null && started.length > 0
  }

  /** Adds the transfers to `started` as they come, and returns the error that has ended it. */
  const start = async (picked: Picked, task: Task, started: Transfer[]): Promise<EngineError | null> => {
    const { requests, leftOut: rows } = requestsFor(picked, task)
    const leftOut = leftOutText(rows, task.operation)
    let error: EngineError | null = null
    try {
      for (const request of requests) {
        // One after the other, because each of them can be the one that fails.
        started.push(await engine.startTransfer(request))
      }
      if (requests.length > 1) toast({ text: `This is a lot, so it became ${requests.length} transfers.` })
      if (leftOut !== '') toast({ text: leftOut, tone: 'danger' })
    } catch (err) {
      error = toEngineError(err)
      const name = picked.rows.length === 1 ? picked.rows[0]?.entry.name : undefined
      toast({ text: failureText(error, verbs[task.operation], started, name), tone: 'danger', ...showBlocking(error) })
    }
    if (started.length > 0) addLine({ started, leftOut })
    return error
  }

  /**
   * Gives something a new name. It throws if the name is taken, so that the user can type another one.
   * `onRenamed` can come later, because the result does not wait for a slow server.
   */
  const rename = async (from: Location, { entry }: Row, name: string, onRenamed: () => void): Promise<void> => {
    const started = await engine.startTransfer({
      operation: 'move',
      sources: [sourceOf(from, entry)],
      target: from,
      name,
      on_conflict: 'fail',
    })
    const tell = async () => {
      const later = await whenEnded(engine, started.id, aWhile)
      if (later !== null && later.files.done > 0) onRenamed()
    }
    void tell()
    const ended = await whenEnded(engine, started.id, patience)
    if (ended !== null && ended.files.failed > 0) {
      const failure = await failureOf(engine, started.id).catch(() => null)
      if (failure?.code === 'exists') {
        // Nothing has happened, and the dialog says why. The list of transfers need not say it too.
        await engine.removeTransfer(started.id).catch(() => {})
        throw fromPayload(failure)
      }
    }
    addLine({ started: [started], leftOut: '' })
  }

  /** Makes a folder. It throws if that did not work. */
  const makeFolder = (place: Location, name: string): Promise<Entry> =>
    engine.client.createFolder(place.connection, { path: pathIn(place, name) })

  /** Brings back what some transfers have put into the trash. */
  const putBack = async (ids: readonly string[]): Promise<void> => {
    await inTurn(wishBack(ids), async () => {
      const started: Transfer[] = []
      try {
        for (const { id, in_trash: count } of known(ids)) {
          if (count > 0) started.push(await engine.restoreTransfer(id))
        }
        forget(({ started: each }) => each.some(({ id }) => ids.includes(id)))
      } catch (err) {
        const error = toEngineError(err)
        const verb = { past: 'put back', subject: 'Putting back' }
        toast({ text: failureText(error, verb, started), tone: 'danger', ...showBlocking(error) })
      }
      if (started.length > 0) addLine({ started, leftOut: '' })
    })
  }

  const remember = (operation: Undoable['operation'], started: readonly Transfer[], turn: Promise<EngineError | null>) => {
    const settle = async () => {
      const error = await turn
      wish.lost = error !== null && isUnsure(error)
      // It was refused as a whole.
      if (started.length === 0 && !wish.lost) forget((each) => each === wish)
    }
    const wish: Undoable = { operation, started, asked: settle(), lost: false, undoing: false }
    undoable.current = [...undoable.current, wish]
  }
  const forget = (isOver: (wish: Undoable) => boolean) => {
    undoable.current = undoable.current.filter((each) => !isOver(each))
  }

  /** Whether something of it was in the trash, or can still get there. */
  const canUndo = ({ operation, started, lost, undoing }: Undoable): boolean => {
    if (undoing) return false
    const now = known(idsOf(started))
    const hasDone = ({ in_trash: inTrash, files }: Transfer) =>
      operation === 'copy' ? files.replaced > 0 : inTrash > 0 || files.done > 0
    return lost || now.length < started.length || started.length === 0 || now.some((one) => hasDone(one) || !hasEnded(one))
  }

  /**
   * Brings back what was deleted here last, and never something older in the place of what was done last. A copy that
   * has replaced files stays the last thing until something else is deleted: whoever presses the key once more
   * has not read the answer, or hopes for another one.
   */
  const undo = async (): Promise<void> => {
    const last = undoable.current.findLast((each) => (each.undoing && each.operation === 'copy') || canUndo(each))
    if (!last || last.undoing) return
    last.undoing = true
    await last.asked
    await takeBack(last)
    last.undoing = false
  }

  /** Says why a copy that can have replaced files is not undone. `now` are its transfers that are still in the list. */
  const explainCopy = ({ started, lost }: Undoable, now: readonly Transfer[]) => {
    const replaced = now.some(({ files }) => files.replaced > 0)
    if (!replaced && !lost && now.length === started.length) {
      toast({ text: 'The last copy has replaced nothing, so there is nothing to put back.', tone: 'danger' })
      return
    }
    const why = lost ? 'The answer to the last copy was lost.' : 'The last copy is not in the list of transfers any more.'
    const text = replaced
      ? 'A copy that has replaced files cannot be undone in one step. The old versions went to the trash, and what is still there can be put back one by one.'
      : `Nothing was put back. ${why} If it has replaced files, the old versions went to the trash.`
    const place = oldVersionsOf(started[0] ?? { target: null })
    toast({ text, tone: 'danger', action: { label: 'Old versions', to: place.connection ?? '', onSelect: () => navigate('trash', place) } })
  }

  const takeBack = async (deletion: Undoable): Promise<void> => {
    const ids = idsOf(deletion.started)
    for (const { id } of known(ids)) await whenEnded(engine, id, patience)
    const now = known(ids)
    const isCopy = deletion.operation === 'copy'
    const open = now.find((transfer) => !hasEnded(transfer))
    if (open) {
      const text = `Nothing was put back, because the ${isCopy ? 'copy' : 'deletion'} has not ended yet. You can cancel it.`
      toast({ text, tone: 'danger', action: { label: 'Show it', to: open.id, onSelect: () => navigate('transfers', { id: open.id }) } })
      return
    }
    if (isCopy) {
      // Otherwise the engine has refused it, and the user knows.
      if (ids.length > 0 || deletion.lost) explainCopy(deletion, now)
      return
    }
    if (deletion.lost || now.length < ids.length) {
      // Nothing here knows what it has in the trash, but the trash does.
      forget((each) => each === deletion)
      const text = deletion.lost
        ? 'The answer to the last deletion was lost. If it has happened, you can put everything back from the trash.'
        : 'The last deletion is not in the list of transfers any more. You can put everything back from the trash.'
      toast({ text, tone: 'danger', action: { label: 'Open the trash', to: 'trash', onSelect: () => navigate('trash', {}) } })
    } else if (now.length > 0 && now.every((one) => one.in_trash === 0)) {
      // Whoever has put it back or deleted it for good knows it. The one before is another wish.
      forget((each) => each === deletion)
      const text = now.some(({ files }) => files.done > 0)
        ? 'Nothing of the last deletion is left to put back. It is back already, or it was deleted for good.'
        : 'The last deletion has taken nothing away, so there is nothing to put back.'
      toast({ text, tone: 'danger' })
      return
    }
    if (now.length > 0) await putBack(ids)
  }

  return {
    lines,
    hide,
    run,
    rename,
    makeFolder,
    putBack,
    undo,
    /** Whether the engine has not answered to this yet. */
    isAsked: (...wish: Parameters<typeof wishFor>) => wishes.size > 0 && wishes.has(wishFor(...wish)),
    isPuttingBack: (ids: readonly string[]) => wishes.has(wishBack(ids)),
  }
}

/**
 * Why something was refused, and what is true about the part of it that has started before. `name` is
 * that of the only thing that it was about.
 */
function failureText(error: EngineError, verb: { past: string; subject: string }, started: readonly Transfer[], name?: string): string {
  const { past, subject } = verb
  const entries = started.reduce((sum, { sources }) => sum + sources.length, 0)
  const some = `Only the first ${formatCount(entries)} entries are being ${past}.`
  if (error.code === 'in_use') {
    if (name !== undefined) return `"${visibleText(name)}" was not ${past}: another transfer still works with it.`
    return `${entries > 0 ? some : `Nothing was ${past}.`} Another transfer still works with some of them.`
  }
  const unsure = isUnsure(error)
  return [
    entries > 0 ? some : !unsure && `Nothing was ${past}.`,
    `${errorTitle(error)}. ${sentence(error.message)}`,
    unsure && `${subject} may have started all the same, so look at the transfers before you try again.`,
  ]
    .filter(Boolean)
    .join(' ')
}
