import { useEffect, useRef, useState } from 'react'
import { navigate, useQuery } from '../../app/router'
import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Menu, MenuButton, type MenuItem, type Point } from '../../components/Menu'
import { Name } from '../../components/Name'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { Tabs } from '../../components/Tabs'
import { type Column, VirtualList } from '../../components/VirtualList'
import { toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import { isOnlyAWay } from '../../engine/jump'
import type { Connection, Transfer, TrashEntry, TrashTotals } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { formatBytes, formatCount, formatTime } from '../../lib/format'
import { keysText } from '../../lib/keys'
import { visibleText } from '../../lib/text'
import { baseName, connectionName, isTooEarly, parentOf, placeName } from '../transfers/words'
import { EntryDialog } from './EntryDialog'
import { Erasures } from './Erasures'
import { hasNews, readIn, withNews } from './news'
import { EraseQuestion, ForgetQuestion } from './questions'
import styles from './Trash.module.css'
import { otherTab, type Tab, tabNamed, tabs, type TrashView, useTrash } from './useTrash'
import { useWork } from './useWork'
import { canComeBack, emptyTitle, isBusy, isMissing, limitsFor, limitsText, movesOf, noteOf, numbersOf, tabWords, tooEarly, warningsOf, whatCanStay, whatIsEmptied, whatIsSaid, whereTheyWere } from './words'

/** The last row while more follows. It reads the next page when it comes into sight. */
interface MoreRow {
  id: string
  more: () => void
}
interface EntryRow {
  id: string
  entry: TrashEntry
  /** The folder that it was in, with the connection. */
  folder: string
}
type Row = EntryRow | MoreRow

const isMore = (row: Row): row is MoreRow => 'more' in row
const keyOf = (row: Row) => row.id
const textOf = (row: Row) => (isMore(row) ? '' : baseName(row.entry.path))
const none: ReadonlySet<string> = new Set()

const columns: readonly Column<Row>[] = [
  {
    id: 'name',
    title: 'Name',
    width: 'minmax(120px, 1fr)',
    render: (row) =>
      isMore(row) ? (
        <More load={row.more} />
      ) : (
        <>
          <Icon name={row.entry.kind ?? 'file'} className={cx(row.entry.kind !== 'folder' && styles['quiet'])} />
          <Name>{textOf(row)}</Name>
          {row.entry.kind === 'folder' && <span className="visually-hidden">, folder</span>}
          <EntryNote entry={row.entry} />
        </>
      ),
  },
  { id: 'folder', title: 'Was in', width: 'minmax(110px, 1.2fr)', from: 320, render: (row) => !isMore(row) && <Quiet>{row.folder}</Quiet> },
  { id: 'time', title: 'Since', width: '136px', from: 560, render: (row) => !isMore(row) && <Quiet>{formatTime(row.entry.deleted_at)}</Quiet> },
  {
    id: 'size',
    title: 'Size',
    width: '84px',
    align: 'end',
    from: 460,
    // Of a folder, only the originals of a move were counted, and what is in an object store.
    render: (row) => !isMore(row) && (row.entry.kind === 'file' || row.entry.size !== null) && formatBytes(row.entry.size),
  },
]

/** What is special about an entry. A narrow window has room for its icon only. */
function EntryNote({ entry }: { entry: TrashEntry }) {
  const note = noteOf(entry, useConnections().data)
  if (note === null) return null
  return (
    <span className={cx(styles['note'], styles[note.tone])} data-tip={`${note.text}. ${note.tip}.`}>
      <Icon name={note.icon} />
      <span className="visually-hidden">, </span>
      <span className={styles['noteText']}>{note.text}</span>
    </span>
  )
}

function Quiet({ children }: { children: string }) {
  return (
    <span className={styles['quiet']}>
      <Name>{children}</Name>
    </span>
  )
}

function More({ load }: { load: () => void }) {
  useEffect(() => load(), [load])
  return <span className={styles['quiet']}>Reading more…</span>
}

/**
 * What the user is asked. It has everything that the answer is about, because the page behind it can go on to
 * another connection, with the back button of the browser. `round` counts how often something about that has changed
 * since: what was said before is another question.
 */
type Question = { round: number } & (
  /**
   * `inside` is what was found to be new inside of the chosen entries. The user has to read of it, but has not chosen it.
   * `asOf` is the list of the page that is older than the question. `isNewer` says that something is there by now that was not
   * there when the question began.
   */
  | { about: 'chosen'; entries: readonly TrashEntry[]; inside: readonly TrashEntry[]; asOf: readonly TrashEntry[] | null; isNewer: boolean }
  /** `others` is what the other tab has. */
  | { about: 'all'; connection: string | null; tab: Tab; totals: TrashTotals; others: number | null }
  /** `others` is the connection that has more entries that are missing, with null for all of them. */
  | { about: 'list'; entries: readonly TrashEntry[]; others: string | null | undefined }
)

/**
 * Everything that was deleted with filebridge and is still there, the newest first, and in a tab of its own the
 * old versions of files that copies have replaced: an update can put thousands of them here every night. All
 * of it can be put back or deleted for good. The address "/trash?connection=ID&show=replaced" shows the old
 * versions of one connection.
 */
export function TrashScreen() {
  const query = useQuery('trash')
  const connection = query.get('connection')
  const tab = tabNamed(query.get('show'))
  const { client } = useEngine()
  const { data: connections } = useConnections()
  const { data: transfers } = useTransfers()
  const moves = transfers?.filter(({ originals }) => originals !== null) ?? []
  const trash = useTrash(connection, tab)
  const { present, putBack, erase } = useWork(trash.retry)
  const view = { ...trash, items: trash.items?.map((entry) => present(entry, trash.since)) ?? null }
  // The selection ends when the user goes to another list: back in this one, nobody may think of it any more.
  const place = `${tab} ${connection ?? ''}`
  const [selection, setSelection] = useState({ place, keys: none })
  if (selection.place !== place) setSelection({ place, keys: none })
  const selected = selection.place === place ? selection.keys : none
  // What a transfer works with already is not asked for twice.
  const chosen = view.items?.filter((entry) => selected.has(entry.id) && !isBusy(entry)) ?? []
  // The engine refuses these as long as it is not done with their transfer.
  const early = new Set(transfers?.filter(isTooEarly).map(({ id }) => id))
  const canReturn = (entry: TrashEntry) => canComeBack(entry) && !early.has(entry.transfer)
  const whole = chosen.filter(canReturn)
  const isEarly = whole.length === 0 && chosen.some(canComeBack)
  const restore = (entries: readonly TrashEntry[]) => void putBack(entries)
  const [question, setQuestion] = useState<Question | null>(null)
  // While a question is open, somebody else can find out more about its things, and that has to be in it before a yes.
  if (question !== null && question.about !== 'all' && (question.about === 'list' || question.asOf !== trash.items)) {
    const known = new Map(view.items?.map((entry) => [entry.id, entry]))
    const asNow = (old: TrashEntry) => {
      const now = known.get(old.id)
      return now === undefined || isBusy(now) || whatIsSaid(now) === whatIsSaid(old) ? old : now
    }
    const isOld = (old: TrashEntry) => asNow(old) !== old
    const { entries } = question
    const next = question.about === 'list' ? question : { ...question, inside: question.inside.map(asNow), isNewer: true }
    if (entries.some(isOld) || (question.about === 'chosen' && question.inside.some(isOld))) {
      setQuestion({ ...next, entries: entries.map(asNow), round: question.round + 1 })
    }
  }
  const list = useRef<HTMLDivElement>(null)
  const grid = () => list.current?.querySelector<HTMLElement>('[role="grid"]')

  /** What stays if a whole list goes. The page behind the question can have another one by now, or only the first part of it. */
  const staysOf = ({ connection: of, tab: which }: Question & { about: 'all' }) => {
    const items = of === connection && which === tab ? view.items : null
    // In an object store, only a run of a job replaces something, and that can be behind the first page.
    const canHaveCopies = connections?.some(({ id, counts }) => counts && (of === null || id === of)) ?? true
    return whatCanStay(items ?? [], (items === null || view.more) && canHaveCopies)
  }
  const all = 'All connections'
  const label = connection === null ? all : connectionName(connection, connections)
  const totals = view.head
  const empty = async (old: Question & { about: 'all' }) => {
    const { connection: of, totals: { seen } } = old
    const replaced = old.tab === 'replaced'
    try {
      await erase({ all: { ...(of !== null && { connection: of }), replaced, seen } })
      return true
    } catch (err) {
      if (toEngineError(err).code !== 'changed') throw err
      // Nothing has happened, and the user has to see the new numbers first.
      // If they cannot be read, the refusal counts and not that error.
      const { totals: now } = await client.trash({ connection: of, replaced }).catch(() => ({ totals: null }))
      if (now === null) throw err
      setQuestion({ ...old, totals: now, round: old.round + 1 })
      return false
    }
  }
  const eraseChosen = async (old: Question & { about: 'chosen' }) => {
    const { entries, inside } = old
    const marks = readIn([...entries, ...inside])
    try {
      await erase({ ids: entries.map(({ id }) => id), holds: Object.fromEntries(entries.map(({ id, holds }) => [id, holds])), marks })
      return true
    } catch (err) {
      if (toEngineError(err).code !== 'changed') throw err
      // Nothing has happened. If the reason is something new in these things, the user has to read of it first.
      const now = await withNews(client, entries).catch(() => null)
      const isUnread = (entry: TrashEntry) => hasNews(entry) && entry.mark !== marks[entry.id]
      const unread = now === null ? [] : [...now.entries, ...now.inside].filter(isUnread)
      if (now === null || unread.length === 0) throw err
      // The page does not say what is inside of a chosen thing, so what is new to the user there can be old.
      const isNewer = unread.some(({ id }) => id in marks || entries.some((entry) => entry.id === id))
      // The page can be older than that until it has read its list again.
      setQuestion({ ...old, ...now, asOf: trash.items, isNewer, round: old.round + 1 })
      return false
    }
  }
  const askToErase = (entries: readonly TrashEntry[]) => setQuestion({ about: 'chosen', entries, inside: [], asOf: null, isNewer: false, round: 0 })
  const askToForget = (entries: readonly TrashEntry[]) => {
    const own = new Set(entries.map(({ id }) => id))
    const isAnother = (entry: TrashEntry) => isMissing(entry) && !own.has(entry.id)
    setQuestion({ about: 'list', entries, others: view.more || view.items?.some(isAnother) ? connection : undefined, round: 0 })
  }
  return (
    <Screen
      title="Trash"
      nextFocus={grid}
      actions={
        <>
          <MenuButton
            label={visibleText(label)}
            items={[
              { label: all, checked: connection === null, onSelect: () => show(null, tab) },
              'separator',
              ...(connections ?? []).filter((each) => !isOnlyAWay(each)).map((each) => ({
                label: visibleText(each.label),
                checked: each.id === connection,
                onSelect: () => show(each.id, tab),
              })),
            ]}
          />
          <Button
            icon="putBack"
            {...(whole.length > 0 && { variant: 'primary' as const })}
            disabled={whole.length === 0 && !isEarly}
            off={isEarly ? tooEarly : undefined}
            data-tip={tab === 'deleted' ? keysText('Ctrl+Enter') : `${keysText('Ctrl+Enter')}. If its name is taken, an old version gets another one`}
            onClick={() => {
              // The button cannot be used without a selection, and would lose the focus with it.
              grid()?.focus()
              restore(whole)
            }}
          >
            Put back
          </Button>
          {/* Away from the first button, and always in the same order. */}
          <div className={styles['forGood']}>
            <Button
              icon="trash"
              disabled={chosen.length === 0}
              data-tip={keysText('Del')}
              onClick={() => {
                grid()?.focus()
                askToErase(chosen)
              }}
            >
              Delete for good
            </Button>
            <Button
              disabled={totals === null}
              off={totals?.things === 0 ? nothingToEmpty(tab, totals) : undefined}
              className={styles['empty']}
              onClick={() => totals && setQuestion({ about: 'all', connection, tab, totals, others: view.counts[otherTab(tab)], round: 0 })}
            >
              <Name>{connection === null ? tabWords[tab].empty : `${tabWords[tab].empty} of "${label}"`}</Name>
            </Button>
          </div>
        </>
      }
    >
      <div ref={list} className={styles['list']}>
        <Tabs
          label="What is in the trash"
          tabs={tabs.map((id) => {
            const count = view.counts[id]
            return { id, label: tabWords[id].label, ...(count !== null && { extra: formatCount(count) }) }
          })}
          value={tab}
          onChange={(next) => show(connection, next)}
        >
          <Entries
            // Another connection is another list, which begins at its top.
            key={place}
            tab={tab}
            view={view}
            connections={connections}
            place={connection === null ? null : label}
            selected={selected}
            chosen={chosen}
            canReturn={canReturn}
            onSelect={(keys) => setSelection({ place, keys })}
            onPutBack={restore}
            onErase={askToErase}
            onForget={askToForget}
          />
        </Tabs>
        <Erasures connection={connection} />
      </div>
      {question?.about === 'all' && (
        <EraseQuestion
          // Other numbers are another question, which begins at the button that deletes nothing.
          key={question.round}
          about={whatIsEmptied(
            question.tab,
            question.connection === null ? 'all connections' : `"${connectionName(question.connection, connections)}"`,
            question.others,
            question.totals.holds,
          )}
          stays={staysOf(question)}
          numbers={question.totals}
          warnings={question.tab === 'deleted' ? warningsOf(moves.filter((move) => move.in_trash > 0 && isFrom(move, question.connection))) : []}
          hasChanged={question.round > 0}
          onConfirm={() => empty(question)}
          onClose={() => setQuestion(null)}
        />
      )}
      {question?.about === 'chosen' && (
        <EraseQuestion
          key={question.round}
          chosen={question.entries}
          inside={question.inside}
          about={whereTheyWere(question.entries, connections)}
          limits={limitsText(limitsFor(question.entries, connections))}
          stays={whatCanStay(question.entries)}
          numbers={numbersOf(question.entries)}
          warnings={warningsOf(movesOf(moves, question.entries), question.entries)}
          // The reason can be the same as before, and only the file another one.
          hasChanged={question.isNewer}
          // Nothing goes that these numbers do not have, or that somebody has to look at without having heard of it.
          onConfirm={() => eraseChosen(question)}
          onClose={() => setQuestion(null)}
        />
      )}
      {question?.about === 'list' && (
        <ForgetQuestion
          key={question.round}
          entries={question.entries}
          connections={connections}
          others={question.others}
          onAnswered={trash.retry}
          onClose={() => setQuestion(null)}
        />
      )}
    </Screen>
  )
}

function nothingToEmpty(tab: Tab, { left }: TrashTotals): string {
  return left === 0 ? tabWords[tab].nothing : 'Other transfers work with what is in the trash, nobody knows whether all of it is there, or you have to look at it first'
}

const isFrom = ({ sources }: Transfer, connection: string | null) => connection === null || sources.some((source) => source.connection === connection)

function show(connection: string | null, tab: Tab) {
  navigate('trash', { connection, show: tab === 'deleted' ? null : tab }, { replace: true })
}

function Entries({
  tab,
  view: { items, head, counts, pages, more, error, loadMore, hold, retry },
  connections,
  place,
  selected,
  chosen,
  canReturn,
  onSelect,
  onPutBack,
  onErase,
  onForget,
}: {
  tab: Tab
  view: TrashView
  connections: readonly Connection[] | null
  /** The connection in words, if only one is shown. */
  place: string | null
  selected: ReadonlySet<string>
  chosen: readonly TrashEntry[]
  /** Whether an entry can be put back now. */
  canReturn: (entry: TrashEntry) => boolean
  onSelect: (keys: ReadonlySet<string>) => void
  onPutBack: (entries: readonly TrashEntry[]) => void
  onErase: (entries: readonly TrashEntry[]) => void
  onForget: (entries: readonly TrashEntry[]) => void
}) {
  const words = tabWords[tab]
  const [menu, setMenu] = useState<{ entry: TrashEntry; at: Point } | null>(null)
  const [shown, setShown] = useState<TrashEntry | null>(null)
  if (items === null) {
    if (error) return <ErrorPanel title="The trash could not be read" error={error} onRetry={retry} />
    return <Loading>Reading the trash…</Loading>
  }
  const rows: Row[] = items.map((entry) => ({ id: entry.id, entry, folder: placeName({ connection: entry.connection, path: parentOf(entry.path) }, connections) }))
  // Its id changes with every page, so that the End key reads one page and not all of them.
  if (more) rows.push({ id: `more ${pages}`, more: loadMore })
  // A part of the others can be gone, or their transfer is not done yet, and they cannot be put back.
  const whole = chosen.filter(canReturn)
  const failed = chosen.filter(({ problem }) => problem !== null)
  const menuItems = (entry: TrashEntry): MenuItem[] => [
    { label: 'Put back', icon: 'putBack', shortcut: 'Ctrl+Enter', disabled: whole.length === 0, onSelect: () => onPutBack(whole) },
    { label: 'Details', icon: 'info', shortcut: 'Enter', onSelect: () => setShown(entry) },
    'separator',
    { label: 'Delete for good', icon: 'trash', shortcut: 'Del', danger: true, disabled: chosen.length === 0, onSelect: () => onErase(chosen) },
    ...(failed.length > 0 ? [{ label: 'Take off the list', icon: 'close' as const, onSelect: () => onForget(failed) }] : []),
  ]
  // What the list knows about it goes on while the dialog is open.
  const present = items.find(({ id }) => id === shown?.id)
  const open = present ?? shown
  // What is selected or open must not go out of the pages either. The lowest row keeps all that are above it.
  const holdAll = (key: string | null) => {
    const ids = [key, shown?.id, chosen.at(-1)?.id]
    hold(items.findLast(({ id }) => ids.includes(id))?.id ?? null)
  }
  return (
    <>
      {error && <ErrorPanel title="This list could not be read again and may be old" error={error} onRetry={retry} />}
      {items.length > 0 && <p className={styles['about']}>{words.about}</p>}
      <VirtualList
        label="Trash"
        items={rows}
        columns={columns}
        keyOf={keyOf}
        textOf={textOf}
        // A copy that replaces files puts new rows at the top all the time.
        onHold={holdAll}
        selected={selected}
        onSelect={onSelect}
        onOpen={(row) => {
          if (!isMore(row)) setShown(row.entry)
        }}
        onMenu={(row, at) => {
          if (row && !isMore(row)) setMenu({ entry: row.entry, at })
        }}
        onKeyDown={(event) => {
          const command = event.ctrlKey || event.metaKey
          if (command && event.key === 'Enter') onPutBack(whole)
          // A Mac has no key for Delete, and its file manager uses this one.
          else if (event.key === 'Delete' || (event.metaKey && event.key === 'Backspace')) {
            if (chosen.length > 0) onErase(chosen)
          } else return
          event.preventDefault()
        }}
        rowProps={(row) => ({ className: cx(!isMore(row) && isBusy(row.entry) && styles['leaving']) })}
        empty={
          <EmptyState icon="trash" title={emptyTitle(tab, place, counts[otherTab(tab)])}>
            {words.source}
          </EmptyState>
        }
      />
      {items.length > 0 && (
        <p className={styles['summary']}>
          {chosen.length > 0 && `${formatCount(chosen.length)} of `}
          {words.count(items.length)}
          {chosen.length > 0 && ' selected'}
          {more && `. ${head ? `${formatCount(head.things + head.left)} are in the trash, and more` : 'More'} of them come when you go to the end of the list.`}
        </p>
      )}
      {menu && <Menu label="Trash" items={menuItems(menu.entry)} at={menu.at} onClose={() => setMenu(null)} />}
      {open && (
        <EntryDialog
          entry={open}
          isGone={present === undefined}
          connections={connections}
          onPutBack={() => {
            setShown(null)
            onPutBack([open])
          }}
          onErase={() => {
            setShown(null)
            onErase([open])
          }}
          onForget={() => {
            setShown(null)
            onForget([open])
          }}
          onClose={() => setShown(null)}
        />
      )}
    </>
  )
}
