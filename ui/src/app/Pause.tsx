import { useState } from 'react'
import { Button } from '../components/Button'
import { MenuButton } from '../components/Menu'
import { toastError } from '../components/Toast'
import { isAbort, toEngineError } from '../engine/errors'
import { useEngine, useEngineState, usePause } from '../engine/hooks'
import type { NewPause } from '../engine/types'
import { Icon } from '../icons/Icon'
import { formatTime } from '../lib/format'
import { linkTo } from './router'
import styles from './Pause.module.css'

const hour = 3600
/** When a pause until the morning ends, by the clock of the computer with the engine. The icon and the commands say the same. */
const morning = '08:00'

/** "until 08:00", or with the day if that is not today. */
export function untilText(until: string, now = new Date()): string {
  const text = formatTime(until)
  return `until ${text.slice(0, 10) === formatTime(now.toISOString()).slice(0, 10) ? text.slice(-5) : text}`
}

function useSteps() {
  const store = useEngine()
  const [busy, setBusy] = useState(false)
  const run = (action: () => Promise<unknown>) => {
    setBusy(true)
    action()
      .catch((err: unknown) => {
        if (!isAbort(err)) toastError(toEngineError(err))
      })
      .finally(() => setBusy(false))
  }
  return { busy, pause: (how: NewPause) => run(() => store.pauseAll(how)), goOn: () => run(() => store.resumeAll()) }
}

/** Says on each page that everything is paused: a pause that somebody has forgotten is a backup that does not come. */
export function PauseStrip() {
  const pause = usePause()
  const room = useEngineState((state) => state.room.data)
  const hasFolders = useEngineState((state) => state.volumes.data?.some(({ state: is }) => is !== 'off') ?? false)
  const canWrite = useEngineState((state) => state.volumes.data?.some(({ state: is, read_only: isOnlyRead }) => is !== 'off' && !isOnlyRead) ?? false)
  const { busy, goOn } = useSteps()
  return (
    // Always there, because screen readers only follow a region that they know already.
    <div role="status">
      {pause?.paused && (
        <div className={styles['strip']}>
          <Icon name="pause" />
          <p>
            {`Everything is paused${pause.until === null ? '' : ` ${untilText(pause.until)}`}. Transfers and comparisons wait, and so does what programs save.`}
            {hasFolders && ` What programs open in your folders still comes from the server${canWrite ? ', and what they rename or delete there happens at once' : ''}.`}
          </p>
          <Button variant="primary" icon="play" busy={busy} onClick={goOn}>
            Go on
          </Button>
        </div>
      )}
      {room?.is_low && (
        <div className={`${styles['strip']} ${styles['low']}`}>
          <Icon name="warning" />
          <p>
            {`The room for files that wait to be sent is ${Math.min(99, Math.floor((room.used * 100) / Math.max(1, room.most)))}% full. When it is full, programs cannot save in your folders any more.`}
          </p>
          <a {...linkTo('unsent', {})}>Show the files</a>
        </div>
      )}
    </div>
  )
}

/** Makes everything wait. While it does, the strip above the screens has the way back. */
export function PauseButton() {
  const pause = usePause()
  const { pause: start } = useSteps()
  if (pause === null || pause.paused) return null
  return (
    <MenuButton
      iconOnly
      variant="quiet"
      label="Pause everything"
      icon="pause"
      items={[
        { label: 'Pause everything for an hour', onSelect: () => start({ seconds: hour }) },
        { label: `Pause everything until the morning (${morning})`, onSelect: () => start({ until: morning }) },
        { label: 'Pause everything until I go on', onSelect: () => start({}) },
      ]}
    />
  )
}
