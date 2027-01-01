import { useRef, useState } from 'react'
import { showBlocking } from '../../app/blocked'
import { navigate } from '../../app/router'
import { toast } from '../../components/Toast'
import { failureOf, whenEnded } from '../../engine/ended'
import { type EngineError, errorTitle, fromPayload, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { canBeRenamed } from '../../engine/lens'
import { needsUser } from '../../engine/store'
import type { Connection, Entry, Location, NewTransfer, Transfer } from '../../engine/types'
import { plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { pastOf, usePastQuestion } from '../encrypted/PastQuestion'
import { readsOnly } from '../encrypted/words'
import { hasEnded, isAtOriginals, isBeingFinished, isReplacing, isTooEarly, oldVersionsOf, unsettledOf } from '../transfers/words'
import { mustBeSame } from './moved'
import { pathIn, placeText, stepsTo } from './place'
import { clashOf, leftOutText, type Picked, refusal, requestsFor, sourceOf, type Task, verbs } from './requests'
import type { Row } from './rows'
import { useSizeQuestion } from './SizeQuestion'

/** What has become of one wish of the user: its transfers, and what is in none of them, in words. */
export interface Started {
  started: readonly Transfer[]
  leftOut: string
  /** What can be missing without anybody knowing. */
  note?: string
  /** If it puts back the originals of a move, where their copies are. They stay there. */
  copies?: Location | undefined
}

/**
 * Something that the key for undoing is about: a deletion, a move, or a copy that can have replaced files. Of the
 * last one, and of a move within one connection, it only says why it does not undo them. It is there from the click
 * on: whoever sees a slip at once is faster than the engine.
 */
interface Undoable {
  /** A move is "away" if it copies, which it mostly does to another connection. Only then the originals are in the trash. */
  operation: 'delete' | 'copy' | 'move' | 'away'
  /** Its transfers. More of them can come until `asked` has settled. */
  started: readonly Transfer[]
  asked: Promise<void>
  /** An answer has not arrived, so there can be a transfer that is not in `started`. */
  lost: boolean
  undoing: boolean
}

/** What has become of a wish: whether all of it is on its way, and the rows that are. */
interface Begun {
  isWhole: boolean
  rows: readonly Row[]
}
const nothingBegun: Begun = { isWhole: false, rows: [] }

/** Longer than a server needs for a new name, and shorter than the patience in front of a dialog. */
const patience = 3_000
/** Later than that, nobody waits for a row with a new name any more. */
const aWhile = 60_000

const findUnsettled = (transfers: readonly Transfer[]) => transfers.map(unsettledOf).find((text) => text !== null) ?? null
const idsOf = (transfers: readonly Transfer[]) => transfers.map(({ id }) => id)

/** The same wish has the same text: what to do, with which rows, and where they go. */
const wishFor = ({ from, rows }: Picked, { operation, target }: { operation: string; target?: Location | null }): string =>
  [operation, placeText(from), target ? placeText(target) : '', ...rows.map(({ key }) => key)].join('\0')
/** The key and the button have the same transfers in another order. */
const wishBack = (ids: readonly string[]) => `restore ${ids.toSorted().join()}`

/**
 * Everything that the Files screen can start, and the lines that tell of it. Only what an object store
 * would have to copy, and what would not be encrypted in an encrypted folder, asks a `question` first, and all of it says what it
 * could not do. `onOpen` shows an encrypted folder in place of the one that was the target.
 */
export function useTasks(onOpen: (encrypted: Connection, target: Location) => void) {
  const engine = useEngine()
  const [lines, setLines] = useState<readonly Started[]>([])
  // The wishes that have no answer yet. The keys need to know at once, the buttons when they are drawn.
  const asked = useRef(new Set<string>())
  const [wishes, setWishes] = useState<ReadonlySet<string>>(new Set())
  const queue = useRef<Promise<unknown>>(Promise.resolve())
  /** The last one is at the end. */
  const undoable = useRef<readonly Undoable[]>([])
  /** The line whose question is open. */
  const held = useRef<Started | null>(null)
  const { ask, question } = useSizeQuestion()
  const past = usePastQuestion()

  /** Those of some transfers that are still in the list, as they are now. */
  const known = (ids: readonly string[]): Transfer[] =>
    engine.getState().transfers.data?.filter(({ id }) => ids.includes(id)) ?? []
  const whyFailed = (error: EngineError, verb: { past: string; subject: string }, started: readonly Transfer[], name?: string, wasAsked = true) =>
    failureText(error, verb, started, name, wasAsked, engine.getState().connections.data)
  const isRunning = ({ started }: Started) => known(idsOf(started)).some((transfer) => !hasEnded(transfer))

  /** The new line comes first, where there is always room for it. Of the others, those stay that have not ended or ask something. */
  const addLine = (line: Started) => setLines((all) => [line, ...all.filter((each) => isRunning(each) || each === held.current)])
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

  /** The result throws if one of the connections leads somewhere else by then. */
  const lookAt = (places: readonly (Location | null)[]): (() => void) => {
    const { data: before } = engine.getState().connections
    return () => {
      for (const place of places) if (place) mustBeSame(place.connection, before, engine.getState().connections.data)
    }
  }

  /** Starts a copy, a move or a delete. The result says whether all of it has started, and with which rows. */
  const run = async (picked: Picked, task: Task): Promise<Begun> => {
    const all = engine.getState().connections.data
    // Keys, a paste or a drop can start the same thing without touching a button.
    const from = task.operation === 'copy' && task.target ? undefined : readsOnly(picked.from, all)
    const to = task.operation === 'delete' ? undefined : readsOnly(task.target, all)
    const refused = from ?? to ?? refusal(picked, task)
    if (refused !== null) {
      toast({ text: refused, tone: 'danger' })
      return nothingBegun
    }
    const started: Transfer[] = []
    const wanted = requestsFor(picked, task)
    const clash = clashOf(wanted.requests)
    if (clash !== null) {
      toast({ text: clash, tone: 'danger' })
      return nothingBegun
    }
    // It can wait for others or for an answer, and is only about what the user has seen.
    const look = lookAt([picked.from, 'target' in task ? task.target : null])
    const turn = inTurn(wishFor(picked, task), () => start(picked, task, wanted, started, look))
    if (turn === null) return nothingBegun
    if (task.operation === 'delete') remember('delete', started, turn)
    else if (task.operation === 'move') remember(task.target.connection === picked.from.connection ? 'move' : 'away', started, turn)
    else if (wanted.requests.some(({ on_conflict: rule }) => rule && isReplacing({ operation: 'copy', on_conflict: rule }))) remember('copy', started, turn)
    if ((await turn) === null && started.length > 0 && started.length === wanted.requests.length) return { isWhole: true, rows: picked.rows }
    const paths = new Set(started.flatMap(({ sources }) => sources.map(({ path }) => path)))
    return { isWhole: false, rows: picked.rows.filter(({ entry }) => stepsTo(entry.path).some((step) => paths.has(step))) }
  }

  /** Adds the transfers to `started` as they come, and returns the error that has ended it. */
  const start = async (picked: Picked, task: Task, { requests, leftOut: rows }: ReturnType<typeof requestsFor>, started: Transfer[], look: () => void): Promise<EngineError | null> => {
    let leftOut = leftOutText(rows, task.operation)
    const name = picked.rows.length === 1 ? picked.rows[0]?.entry.name : undefined
    try {
      look()
      if (!(await mayBegin(picked, task))) return null
    } catch (err) {
      const why = toEngineError(err)
      toast({ text: whyFailed(why, verbs[task.operation], [], name, false), tone: 'danger', ...showBlocking(why) })
      return null
    }
    let error: EngineError | null = null
    try {
      let isStopped = false
      const agreed = new Set<string>()
      for (const request of requests) {
        look()
        // One after the other, because each of them can be the one that fails.
        const transfer = await startOrAsk(request, agreed, look)
        isStopped = transfer === null
        if (transfer === null) break
        started.push(transfer)
      }
      const folders = new Set(requests.map(({ target }) => target && placeText(target))).size
      // Whoever has said no knows it.
      if (isStopped) leftOut = ''
      else if (folders > 1) toast({ text: `These are in ${folders} folders, and each of them has a transfer of its own.` })
      // What is in the target already gets a second copy, by a transfer of its own.
      else if (requests.length > new Set(requests.map(({ on_conflict: rule }) => rule)).size) toast({ text: `This is a lot, so it became ${requests.length} transfers.` })
      if (leftOut !== '') toast({ text: leftOut, tone: 'danger' })
    } catch (err) {
      error = toEngineError(err)
      toast({ text: whyFailed(error, verbs[task.operation], started, name), tone: 'danger', ...showBlocking(error) })
    }
    if (started.length > 0) addLine({ started, leftOut })
    return error
  }

  /**
   * Starts a transfer. If it would go into an encrypted folder as it is, the user decides, and null means that nothing shall happen. A yes
   * is `agreed` for this folder and this wish, and for nothing else.
   */
  const startOrAsk = async (request: NewTransfer, agreed: Set<string>, look: () => void): Promise<Transfer | null> => {
    try {
      return await engine.startTransfer(request)
    } catch (err) {
      const { target, operation } = request
      const encrypted = pastOf(toEngineError(err), engine.getState().connections.data)
      if (!encrypted || !target) throw err
      const answer = agreed.has(encrypted.id) ? 'plain' : await past.ask(encrypted, operation === 'move' ? 'move' : 'copy')
      if (answer === 'open') onOpen(encrypted, target)
      if (answer !== 'plain') return null
      look() // the answer is only about the folder that the question has named
      agreed.add(encrypted.id)
      return engine.startTransfer({ ...request, unencrypted: true })
    }
  }

  /** Asks the user where that is needed. The store itself copies only what it could also give a new name. */
  const mayBegin = async (picked: Picked, task: Task): Promise<boolean> => {
    if (task.operation === 'copy') return true
    const connections = engine.getState().connections.data ?? []
    const isAway = task.operation === 'move' && !picked.rows.some(({ entry }) => canBeRenamed({ ...picked.from, path: entry.path }, task.target, connections))
    return isAway || ask(picked, task.operation)
  }

  /**
   * Gives something a new name. It throws if the name is taken, so that the user can type another one.
   * `onRenamed` can come later, because the result does not wait for a slow server. If the user does not
   * want it after all, it throws an AbortError, and nothing has happened.
   */
  const rename = async (from: Location, row: Row, name: string, onRenamed: () => void): Promise<void> => {
    const { entry } = row
    const look = lookAt([from])
    if (!(await ask({ from, rows: [row] }, 'rename'))) throw new DOMException('the user has said no', 'AbortError')
    look()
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

  /** Makes a folder or an empty file. It throws if that did not work. */
  const make = (kind: 'folder' | 'file', place: Location, name: string): Promise<Entry> => {
    const what = { path: pathIn(place, name) }
    return kind === 'folder' ? engine.client.createFolder(place.connection, what) : engine.client.createFile(place.connection, what)
  }

  /** Tells of a transfer that somebody else has started here: the one with the files that this page has handed over. */
  const adopt = (transfer: Transfer, leftOut: string, note: string): void => {
    addLine({ started: [transfer], leftOut, note })
    // The line goes with the next one, and what is missing has to be read before that.
    if (leftOut !== '') toast({ text: leftOut, tone: 'danger' })
    if (isReplacing(transfer)) remember('copy', [transfer], Promise.resolve(null))
  }

  /** Brings back what some transfers have put into the trash. */
  const putBack = async (ids: readonly string[]): Promise<void> => {
    await inTurn(wishBack(ids), async () => {
      const started: Transfer[] = []
      const [first] = known(ids)
      const copies = first?.originals ? (first.target ?? undefined) : undefined
      const unsettled = findUnsettled(known(ids))
      try {
        for (const { id, in_trash: count } of known(ids)) {
          if (count > 0) started.push(await engine.restoreTransfer(id))
        }
        // What is still on its way into the trash can only come back later, with the same key.
        if (unsettled === null) forget(({ started: each }) => each.some(({ id }) => ids.includes(id)))
        else toast({ text: `Not everything can be put back yet. ${unsettled}`, tone: 'danger' })
      } catch (err) {
        const error = toEngineError(err)
        const verb = { past: 'put back', subject: 'Putting back' }
        toast({ text: whyFailed(error, verb, started), tone: 'danger', ...showBlocking(error) })
      }
      if (started.length > 0) addLine({ started, leftOut: '', copies })
    })
  }

  const remember = (operation: Undoable['operation'], started: readonly Transfer[], turn: Promise<EngineError | null>) => {
    const settle = async () => {
      const error = await turn
      wish.lost = error !== null && isUnsure(error)
      // Only the answer says whether a move copies: two connections can lead to one server, and one to two.
      if (operation === 'move' || operation === 'away') wish.operation = started.length === 0 ? operation : started.some(({ originals }) => originals !== null) ? 'away' : 'move'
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
    // Even if a move has done nothing: whoever presses the key means it, and not a deletion before it.
    if (operation === 'move' || operation === 'away') return true
    const now = known(idsOf(started))
    const hasDone = ({ in_trash: inTrash, files }: Transfer) =>
      operation === 'copy' ? files.replaced > 0 : inTrash > 0 || files.done > 0
    return lost || now.length < started.length || started.length === 0 || now.some((one) => hasDone(one) || !hasEnded(one) || unsettledOf(one) !== null)
  }

  /**
   * Brings back what was deleted here last, and never something older in the place of what was done last. A copy that
   * has replaced files, or a move within one connection, stays the last thing until something else is done: whoever
   * presses the key once more has not read the answer, or hopes for another one.
   */
  const undo = async (): Promise<void> => {
    // Two deletions come back with two presses. Everything else has only an answer, or can take long.
    const last = undoable.current.findLast((each) => (each.undoing && each.operation !== 'delete') || canUndo(each))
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
    if (deletion.operation === 'move') {
      // Otherwise the engine has refused it, and the user knows.
      if (ids.length > 0 || deletion.lost) {
        toast({ text: 'This key does not take back a move on one server. Move it back yourself.', tone: 'danger' })
      }
      return
    }
    const what = { delete: 'deletion', copy: 'copy', away: 'move' }[deletion.operation]
    // A move that still copies does not end in a moment.
    for (const each of known(ids)) if (each.originals === null || isAtOriginals(each)) await whenEnded(engine, each.id, patience)
    const now = known(ids)
    const isCopy = deletion.operation === 'copy'
    const open = now.find((transfer) => !hasEnded(transfer))
    if (open) {
      // One that does not go on by itself never ends if somebody only waits for it.
      const first = open.state === 'paused' ? 'resume it' : needsUser(open) ? 'see what it needs from you' : 'wait'
      const next = isBeingFinished(open) ? `It cannot be cancelled any more, so ${first}, and press the key again when it has ended.` : 'You can cancel it.'
      const text = `Nothing was put back, because the ${what} has not ended yet. ${next}`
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
        ? `The answer to the last ${what} was lost. If it has happened, you can put everything back from the trash.`
        : `The last ${what} is not in the list of transfers any more. You can put everything back from the trash.`
      toast({ text, tone: 'danger', action: { label: 'Open the trash', to: 'trash', onSelect: () => navigate('trash', {}) } })
    } else if (now.length > 0 && (now.some(isTooEarly) || now.every((one) => one.in_trash === 0))) {
      const first = now.find(isTooEarly) ?? now.find((one) => unsettledOf(one) !== null)
      if (first) {
        // It stays the last thing. The next press must not bring back something older in its place.
        const text = `Nothing was put back. ${unsettledOf(first)}${isTooEarly(first) ? ' Press the key again when that has ended.' : ''}`
        toast({ text, tone: 'danger', action: { label: 'Show it', to: first.id, onSelect: () => navigate('transfers', { id: first.id }) } })
        return
      }
      // Whoever has put it back or deleted it for good knows it. The one before is another wish.
      forget((each) => each === deletion)
      const text =
        deletion.operation === 'away'
          ? 'Nothing of the last move is left to put back.'
          : now.some(({ files }) => files.done > 0)
            ? 'Nothing of the last deletion is left to put back. It is back already, or it was deleted for good.'
            : 'The last deletion has taken nothing away, so there is nothing to put back.'
      toast({ text, tone: 'danger' })
      return
    }
    if (now.length > 0) await putBack(ids)
  }

  return {
    lines,
    /** The dialog that asks before something large, or before something goes into an encrypted folder as it is, or null. */
    question: question ?? past.question,
    hide,
    /** Keeps a line as long as it asks something. With null, there is no such line. */
    hold: (line: Started | null) => void (held.current = line),
    run,
    rename,
    make,
    adopt,
    putBack,
    undo,
    /** Whether the engine has not answered to this yet. */
    isAsked: (...wish: Parameters<typeof wishFor>) => wishes.size > 0 && wishes.has(wishFor(...wish)),
    isPuttingBack: (ids: readonly string[]) => wishes.has(wishBack(ids)),
  }
}

/**
 * Why something was refused, and what is true about the part of it that has started before. `name` is
 * that of the only thing that it was about. It is not `asked` if the engine has not got the wish at all.
 */
function failureText(
  error: EngineError,
  verb: { past: string; subject: string },
  started: readonly Transfer[],
  name: string | undefined,
  asked: boolean,
  connections: readonly Connection[] | null,
): string {
  const { past, subject } = verb
  const entries = started.reduce((sum, { sources }) => sum + sources.length, 0)
  const some = `Only ${plural(entries, 'entry', 'entries')} ${entries === 1 ? 'is' : 'are'} being ${past}.`
  // What a program has saved and nobody has sent is no transfer, and the message says what to do.
  if (error.code === 'in_use' && error.details?.changes === undefined) {
    if (name !== undefined) return `"${visibleText(name)}" was not ${past}: another transfer still works with it.`
    return `${entries > 0 ? some : `Nothing was ${past}.`} Another transfer still works with some of them.`
  }
  const unsure = asked && isUnsure(error)
  return [
    entries > 0 ? some : !unsure && `Nothing was ${past}.`,
    `${errorTitle(error, connections)}. ${sentence(error.message)}`,
    unsure && `${subject} may have started all the same, so look at the transfers before you try again.`,
  ]
    .filter(Boolean)
    .join(' ')
}
