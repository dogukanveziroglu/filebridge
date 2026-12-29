import { linkTo } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { errorTitle } from '../../engine/errors'
import { useTransfers } from '../../engine/hooks'
import type { Connection, TrashEntry } from '../../engine/types'
import { formatBytes, formatCount, formatTime, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { baseName, isTooEarly, parentOf, placeName } from '../transfers/words'
import styles from './Trash.module.css'
import { canComeBack, isBusy, isMissing, keptBy, lookFirst, tooEarly, whyUnproven } from './words'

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
  const { connection, path, place, kind, size, deleted_at: time, transfer, replaced, restoring, unclear, unproven, problem, way, objects, earlier, moved_to: movedTo } = entry
  // Of what is not there any more, nobody may say that something keeps it, or where it is.
  const isLost = isMissing(entry)
  const kept = isLost ? null : keptBy(entry)
  const facts: [string, string][] = [
    ['Was in', placeName({ connection, path: parentOf(path) }, connections)],
    // Nothing is at a place of its own if the bucket only hides it.
    way === 'versions'
      ? ['Is now', kept?.text ?? 'not found']
      : [isLost ? 'Should be in' : 'Is now in', placeName({ connection, path: parentOf(place) }, connections)],
    [replaced ? 'Replaced' : movedTo ? 'Moved' : 'Deleted', formatTime(time)],
    ...(objects !== null && kind !== 'file' ? [['Files', formatCount(objects)] satisfies [string, string]] : []),
    // Of a folder, only the originals of a move were counted, and what is in an object store.
    ...(kind === 'file' || size !== null ? [['Size', formatBytes(size)] satisfies [string, string]] : []),
    ...(earlier.count > 0 ? [['Earlier versions', `${formatCount(earlier.count)}, ${formatBytes(earlier.bytes)}`] satisfies [string, string]] : []),
  ]
  const busy = isBusy(entry)
  const by = transfers?.find(({ id }) => id === transfer)
  const isEarly = by !== undefined && isTooEarly(by)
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
          <Button variant="primary" icon="putBack" disabled={busy || !canComeBack(entry) || isEarly || isGone} onClick={onPutBack}>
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
      {!isGone && !busy && isEarly && <p>{tooEarly}.</p>}
      {!isGone && !busy && kept && <p>{kept.rules}.</p>}
      {!isGone && !busy && <State entry={entry} />}
      {/* If it is unclear, that has been said already. */}
      {!isGone && !busy && unproven && !problem && !unclear && <p>{`${lookFirst}: ${whyUnproven(entry)}`}</p>}
      {!isGone && !busy && problem && (
        <div className={styles['problem']}>
          <h3>{unproven && !isLost ? lookFirst : `The last try has failed: ${errorTitle(problem)}`}</h3>
          <p className="server-text">{sentence(problem.message)}</p>
          {problem.code === 'cannot_erase' && way === 'folder' && !problem.retryable && <p>You can delete it there with another program, and then take it off the list.</p>}
          <Button onClick={onForget}>Take off the list</Button>
        </div>
      )}
      {by && <a {...linkTo('transfers', { id: transfer })}>{replaced ? 'Show the copy that has replaced it' : movedTo ? 'Show the move' : 'Show the transfer that has deleted it'}</a>}
    </Dialog>
  )
}

/** What the user has to know before one of the buttons. */
function State({ entry }: { entry: TrashEntry }) {
  const { kind, incomplete, unclear, holds, replaced, earlier } = entry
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
          A part of {kind === 'file' ? 'it' : 'this folder'} may be gone, because deleting it for good had begun.{' '}
          {canComeBack(entry) ? 'What is left can still be put back.' : 'It cannot be put back any more, only deleted for good.'}
        </p>
      )}
      {earlier.count > 0 && <p>The bucket has kept earlier versions of it too. They go with it if you delete it for good.</p>}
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
