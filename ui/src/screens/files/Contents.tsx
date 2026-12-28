import { type ReactNode, useEffect, useState } from 'react'
import { navigate } from '../../app/router'
import { Button, Spinner } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { EmptyState, Loading } from '../../components/States'
import { type EngineError, errorTitle } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { canSignInAgain, hasPassword, lacksSignIn, needsOtherClient } from '../../engine/signin'
import type { Location } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatCount, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { repairOf } from '../connections/texts'
import styles from './Files.module.css'
import { parentOf } from './place'
import type { PaneState } from './usePane'

/** What stands in the place of the rows when there are none, and says why. */
export function NoRows({ pane, onGo }: { pane: PaneState; onGo: (path: string) => void }) {
  const { place, view, list, filter } = pane
  const { folder, loading, error } = view
  if (!place) return <NoPlace />
  if (!folder) {
    if (error) return <Unreadable error={error} place={place} onRetry={view.reload} onGo={onGo} />
    return <Waiting server={pane.server} onRetry={view.reload} />
  }
  if (loading && folder.entries.length === 0) return <Loading />
  if (list.filtered > 0) {
    return (
      <EmptyState
        icon="search"
        title={`Nothing matches "${visibleText(filter)}"`}
        action={<Button onClick={() => pane.setFilter('')}>Clear the filter</Button>}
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
  return (
    <Notice>
      <ErrorPanel error={error} onRetry={onRetry} {...(title && { title })} />
      <SignIn error={error} connection={connection} />
      {path !== '' && error.code !== 'not_found' && (
        <Button icon="up" onClick={() => onGo(parentOf(path))}>
          Go to the folder above
        </Button>
      )}
    </Notice>
  )
}

/** Leads to the place where the user can sign in again, if the service or the server has refused them. */
function SignIn({ error, connection: id }: { error: EngineError; connection: string }) {
  const connections = useConnections().data
  const connection = connections?.find((each) => each.id === id)
  if (error.code !== 'remote_auth_failed' || error.details?.asked !== undefined || !connection || connection.built_in) return null
  const between = connections?.find((each) => each.id === error.details?.connection)
  if (between && between.id !== id) {
    return (
      <Button icon="key" onClick={() => navigate('connections', { password: between.id })}>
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
        <Button icon={again ? 'edit' : 'key'} onClick={() => navigate('connections', {})}>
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

/** After a few seconds, it says how long the server has been silent, so that it does not look broken. */
function Waiting({ server, onRetry }: { server: string; onRetry: () => void }) {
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
  )
}

/** Above the rows: what is wrong with a list that is there. */
export function ListNotes({ pane: { place, view } }: { pane: PaneState }) {
  const { folder, loading, error, reload } = view
  const connections = useConnections().data
  if (!folder) return null
  if (error) {
    // The more important news of the two comes first.
    const alarm = error.details?.challenge?.old_fingerprint !== undefined
    const title = alarm ? `${errorTitle(error, connections)}, and this list is old` : 'This list is old or not complete'
    return (
      <div className={styles['notes']}>
        <ErrorPanel error={error} title={title} onRetry={reload} />
        {place && <SignIn error={error} connection={place.connection} />}
      </div>
    )
  }
  const [first, ...more] = folder.warnings
  // While the pages of a large folder arrive, that the list is not complete is no news.
  if (folder.complete || (loading && first === undefined)) return null
  return (
    <div role="note" className={styles['incomplete']}>
      <Icon name="warning" />
      <div>
        <strong>This list is not complete.</strong> {first !== undefined && sentence(first)}
        {more.length > 0 && (
          <details>
            <summary>{plural(more.length, 'more warning')}</summary>
            <ul>
              {more.map((warning) => (
                <li key={warning}>{sentence(warning)}</li>
              ))}
            </ul>
          </details>
        )}
      </div>
    </div>
  )
}
