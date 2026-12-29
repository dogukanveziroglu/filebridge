import { type ReactNode, useEffect, useRef, useState } from 'react'
import { navigate } from '../../app/router'
import { Button, Spinner } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { useOwnClick } from '../../components/ownClick'
import { toast } from '../../components/Toast'
import { fromPayload, isAbort } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import styles from './Files.module.css'
import type { Picked } from './requests'
import { confirmFor, type Counted, countingText, isMuch, nothing, sizeOfAll, sizeTexts, titleFor, waitingText, type Wish } from './sizes'

/** Most answers come sooner, and then no dialog flickers. */
const aMoment = 300

interface Question {
  picked: Picked
  wish: Wish
  /** What was counted so far, or all of it. */
  size: Counted
  onNo: () => void
  /** Null as long as the engine counts. */
  onYes: (() => void) | null
}

/**
 * Asks before a deletion, a move or a new name in an object store, if it has to copy very much for that, or if nobody can
 * say how much. `ask` is true if it can begin. It throws if none of it can be done. Nothing has begun then.
 */
export function useSizeQuestion(): {
  ask: (picked: Picked, wish: Wish) => Promise<boolean>
  question: ReactNode
} {
  const engine = useEngine()
  const [question, setQuestion] = useState<Question | null>(null)
  // There is room for one question. A second one would take the place of the first, which nobody could answer any more.
  const last = useRef<Promise<unknown>>(Promise.resolve())
  // Another page hides this one and its dialog. Both are there again when the user comes back.
  const isHere = useRef(true)
  useEffect(() => {
    isHere.current = true
    return () => {
      isHere.current = false
    }
  }, [])

  const askNow = async (picked: Picked, wish: Wish): Promise<boolean> => {
    const request = new AbortController()
    const onNo = () => request.abort()
    let size: Counted = nothing
    let isShown = false
    let isSeen = false
    let takeAway: (() => void) | null = null
    const showCounting = () => {
      isShown = true
      isSeen ||= isHere.current
      setQuestion({ picked, wish, size, onNo, onYes: null })
    }
    const timer = setTimeout(showCounting, aMoment)
    try {
      size = await sizeOfAll(engine.client, picked, wish, request.signal, (soFar) => {
        size = soFar
        if (isShown) showCounting()
      })
      clearTimeout(timer)
      if (request.signal.aborted) return false
      if (size.refused !== null) throw fromPayload(size.refused)
      // Whoever has gone away from the open dialog has not closed it, but nobody knows whether they still want it.
      if (!isMuch(size) && (isHere.current || !isSeen)) return true
      if (!isHere.current) {
        takeAway = toast({ text: waitingText(picked, wish), tone: 'danger', action: { label: 'Show the question', to: 'files', onSelect: () => navigate('files') } })
      }
      return await new Promise<boolean>((resolve) => {
        request.signal.addEventListener('abort', () => resolve(false))
        setQuestion({ picked, wish, size, onNo, onYes: () => resolve(true) })
      })
    } catch (err) {
      if (isAbort(err)) return false
      throw err
    } finally {
      clearTimeout(timer)
      takeAway?.()
      setQuestion(null)
    }
  }

  const ask = (picked: Picked, wish: Wish): Promise<boolean> => {
    // If the list of the connections is not there, the engine still knows which one it is.
    const connection = engine.getState().connections.data?.find(({ id }) => id === picked.from.connection)
    if (connection?.counts === false) return Promise.resolve(true)
    const turn = last.current.then(() => askNow(picked, wish))
    last.current = turn.catch(() => {})
    return turn
  }
  return { ask, question: question && <SizeDialog {...question} /> }
}

/** It opens by itself after a while, so a key or a click that was meant for something else must not say yes. */
function SizeDialog({ picked, wish, size, onNo, onYes }: Question) {
  const isCounting = onYes === null
  const isOwnClick = useOwnClick(!isCounting)
  const [hasCounted] = useState(isCounting)
  const texts = sizeTexts(picked, wish, size)
  return (
    <Dialog
      title={titleFor(picked, wish)}
      described
      onClose={onNo}
      footer={
        <>
          <Button data-autofocus onClick={onNo}>
            Cancel
          </Button>
          <Button
            variant="primary"
            disabled={isCounting}
            onClick={(event) => {
              if (isOwnClick(event)) onYes?.()
            }}
          >
            {confirmFor[wish]}
          </Button>
        </>
      }
    >
      {isCounting ? (
        <p className={styles['counting']}>
          <Spinner />
          <span>{countingText(picked, size)}</span>
        </p>
      ) : (
        texts.map((text) => <p key={text}>{text}</p>)
      )}
      {/* Screen readers read the text of a dialog only when it opens. This says what comes later, without the changing
          numbers, and is always there, because they only follow a region that they know already. */}
      <p role="status" className="visually-hidden">
        {isCounting ? 'Counting' : hasCounted && texts.join(' ')}
      </p>
    </Dialog>
  )
}
