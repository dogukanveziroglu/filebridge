import { useId, useState } from 'react'
import { Button } from '../components/Button'
import { Dialog } from '../components/Dialog'
import { ErrorPanel } from '../components/ErrorPanel'
import { RadioGroup, Switch } from '../components/Field'
import { MenuButton, type MenuItem } from '../components/Menu'
import { Loading } from '../components/States'
import { type EngineError, toEngineError } from '../engine/errors'
import { useEngine, useEngineState } from '../engine/hooks'
import type { AtSignIn, DoubleClick, NewNotices, NoticeLevel, Notices } from '../engine/types'
import { Icon } from '../icons/Icon'
import { visibleText } from '../lib/text'
import { useRead } from '../screens/connections/read'
import styles from './Settings.module.css'
import { SpeedDialog } from './Speed'
import { useThemeItems } from './ThemeMenu'

/** What is about filebridge as a whole. It is one button, because a narrow window has no room for another. */
export function SettingsMenu() {
  const colours = useThemeItems()
  const doubleClick = useDoubleClickItems()
  const [open, setOpen] = useState<'sign-in' | 'speed' | 'notices' | null>(null)
  return (
    <>
      <MenuButton
        iconOnly
        variant="quiet"
        label="Settings"
        icon="settings"
        items={[...colours, 'separator', ...doubleClick, 'separator', { label: 'Limit the speed…', onSelect: () => setOpen('speed') }, { label: 'Notifications…', onSelect: () => setOpen('notices') }, { label: 'Start at the sign-in…', onSelect: () => setOpen('sign-in') }]}
      />
      {open === 'sign-in' && <SignInDialog onClose={() => setOpen(null)} />}
      {open === 'speed' && <SpeedDialog onClose={() => setOpen(null)} />}
      {open === 'notices' && <NoticesDialog onClose={() => setOpen(null)} />}
    </>
  )
}

const doubleClicks: readonly { what: DoubleClick; label: string }[] = [
  { what: 'preview', label: 'A double-click on a file shows a preview' },
  { what: 'details', label: '… shows its details' },
  { what: 'edit', label: '… opens it in its program to edit' },
  { what: 'read', label: '… opens it in its program to read' },
]

/** What a double-click on a file does. The engine keeps it, because each of its starts is another page for the browser. */
function useDoubleClickItems(): MenuItem[] {
  const engine = useEngine()
  const now = useEngineState((state) => state.shown?.double_click) ?? 'preview'
  return doubleClicks.map(({ what, label }) => ({ label, checked: what === now, onSelect: () => engine.setDoubleClick(what) }))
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

const levels: { value: NoticeLevel; label: string; hint: string }[] = [
  { value: 'all', label: 'Everything', hint: 'Also when something that took longer than a minute is done, and when a folder is away for more than five minutes or is back.' },
  { value: 'needs', label: 'Only what needs me', hint: 'Such as a sign-in, or files that could not be sent.' },
  { value: 'off', label: 'Nothing', hint: 'The icon still shows an exclamation mark if something needs you.' },
]

/** What the icon tells while no page is in front. */
function NoticesDialog({ onClose }: { onClose: () => void }) {
  const { client } = useEngine()
  const question = useId()
  const [{ data, error }, readAgain] = useRead((from, signal) => from.notices(signal))
  const [changed, setChanged] = useState<Notices | null>(null)
  const [failure, setFailure] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const now = changed ?? data

  const change = async (to: NewNotices) => {
    if (busy) return
    setBusy(true)
    setFailure(null)
    try {
      setChanged(await client.setNotices(to))
    } catch (err) {
      setFailure(toEngineError(err))
    }
    setBusy(false)
  }

  return (
    <Dialog title="Notifications" onClose={onClose}>
      {error && <ErrorPanel error={error} title="This could not be read" onRetry={readAgain} />}
      {!error && now === null && <Loading>Asking the engine…</Loading>}
      {now && now.problem !== '' && (
        <ul className={styles['list']}>
          <li className={styles['problem']}>
            <Icon name="warning" />
            <p>{visibleText(now.problem)}</p>
          </li>
        </ul>
      )}
      {now && now.problem === '' && (
        <>
          <p>They come from the icon of filebridge in the tray, while nobody looks at this page. They never have the name of a file.</p>
          <p id={question}>Tell me about</p>
          <RadioGroup
            labelledBy={question}
            value={now.show}
            options={levels}
            onChange={(show) => void change({ show: levels.find(({ value }) => value === show)?.value ?? now.show, names: now.names })}
          />
          <Switch
            label="With the names of servers and jobs"
            hint="Everybody who sees your screen can read them, also while it is locked if your system shows notifications then."
            checked={now.names}
            disabled={now.show === 'off'}
            onChange={(names) => void change({ show: now.show, names })}
          />
          {failure && <ErrorPanel error={failure} title="This could not be changed" />}
        </>
      )}
    </Dialog>
  )
}
