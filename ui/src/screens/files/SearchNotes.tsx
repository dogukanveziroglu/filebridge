import type { ReactNode } from 'react'
import { Button, Spinner } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { useOwnClick } from '../../components/ownClick'
import { EmptyState, Loading } from '../../components/States'
import { fromPayload } from '../../engine/errors'
import type { ErrorPayload, Location } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatCount, plural } from '../../lib/format'
import { keysText } from '../../lib/keys'
import { sentence, visibleText } from '../../lib/text'
import { Notice, SignIn } from './Contents'
import styles from './Files.module.css'
import { nameOf } from './place'
import type { PaneState } from './usePane'
import type { Search } from './useSearch'
import { costText, placeBelow, waitText, whyNotAll } from './walkWords'

/** Above the rows: the offer to search all folders below, and how far a search is. */
export function SearchBar({ pane, onSearch }: { pane: PaneState; onSearch: () => void }) {
  const { place, search, filter } = pane
  if (!place) return null
  return (
    <>
      {search && <Found pane={pane} place={place} search={search} />}
      {filter !== '' && filter !== search?.text && (
        <div className={styles['offer']}>
          <Button variant="quiet" icon="search" data-tip={keysText('Shift+Enter')} onClick={onSearch}>
            Search all folders below
          </Button>
          <kbd aria-hidden="true">{keysText('Shift+Enter')}</kbd>
        </div>
      )}
    </>
  )
}

/**
 * Below the rows: what a search or a count waits for, what it asks, and what is missing. It comes while somebody works with
 * the rows, and above them it would push another one below the pointer.
 */
export function WalkNotes({ pane }: { pane: PaneState }) {
  const { place, search } = pane
  if (!place) return null
  return (
    <section aria-label="Notes" className={styles['about']}>
      {search?.end === null && search.walk?.state === 'asks' && (
        <Question requests={search.walk.requests} isAnswered={search.isAnswered} onGoOn={pane.goOnSearching} onStop={pane.stopSearch} />
      )}
      {search && <Waits search={search} connection={place.connection} />}
      {search && search.hits.length > 0 && <NotAll search={search} place={place} />}
      <SizeQuestions pane={pane} said={(search?.end === null && search.walk?.reason?.message) || null} />
    </section>
  )
}

function Found({ pane, place, search }: { pane: PaneState; place: Location; search: Search }) {
  const { walk, end, hits, text } = search
  const isGoing = end === null
  const isIdle = walk?.state === 'asks' || walk?.state === 'waiting'
  // It comes to the place of the other button, where somebody can click twice.
  const isOwnClick = useOwnClick(!isGoing)
  const folder = place.path === '' ? pane.server : nameOf(place.path)
  const found = `${formatCount(hits.length)} found, ${plural(walk?.folders ?? 0, 'folder')} read`
  return (
    <section aria-label="Search" className={styles['search']}>
      <div className={styles['found']}>
        {isGoing && !isIdle ? <Spinner /> : <Icon name={isGoing ? 'waiting' : 'search'} />}
        <p>
          “{visibleText(text)}” in {visibleText(folder)}: <span className={styles['numbers']}>{found}</span>
        </p>
        <span className={styles['choices']}>
          {isGoing ? (
            <Button key="stop" icon="stop" onClick={pane.stopSearch}>
              Stop
            </Button>
          ) : (
            <Button key="again" icon="refresh" onClick={(event) => isOwnClick(event) && pane.searchAgain()}>
              Search again
            </Button>
          )}
          <Button icon="folder" onClick={pane.closeSearch}>
            Back to the folder
          </Button>
        </span>
      </div>
      <p role="status" className="visually-hidden">
        {isGoing ? '' : `The search has ended. ${found}.`}
      </p>
    </section>
  )
}

/** Nothing goes on before the user has said so. It takes the place of the last rows, so a click can have been meant for one of them. */
function Question({ children, requests, isAnswered, onGoOn, onStop }: { children?: ReactNode; requests: number; isAnswered: boolean; onGoOn: () => void; onStop: () => void }) {
  const isOwnClick = useOwnClick(true)
  return (
    <div role="alert" className={styles['ask']}>
      <Icon name="warning" />
      <p>
        {children}
        {costText(requests)} Go on?
      </p>
      <span className={styles['choices']}>
        <Button busy={isAnswered} onClick={(event) => isOwnClick(event) && onGoOn()}>
          Go on
        </Button>
        {children && <Button onClick={onStop}>Stop</Button>}
      </span>
    </div>
  )
}

/** One question about the cost for each folder whose size is being worked out. What their server wants counts for all of them, so it stands there once. */
function SizeQuestions({ pane: { sizes, place }, said }: { pane: PaneState; said: string | null }) {
  const told = new Set([said])
  return [...sizes.all].map(([path, { walk, end, isAnswered }]) => {
    if (end !== null || !walk || !place) return null
    if (walk.state === 'asks') {
      return (
        <Question key={path} requests={walk.requests} isAnswered={isAnswered} onGoOn={() => sizes.goOn(path)} onStop={() => sizes.stop([path])}>
          The size of “{visibleText(nameOf(path))}”:{' '}
        </Question>
      )
    }
    if (!walk.reason || !isForUser(walk.reason) || told.has(walk.reason.message)) return null
    told.add(walk.reason.message)
    return <NeedsUser key={path} reason={walk.reason} connection={place.connection} />
  })
}

/** Another try does not help then, and neither does waiting for the others. */
const isForUser = ({ code, retryable }: ErrorPayload) => !retryable && code !== 'in_use'

function NeedsUser({ reason, connection }: { reason: ErrorPayload; connection: string }) {
  const error = fromPayload(reason)
  return (
    <div className={styles['notes']}>
      <ErrorPanel error={error} />
      <SignIn error={error} connection={connection} />
    </div>
  )
}

function Waits({ search, connection }: { search: Search; connection: string }) {
  const { walk, end } = search
  const reason = end === null && walk?.state === 'waiting' ? walk.reason : null
  if (reason && isForUser(reason)) return <NeedsUser reason={reason} connection={connection} />
  const text = waitText(search)
  if (text === null) return null
  return (
    <p role="note" className={styles['wait']}>
      <Icon name="waiting" />
      {text}
    </p>
  )
}

/** What is missing, and the folders that nobody could read. */
function NotAll({ search, place }: { search: Search; place: Location }) {
  const reasons = whyNotAll(search)
  // While it goes on, only what stays is worth a line.
  if (reasons.length === 0) return null
  return (
    <div role="note" className={styles['incomplete']}>
      <Icon name="warning" />
      <div>
        <strong>There can be more.</strong> {reasons.join(' ')}
        <Unread search={search} place={place} />
      </div>
    </div>
  )
}

function Unread({ search: { walk }, place }: { search: Search; place: Location }) {
  if (!walk || walk.problems.length === 0) return null
  const others = walk.unread - walk.problems.length
  return (
    <details>
      <summary>Which folders</summary>
      <ul>
        {walk.problems.map(({ path, error }) => (
          <li key={path}>
            {path === place.path ? 'This folder' : visibleText(placeBelow(place.path, path))}: {sentence(error.message)}
          </li>
        ))}
        {others > 0 && <li>{`And ${formatCount(others)} more.`}</li>}
      </ul>
    </details>
  )
}

/** In the place of the rows as long as nothing was found, or if nothing was. */
export function NoHits({ pane, search }: { pane: PaneState; search: Search }) {
  const { place } = pane
  const { walk, end, error, text, hidden } = search
  if (end === null) {
    const isIdle = walk?.state === 'asks' || walk?.state === 'waiting'
    return isIdle ? <EmptyState icon="search" title="Nothing found so far" /> : <Loading>Nothing found so far</Loading>
  }
  if (!walk && error) {
    return (
      <Notice>
        <ErrorPanel error={error} title="The search has not begun" onRetry={pane.searchAgain} />
      </Notice>
    )
  }
  const reasons = whyNotAll(search)
  const others = !hidden && <Button onClick={() => pane.setShowHidden(true)}>Search hidden ones too</Button>
  const left = !hidden && <p>Hidden files and folders were left out.</p>
  if (reasons.length === 0) {
    return (
      <EmptyState icon="search" title={`Nothing here or below fits “${visibleText(text)}”`} action={others}>
        {left}
      </EmptyState>
    )
  }
  return (
    <div className={styles['unsure']}>
      <Icon name="warning" />
      <h3>Nothing was found, but there can be something</h3>
      <p>{reasons.join(' ')}</p>
      {place && <Unread search={search} place={place} />}
      {left}
      {others}
    </div>
  )
}
