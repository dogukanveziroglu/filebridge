import { useState } from 'react'
import { Button } from '../components/Button'
import { Dialog } from '../components/Dialog'
import { ErrorPanel } from '../components/ErrorPanel'
import { Switch } from '../components/Field'
import { MenuButton } from '../components/Menu'
import { Loading } from '../components/States'
import { type EngineError, toEngineError } from '../engine/errors'
import { useEngine } from '../engine/hooks'
import type { AtSignIn } from '../engine/types'
import { Icon } from '../icons/Icon'
import { visibleText } from '../lib/text'
import { useRead } from '../screens/connections/read'
import styles from './Settings.module.css'
import { SpeedDialog } from './Speed'
import { useThemeItems } from './ThemeMenu'

/** What is about filebridge as a whole. It is one button, because a narrow window has no room for another. */
export function SettingsMenu() {
  const colours = useThemeItems()
  const [open, setOpen] = useState<'sign-in' | 'speed' | null>(null)
  return (
    <>
      <MenuButton
        iconOnly
        variant="quiet"
        label="Settings"
        icon="settings"
        items={[...colours, 'separator', { label: 'Limit the speed…', onSelect: () => setOpen('speed') }, { label: 'Start at the sign-in…', onSelect: () => setOpen('sign-in') }]}
      />
      {open === 'sign-in' && <SignInDialog onClose={() => setOpen(null)} />}
      {open === 'speed' && <SpeedDialog onClose={() => setOpen(null)} />}
    </>
  )
}

/** Whether the system starts the engine when its user signs in. */
function SignInDialog({ onClose }: { onClose: () => void }) {
  const { client } = useEngine()
  const [{ data, error }, readAgain] = useRead((from, signal) => from.atSignIn(signal))
  const [changed, setChanged] = useState<AtSignIn | null>(null)
  const [failure, setFailure] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const now = changed ?? data

  const change = async (on: boolean) => {
    if (busy) return
    setBusy(true)
    setFailure(null)
    try {
      setChanged(await client.setAtSignIn({ on }))
    } catch (err) {
      setFailure(toEngineError(err))
    }
    setBusy(false)
  }

  return (
    <Dialog title="Start at the sign-in" onClose={onClose}>
      {error && <ErrorPanel error={error} title="This could not be read" onRetry={readAgain} />}
      {!error && now === null && <Loading>Asking the engine…</Loading>}
      {now && (
        <>
          <Switch
            label="Start filebridge when I sign in"
            hint="The engine then runs in the background as soon as you sign in to its computer, and brings back the folders that are mounted whenever it starts."
            checked={now.on}
            aria-busy={busy || undefined}
            onChange={(on) => void change(on)}
          />
          {failure && <ErrorPanel error={failure} title="This could not be changed" />}
          {(now.problem || (now.on && now.notes.length > 0)) && (
            <ul className={styles['list']}>
              {now.problem && !failure && (
                <li className={styles['problem']}>
                  <Icon name="warning" />
                  <p>{visibleText(now.problem)}</p>
                </li>
              )}
              {now.on &&
                now.notes.map((text) => (
                  <li key={text}>
                    <Icon name="info" />
                    <p>{visibleText(text)}</p>
                  </li>
                ))}
            </ul>
          )}
          {now.can_repair && (
            <div>
              <Button busy={busy} onClick={() => void change(true)}>
                Switch it on again
              </Button>
            </div>
          )}
        </>
      )}
    </Dialog>
  )
}
