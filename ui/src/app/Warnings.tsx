import { useLayoutEffect, useState } from 'react'
import { Button } from '../components/Button'
import { Dialog } from '../components/Dialog'
import { errorTitle } from '../engine/errors'
import { useEngineState } from '../engine/hooks'
import { Icon } from '../icons/Icon'
import { sentence, visibleText } from '../lib/text'
import styles from './Warnings.module.css'

export interface EngineWarnings {
  all: string[]
  /** The ones that the user has not put away yet. */
  fresh: string[]
  hide: () => void
}

/** What the engine warns about, with the state of its store in words. */
export function useEngineWarnings(): EngineWarnings {
  const { data, error } = useEngineState((state) => state.engine)
  const [seen, setSeen] = useState<ReadonlySet<string>>(new Set())
  const all = [...(data?.warnings ?? [])]
  if (data && data.store !== 'ready') all.unshift(`${errorTitle({ code: `store_${data.store}` })}.`)
  if (error) all.unshift(`The state of the engine could not be read, so its warnings may be old. ${sentence(error.message)}`)
  return { all, fresh: all.filter((text) => !seen.has(text)), hide: () => setSeen(new Set(all)) }
}

/** Shows a new warning above the screens until the user has put it away. */
export function WarningStrip({ warnings: { all, fresh, hide } }: { warnings: EngineWarnings }) {
  const [open, setOpen] = useState(false)
  const first = fresh[0]
  // The strip makes the screen lower. Whoever works with the keys must not lose sight of the place where they are.
  useLayoutEffect(() => {
    const held = document.activeElement
    if (first !== undefined && held?.closest('main') && held.matches(':focus-visible')) held.scrollIntoView({ block: 'nearest' })
  }, [first])
  return (
    <>
      {/* Always there, because screen readers only follow a region that they know already. */}
      <div role="status">
        {first !== undefined && (
          <div className={styles['strip']}>
            <Icon name="warning" />
            <p>{visibleText(first)}</p>
            {fresh.length > 1 && (
              <Button variant="quiet" onClick={() => setOpen(true)}>
                Show all {fresh.length}
              </Button>
            )}
            <Button variant="quiet" onClick={hide}>
              Hide
            </Button>
          </div>
        )}
      </div>
      {open && <WarningDialog warnings={all} onClose={() => setOpen(false)} />}
    </>
  )
}

export function WarningDialog({ warnings, onClose }: { warnings: readonly string[]; onClose: () => void }) {
  return (
    <Dialog title="Warnings of the engine" onClose={onClose}>
      <ul className={styles['list']}>
        {warnings.map((text) => (
          <li key={text}>
            <Icon name="warning" />
            <p>{visibleText(text)}</p>
          </li>
        ))}
      </ul>
    </Dialog>
  )
}
