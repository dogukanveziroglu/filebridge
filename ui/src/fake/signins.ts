import type { ServerSignIn, SignInAnswer } from '../engine/types'
import { Failure, payload } from './fail'
import type { FakeConnection } from './world'

/** The sign-ins to servers that ask the user something. Each question gets one try, as at the engine. */
export class SignIns {
  /** Every answer that a server has got. */
  readonly answers: string[] = []
  private readonly all = new Map<string, { now: ServerSignIn; to: FakeConnection }>()
  private count = 0

  private readonly onSignedIn: () => void

  constructor(onSignedIn: () => void) {
    this.onSignedIn = onSignedIn
  }

  begin(to: FakeConnection): ServerSignIn {
    for (const { now, to: other } of this.all.values()) if (other === to && now.state === 'question') return now
    const { id, label, options, asks } = to
    const address = `${options['host']?.value}:${options['port']?.value || '22'}`
    const now: ServerSignIn = {
      id: `s_${++this.count}`,
      connection: id,
      state: asks ? 'question' : 'done',
      server: { connection: id, label, address },
      step: this.count,
      title: '',
      text: '',
      questions: asks ? [{ text: asks.text, echo: asks.echo }] : [],
      said: '',
      expires_at: new Date(Date.now() + 180_000).toISOString(),
      error: null,
    }
    this.all.set(now.id, { now, to })
    return now
  }

  get(id: string): ServerSignIn {
    return this.find(id).now
  }

  answer(id: string, { step, answers }: SignInAnswer): ServerSignIn {
    const { now, to } = this.find(id)
    if (now.state !== 'question' || step !== now.step) throw new Failure('changed', 'this question is over')
    this.answers.push(...answers)
    const isRight = to.asks?.takes.includes(answers[0] ?? '') === true
    const text = `“${to.label}” has not let you in; the code can be wrong, too old or used already, or the server has another password for you by now`
    const next: ServerSignIn = { ...now, questions: [], state: isRight ? 'done' : 'failed', error: isRight ? null : payload('remote_auth_failed', text, { asked: now.questions[0]?.text ?? '' }) }
    this.all.set(id, { now: next, to })
    if (isRight && to.asks) {
      to.asks.isIn = true
      this.onSignedIn()
    }
    return next
  }

  end(id: string): void {
    this.find(id)
    this.all.delete(id)
  }

  private find(id: string) {
    const found = this.all.get(id)
    if (!found) throw new Failure('not_found', 'this sign-in is over')
    return found
  }
}
