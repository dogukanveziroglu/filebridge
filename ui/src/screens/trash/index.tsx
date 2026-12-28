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
import { useConnections, useEngine } from '../../engine/hooks'
import type { Connection, TrashEntry, TrashTotals } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { cx } from '../../lib/cx'
import { formatBytes, formatCount, formatTime } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { baseName, connectionName, parentOf, placeName } from '../transfers/words'
import { EntryDialog } from './EntryDialog'
import { Erasures } from './Erasures'
import { hasNews, readIn, withNews } from './news'
import { EraseQuestion, ForgetQuestion } from './questions'
import styles from './Trash.module.css'
import { otherTab, type Tab, tabNamed, tabs, type TrashView, useTrash } from './useTrash'
import { useWork } from './useWork'
import { emptyTitle, isBusy, isMissing, noteOf, numbersOf, tabWords, whatIsEmptied, whereTheyWere } from './words'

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
    // Nobody has counted what is in a folder.
    render: (row) => !isMore(row) && row.entry.kind === 'file' && formatBytes(row.entry.size),
  },
]

/** What is special about an entry. A narrow window has room for its icon only. */
function EntryNote({ entry }: { entry: TrashEntry }) {
  const note = noteOf(entry)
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
 * another connection, with the back button of the browser.
 */
type Question =
  | { about: 'chosen'; entries: readonly TrashEntry[] }
  /** `others` is what the other tab has, and `round` counts how often the numbers were old when the user said yes. */
  | { about: 'all'; connection: string | null; tab: Tab; totals: TrashTotals; others: number | null; round: number }
  /** `others` is the connection that has more entries that are missing, with null for all of them. */
  | { about: 'list'; entries: readonly TrashEntry[]; others: string | null | undefined }
  /**
   * `inside` is what was found to be new inside of the chosen entries. The user has to read of it, but has not chosen it.
   * `isNewer` says that he has read of something there a moment ago, and that something else is there by now.
   */
  | { about: 'news'; entries: readonly TrashEntry[]; inside: readonly TrashEntry[]; isNewer: boolean }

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
  const whole = chosen.filter(({ incomplete }) => !incomplete)
  const restore = (entries: readonly TrashEntry[]) => void putBack(entries)
  const [question, setQuestion] = useState<Question | null>(null)
  const list = useRef<HTMLDivElement>(null)
  const grid = () => list.current?.querySelector<HTMLElement>('[role="grid"]')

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
  const eraseChosen = async (entries: readonly TrashEntry[], inside: readonly TrashEntry[]) => {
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
      setQuestion({ about: 'news', ...now, isNewer: unread.some(({ id }) => id in marks) })
      return false
    }
  }
  const inside = question?.about === 'news' ? question.inside : []
  const askToForget = (entries: readonly TrashEntry[]) => {
    const own = new Set(entries.map(({ id }) => id))
    const isAnother = (entry: TrashEntry) => isMissing(entry) && !own.has(entry.id)
    setQuestion({ about: 'list', entries, others: view.more || view.items?.some(isAnother) ? connection : undefined })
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
              ...(connections ?? []).map((each) => ({
                label: visibleText(each.label),
                checked: each.id === connection,
                onSelect: () => show(each.id, tab),
              })),
            ]}
          />
          <Button
            icon="putBack"
            {...(whole.length > 0 && { variant: 'primary' as const })}
            disabled={whole.length === 0}
            data-tip={tab === 'deleted' ? 'Ctrl+Enter' : 'Ctrl+Enter. If its name is taken, an old version gets another one'}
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
              data-tip="Del"
              onClick={() => {
                grid()?.focus()
                setQuestion({ about: 'chosen', entries: chosen })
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
            onSelect={(keys) => setSelection({ place, keys })}
            onPutBack={restore}
            onErase={(entries) => setQuestion({ about: 'chosen', entries })}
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
          numbers={question.totals}
          hasChanged={question.round > 0}
          onConfirm={() => empty(question)}
          onClose={() => setQuestion(null)}
        />
      )}
      {(question?.about === 'chosen' || question?.about === 'news') && (
        <EraseQuestion
          only={question.entries.length === 1 ? question.entries[0] : undefined}
          about={whereTheyWere(question.entries, connections)}
          numbers={numbersOf(question.entries)}
          // Nothing goes that these numbers do not have.
          onConfirm={() => eraseChosen(question.entries, inside)}
          news={[...question.entries, ...inside].filter(hasNews)}
          // The reason can be the same as before, and only the file another one.
          hasChanged={question.about === 'news' && question.isNewer}
          // With other news it is another question, which begins at the button that deletes nothing.
          key={JSON.stringify(readIn([...question.entries, ...inside]))}
          onClose={() => setQuestion(null)}
        />
      )}
      {question?.about === 'list' && (
        <ForgetQuestion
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
  return left === 0 ? tabWords[tab].nothing : 'Other transfers work with what is in the trash, or nobody knows whether all of it is there'
}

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
  // A part of the others can be gone, and they cannot be put back.
  const whole = chosen.filter(({ incomplete }) => !incomplete)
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
