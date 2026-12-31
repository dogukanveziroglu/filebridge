import { useId, useState } from 'react'
import { navigate } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { RadioGroup } from '../../components/Field'
import { type EngineError, isAbort, toEngineError } from '../../engine/errors'
import { keyOfName } from '../../engine/handover'
import { useConnections, useEngine } from '../../engine/hooks'
import { inOneDirection, sideNames } from '../../engine/jobs'
import type { Entry, Location, Mode } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { placeName } from '../transfers/words'
import { compareFolders } from './begin'
import styles from './Jobs.module.css'
import { lastName, modeText, type Names } from './words'

/**
 * Which of two folders is the original, as long as nobody has said it: never one that is empty beside one that is not. Else it is the one on this computer,
 * and between two of one kind the one on the left. The pane that was used last says nothing: people open the original first and then its copy.
 */
export function likelyOriginal(folders: readonly [Location, Location], isEmpty: readonly [boolean, boolean]): 0 | 1 {
  if (isEmpty[0] !== isEmpty[1]) return isEmpty[0] ? 1 : 0
  const [isHere, isThere] = folders.map(({ connection }) => connection === 'local')
  return !isHere && isThere ? 1 : 0
}

/** What somebody wants to compare: the folder that is selected in a pane, or the one that is open there. */
export interface Compared {
  folders: readonly [Location, Location]
  /**
   * Only one of the two is a selected folder. Then the other one can also be the folder with the same name in the one that is open there, and people mean
   * that more often: it is where a copy of the selected folder comes. `open` is which of the two is an open one.
   */
  counterpart?: { open: 0 | 1; folder: Location; isThere: boolean }
  /** Something else is selected, such as files, and that is not what is compared. */
  hasOthers: boolean
}

interface Shown {
  place: Location | null
  /** The one folder that is selected, if nothing else is. */
  picked: Location | null
  hasOthers: boolean
  /** The entries of the open folder, as far as they are known. */
  entries: readonly Pick<Entry, 'name' | 'kind' | 'path'>[]
}

/** What *Compare…* means with these two panes. */
export function comparedIn(left: Shown, right: Shown): Compared | null {
  const [a, b] = [left.picked ?? left.place, right.picked ?? right.place]
  if (!a || !b) return null
  const compared: Compared = { folders: [a, b], hasOthers: left.hasOthers || right.hasOthers }
  if ((left.picked === null) === (right.picked === null)) return compared
  const [picked, open, pane] = left.picked ? [a, b, right] : [b, a, left]
  const name = lastName(picked.path)
  // A Mac can write é in another way than a server, and the engine makes no second folder that looks the same.
  if (keyOfName(lastName(open.path)) === keyOfName(name)) return compared // it is open already
  const same = pane.entries.find((entry) => entry.name === name) ?? pane.entries.find((entry) => keyOfName(entry.name) === keyOfName(name))
  const folder = { connection: open.connection, path: same?.path ?? (open.path === '' ? name : `${open.path}/${name}`) }
  if ((same && same.kind !== 'folder') || (folder.connection === picked.connection && folder.path === picked.path)) return compared
  return { ...compared, counterpart: { open: left.picked ? 1 : 0, folder, isThere: same !== undefined } }
}

/** People know from copying that a folder comes into the open one. Here the two folders themselves are compared. */
function intoText(a: Location, b: Location, names: Names, isAsked: boolean): string | null {
  const [from, to] = [a, b].map(({ path }) => lastName(path))
  if (!from || keyOfName(from) === keyOfName(to ?? '')) return null
  return `What is in ${names.a} goes right into ${names.b}, not into a folder “${visibleText(from)}” there.${isAsked ? '' : ' If you want such a folder, make it first and open it.'}`
}

/** Asks which one of two folders is the original, and what shall happen with the differences. Nothing is changed before somebody has seen the plan. */
export function CompareDialog({ compared: { folders: shown, counterpart, hasOthers }, isEmpty, onClose }: { compared: Compared; isEmpty: readonly [boolean, boolean]; onClose: () => void }) {
  const engine = useEngine()
  const { data: connections } = useConnections()
  const id = useId()
  const [mode, setMode] = useState<Mode>('copy')
  const [takesOpen, setTakesOpen] = useState(counterpart === undefined)
  const other = takesOpen ? undefined : counterpart
  const folders: readonly [Location, Location] = !other ? shown : other.open === 0 ? [other.folder, shown[1]] : [shown[0], other.folder]
  /** Its folder is made first, so it has nothing that anybody could want to copy. */
  const isMade = other !== undefined && !other.isThere
  const [said, setSaid] = useState<0 | 1 | null>(null)
  const original = other && isMade ? (other.open === 0 ? 1 : 0) : (said ?? likelyOriginal(folders, other ? [false, false] : isEmpty))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const [a, b] = original === 0 ? folders : [folders[1], folders[0]]
  const names = sideNames({ a, b }, connections)
  const both = sideNames({ a: folders[0], b: folders[1] }, connections)
  const into = intoText(a, b, names, counterpart !== undefined)
  const open = counterpart && sideNames({ a: shown[counterpart.open === 0 ? 1 : 0], b: shown[counterpart.open] }, connections)
  const name = counterpart && visibleText(lastName(counterpart.folder.path))

  const compare = async () => {
    setBusy(true)
    setError(null)
    try {
      if (isMade) {
        // Two presses, or another window, can have made it. A file with that name is what the comparison refuses then.
        await engine.client.createFolder(b.connection, { path: b.path }).catch((err: unknown) => {
          if (toEngineError(err).code !== 'exists') throw err
        })
      }
      await compareFolders(engine, { ...inOneDirection, name: '', a, b, mode, leave_out: [], with_system_files: false, may_delete: null })
      onClose()
    } catch (err) {
      setBusy(false)
      if (!isAbort(err)) setError(toEngineError(err))
    }
  }
  const show = async (busyRun: string) => {
    try {
      const { job } = await engine.client.run(busyRun)
      onClose()
      navigate('jobs', { id: job })
    } catch (err) {
      setError(toEngineError(err))
    }
  }
  const run = error?.code === 'in_use' ? error.details?.run : undefined
  return (
    <Dialog
      title={`Compare ${both.a} and ${both.b}`}
      onClose={onClose}
      onSubmit={() => {
        if (!busy) void compare()
      }}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy}>
            {isMade ? `Make “${name}” and compare` : 'Compare'}
          </Button>
        </>
      }
    >
      {counterpart && open && (
        <fieldset className={styles['question']}>
          <legend id={`${id}-with`}>Compare the selected folder {open.a} with what?</legend>
          <RadioGroup
            labelledBy={`${id}-with`}
            options={[
              counterpart.isThere
                ? { value: 'same', label: `“${name}” in ${open.b}`, hint: visibleText(placeName(counterpart.folder, connections)) }
                : { value: 'same', label: `Make “${name}” in ${open.b} and compare with it` },
              { value: 'open', label: `${open.b} itself` },
            ]}
            value={takesOpen ? 'open' : 'same'}
            onChange={(next) => {
              setTakesOpen(next === 'open')
              setSaid(null) // it was said about another folder
            }}
          />
        </fieldset>
      )}
      {!isMade && (
        <fieldset className={styles['question']}>
          <legend id={`${id}-original`}>Which one is the original?</legend>
          <RadioGroup
            labelledBy={`${id}-original`}
            options={folders.map((folder, n) => ({ value: String(n), label: n === 0 ? both.a : both.b, hint: visibleText(placeName(folder, connections)) }))}
            value={String(original)}
            onChange={(next) => setSaid(next === '1' ? 1 : 0)}
          />
        </fieldset>
      )}
      <fieldset className={styles['question']}>
        <legend id={`${id}-mode`}>What shall happen?</legend>
        <RadioGroup
          labelledBy={`${id}-mode`}
          options={(['copy', 'mirror'] as const).map((value) => ({ value, label: modeText(value, names) }))}
          value={mode}
          onChange={(next) => setMode(next === 'mirror' ? 'mirror' : 'copy')}
        />
      </fieldset>
      {into && <p className={styles['muted']}>{into}</p>}
      {hasOthers && <p className={styles['muted']}>These are the open folders. Of what is selected, only a single folder can be compared.</p>}
      <p className={styles['muted']}>
        {isMade ? `Only the new folder is made now. No file is copied before you have seen what would happen.` : 'Both folders are read first. Nothing is changed before you have seen what would happen.'}
      </p>
      {error && <ErrorPanel title={error.details?.field ? 'These two folders cannot be compared' : undefined} error={error} />}
      {run && (
        <p>
          <Button
            onClick={() => {
              void show(run)
            }}
          >
            Show that comparison
          </Button>
        </p>
      )}
    </Dialog>
  )
}
