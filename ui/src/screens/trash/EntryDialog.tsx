import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { errorTitle } from '../../engine/errors'
import { useTransfers } from '../../engine/hooks'
import type { Connection, TrashEntry } from '../../engine/types'
import { formatBytes, formatTime, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { baseName, parentOf, placeName } from '../transfers/words'
import styles from './Trash.module.css'
import { isBusy, isMissing, lookFirst, whyUnproven } from './words'

/** Everything about one entry. Its place counts most when filebridge cannot put it back. */
export function EntryDialog({
  entry,
  isGone,
  connections,
  onPutBack,
  onErase,
  onForget,
  onClose,
}: {
  entry: TrashEntry
  /** Somebody has put it back or deleted it since the dialog was opened. */
  isGone: boolean
  connections: readonly Connection[] | null
  onPutBack: () => void
  onErase: () => void
  onForget: () => void
  onClose: () => void
}) {
  const { data: transfers } = useTransfers()
  const { connection, path, place, kind, size, deleted_at: time, transfer, replaced, restoring, incomplete, unclear, unproven, problem, moved_to: movedTo } = entry
  const facts: [string, string][] = [
    ['Was in', placeName({ connection, path: parentOf(path) }, connections)],
    ['Is now in', placeName({ connection, path: parentOf(place) }, connections)],
    [replaced ? 'Replaced' : movedTo ? 'Moved' : 'Deleted', formatTime(time)],
    // Of a folder, only the originals of a move were counted.
    ...(kind === 'file' || size !== null ? [['Size', formatBytes(size)] satisfies [string, string]] : []),
  ]
  const busy = isBusy(entry)
  return (
    <Dialog
      title={visibleText(baseName(path))}
      onClose={onClose}
      footer={
        <>
          <Button icon="trash" className={styles['first']} disabled={busy || isGone} onClick={onErase}>
            Delete for good
          </Button>
          <Button onClick={onClose} data-autofocus>
            Close
          </Button>
          <Button variant="primary" icon="putBack" disabled={busy || incomplete || isGone} onClick={onPutBack}>
            Put back
          </Button>
        </>
      }
    >
      <dl className={styles['facts']}>
        {facts.map(([name, value]) => (
          <div key={name}>
            <dt>{name}</dt>
            <dd>{visibleText(value)}</dd>
          </div>
        ))}
      </dl>
      {isGone && <p>It is not in the trash any more.</p>}
      {!isGone && busy && <p>{restoring ? 'It is on its way back.' : 'It is being deleted for good.'}</p>}
      {movedTo && (
        <p>
          This is the original of something that was moved.
          {!unproven && ` Its copy went to "${visibleText(placeName(movedTo, connections))}" and was verified then.`}
        </p>
      )}
      {!isGone && !busy && <State entry={entry} />}
      {/* If it is unclear, that has been said already. */}
      {!isGone && !busy && unproven && !problem && !unclear && <p>{`${lookFirst}: ${whyUnproven(entry)}`}</p>}
      {!isGone && !busy && problem && (
        <div className={styles['problem']}>
          <h3>{unproven && !isMissing(entry) ? lookFirst : `The last try has failed: ${errorTitle(problem)}`}</h3>
          <p className="server-text">{sentence(problem.message)}</p>
          {problem.code === 'cannot_erase' && !problem.retryable && <p>You can delete it there with another program, and then take it off the list.</p>}
          <Button onClick={onForget}>Take off the list</Button>
        </div>
      )}
      {transfers?.some(({ id }) => id === transfer) && <a {...linkTo('transfers', { id: transfer })}>{replaced ? 'Show the copy that has replaced it' : movedTo ? 'Show the move' : 'Show the transfer that has deleted it'}</a>}
    </Dialog>
  )
}

/** What the user has to know before one of the buttons. */
function State({ entry: { incomplete, unclear, holds, replaced } }: { entry: TrashEntry }) {
  return (
    <>
      {replaced && (
        <p>
          This is the old version of a file that a copy has replaced. If you put it back and its name is taken, it gets
          another one.
        </p>
      )}
      {incomplete && (
        <p>
          A part of this folder may be gone, because deleting it for good had begun. It cannot be put back any more, only
          deleted for good.
        </p>
      )}
      {unclear && <p>Nobody knows whether it has got here, and whether all of it has. Look at its old place too.</p>}
      {holds > 0 && (
        <p>
          {plural(holds, 'other entry', 'other entries')} of the trash {holds === 1 ? 'is' : 'are'} inside of this folder and{' '}
          {holds === 1 ? 'goes' : 'go'} with it.
        </p>
      )}
    </>
  )
}
