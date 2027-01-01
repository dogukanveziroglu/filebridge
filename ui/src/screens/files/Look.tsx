import { type ReactNode, useEffect, useMemo, useRef, useState } from 'react'
import { Button, Spinner } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import { useConnections } from '../../engine/hooks'
import { type Glance, pictureOf, textOf } from '../../engine/preview'
import type { Location } from '../../engine/types'
import { formatBytes } from '../../lib/format'
import { inPieces, sentence, visibleLines, visibleName, visibleText } from '../../lib/text'
import { Notice, SignIn } from './Contents'
import { glanceText, infoParts, type Line, manyLines, whyNoDetails, whyNoPreview } from './lookWords'
import styles from './Look.module.css'
import type { Row } from './rows'
import { type Asked, useAsked } from './useAsked'

/** What is looked at: the selected rows of a pane, or an old version of a file. */
export interface Looked {
  connection: string
  /** What the connection is called. */
  server: string
  rows: readonly Row[]
  /** The version of the only row, by its id. */
  version?: string
  /** Reads the list again, because a row is not true any more. */
  onReload: () => void
}

/** The connection can lead somewhere else later, and then an answer from before says nothing. */
const useWhere = (id: string) => useConnections().data?.find((each) => each.id === id)?.where ?? ''

/** Shows what is in a file: a picture, or the beginning of a text. Nothing in it can act as a part of the page. */
export function PreviewBox({ connection, server, rows, version, onReload }: Looked) {
  const where = useWhere(connection)
  const why = whyNoPreview(rows)
  const [row] = rows
  const { path = '', size = null, mtime = null } = row?.entry ?? {}
  const asked = useAsked(why === null ? JSON.stringify([where, connection, path, size, mtime, version ?? null]) : null, (client, signal) =>
    client.preview(connection, version === undefined ? { path, size, mtime } : { path, version }, signal),
  )
  if (why !== null) return <p className={styles['why']}>{why}</p>
  const { data } = asked
  return (
    <Answered asked={asked} at={{ connection, path }} server={server} onReload={onReload}>
      {data && <Glimpse key={`${path} ${data.mtime} ${data.size}`} name={row?.entry.name ?? ''} glance={data} />}
    </Answered>
  )
}

function Glimpse({ name, glance }: { name: string; glance: Glance }) {
  // Once for each text, and not each time that the screen is drawn again.
  const pieces = useMemo(() => (glance.kind === 'text' ? inPieces(visibleLines(textOf(glance))) : []), [glance])
  if (glance.kind === 'picture') return <Picture name={name} glance={glance} />
  if (glance.kind === 'text') {
    return (
      <figure className={styles['figure']}>
        {/* It has the focus for whoever scrolls with the keys. React writes it as text, whatever it says. */}
        {/* oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex */}
        <pre tabIndex={0} role="region" aria-label={`Text of ${visibleName(name)}`} dir="auto" className={styles['text']}>
          {pieces.map((piece, n) => (
            <span key={n} className={styles['piece']}>
              {piece}
            </span>
          ))}
        </pre>
        <figcaption>{glanceText(glance)}</figcaption>
      </figure>
    )
  }
  return (
    <p role="status" className={styles['why']}>
      {sentence(glance.refused?.message ?? 'there is nothing to see')}
    </p>
  )
}

/** The longest side of what is drawn. More does not fit on a screen, and would only need memory. */
const mostDrawn = 2560

/** Whether nothing was drawn. WebKit unpacks also what is damaged, as far as it gets, and says nothing about it. */
function isBlank(context: CanvasRenderingContext2D, { width, height }: HTMLCanvasElement): boolean {
  const step = 256
  try {
    for (let top = 0; top < height; top += step) {
      const { data } = context.getImageData(0, top, width, Math.min(step, height - top))
      if (new Uint32Array(data.buffer).some((pixel) => pixel !== 0)) return false
    }
  } catch {
    return false // A browser can allow drawing and refuse to give the pixels back. Show what was drawn.
  }
  return true
}

const pictureProblems = {
  damaged: 'The browser cannot show this picture. The file is damaged, or it is something else than it says.',
  blank: 'There is nothing to see in this picture. The file is damaged, or the picture is transparent everywhere.',
  unavailable: 'The browser cannot draw this picture.',
}

/** Draws a picture. An animated one stays still. */
function Picture({ name, glance }: { name: string; glance: Glance }) {
  const canvas = useRef<HTMLCanvasElement>(null)
  const [state, setState] = useState<'unpacking' | 'drawn' | keyof typeof pictureProblems>('unpacking')
  useEffect(() => {
    let isOver = false
    const draw = (picture: ImageBitmap | null) => {
      if (!picture) return
      const element = canvas.current
      try {
        if (isOver || !element) return
        const scale = Math.min(1, mostDrawn / Math.max(picture.width, picture.height))
        element.width = Math.max(1, Math.round(picture.width * scale))
        element.height = Math.max(1, Math.round(picture.height * scale))
        const context = element.getContext('2d')
        if (!context) return setState('unavailable')
        context.drawImage(picture, 0, 0, element.width, element.height)
        setState(isBlank(context, element) ? 'blank' : 'drawn')
      } catch {
        setState('unavailable')
      } finally {
        picture.close()
      }
    }
    pictureOf(glance, () => !isOver).then(draw, () => !isOver && setState('damaged'))
    return () => {
      isOver = true
    }
  }, [glance])
  if (state !== 'unpacking' && state !== 'drawn') {
    return (
      <p role="status" className={styles['why']}>
        {pictureProblems[state]}
      </p>
    )
  }
  return (
    <figure className={styles['figure']}>
      <div className={styles['frame']}>
        <canvas ref={canvas} role="img" aria-label={`Picture ${visibleName(name)}`} hidden={state !== 'drawn'} />
        {state === 'unpacking' && <Loading>Unpacking…</Loading>}
      </div>
      <figcaption>{glanceText(glance)}</figcaption>
    </figure>
  )
}

/** Shows what is known about the selected things. For one of them the server is asked, and for several the list is enough. */
export function DetailsBox({ connection, server, rows, onReload }: Looked) {
  const where = useWhere(connection)
  const [row] = rows
  const one = rows.length === 1 && row ? row : null
  const why = one && whyNoDetails(one)
  const { path = '', kind = 'file', size = null, mtime = null } = one?.entry ?? {}
  const of = one && why === null ? JSON.stringify([where, connection, path, kind, size, mtime]) : null
  const asked = useAsked(of, (client, signal) => client.info(connection, { path, kind }, signal))
  /** The thing whose checksum somebody wants to know. For another one, it is asked for anew. */
  const [wanted, setWanted] = useState<string | null>(null)
  const info = asked.data
  const sum = useAsked(of !== null && wanted === of && info ? `sum ${of} ${info.size} ${info.mtime}` : null, (client, signal) =>
    client.checksum(connection, { path, size: info?.size ?? null, mtime: info?.mtime ?? null }, signal),
  )
  if (!row) return <p className={styles['why']}>Choose something in the list to see what is known about it.</p>
  if (!one) return <Lines lines={manyLines(rows)} />
  if (why !== null) return <p className={styles['why']}>{why}</p>
  const canSum = info?.kind === 'file' && info.size !== null && info.hashes['SHA-256'] === undefined
  return (
    <Answered asked={asked} at={{ connection, path }} server={server} onReload={onReload}>
      {info && (
        <div className={styles['details']}>
          {infoParts(info, sum.data?.sha256 ?? null).map(({ title, lines }) => (
            <section key={title} aria-label={title}>
              <h3>{title}</h3>
              <Lines lines={lines} />
            </section>
          ))}
          {canSum && !sum.data && (
            <div className={styles['sum']}>
              {sum.since !== null ? (
                <>
                  <p role="status">
                    <Spinner /> Reading the whole file, {formatBytes(info.size)}…
                  </p>
                  <Button icon="stop" onClick={() => setWanted(null)}>
                    Stop
                  </Button>
                </>
              ) : (
                <>
                  {sum.error && <ErrorPanel error={sum.error} />}
                  <Button onClick={() => (wanted === of ? sum.again() : setWanted(of))}>Work out the checksum</Button>
                  <p className={styles['note']}>The whole file is read for that, {formatBytes(info.size)}.</p>
                </>
              )}
            </div>
          )}
        </div>
      )}
    </Answered>
  )
}

function Lines({ lines }: { lines: readonly Line[] }) {
  return (
    <dl className={styles['lines']}>
      {lines.map(([name, value]) => (
        <div key={name}>
          <dt>{visibleText(name)}</dt>
          <dd>{visibleText(value)}</dd>
        </div>
      ))}
    </dl>
  )
}

const patience = 4

/** What stands in the place of an answer that is not there. */
function Answered({
  asked: { data, error, since, isStopped, stop, again },
  at,
  server,
  onReload,
  children,
}: {
  asked: Asked<unknown>
  at: Location
  server: string
  onReload: () => void
  children: ReactNode
}) {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (since === null) return
    const clock = setInterval(() => setNow(Date.now()), 500)
    return () => clearInterval(clock)
  }, [since])
  if (data) return children
  if (error) {
    return (
      <Notice>
        <ErrorPanel error={error} onRetry={again} {...(error.code === 'changed' && { title: 'This is another file by now than the one in the list' })} />
        <SignIn error={error} connection={at.connection} />
        {(error.code === 'changed' || error.code === 'path_not_found') && (
          <Button icon="refresh" onClick={onReload}>
            Read the list again
          </Button>
        )}
      </Notice>
    )
  }
  if (isStopped) {
    return (
      <div className={styles['waiting']}>
        <p role="status">Stopped.</p>
        <Button icon="refresh" onClick={again}>
          Try again
        </Button>
      </div>
    )
  }
  const seconds = since === null ? 0 : Math.floor((now - since) / 1000)
  if (seconds < patience) return <Loading />
  return (
    <div className={styles['waiting']}>
      <Spinner />
      <p role="status">Still waiting for {visibleText(server)}</p>
      <p className={styles['note']}>No answer for {seconds} s. Copies and programs that have files open there go first.</p>
      <Button icon="stop" onClick={stop}>
        Stop
      </Button>
    </div>
  )
}
