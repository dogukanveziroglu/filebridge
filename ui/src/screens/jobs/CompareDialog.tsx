import { useId, useState } from 'react'
import { navigate } from '../../app/router'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { RadioGroup } from '../../components/Field'
import { type EngineError, isAbort, toEngineError } from '../../engine/errors'
import { useConnections, useEngine } from '../../engine/hooks'
import { inOneDirection, sideNames } from '../../engine/jobs'
import type { Location, Mode } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { placeName } from '../transfers/words'
import { compareFolders } from './begin'
import styles from './Jobs.module.css'
import { modeText } from './words'

/** Asks what shall happen with the differences between two folders, and which one is the original. Nothing is changed before somebody has seen the plan. */
export function CompareDialog({ folders, first, onClose }: { folders: readonly [Location, Location]; first: 0 | 1; onClose: () => void }) {
  const engine = useEngine()
  const { data: connections } = useConnections()
  const id = useId()
  const [mode, setMode] = useState<Mode>('copy')
  const [original, setOriginal] = useState(first)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  const [a, b] = original === 0 ? folders : [folders[1], folders[0]]
  const names = sideNames({ a, b }, connections)
  const both = sideNames({ a: folders[0], b: folders[1] }, connections)

  const compare = async () => {
    setBusy(true)
    setError(null)
    try {
      await compareFolders(engine, { ...inOneDirection, name: '', a, b, mode, leave_out: [], with_system_files: false, may_delete: null })
      onClose()
    } catch (err) {
      setBusy(false)
      if (!isAbort(err)) setError(toEngineError(err))
    }
  }
  const show = async (other: string) => {
    try {
      const { job } = await engine.client.run(other)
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
            Compare
          </Button>
        </>
      }
    >
      <fieldset className={styles['question']}>
        <legend id={`${id}-mode`}>What shall happen?</legend>
        <RadioGroup
          labelledBy={`${id}-mode`}
          options={(['copy', 'mirror'] as const).map((value) => ({ value, label: modeText(value, names) }))}
          value={mode}
          onChange={(next) => setMode(next === 'mirror' ? 'mirror' : 'copy')}
        />
      </fieldset>
      <fieldset className={styles['question']}>
        <legend id={`${id}-original`}>Which one is the original?</legend>
        <RadioGroup
          labelledBy={`${id}-original`}
          options={folders.map((folder, n) => ({ value: String(n), label: n === 0 ? both.a : both.b, hint: visibleText(placeName(folder, connections)) }))}
          value={String(original)}
          onChange={(next) => setOriginal(next === '1' ? 1 : 0)}
        />
      </fieldset>
      <p className={styles['muted']}>Both folders are read first. Nothing is changed before you have seen what would happen.</p>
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
