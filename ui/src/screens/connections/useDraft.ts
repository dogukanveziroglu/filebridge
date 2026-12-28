import { useEffect, useEffectEvent, useRef, useState } from 'react'
import { reset, useQuery, useScreen } from '../../app/router'
import { toast } from '../../components/Toast'
import type { EngineClient } from '../../engine/client'
import { EngineError, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Draft } from '../../engine/types'

/** How often the engine is asked while it is busy or waits for the browser, in milliseconds. */
const pace = 1000

/** Stands for an error of a request that got no answer, once the engine answers again. */
export const wasAway = new EngineError({
  code: 'engine_unreachable',
  message: 'it did not answer, so what you have sent has probably not arrived; try again',
  retryable: true,
})

export interface Steps {
  /** What the draft waits for. While the engine is at work this is the step before, so that nothing jumps. */
  shown: Draft
  /** The engine or the service is at work, and nothing can be answered. */
  busy: boolean
  /** What went wrong with the last answer, or with looking after the draft. */
  error: EngineError | null
  /** The engine does not know the draft any more: it was too old, or the engine was started again. */
  gone: boolean
  answer: (answer: string) => void
  /** The address at which a browser on another computer has ended. */
  paste: (address: string) => void
  retry: () => void
}

/**
 * Follows a draft from one step to the next. `answers` are those that the user has given before, by the name of the
 * question. Each of them is used once, so that a wrong one ends in the question and not in a circle.
 */
export function useDraft(first: Draft, answers: Readonly<Record<string, string>>): Steps {
  const { client } = useEngine()
  const [draft, setDraft] = useState(first)
  const [shown, setShown] = useState<Draft>(() =>
    first.question && answers[first.question.name] !== undefined ? { ...first, state: 'working', question: null } : first,
  )
  const [sending, setSending] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)
  /** The engine could not be asked how the draft is. That ends as soon as it answers, and an error of the user does not. */
  const [lost, setLost] = useState<EngineError | null>(null)
  const [gone, setGone] = useState(false)
  const underWay = useRef(false)
  const used = useRef(new Set<string>())

  const prepared = ({ question }: Draft): string | undefined => {
    if (!question || used.current.has(question.name)) return undefined
    used.current.add(question.name)
    return answers[question.name]
  }
  const receive = (next: Draft) => {
    setDraft(next)
    setLost(null)
    if (next.state !== 'working') setShown(next)
  }

  /** Sends something, and then the answers that are there already. */
  const send = async (action: () => Promise<Draft>) => {
    if (underWay.current) return
    underWay.current = true
    setSending(true)
    setError(null)
    let last = draft
    try {
      last = await action()
      for (;;) {
        const answer = prepared(last)
        if (answer === undefined) break
        last = await client.answerDraft(last.id, { step: last.step, answer })
      }
      receive(last)
    } catch (err) {
      const failure = toEngineError(err)
      const now = await afterFailure(client, last, failure)
      if (now === 'gone') setGone(true)
      else {
        receive(now)
        const moved = now.step !== last.step || now.state !== last.state
        // If it has failed meanwhile, its own error says why.
        if (!moved || (failure.code === 'changed' && now.state !== 'failed')) setError(isUnsure(failure) && now !== last ? wasAway : failure)
      }
    } finally {
      underWay.current = false
      setSending(false)
    }
  }

  const { id, step, state } = draft
  const begin = useEffectEvent(() => {
    const answer = prepared(first)
    if (answer !== undefined) void send(() => client.answerDraft(id, { step, answer }))
  })
  useEffect(() => {
    const timer = setTimeout(begin)
    return () => clearTimeout(timer)
  }, [])

  const found = useEffectEvent((next: Draft) => {
    const moves = next.step !== step || next.state !== state
    // "This step is over" is about the one that comes next, which can take a moment.
    const isComing = error?.code === 'changed' && state === 'working' && next.state !== 'failed'
    if (moves && !isComing) setError(null)
    else if (error && isUnsure(error)) setError(wasAway)
    if (next.question && answers[next.question.name] !== undefined) void send(() => Promise.resolve(next))
    else receive(next)
  })
  const missed = useEffectEvent((failure: EngineError) => {
    if (failure.code === 'not_found') setGone(true)
    else setLost(failure) // it goes on, because the engine can come back
  })
  const waits = !gone && !sending && (state === 'working' || state === 'sign_in')
  useEffect(() => {
    if (!waits) return
    const follow = new AbortController()
    const { signal } = follow
    const look = async () => {
      // At once, because the page can have been loaded again, or the user comes back from another screen.
      while (!signal.aborted) {
        try {
          const next = await client.draft(id, signal)
          if (!signal.aborted) found(next)
        } catch (err) {
          if (!signal.aborted) missed(toEngineError(err))
        }
        await untilNext(signal)
      }
    }
    void look()
    return () => follow.abort()
  }, [client, id, waits])

  return {
    shown,
    busy: sending || state === 'working',
    // Not at the old step and not at the end, because it says that this is the next one.
    error: lost ?? (error?.code === 'changed' && (state === 'working' || state === 'done') ? null : error),
    gone,
    answer: (answer) => void send(() => client.answerDraft(id, { step, answer })),
    paste: (address) => void send(() => client.pasteAddress(id, { step, address })),
    retry: () => void send(() => client.retryDraft(id, step)),
  }
}

/**
 * Looks after the draft in the address of this screen while another one is visible, because the page of the draft does nothing
 * then. The engine has to know that somebody still waits for the sign-in, and the user wants to know when it is complete.
 */
export function useHiddenDraft(): void {
  const engine = useEngine()
  const query = useQuery('connections')
  const id = query.get('draft')
  const isHidden = useScreen() !== 'connections'
  // Whoever has gone on by themselves is not sent back to where they came from, when they look at the connections later.
  const stay = useEffectEvent(() => reset('connections', { ...Object.fromEntries(query), from: null }))
  useEffect(() => {
    if (id === null || !isHidden) return
    const follow = new AbortController()
    const { signal } = follow
    /** Whether nothing changes any more without the user. */
    const look = async (): Promise<boolean> => {
      const { state, connection, label } = await engine.client.draft(id, signal)
      if (state === 'done' && connection !== null && !signal.aborted) {
        toast({ text: `You are signed in to “${label}”.`, tone: 'ok' })
        stay()
        await engine.draftSaved(connection).catch(engine.refresh)
      }
      return state !== 'working' && state !== 'sign_in'
    }
    const follows = async () => {
      while (!signal.aborted) {
        if (await look().catch((err: unknown) => toEngineError(err).code === 'not_found')) return
        await untilNext(signal)
      }
    }
    void follows()
    return () => follow.abort()
  }, [engine, id, isHidden])
}

/** The draft after a request that has failed. It can have moved on: only the answer was lost, or another window was faster. */
async function afterFailure(client: EngineClient, last: Draft, failure: EngineError): Promise<Draft | 'gone'> {
  if (failure.code === 'not_found') return 'gone'
  if (failure.code !== 'changed' && !isUnsure(failure)) return last
  try {
    return await client.draft(last.id)
  } catch (err) {
    return toEngineError(err).code === 'not_found' ? 'gone' : last
  }
}

/** Waits a moment, or until the user comes back to this page: browsers slow a page down that is out of sight. */
function untilNext(signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const done = () => {
      clearTimeout(timer)
      document.removeEventListener('visibilitychange', seen)
      signal.removeEventListener('abort', done)
      resolve()
    }
    const seen = () => {
      if (document.visibilityState === 'visible') done()
    }
    const timer = setTimeout(done, pace)
    document.addEventListener('visibilitychange', seen)
    signal.addEventListener('abort', done)
  })
}
