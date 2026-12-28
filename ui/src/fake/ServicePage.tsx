import { useState } from 'react'
import { Button } from '../components/Button'

const channel = () => new BroadcastChannel('filebridge-fake-sign-in')

/** Tells the fake engine, which is in another tab, what the person at the page of the service has done. */
export function onService(listen: (yes: boolean, state: string) => void): void {
  channel().addEventListener('message', ({ data }: MessageEvent<{ yes: boolean; state: string }>) => listen(data.yes, data.state))
}

/** Stands for the sign-in page of every service. No real one is ever asked. */
export function ServicePage() {
  const query = new URLSearchParams(window.location.search)
  const state = query.get('state') ?? ''
  const [done, setDone] = useState<boolean | null>(null)
  const say = (yes: boolean) => {
    // A channel has no target: only pages of the same origin can hear it.
    // oxlint-disable-next-line unicorn/require-post-message-target-origin
    channel().postMessage({ yes, state })
    setDone(yes)
  }
  return (
    <main style={{ display: 'grid', gap: 16, justifyItems: 'start', maxWidth: 560, margin: '48px auto', padding: 16 }}>
      <h1>Not a real service</h1>
      {done === null ? (
        <>
          <p>This page stands for the sign-in page of “{query.get('service')}”. Does filebridge get into the files?</p>
          <div style={{ display: 'flex', gap: 8 }}>
            <Button variant="primary" onClick={() => say(true)}>
              Yes
            </Button>
            <Button onClick={() => say(false)}>No</Button>
          </div>
          <p>A browser on another computer would end at this address:</p>
          <p style={{ overflowWrap: 'anywhere' }}>
            <code>http://localhost:53682/?code=fake&amp;state={state}</code>
          </p>
        </>
      ) : (
        <p>{done ? 'You are signed in.' : 'You are not signed in.'} You can close this page and go back to filebridge.</p>
      )}
    </main>
  )
}
