import { useEffectEvent, useId, useLayoutEffect, useRef } from 'react'
import { Button, IconButton } from '../../components/Button'
import { EmptyState } from '../../components/States'
import type { Ways } from '../../engine/jump'
import { lacksSignIn } from '../../engine/signin'
import type { Connection } from '../../engine/types'
import { formatCount, plural } from '../../lib/format'
import { challengeIn, type Checked, type Checks, isStillAWay, reachedOf } from './checks'
import styles from './Imported.module.css'
import { programName } from './importWords'
import { useRead } from './read'

/**
 * What has just come from another program, above the list. Nothing is checked by itself: a wrong password
 * at thirty servers at once looks like an attack.
 */
export function Imported({
  connections,
  ways,
  checks,
  arrived,
  onSeen,
  onCheck,
  running,
  onClose,
}: {
  /** Those that are still there. */
  connections: readonly Connection[]
  /** Of all connections. */
  ways: ReadonlyMap<string, Ways>
  checks: Checks['last']
  /** They have come just now, so the user is taken here. `onSeen` ends that. */
  arrived: boolean
  onSeen: () => void
  onCheck: (ids: readonly string[]) => void
  /** Some of them are being checked, or wait for their turn. This message goes away with the list, and the checks do not. */
  running: boolean
  onClose: () => void
}) {
  const box = useRef<HTMLDivElement>(null)
  const text = useId()
  const seen = useEffectEvent(onSeen)
  useLayoutEffect(() => {
    if (!arrived) return
    box.current?.focus()
    seen()
  }, [arrived])

  // Some work without one, with the sign-in of this computer.
  const needsSignIn = (each: Connection) => lacksSignIn(each) && checks[each.id]?.state !== 'works'
  const unsigned = connections.filter(needsSignIn).length
  const ready = connections.filter((each) => !needsSignIn(each))
  // A server without files is all right if it leads to at least one of the others.
  const isFine = (id: string) => isStillAWay(checks[id], ways.get(id)) && reachedOf(ways.get(id), checks).length > 0
  const states = ready.map(({ id }) => (isFine(id) ? 'works' : stateOf(checks[id])))
  const count = (state: ReturnType<typeof stateOf>) => states.filter((each) => each === state).length
  const [works, waits, failed] = [count('works'), count('waits'), count('failed')]
  const done = works + waits + failed
  const open = ready.filter((_, n) => states[n] === undefined)
  return (
    <div ref={box} tabIndex={-1} role="group" aria-label="Imported connections" aria-describedby={text} className={styles['imported']}>
      <div id={text}>
        <h2>{plural(connections.length, 'connection was', 'connections were')} imported</h2>
        <p role="status">
          {ready.length > 0 &&
            (done === 0 && !running
              ? 'They are saved, but filebridge has not tried them yet.'
              : done < ready.length
                ? `${formatCount(done)} of ${formatCount(ready.length)} checked`
                : outcome(works, waits, failed))}{' '}
          {unsigned > 0 &&
            `${unsigned === connections.length ? (unsigned === 1 ? 'It still needs' : 'They still need') : `${formatCount(unsigned)} of them still ${unsigned === 1 ? 'needs' : 'need'}`} a sign-in. The list has a button for that.`}
        </p>
      </div>
      {(running || open.length > 0) && (
        <Button icon="refresh" busy={running} onClick={() => onCheck(open.map(({ id }) => id))}>
          {running ? 'Checking…' : done > 0 ? 'Check the others' : ready.length === 1 ? 'Check it' : 'Check all'}
        </Button>
      )}
      <IconButton icon="close" label="Close this message" onClick={onClose} />
    </div>
  )
}

/** The state of a check. A server that nobody has approved yet is a question, and nothing that is wrong. */
function stateOf(checked: Checked | undefined) {
  const challenge = challengeIn(checked)
  return challenge && challenge.old_fingerprint === undefined ? 'waits' : checked?.state
}

/** What has come out for all of them. */
function outcome(works: number, waits: number, failed: number): string {
  const all = works + waits + failed
  if (works === all) return all === 1 ? 'It works.' : 'All of them work.'
  const wait = 'for your approval of the server. The list has a button for that.'
  if (waits === all) return all === 1 ? `It waits ${wait}` : `They wait ${wait}`
  return [
    `${works === 0 ? 'None' : formatCount(works)} of ${formatCount(all)} ${works > 1 ? 'work' : 'works'}.`,
    waits > 0 && `${formatCount(waits)} ${waits === 1 ? 'waits' : 'wait'} ${wait}`,
    failed > 0 && (waits > 0 ? `${formatCount(failed)} ${failed === 1 ? 'does' : 'do'} not work: the list says why.` : 'The list says what is wrong.'),
  ]
    .filter(Boolean)
    .join(' ')
}

/** There is no server yet. If other programs know some, that is the fastest way to have them here. */
export function NoServers({ onAdd, onImport }: { onAdd: () => void; onImport: () => void }) {
  // Without an answer, there is nothing to offer, and that is all.
  const [{ data }] = useRead((client, signal) => client.importSources(signal))
  const programs = (data ?? []).filter(({ found }) => found).map(({ source }) => programName(source))
  return (
    <EmptyState
      icon="server"
      title="No servers yet"
      action={
        <div className={styles['buttons']}>
          {programs.length > 0 && (
            <Button icon="search" onClick={onImport}>
              Look at them
            </Button>
          )}
          <Button icon="plus" onClick={onAdd}>
            Add the first one
          </Button>
        </div>
      }
    >
      <p>Add a server or a cloud service to see its files next to those of this computer.</p>
      {programs.length > 0 && <p>filebridge has found the settings of {programs.join(' and ')} on this computer.</p>}
    </EmptyState>
  )
}
