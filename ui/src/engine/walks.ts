import type { EngineClient } from './client'
import { type EngineError, isUnsure, toEngineError } from './errors'
import type { Hit, NewWalk, Walk } from './types'

/**
 * Why a walk does not go on: it is `done`, somebody has `stopped` it, its page has `left` it for another folder, there is
 * no room for more hits (`full`), or it is `broken` by the engine or by an error.
 */
export type WalkEnd = 'done' | 'stopped' | 'left' | 'full' | 'broken'

/** A walk as far as this page knows it. */
export interface Followed {
  /** The last answer. Null before the first one. */
  walk: Walk | null
  hits: readonly Hit[]
  /** Null while it goes on. */
  end: WalkEnd | null
  /** What has broken it. While it goes on: the engine did not answer to the last question, and is asked again. */
  error: EngineError | null
  /** The user has said that it can go on, and it has not yet. */
  isAnswered: boolean
}

/** More than anybody looks through, and few enough for a list on a page. */
export const mostHits = 10_000
/** How many hits an answer has at most. */
const fullPage = 500
const [shortest, longest, retry] = [50, 500, 1_000] // between two questions, in milliseconds

/**
 * Begins a walk and asks for it until it ends. It goes on without a component, because a search can take minutes, and the user
 * can look at another screen meanwhile. Whoever does not need it any more has to call `stop`.
 */
export class WalkFollower {
  private now: Followed = { walk: null, hits: [], end: null, error: null, isAnswered: false }
  private readonly listeners = new Set<() => void>()
  private readonly client: EngineClient
  private id: string | null = null
  /** How many questions about it have begun, and which was the last one before the engine has heard that it can go on. */
  private asked = 0
  private heard = 0

  constructor(client: EngineClient, body: NewWalk) {
    this.client = client
    void this.run(body)
  }

  get = (): Followed => this.now

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => void this.listeners.delete(listener)
  }

  /** Ends it. What was found stays. */
  stop(end: 'stopped' | 'left' = 'stopped'): void {
    this.ends(end)
  }

  /** Lets it send more requests, for which the service can charge. */
  async goOn(): Promise<void> {
    if (this.id === null || this.now.end !== null || this.now.isAnswered) return
    this.set({ isAnswered: true })
    this.heard = Number.POSITIVE_INFINITY
    // If that fails, the engine asks once more.
    await this.client.goOnWithWalk(this.id).catch(() => {})
    this.heard = this.asked
  }

  private async run(body: NewWalk): Promise<void> {
    try {
      this.id = (await this.client.startWalk(body)).id
    } catch (err) {
      this.ends('broken', toEngineError(err))
      return
    }
    // The user was faster than the engine.
    if (this.now.end !== null) this.forget()
    let cursor: string | null = null
    let pause = shortest
    while (this.now.end === null) {
      const n = ++this.asked
      try {
        // One after the other: the engine forgets what is before a cursor.
        const walk: Walk = await this.client.walk(this.id, cursor)
        cursor = walk.next
        pause = this.takes(walk, n > this.heard) ? 0 : Math.min(2 * pause, longest)
      } catch (err) {
        const error = toEngineError(err)
        if (!isUnsure(error)) {
          this.ends('broken', error)
          return
        }
        // Only the answer is missing, so the same question gets it again.
        if (this.now.end === null) this.set({ error })
        pause = retry
      }
      if (pause > 0) await new Promise((resolve) => setTimeout(resolve, pause))
    }
  }

  /** Takes an answer. It `isNews` if the engine has heard everything of the user before. The result is true if there is more already. */
  private takes(walk: Walk, isNews: boolean): boolean {
    if (this.now.end !== null) return false
    const hits = walk.hits.length === 0 ? this.now.hits : [...this.now.hits, ...walk.hits].slice(0, mostHits)
    const isAnswered = this.now.isAnswered && !isNews
    this.set({ walk: { ...walk, hits: [] }, hits, error: null, isAnswered })
    const hasEnded = walk.state === 'done' || walk.state === 'stopped'
    if (hasEnded && walk.next === null) this.ends(walk.state === 'done' ? 'done' : 'broken')
    else if (hits.length >= mostHits) this.ends('full')
    return hasEnded || walk.hits.length >= fullPage
  }

  private ends(end: WalkEnd, error: EngineError | null = null): void {
    if (this.now.end !== null) return
    this.set({ end, error, isAnswered: false })
    this.forget()
  }

  /** The engine need not keep it any longer. If it does not hear that, it finds out by itself after five minutes. */
  private forget(): void {
    if (this.id !== null) void this.client.stopWalk(this.id).catch(() => {})
  }

  private set(change: Partial<Followed>): void {
    this.now = { ...this.now, ...change }
    for (const listener of this.listeners) listener()
  }
}
