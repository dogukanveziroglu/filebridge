import { useEffect, useState } from 'react'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Name } from '../../components/Name'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { type Column, VirtualList } from '../../components/VirtualList'
import { toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useNewConnections } from '../../engine/hooks'
import type { Loaded } from '../../engine/store'
import type { MadeLink } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatTime, plural } from '../../lib/format'
import { baseName, parentOf, placeName } from '../transfers/words'
import styles from './Shared.module.css'

interface Row extends MadeLink {
  /** The folder that it is in, with the connection. */
  folder: string
}

const keyOf = ({ id }: Row) => id
const textOf = ({ path }: Row) => baseName(path)
const stay = () => {}

const columns: readonly Column<Row>[] = [
  {
    id: 'name',
    title: 'Name',
    width: 'minmax(90px, 1fr)',
    render: ({ path, kind }) => (
      <>
        <Icon name={kind} />
        <Name>{baseName(path)}</Name>
      </>
    ),
  },
  { id: 'folder', title: 'Is in', width: 'minmax(90px, 1.2fr)', from: 340, render: ({ folder }) => <Name>{folder}</Name> },
  { id: 'ends', title: 'Works until', width: '136px', render: ({ ends }) => (ends === null ? 'Without an end' : formatTime(ends)) },
  { id: 'made', title: 'Made', width: '136px', from: 640, render: ({ created_at: made }) => formatTime(made) },
]

/** Every link that filebridge has made and that still works, on all connections, the newest first. */
export function SharedScreen() {
  const [{ data, error }, retry] = useLinks()
  const { data: connections } = useConnections()
  useNewConnections(data?.map(({ connection }) => connection))
  const rows = data?.map((link) => ({ ...link, folder: placeName({ connection: link.connection, path: parentOf(link.path) }, connections) }))
  return (
    <Screen title="Shared">
      {error && <ErrorPanel title={data ? 'This list could not be read again and may be old' : 'The links could not be read'} error={error} onRetry={retry} />}
      {!data && !error && <Loading>Reading the links…</Loading>}
      {rows && rows.length > 0 && (
        <p className={styles['about']}>
          Everybody who has one of these links can open the file that has this name, without signing in, until the link ends. Then it goes off
          this list. If you rename or delete the file, the link stays, and opens whatever file gets the name next. Nobody can take a link to
          S3 back before its end, or show its address again.
        </p>
      )}
      {rows && (
        <VirtualList
          label="Shared"
          items={rows}
          columns={columns}
          keyOf={keyOf}
          textOf={textOf}
          onHold={stay} // new ones come at the top
          empty={
            <EmptyState icon="link" title="No link works at the moment">
              To make one, open the menu of a file in S3 with a right click under Files, and choose “Share…”. Links that were made with
              another program are not in this list.
            </EmptyState>
          }
        />
      )}
      {rows && rows.length > 0 && <p className={styles['summary']}>{plural(rows.length, 'link')}</p>}
    </Screen>
  )
}

/** How long to wait before the list is read again. */
const pause = 5_000

/**
 * The links, for as long as somebody looks at them. No event tells of a new one or of the end of one, and another window or
 * the command line can make them too, so the list is read again and again.
 */
function useLinks(): [Loaded<MadeLink[]>, () => void] {
  const { client } = useEngine()
  const [loaded, setLoaded] = useState<Loaded<MadeLink[]>>({ data: null, error: null })
  const [round, setRound] = useState(0)
  useEffect(() => {
    const end = new AbortController()
    const { signal } = end
    let timer: ReturnType<typeof setTimeout> | undefined
    let isReading = false
    const read = async () => {
      if (isReading || document.visibilityState === 'hidden') return
      isReading = true
      clearTimeout(timer)
      const answer = await client.links({}, signal).then(
        (data) => ({ data, error: null }),
        (err: unknown) => ({ error: toEngineError(err) }),
      )
      isReading = false
      if (signal.aborted) return
      setLoaded((before) => ({ ...before, ...answer }))
      timer = setTimeout(look, pause)
    }
    const look = () => void read()
    look()
    document.addEventListener('visibilitychange', look)
    return () => {
      clearTimeout(timer)
      document.removeEventListener('visibilitychange', look)
      end.abort()
    }
    // "round" only serves to run this again.
    // oxlint-disable-next-line react/exhaustive-effect-dependencies
  }, [client, round])
  return [loaded, () => setRound((n) => n + 1)]
}
