import { Button } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { Dialog } from '../../components/Dialog'
import { useOwnClick } from '../../components/ownClick'
import type { EngineError } from '../../engine/errors'
import { isOnlyAWay } from '../../engine/jump'
import type { Connection, Details } from '../../engine/types'
import { plural } from '../../lib/format'
import { joined } from './importWords'
import { useThing } from './volumeWords'

/** Asks what the engine wants to hear before it saves a change: whether the files are the same ones, or whether everybody may read them. */
export function ChangeQuestion({
  error: { details = {} },
  connection,
  onYes,
  onCopy,
  onClose,
}: {
  /** The refusal, of which `questionIn` knows the question. */
  error: EngineError
  /** The one that changes. A new one has none. */
  connection?: Connection
  onYes: () => void
  /** Leaves the connection as it is, and makes a second one with what was typed. */
  onCopy?: () => void
  onClose: () => void
}) {
  const isOwnClick = useOwnClick(true)
  const thing = useThing()
  if (details.make_public) {
    return (
      <ConfirmDialog danger title="Let everybody read it?" confirm="Yes, let everybody read it" onConfirm={onYes} onClose={onClose}>
        <p>Everybody on the internet can then read what you upload here.</p>
      </ConfirmDialog>
    )
  }
  const isWay = connection !== undefined && isOnlyAWay(connection)
  const { belongs, wrong } = usesText(details, thing)
  return (
    <Dialog
      title={isWay ? 'Does it lead to the same servers?' : 'Are the same files there?'}
      described
      onClose={onClose}
      footer={
        <>
          {/* It has the focus, so that a second Enter from the form does not say yes. */}
          <Button onClick={onClose} data-autofocus>
            Cancel
          </Button>
          {onCopy && <Button onClick={(event) => isOwnClick(event) && onCopy()}>Save as a new connection</Button>}
          <Button variant="primary" onClick={(event) => isOwnClick(event) && onYes()}>
            {isWay ? 'Yes, the same servers' : 'Yes, the same files'}
          </Button>
        </>
      }
    >
      <p>{belongs}</p>
      <p>{isWay ? 'If the new place does not lead to them, they cannot be reached any more.' : wrong}</p>
      {onCopy && <p>As a new connection, it stands beside this one, and this one stays as it is.</p>}
    </Dialog>
  )
}

/** What belongs to a connection, and what becomes of it if other files are at the new place. */
export function usesText({ uses, volumes = [], connections = [] }: Details, thing = 'folder'): { belongs: string; wrong: string } {
  const { transfers = 0, unfinished = 0, in_trash: inTrash = 0, unsent = 0, links = 0, jobs = 0 } = uses ?? {}
  const all: [n: number, one: string, many: string, wrong: string][] = [
    [transfers, 'transfer', 'transfers', 'these transfers will fail or go on at the wrong place'],
    [unfinished, 'unfinished copy', 'unfinished copies', 'what is left of unfinished copies stays at the old place'],
    [inTrash, 'thing in the trash', 'things in the trash', 'what is in the trash cannot be put back until you change this back'],
    // Also what was deleted before it was sent: that goes nowhere by itself, but people can put it back.
    [unsent, 'file that programs have saved and the server does not have', 'files that programs have saved and the server does not have', 'what the server does not have goes to the new place, also if somebody puts it back later'],
    [links, 'link to a file', 'links to files', 'the list “Shared” does not fit them'],
    [jobs, 'comparison of two folders', 'comparisons of two folders', 'what jobs know of their last run does not fit them, so the next run can take files for deleted that were never there'],
    [volumes.length, `${thing} of this computer`, `${thing}s of this computer`, `programs find those other files in the ${thing}s of this computer`],
    [connections.length, 'connection that needs it', 'connections that need it', 'connections that need it may not work any more or show those other files'],
  ]
  const there = all.filter(([n]) => n > 0)
  const isOne = there.length === 1 && there[0]?.[0] === 1
  return {
    belongs: `${joined(there.map(([n, one, many]) => plural(n, one, many)))} ${isOne ? 'belongs' : 'belong'} to this connection.`,
    wrong: `If other files are there, ${joined(there.map((each) => each[3]))}.`,
  }
}
