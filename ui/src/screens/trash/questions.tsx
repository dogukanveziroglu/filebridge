import { useState } from 'react'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { Checkbox } from '../../components/Field'
import { toast } from '../../components/Toast'
import { useEngine } from '../../engine/hooks'
import type { TrashEntry } from '../../engine/types'
import { plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { baseName, parentOf } from '../transfers/words'
import { isMissing, type Numbers, whatGoes } from './words'

/** Asks before something is deleted for good. It is the only question, so it says everything that goes. */
export function EraseQuestion({
  name,
  place,
  numbers,
  hasChanged = false,
  news = [],
  onConfirm,
  onClose,
}: {
  /** That of the only entry that was chosen. */
  name?: string | undefined
  /** Whose trash is emptied, in words. */
  place?: string
  numbers: Numbers
  /** The user has said yes to other numbers a moment ago. */
  hasChanged?: boolean
  /** The entries with something in their place that nobody has chosen yet. All of them have a problem. */
  news?: readonly TrashEntry[]
  onConfirm: () => Promise<unknown>
  onClose: () => void
}) {
  return (
    <ConfirmDialog
      danger
      title={`Delete ${name === undefined ? plural(numbers.things, 'thing') : `"${visibleText(name)}"`} for good?`}
      confirm="Delete for good"
      dismiss={numbers.things === 1 ? 'Keep it' : 'Keep them'}
      onConfirm={onConfirm}
      onClose={onClose}
    >
      {news.length > 0 && (
        <p>
          <strong>{news.length === 1 ? 'Look at this before you delete it:' : 'Look at these before you delete them:'}</strong>
        </p>
      )}
      {news.map(({ id, path, problem }) => (
        <p key={id} className="server-text">{`"${visibleText(path)}": ${sentence(problem?.message ?? '')}`}</p>
      ))}
      {hasChanged && (
        <p>
          <strong>The trash has changed meanwhile. This is what would go now.</strong>
        </p>
      )}
      {place !== undefined && <p>This empties the trash of {visibleText(place)}.</p>}
      {whatGoes(numbers).map((text) => (
        <p key={text}>{text}</p>
      ))}
    </ConfirmDialog>
  )
}

/** Asks before entries go off the list although they may still be there. No file is touched. */
export function ForgetQuestion({
  entries,
  others,
  onAnswered,
  onClose,
}: {
  /** All of them have a problem. */
  entries: readonly TrashEntry[]
  /** The connection whose other missing entries can go too, with null for all of them. Undefined if there are none. */
  others: string | null | undefined
  onAnswered: () => void
  onClose: () => void
}) {
  const engine = useEngine()
  const [all, setAll] = useState(false)
  const [first] = entries
  const one = entries.length === 1
  const missing = entries.filter(isMissing).length
  const forget = async () => {
    const which = all ? { missing: true, ...(others && { connection: others }) } : { ids: entries.map(({ id }) => id) }
    // Whatever comes out of it, the list can be old by now.
    const { removed } = await engine.forgetTrash(which).finally(onAnswered)
    toast({ text: `${plural(removed, 'entry', 'entries')} taken off the list` })
  }
  return (
    <ConfirmDialog
      danger
      title={`Take ${one && first ? `"${visibleText(baseName(first.path))}"` : plural(entries.length, 'entry', 'entries')} off the list?`}
      confirm="Take off the list"
      dismiss={one ? 'Keep it' : 'Keep them'}
      onConfirm={forget}
      onClose={onClose}
    >
      {missing > 0 && (
        <p>
          {missing < entries.length && `${plural(missing, 'entry', 'entries')} of them ${missing === 1 ? 'was' : 'were'} not found. `}
          Do this only if you have deleted {one ? 'it' : 'them'} yourself. If a disk is only away, connect that first.
        </p>
      )}
      {missing < entries.length && (
        <p>
          What is still there takes up space, and filebridge cannot find it any more.
          {one && first && ` It is in the folder "${visibleText(parentOf(first.place))}".`}
        </p>
      )}
      <p>No file is touched.</p>
      {missing === entries.length && others !== undefined && (
        <Checkbox label="Also all others that were not found at their places" checked={all} onChange={setAll} />
      )}
    </ConfirmDialog>
  )
}
