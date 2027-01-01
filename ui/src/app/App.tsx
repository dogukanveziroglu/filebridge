import { Activity, type ReactNode, useEffect, useRef } from 'react'
import { Toasts } from '../components/Toast'
import { Tooltips } from '../components/Tooltip'
import { useEngineState, useJobs } from '../engine/hooks'
import { needing } from '../engine/jobs'
import { cx } from '../lib/cx'
import { focusTitle, useKeptFocus } from '../lib/focus'
import { ConnectionsScreen } from '../screens/connections'
import { useHiddenDraft } from '../screens/connections/useDraft'
import { FilesScreen } from '../screens/files'
import { HiddenHandOvers } from '../screens/files/useUploads'
import { JobsScreen } from '../screens/jobs'
import { SharedScreen } from '../screens/shared'
import { TransfersScreen } from '../screens/transfers'
import { TrashScreen } from '../screens/trash'
import { UnsentScreen } from '../screens/unsent'
import styles from './App.module.css'
import { Connecting, SignIn, Unreachable } from './Gate'
import { useFront } from './front'
import { PauseStrip } from './Pause'
import { linkTo, type ScreenName, useQuery, useScreen } from './router'
import { SettingsMenu } from './Settings'
import { StatusBar } from './StatusBar'
import { useEngineWarnings, WarningStrip } from './Warnings'

const names: Record<ScreenName, string> = {
  files: 'Files',
  transfers: 'Transfers',
  jobs: 'Jobs',
  trash: 'Trash',
  unsent: 'Not sent',
  shared: 'Shared',
  connections: 'Connections',
}

/** Decides between the screens and the pages that stand in for them without an engine. */
export function App() {
  const link = useEngineState((state) => state.link)
  // Once something has been read, the screens stay alive below a break, with all that is open
  // and typed in them.
  const opened = useEngineState((state) => state.engine.data !== null || state.connections.data !== null)
  return (
    <>
      {link.state === 'signed_out' ? (
        <SignIn ended={link.ended} error={link.error} />
      ) : (
        <>
          {opened || link.state === 'online' ? <Shell /> : link.state === 'connecting' && <Connecting />}
          {link.state === 'unreachable' && <Unreachable />}
        </>
      )}
      <Toasts />
      <Tooltips />
    </>
  )
}

function Shell() {
  const screen = useScreen()
  const warnings = useEngineWarnings()
  useHiddenDraft()
  useFront()
  const nav = useRef<HTMLElement>(null)
  useKeptFocus(nav, () => nav.current?.querySelector<HTMLElement>('[aria-current]')) // a link can go away, see hasUnsent
  // Most people have no folder in which programs can write. Only the answer and not the list, or each file that a program saves would
  // draw all screens again.
  const hasUnsent = useEngineState(({ changes }) => changes.data?.some(({ state }) => state !== 'kept') ?? false)

  useEffect(() => {
    document.title = `${names[screen]} – filebridge`
    return () => {
      document.title = 'filebridge'
    }
  }, [screen])

  return (
    <div className={styles['shell']}>
      <header className={styles['top']}>
        <img src="/favicon.svg" alt="filebridge" width="20" height="20" />
        <nav ref={nav} aria-label="Screens">
          <ScreenLink name="files" />
          <ScreenLink name="transfers" />
          <JobsLink />
          <ScreenLink name="trash" />
          {(hasUnsent || screen === 'unsent') && <ScreenLink name="unsent" />}
          <ScreenLink name="shared" />
          <ScreenLink name="connections" />
        </nav>
        <SettingsMenu />
      </header>
      <WarningStrip warnings={warnings} />
      <PauseStrip />
      <main>
        <Pane name="files">
          <FilesScreen />
        </Pane>
        <Pane name="transfers">
          <TransfersScreen />
        </Pane>
        <Pane name="jobs">
          <JobsScreen />
        </Pane>
        <Pane name="trash">
          <TrashScreen />
        </Pane>
        <Pane name="unsent">
          <UnsentScreen />
        </Pane>
        <Pane name="shared">
          <SharedScreen />
        </Pane>
        <Pane name="connections">
          <ConnectionsScreen />
        </Pane>
      </main>
      <StatusBar warnings={warnings} />
      <HiddenHandOvers isHidden={screen !== 'files'} />
    </div>
  )
}

/** Says how many jobs need somebody, also while nobody looks at them. */
function JobsLink() {
  const n = needing(useJobs().data).length
  return <ScreenLink name="jobs" more={n > 0 ? ` (${n})` : ''} />
}

function ScreenLink({ name, more = '' }: { name: ScreenName; more?: string }) {
  const current = useScreen() === name
  useQuery(name) // the link leads to the last address of the screen, which changes
  return (
    <a {...linkTo(name)} aria-current={current ? 'page' : undefined} className={cx(styles['link'])}>
      {names[name]}
      {more}
    </a>
  )
}

/** A screen keeps its state while it is hidden, but its effects are stopped. */
function Pane({ name, children }: { name: ScreenName; children: ReactNode }) {
  const isVisible = useScreen() === name
  const box = useRef<HTMLDivElement>(null)
  const wasVisible = useRef(isVisible)
  // A link in a screen goes away with it, and the focus with the link. The navigation keeps it, and a screen
  // with a better place than its title has taken it already.
  useEffect(() => {
    const appears = isVisible && !wasVisible.current
    wasVisible.current = isVisible
    const held = document.activeElement
    const isLost = held === document.body || (held?.closest('main') && !box.current?.contains(held))
    if (appears && isLost) focusTitle(box.current)
  }, [isVisible])
  return (
    <Activity mode={isVisible ? 'visible' : 'hidden'}>
      <div ref={box} className={styles['pane']}>
        {children}
      </div>
    </Activity>
  )
}
