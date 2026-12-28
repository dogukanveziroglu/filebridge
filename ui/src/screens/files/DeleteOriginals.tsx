import { useEffect, useEffectEvent, useState } from 'react'
import { navigate } from '../../app/router'
import { Button } from '../../components/Button'
import { toast, toastError } from '../../components/Toast'
import { isAbort, toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useEngineState } from '../../engine/hooks'
import { serverTypes } from '../../engine/lens'
import { readUntilAnswered } from '../../engine/reading'
import type { Transfer, Trash, TrashTotals } from '../../engine/types'
import { formatCount } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { hasEnded, originOf, placeName } from '../transfers/words'
import { EraseQuestion } from '../trash/questions'
import { signsOf } from '../trash/useTrash'
import { useWork } from '../trash/useWork'
import { hasToBeSeen, type Limits, limitsOf, limitsText, warningsOf } from '../trash/words'

/** How many originals the line names. */
const mostNamed = 3

/** What the trash says about the originals of a move. */
export interface Originals {
  /**
   * Whether there is one that filebridge can still try to delete for good. It looks at each one before that, so it is
   * asked first on every server. After it has said that it cannot do it there, or that somebody has to look first, the
   * same offer again would lead nowhere.
   */
  canTry: boolean
  /** What it can certainly not delete there, which the question says. */
  limits: Limits
  /**
   * All of them are there as they were copied, or somebody has to look at one first. With "busy", nobody can say either:
   * another transfer works with them.
   */
  state: 'proven' | 'look' | 'busy'
  /** Where they are in the trash. These are all of them only if there is nothing left to try. */
  places: readonly string[]
}

/** Asks the trash about the originals of a transfer, or with null about none. Null if nobody knows, or if there are none. */
export function useOriginals(transfer: Transfer | null): Originals | null {
  const { client } = useEngine()
  const { data: connections } = useConnections()
  const [found, setFound] = useState<Originals | null>(null)
  const { id = null, in_trash: inTrash = 0, sources = [], originals = null } = transfer ?? {}
  const unclear = originals?.unclear ?? 0
  const servers = serverTypes(sources[0]?.connection, connections).join()
  // How a try to delete them or to put them back has ended can change no number of the move. What it does until then says
  // nothing about them, and there can be news of that several times in a second.
  const signs = useEngineState((state) =>
    (id === null ? [] : (state.transfers.data ?? []))
      .filter(({ operation }) => operation === 'erase' || operation === 'restore')
      .map((each) => (hasEnded(each) ? signsOf([each], 'deleted') : each.id))
      .join(),
  )
  useEffect(() => {
    if (id === null || servers === '') return
    const types = servers.split(',')
    return readUntilAnswered(async (signal) => {
      const places: string[] = []
      let hasFolder = false
      let state: Originals['state'] = 'busy'
      let canTry = false
      for (let cursor: string | null | undefined; cursor !== null; ) {
        const page: Trash = await client.trash({ transfer: id, cursor: cursor ?? null }, signal)
        // The totals are about all pages: an erase of everything leaves what is not proven.
        if (page.totals?.left === 0) state = 'proven'
        for (const entry of page.entries) {
          places.push(entry.place)
          hasFolder ||= entry.kind !== 'file'
          const hasToBeLookedAt = hasToBeSeen(entry) || entry.unclear
          if (state === 'busy' && hasToBeLookedAt) state = 'look'
          canTry ||= !hasToBeLookedAt && (entry.problem?.code !== 'cannot_erase' || entry.problem.retryable)
        }
        // One that nobody has tried yet is enough to know what to offer.
        cursor = !canTry || (servers === 'webdav' && !hasFolder) ? page.next : null
      }
      const limits = limitsOf(types, hasFolder)
      if (!signal.aborted) setFound(places.length === 0 ? null : { canTry, limits, state, places })
    })
    // Others can take them out of the trash.
    // oxlint-disable-next-line react/exhaustive-effect-dependencies
  }, [client, id, servers, inTrash, unclear, signs])
  return id === null ? null : found
}

/**
 * Says what frees the space where filebridge has tried it and cannot do it, and how the list of the trash hears of it. It
 * names the things and never the folder around them: something that is in no list any more can be beside them.
 */
export function freeSpaceText(places: readonly string[]): string {
  const [it, this_] = places.length === 1 ? ['it', 'this'] : ['them', 'these']
  const names = places.slice(0, mostNamed).map((place) => `"${visibleText(place)}"`)
  const more = places.length - names.length
  const all = more > 0 ? `${names.join(', ')}, and ${formatCount(more)} more that the page “Trash” has` : names.join(', ')
  return (
    `The originals cannot be deleted from here. To free the space, delete exactly ${this_} on the server itself, and nothing beside ${it}: ${all}. ` +
    `After that, choose ${it} on the page “Trash” and take ${it} off the list.`
  )
}

/** Deletes the originals of a move for good, after a question. */
export function DeleteOriginals({
  transfer,
  limits,
  onAsk,
}: {
  transfer: Transfer
  limits: Limits
  /** The question begins, with the click, or it is over. The line has to stay until then. */
  onAsk: (isAsking: boolean) => void
}) {
  const { client } = useEngine()
  const { data: connections } = useConnections()
  const { id } = transfer
  const [question, setQuestion] = useState<{ totals: TrashTotals; round: number } | null>(null)
  const [busy, setBusy] = useState(false)
  const { erase } = useWork(() => {})
  const isAsking = busy || question !== null
  const tell = useEffectEvent(onAsk)
  useEffect(() => {
    if (!isAsking) return
    tell(true)
    return () => tell(false)
  }, [isAsking])
  const ask = async (round: number): Promise<void> => {
    const { pathname } = window.location
    const { totals } = await client.trash({ transfer: id })
    // Whoever has gone on to another page meanwhile must not find a question when he comes back, perhaps much later.
    if (window.location.pathname !== pathname) return
    if (totals !== null && totals.things > 0) {
      setQuestion({ totals, round })
      return
    }
    setQuestion(null)
    const text = 'None of the originals can be deleted from here. Another transfer works with them, or you have to look at them first.'
    toast({ text, tone: 'danger', action: { label: 'Open the trash', to: 'trash', onSelect: () => navigate('trash', {}) } })
  }
  const open = () => {
    setBusy(true)
    ask(0)
      .catch((err: unknown) => {
        if (!isAbort(err)) toastError(toEngineError(err))
      })
      .finally(() => setBusy(false))
  }
  const confirm = async ({ totals, round }: { totals: TrashTotals; round: number }): Promise<boolean> => {
    try {
      await erase({ all: { transfer: id, seen: totals.seen } })
      return true
    } catch (err) {
      if (toEngineError(err).code !== 'changed') throw err
      // Nothing has happened, and the user has to see the new numbers first.
      await ask(round + 1)
      return false
    }
  }

  const from = originOf(transfer, connections)
  const to = transfer.target ? placeName(transfer.target, connections) : ''
  return (
    <>
      <Button icon="trash" busy={busy} onClick={open}>
        Delete the originals…
      </Button>
      {question && (
        <EraseQuestion
          // Other numbers are another question, which begins at the button that deletes nothing.
          key={question.round}
          about={`${question.totals.things === 1 ? 'It was' : 'They were'} moved from "${from}" to "${to}". Every copy was verified, but nobody has looked at the copies since.`}
          limits={limitsText(limits)}
          numbers={question.totals}
          warnings={warningsOf([transfer])}
          hasChanged={question.round > 0}
          onConfirm={() => confirm(question)}
          onClose={() => setQuestion(null)}
        />
      )}
    </>
  )
}
