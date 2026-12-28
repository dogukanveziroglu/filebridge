import { type ReactNode, useEffect, useRef, useState } from 'react'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { toast, toastError } from '../../components/Toast'
import { type EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useChanges, useConnections, useEngine } from '../../engine/hooks'
import type { Change } from '../../engine/types'
import { formatCount } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { baseName } from '../transfers/words'
import { ElsewhereDialog, FolderQuestion, GiveUpQuestion, PartQuestion, SaveDialog } from './dialogs'
import { type Asked, Line } from './Line'
import styles from './Unsent.module.css'
import { deletedText, goneText, type Group, groupNotes, groupsOf, groupTitles } from './words'

/** More of them would make the page slow, and the others follow as soon as these are gone. */
const most = 100

const order: readonly Group[] = ['yours', 'waiting', 'deleted']

const dialogs = { part: PartQuestion, folder: FolderQuestion, elsewhere: ElsewhereDialog, save: SaveDialog, giveUp: GiveUpQuestion }

/** The files that programs have saved in a folder of this computer and that are not at their server yet. */
export function UnsentScreen() {
  const engine = useEngine()
  const { data, error } = useChanges()
  const connections = useConnections().data ?? []
  const groups = groupsOf(data ?? [])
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
      {data === null && !error && <Loading>Reading the list…</Loading>}
      {data && order.every((group) => groups[group].length === 0) && (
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
  if (changes.length === 0) return null
  return (
    <section className={styles['group']}>
      <h2>
        {title} <span className={styles['muted']}>{formatCount(changes.length)}</span>
      </h2>
      {note && <p className={styles['muted']}>{note}</p>}
      <ul aria-label={title}>{changes.slice(0, most).map(children)}</ul>
      {changes.length > most && <p className={styles['muted']}>And {formatCount(changes.length - most)} more, which follow when these are gone.</p>}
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
