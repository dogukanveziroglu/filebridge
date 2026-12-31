import { type ReactNode, useEffect, useState } from 'react'
import { navigate } from '../../app/router'
import { Button, Spinner } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { FolderWarnings } from '../../components/FolderWarnings'
import { EmptyState, Loading } from '../../components/States'
import { type EngineError, errorTitle } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import { isAnother } from '../../engine/jump'
import { wrongPasswordOf } from '../../engine/lens'
import { canSignInAgain, hasPassword, lacksSignIn, needsOtherClient, repairAt, repairOf } from '../../engine/signin'
import type { Location } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatCount, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { someOf } from '../connections/importWords'
import styles from './Files.module.css'
import { parentOf, samePlace } from './place'
import type { PaneState } from './usePane'

/** Whether a transfer that has done something already brings things into a folder. */
function useIsComing(place: Location | null): boolean {
  const { data } = useTransfers()
  return (data ?? []).some(({ state, target, files }) => state === 'active' && files.done > 0 && place !== null && target !== null && samePlace(target, place))
}

/** What stands in the place of the rows when there are none, and says why. */
export function NoRows({ pane, onGo, onSearch, onStop }: { pane: PaneState; onGo: (path: string) => void; onSearch: () => void; onStop: (() => void) | null }) {
  const isComing = useIsComing(pane.place)
  const { place, view, list, filter } = pane
  const { folder, loading, error } = view
  if (!place) return <NoPlace />
  if (!folder) {
    if (error) return <Unreadable error={error} place={place} onRetry={view.reload} onGo={onGo} />
    return <Waiting server={pane.server} onRetry={view.reload} onStop={onStop} />
  }
  if (loading && folder.entries.length === 0) return <Loading />
  if (list.filtered > 0) {
    return (
      <EmptyState
        icon="search"
        title={`Nothing matches "${visibleText(filter)}"`}
        // Whoever types here looks for something, and the button above the list is easy to miss.
        action={
          <span className={styles['choices']}>
            <Button icon="search" onClick={onSearch}>
              Search the folders below too
            </Button>
            <Button onClick={() => pane.setFilter('')}>Clear the filter</Button>
          </span>
        }
      >
        {loading ? 'The folder is still being read.' : `The filter hides ${plural(list.filtered, 'entry', 'entries')}.`}
      </EmptyState>
    )
  }
  if (list.hidden > 0) {
    return (
      <EmptyState
        icon="eyeOff"
        title={list.hidden === 1 ? 'There is one hidden entry' : `There are ${formatCount(list.hidden)} hidden entries`}
        action={<Button onClick={() => pane.setShowHidden(true)}>Show hidden entries</Button>}
      />
    )
  }
  if (error || !folder.complete) {
    return (
      <div className={styles['unsure']}>
        <Icon name="warning" />
        <h3>No entries to show</h3>
        <p>That does not mean that the folder is empty: it could not be read completely.</p>
        {list.trash && <p>{inTheTrash}</p>}
        <Button icon="refresh" onClick={view.reload}>
          Try again
        </Button>
      </div>
    )
  }
  // The list is read again when the transfer has ended, and until then "empty" would not be true.
  if (isComing) {
    return (
      <EmptyState icon="folder" title="Something is on its way into this folder" action={<Button onClick={view.reload}>Show what is here already</Button>}>
        The list shows it by itself at the end.
      </EmptyState>
    )
  }
  if (!list.trash) return <EmptyState icon="folder" title="This folder is empty" />
  return (
    <EmptyState
      icon="folder"
      title="This folder is empty"
      action={<Button onClick={() => navigate('trash', { connection: place.connection })}>Open the trash</Button>}
    >
      {inTheTrash}
    </EmptyState>
  )
}

const inTheTrash = 'What was deleted here is in the trash.'

/** Without a place, because the connections are not known or because there are none. */
function NoPlace() {
  const { refresh } = useEngine()
  const { data, error } = useConnections()
  if (data) {
    return (
      <EmptyState
        icon="server"
        title="There are no connections yet"
        action={<Button onClick={() => navigate('connections')}>Go to Connections</Button>}
      />
    )
  }
  if (error) return <Notice><ErrorPanel error={error} onRetry={refresh} /></Notice>
  return <Loading>Reading the connections…</Loading>
}

function Unreadable({
  error,
  place: { connection, path },
  onRetry,
  onGo,
}: {
  error: EngineError
  place: Location
  onRetry: () => void
  onGo: (path: string) => void
}) {
  const titles: Partial<Record<EngineError['code'], string>> = {
    path_not_found: 'This folder does not exist',
    not_found: 'This connection no longer exists',
  }
  const title = titles[error.code]
  const connections = useConnections().data
  // Only this computer has one, and the folders for downloads are on it.
  const home = connections?.find(({ id }) => id === connection)?.home
  const users = home === undefined ? [] : (connections ?? []).filter((each) => each.download_to === `/${path}`).map((each) => `“${each.label}”`)
  return (
    <Notice>
      <ErrorPanel error={error} onRetry={onRetry} {...(title && { title })} />
      <SignIn error={error} connection={connection} />
      {users.length > 0 && (
        <p>
          {someOf(users)} {users.length === 1 ? 'has' : 'have'} this folder for downloads. You can choose another one under Connections, with “Change…”.
        </p>
      )}
      {path !== '' && error.code !== 'not_found' && (
        <Button icon="up" onClick={() => onGo(parentOf(path))}>
          Go to the folder above
        </Button>
      )}
      {home !== undefined && home !== path && (
        <Button icon="computer" onClick={() => onGo(home)}>
          Go to the home folder
        </Button>
      )}
    </Notice>
  )
}

/** Leads to the place where the user can sign in again, if the service or the server has refused them. */
export function SignIn({ error, connection: id }: { error: EngineError; connection: string }) {
  const connections = useConnections().data
  const connection = connections?.find((each) => each.id === id)
  const [encrypted] = wrongPasswordOf(error, [id], connections)
  if (encrypted) {
    return (
      <Button icon="key" onClick={() => navigate('connections', { password: encrypted.id })}>
        {repairOf(encrypted)}
      </Button>
    )
  }
  if (error.code !== 'remote_auth_failed' || error.details?.asked !== undefined || !connection || connection.built_in) return null
  const between = connections?.find((each) => each.id === error.details?.connection)
  if (between && between.id !== id) {
    const to = repairAt(between, error)
    return (
      <Button icon="key" onClick={() => navigate('connections', 'sign_in' in to ? { ...to, from: 'files' } : to)}>
        {repairOf(between)}
      </Button>
    )
  }
  const client = needsOtherClient(error, connection)
  const again = canSignInAgain(connection)
  return (
    <>
      {again && (
        <Button icon="key" onClick={() => navigate('connections', { sign_in: id, ...(client && { client: 'new' }), from: 'files' })}>
          {client ? 'Sign in with another client id' : lacksSignIn(connection) ? 'Sign in' : 'Sign in again'}
        </Button>
      )}
      {/* A password that was changed at the service is entered there. */}
      {(!again || hasPassword(connection)) && (
        <Button icon={again ? 'edit' : 'key'} onClick={() => navigate('connections', { at: id })}>
          Open Connections
        </Button>
      )}
    </>
  )
}

/** The menu of the browser stays, because the text of an error is worth copying. */
export function Notice({ children }: { children: ReactNode }) {
  return (
    <div role="presentation" className={styles['notice']} onContextMenu={(event) => event.stopPropagation()}>
      {children}
    </div>
  )
}

const patience = 4

/**
 * After a few seconds, it says how long the server has been silent, so that it does not look broken. `onStop` goes
 * back to the folder before, if there is one, and nobody reads this one any more.
 */
function Waiting({ server, onRetry, onStop }: { server: string; onRetry: () => void; onStop: (() => void) | null }) {
  const [start, setStart] = useState(() => Date.now())
  const [seconds, setSeconds] = useState(0)
  useEffect(() => {
    const clock = setInterval(() => setSeconds(Math.floor((Date.now() - start) / 1000)), 500)
    return () => clearInterval(clock)
  }, [start])

  if (seconds < patience) return <Loading />
  return (
    <div className={styles['unsure']}>
      <Spinner />
      <h3 role="status">Still waiting for {visibleText(server)}</h3>
      <p>
        No answer for <span className={styles['clock']}>{seconds} s</span>. The other pane works in the meantime.
      </p>
      <div className={styles['choice']}>
        {onStop && (
          <Button icon="stop" data-tip="Go back to the folder before" onClick={onStop}>
            Stop
          </Button>
        )}
        <Button
          icon="refresh"
          onClick={() => {
            setSeconds(0)
            setStart(Date.now())
            onRetry()
          }}
        >
          Try again
        </Button>
      </div>
    </div>
  )
}

/** Above the rows: the user has chosen another folder for the start, and that one is gone. */
export function LostStart({ pane: { place, lostStart } }: { pane: PaneState }) {
  if (!place || lostStart === null) return null
  return (
    <div role="status" className={styles['incomplete']}>
      <Icon name="warning" />
      <div>
        <strong>The folder that should be shown first does not exist:</strong> {visibleText(lostStart)}. Here the connection begins.{' '}
        <Button onClick={() => navigate('connections', { change: place.connection })}>Choose another one…</Button>
      </div>
    </div>
  )
}

/** Above the rows: what is wrong with a list that is there. */
export function ListNotes({ pane: { place, view } }: { pane: PaneState }) {
  const { folder, loading, error, reload } = view
  const connections = useConnections().data
  if (!folder) return null
  if (error) {
    // The more important news of the two comes first.
    const alarm = error.details?.challenge !== undefined && isAnother(error.details.challenge)
    const title = alarm ? `${errorTitle(error, connections)}, and this list is old` : 'This list is old or not complete'
    return (
      <div className={styles['notes']}>
        <ErrorPanel error={error} title={title} onRetry={reload} />
        {place && <SignIn error={error} connection={place.connection} />}
      </div>
    )
  }
  // While the pages of a large folder arrive, that the list is not complete is no news.
  if (folder.complete || (loading && folder.warnings.length === 0)) return null
  return (
    <div role="note" className={styles['incomplete']}>
      <Icon name="warning" />
      <div>
        <strong>This list is not complete.</strong> <FolderWarnings>{folder.warnings}</FolderWarnings>
      </div>
    </div>
  )
}
