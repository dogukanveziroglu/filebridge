import { type ReactNode, useEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { toast, toastError } from '../../components/Toast'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useChanges, useConnections, useEdits, useEngine, useLeftovers } from '../../engine/hooks'
import type { Change } from '../../engine/types'
import { formatCount, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { isUnsentEdit, straysText } from '../files/editWords'
import { baseName } from '../transfers/words'
import { ElsewhereDialog, FolderQuestion, GiveUpQuestion, PartQuestion, SaveDialog } from './dialogs'
import { type Asked, Line } from './Line'
import styles from './Unsent.module.css'
import { deletedText, goneText, type Group, groupNotes, groupsOf, groupTitles, isUnsent } from './words'

/** More of them at once would make the page slow. */
const most = 100

const order: readonly Group[] = ['yours', 'waiting', 'deleted']

const dialogs = { part: PartQuestion, folder: FolderQuestion, elsewhere: ElsewhereDialog, save: SaveDialog, giveUp: GiveUpQuestion }

/** The files that programs have saved in a folder of this computer and that are not at their server yet. */
export function UnsentScreen() {
  const engine = useEngine()
  const { data, error } = useChanges()
  const connections = useConnections().data ?? []
  const groups = groupsOf(data ?? [])
  // In none of the groups. Some are not in this list either: one that found no room on this computer, or that was saved in a copy to read.
  const edits = useEdits()
  const { strays } = useLeftovers()
  const ofEdits = Math.max((data ?? []).filter((each) => each.edit && isUnsent(each)).length, (edits.data ?? []).filter(isUnsentEdit).length)
  // Here and not in its line, because a file can get into another list while the question is open.
  const [asked, setAsked] = useState<Asked | null>(null)
  const change = asked && data?.find(({ id }) => id === asked.id)
  // Those that the user has given up here. The event that one is gone can come before the answer, and is no news then.
  const givenUp = useRef(new Set<string>())
  const giveUp = async (which: Change) => {
    const { id, path } = which
    givenUp.current.add(id)
    try {
      await engine.giveUpChange(which)
    } catch (err) {
      givenUp.current.delete(id)
      // Its question is gone with it, and the user must not think that it was deleted: it can be at the server.
      // Without a list, for example at the end of the session, nobody knows whether it has gone.
      const { data: known } = engine.getState().changes
      if (known !== null && !known.some((each) => each.id === id)) toast({ text: goneText(visibleText(baseName(path))) })
      throw err
    }
  }
  // The last question that has lost its file while it was open, or its sense: a yes would put back what a program has deleted meanwhile.
  const [lost, setLost] = useState<{ id: string; text: string } | null>(null)
  const told = useRef<typeof lost>(null)
  if (asked !== null && data !== null) {
    const isOver = change?.state === 'deleted' && !asked.isDeleted && asked.question !== 'save' && asked.question !== 'giveUp'
    if (!change || isOver) {
      setLost({ id: asked.id, text: isOver ? deletedText(asked.name) : goneText(asked.name) })
      setAsked(null)
    }
  }
  useEffect(() => {
    if (lost === null || told.current === lost) return // this runs again whenever somebody comes back to this screen
    told.current = lost
    if (!givenUp.current.has(lost.id)) toast({ text: lost.text })
  }, [lost])
  const Open = asked && dialogs[asked.question]
  const refused = groups.yours.filter(({ state }) => state === 'failed')
  return (
    <Screen
      title="Not sent yet"
      nextFocus={(near) => near.closest<HTMLElement>('li[tabindex]')}
      actions={refused.length > 1 && <RetryAll changes={refused} />}
    >
      {error && (
        <ErrorPanel error={error} title={data ? 'This list may be out of date' : 'The list could not be read'} onRetry={engine.refresh} />
      )}
      {/* Not beside the other one, which mostly has the same reason. */}
      {!error && edits.error && (
        <ErrorPanel error={edits.error} title={edits.data ? 'The list of the open files may be out of date' : 'The list of the open files could not be read'} onRetry={engine.refresh} />
      )}
      {((data === null && !error) || (edits.data === null && !edits.error)) && <Loading>Reading the list…</Loading>}
      {ofEdits > 0 && (
        <p>
          {plural(ofEdits, 'save')} in {ofEdits === 1 ? 'a file that is' : 'files that are'} open in a program {ofEdits === 1 ? 'is' : 'are'} not at the server yet. What becomes of{' '}
          {ofEdits === 1 ? 'it' : 'them'} is decided below the panes. <a {...linkTo('files', {})}>{ofEdits === 1 ? 'Show it' : 'Show them'}</a>
        </p>
      )}
      {strays.length > 0 && (
        <p>
          {straysText(strays.length)} <a {...linkTo('files', {})}>Show the {strays.length === 1 ? 'folder' : 'folders'}</a>
        </p>
      )}
      {data && !error && edits.data && !edits.error && ofEdits === 0 && strays.length === 0 && order.every((group) => groups[group].length === 0) && (
        <EmptyState icon="ok" title="The servers have everything">
          What a program saves in a folder of a connection is here until its server has it.
        </EmptyState>
      )}
      {order.map((group) => (
        <Files key={group} title={groupTitles[group]} note={groupNotes[group]} changes={groups[group]}>
          {(each) => <Line key={each.id} change={each} connections={connections} onAsk={setAsked} />}
        </Files>
      ))}
      {Open && change && (
        // Another version is another question.
        <Open
          key={`${asked.id} ${asked.question === 'giveUp' && change.version}`}
          {...{ change, connections, giveUp }}
          // An action can end when the user is at another question already.
          onClose={() => setAsked((now) => (now === asked ? null : now))}
        />
      )}
    </Screen>
  )
}

function Files({ title, note, changes, children }: { title: string; note?: string | undefined; changes: readonly Change[]; children: (change: Change) => ReactNode }) {
  const [shown, setShown] = useState(most)
  const list = useRef<HTMLUListElement>(null)
  if (changes.length === 0) return null
  const left = changes.length - shown
  const showMore = () => {
    flushSync(() => setShown(shown + most))
    const next = list.current?.children[shown]
    if (next instanceof HTMLElement) next.focus() // the button can be gone, or far below
  }
  return (
    <section className={styles['group']}>
      <h2>
        {title} <span className={styles['muted']}>{formatCount(changes.length)}</span>
      </h2>
      {note && <p className={styles['muted']}>{note}</p>}
      <ul ref={list} aria-label={title}>
        {changes.slice(0, shown).map(children)}
      </ul>
      {left > 0 && (
        <p className={styles['muted']}>
          And {formatCount(left)} more. <Button onClick={showMore}>Show {left > most ? `${most} more` : 'them too'}</Button>
        </p>
      )}
    </section>
  )
}

/** For example after somebody has made room at the server. What can be only a part of a file has a question of its own. */
function RetryAll({ changes }: { changes: readonly Change[] }) {
  const engine = useEngine()
  const [busy, setBusy] = useState(false)
  const run = async () => {
    setBusy(true)
    let failure: EngineError | null = null
    for (const { id } of changes) {
      // What a program has deleted meanwhile must not come back.
      if (engine.getState().changes.data?.find((each) => each.id === id)?.state !== 'failed') continue
      try {
        await engine.retryChange(id)
      } catch (err) {
        const error = toEngineError(err)
        if (error.code === 'not_found') continue // it was sent meanwhile
        failure ??= error
        if (isUnsure(error)) break // the others would have no answer either
      }
    }
    if (failure) toastError(failure)
    setBusy(false)
  }
  return (
    <Button icon="refresh" busy={busy} onClick={() => void run()}>
      Try all again
    </Button>
  )
}
