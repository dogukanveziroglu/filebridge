import type { MouseEvent } from 'react'
import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { useOwnClick } from '../../components/ownClick'
import { visibleText } from '../../lib/text'
import { whatText } from './listText'
import type { Picked } from './requests'

/** Asks before a drop moves something, because the hand can have slipped: "Move 3 files to "photos"?" */
export function MoveQuestion({
  picked,
  to,
  note,
  onAnswer,
}: {
  picked: Picked
  /** What the target is called. */
  to: string
  /** What the user has to know before a move, if it goes to another connection. */
  note: string | undefined
  /** Null if nothing shall happen. */
  onAnswer: (operation: 'move' | 'copy' | null) => void
}) {
  const isOwnClick = useOwnClick(true)
  const answer = (operation: 'move' | 'copy') => (event: MouseEvent) => {
    if (isOwnClick(event)) onAnswer(operation)
  }
  return (
    <Dialog
      title={`Move ${whatText(picked.rows)} to "${visibleText(to)}"?`}
      described
      onClose={() => onAnswer(null)}
      footer={
        <>
          <Button onClick={() => onAnswer(null)}>Cancel</Button>
          <Button onClick={answer('copy')}>Copy</Button>
          <Button variant="primary" data-autofocus onClick={answer('move')}>
            Move
          </Button>
        </>
      }
    >
      <p>{note ?? 'With "Copy", the originals stay where they are.'}</p>
    </Dialog>
  )
}
