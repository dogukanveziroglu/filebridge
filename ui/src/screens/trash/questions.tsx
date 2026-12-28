import { useState } from 'react'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { Checkbox } from '../../components/Field'
import { toast } from '../../components/Toast'
import { errorTitle, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { thingAround } from '../../engine/trash'
import type { Connection, TrashEntry } from '../../engine/types'
import { plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { baseName, parentOf } from '../transfers/words'
import styles from './Trash.module.css'
import { hasToBeRead, isMissing, type Numbers, questionFor, shortened, whatGoes, whereTheyWere, whyToLook } from './words'

/** How many things or warnings a question names. */
const mostNamed = 10

/** Asks before something is deleted for good. It is the only question, so it says everything that goes. */
export function EraseQuestion({
  chosen = [],
  inside = [],
  about,
  limits,
  stays,
  numbers,
  warnings = [],
  hasChanged = false,
  onConfirm,
  onClose,
}: {
  /** The entries that were chosen one by one. Those that somebody has to look at first are named. */
  chosen?: readonly TrashEntry[]
  /** What goes along with those because it is inside of them, as far as somebody has to look at it first. */
  inside?: readonly TrashEntry[]
  /** Which list is emptied, or which entries were chosen, in a sentence. */
  about: string
  /** That filebridge cannot delete some of it there, if that is known. */
  limits?: string | undefined
  /** What nobody deletes, although the user could think so. */
  stays?: string | undefined
  numbers: Numbers
  /** What the moves have said that have put the things there. */
  warnings?: readonly string[]
  /** The user has said yes to other numbers a moment ago. */
  hasChanged?: boolean
  onConfirm: () => Promise<unknown>
  onClose: () => void
}) {
  // The engine takes a yes as that of somebody who has read all of this.
  const first = [
    ...chosen.filter(hasToBeRead).map((entry) => whyToLook(entry)),
    ...inside.filter(hasToBeRead).map((entry) => whyToLook(entry, entry.path)),
  ]
  return (
    <ConfirmDialog
      danger
      title={questionFor(numbers, chosen.length === 1 ? chosen[0] : undefined)}
      confirm="Delete for good"
      dismiss={numbers.things === 1 ? 'Keep it' : 'Keep them'}
      onConfirm={onConfirm}
      onClose={onClose}
    >
      {hasChanged && (
        <p>
          <strong>The trash has changed meanwhile. This is what would go now.</strong>
        </p>
      )}
      {first.length > 0 && (
        <Listed title={first.length === 1 ? 'Look at this before you delete it:' : 'Look at these before you delete them:'}>
          {first}
        </Listed>
      )}
      {warnings.length > 0 && <Listed title="Warnings of the moves:">{shortened(warnings, 'The details of the moves have all of them.', mostNamed)}</Listed>}
      <p>{visibleText(about)}</p>
      {limits && <p>{limits}</p>}
      {stays && <p>{stays}</p>}
      {whatGoes(numbers).map((text) => (
        <p key={text}>{text}</p>
      ))}
    </ConfirmDialog>
  )
}

function Listed({ title, children: texts }: { title: string; children: readonly string[] }) {
  return (
    <div className={styles['listed']}>
      <p>
        <strong>{title}</strong>
      </p>
      <ul>
        {/* Two things can have the same name, and the texts of a question stay as they are. */}
        {texts.map((text, at) => (
          <li key={`${at} ${text}`}>{visibleText(text)}</li>
        ))}
      </ul>
    </div>
  )
}

/** Asks before entries go off the list although they may still be there. No file is touched. */
export function ForgetQuestion({
  entries,
  connections,
  others: connection,
  onAnswered,
  onClose,
}: {
  /** All of them have a problem. */
  entries: readonly TrashEntry[]
  connections: readonly Connection[] | null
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
  const inOthers = entries.flatMap((entry) => {
    const around = thingAround(entry.place)
    return entry.unproven && !isMissing(entry) && around !== null ? [`"${entry.path}" is inside of "${baseName(around)}"`] : []
  })
  const isInStore = entries.filter(isMissing).every(({ way }) => way !== 'folder')
  const forget = async () => {
    try {
      // Of all that are missing, the engine keeps those that can also be somewhere else. The chosen ones go by their ids.
      let { removed } = await engine.forgetTrash({ ids: entries.map(({ id }) => id) })
      const taken = () => `${plural(removed, 'entry', 'entries')} taken off the list`
      try {
        if (all) removed += (await engine.forgetTrash({ missing: true, ...(connection && { connection }) })).removed
        toast({ text: taken() })
      } catch (err) {
        // The question is over, because the chosen ones are off the list already.
        const error = toEngineError(err)
        const why = `${errorTitle(error)}. ${sentence(error.message)}`
        toast({ text: `${taken()}. The others may still be there: ${why}`, tone: 'danger' })
      }
    } finally {
      onAnswered() // whatever comes out of it, the list can be old by now
    }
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
      <p>{visibleText(whereTheyWere(entries, connections))}</p>
      {missing > 0 && (
        <p>
          {missing < entries.length && `${plural(missing, 'entry', 'entries')} of them ${missing === 1 ? 'was' : 'were'} not found. `}
          {isInStore
            ? `The bucket does not have ${one ? 'it' : 'them'} in the trash any more: its rules or another program have deleted ${one ? 'it' : 'them'}, or somebody has brought ${one ? 'it' : 'them'} back.`
            : `Do this only if you have deleted ${one ? 'it' : 'them'} yourself. If a disk is only away, connect that first.`}
        </p>
      )}
      {missing < entries.length && (
        <p>
          What is still there takes up space, and filebridge cannot find it any more.
          {one &&
            first &&
            (first.way === 'versions'
              ? ' The bucket keeps it, and only the console of the service can bring it back or delete it then.'
              : ` It is in the folder "${visibleText(parentOf(first.place))}".`)}
        </p>
      )}
      {inOthers.length > 0 && (
        <Listed
          title={`Something in ${inOthers.length === 1 ? 'this' : 'these'} can be nowhere else, and goes with what is around ${inOthers.length === 1 ? 'it' : 'them'} in the trash. Look for it before you delete that for good:`}
        >
          {shortened(inOthers, 'The list of the trash says which ones.', mostNamed)}
        </Listed>
      )}
      <p>No file is touched.</p>
      {missing === entries.length && connection !== undefined && (
        <Checkbox label="Also all others that were not found at their places, deleted or replaced" checked={all} onChange={setAll} />
      )}
    </ConfirmDialog>
  )
}
