import { type ReactNode, useState } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { useOwnClick } from '../../components/ownClick'
import type { EngineError } from '../../engine/errors'
import { encrypts, isEncrypted, leavesFiles } from '../../engine/lens'
import type { Connection } from '../../engine/types'
import { visibleText } from '../../lib/text'

/** The encrypted folder into which something would go as it is, if that is why the engine has refused a request. */
export function pastOf({ code, details }: EngineError, connections: readonly Connection[] | null): Connection | undefined {
  return code === 'bad_request' ? connections?.find((each) => each.id === details?.connection && isEncrypted(each)) : undefined
}

type Verb = 'copy' | 'move'
/** Null if nothing shall happen. */
type Answer = 'open' | 'plain' | null

/** Asks before something goes into an encrypted folder without being encrypted. Nothing has begun as long as nobody has answered. */
export function usePastQuestion(): { ask: (encrypted: Connection, verb: Verb) => Promise<Answer>; question: ReactNode } {
  const [open, setOpen] = useState<{ encrypted: Connection; verb: Verb; onAnswer: (answer: Answer) => void } | null>(null)
  const ask = (encrypted: Connection, verb: Verb) =>
    new Promise<Answer>((resolve) =>
      setOpen({
        encrypted,
        verb,
        onAnswer: (answer) => {
          setOpen(null)
          resolve(answer)
        },
      }),
    )
  return { ask, question: open && <PastDialog {...open} /> }
}

function PastDialog({ encrypted, verb, onAnswer }: { encrypted: Connection; verb: Verb; onAnswer: (answer: Answer) => void }) {
  const isOwnClick = useOwnClick(true)
  const label = visibleText(encrypted.label)
  const isSealed = encrypts(encrypted)
  const there = !isSealed
    ? `“${label}” encrypts nothing either, but it cannot open such files.`
    : leavesFiles(encrypted)
      ? `“${label}” encrypts only the names, so everybody can read the files there too, but it cannot open such files.`
      : `In “${label}”, the same folder encrypts everything.`
  return (
    <Dialog
      title={isSealed ? (leavesFiles(encrypted) ? 'Only the names in this folder are encrypted' : 'This folder is encrypted') : `This folder belongs to “${label}”`}
      described
      onClose={() => onAnswer(null)}
      footer={
        <>
          <Button onClick={() => onAnswer(null)}>Cancel</Button>
          <Button onClick={(event) => isOwnClick(event) && onAnswer('plain')}>{verb === 'copy' ? 'Copy' : 'Move'} without encryption</Button>
          <Button variant="primary" data-autofocus onClick={(event) => isOwnClick(event) && onAnswer('open')}>
            Open “{label}”
          </Button>
        </>
      }
    >
      <p>
        What you {verb} here directly is not encrypted, so everybody who can read this folder at the server can read it.{' '}
        {there} Open that one, and {verb} the files there.
      </p>
    </Dialog>
  )
}
