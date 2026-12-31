import { type ReactNode, useEffect, useEffectEvent, useRef, useState } from 'react'
import { type EngineError, fromPayload, toEngineError } from '../engine/errors'
import { useConnections, useEngine } from '../engine/hooks'
import type { ServerSignIn, SignInQuestion } from '../engine/types'
import { sentence, visibleText } from '../lib/text'
import { Button } from './Button'
import styles from './CodeDialog.module.css'
import { Dialog } from './Dialog'
import { PasswordField, TextField } from './Field'
import { Loading } from './States'

/** How long the page waits before it asks again how a question is. Another window can have answered it, or the server has given up. */
const lookAgain = 2_000

/**
 * Signs in to an SSH server that wants something from the user, such as a one-time code or a yes on the phone. Render it only when somebody has
 * just asked for it: it begins the sign-in at once. The questions are those of the server. The answers go to the engine and to that server, and
 * the page keeps them only until they are sent.
 */
export function CodeDialog(props: CodeDialogProps) {
  const [round, setRound] = useState(0)
  return <Attempt key={round} {...props} onAgain={() => setRound(round + 1)} />
}

interface CodeDialogProps {
  /** The connection to whose server the user signs in, as `details.sign_in` has it. */
  connection: string
  /** Do again what has failed before. It can also ask something else then, such as about the key of the server. */
  onSignedIn: () => void
  onClose: () => void
}

/** One sign-in. Each of them has one try, so a wrong code goes to the server once. */
function Attempt({ connection: id, onSignedIn, onClose, onAgain }: CodeDialogProps & { onAgain: () => void }) {
  const { client } = useEngine()
  const label = useConnections().data?.find((each) => each.id === id)?.label
  const [now, setNow] = useState<ServerSignIn | null>(null)
  const [problem, setProblem] = useState<EngineError | null>(null)
  const [sending, setSending] = useState(false)
  const last = useRef<ServerSignIn | null>(null)
  const answered = useRef(0) // the step of the last question that was answered here
  const isOver = useRef(false)
  const show = (next: ServerSignIn) => {
    if (isOver.current || (next.state === 'question' && next.step === answered.current)) return // a look from before the answer
    last.current = next
    if (next.state !== 'done' && next.error?.code !== 'trust_required') {
      setNow(next)
      return
    }
    isOver.current = true
    onSignedIn()
  }

  const seen = useEffectEvent(show)
  const failed = useEffectEvent((err: unknown) => setProblem(toEngineError(err)))
  // Asks how it is until it has ended. What somebody types stays as it is as long as the question is the same.
  useEffect(() => {
    const leaving = new AbortController()
    const { signal } = leaving
    const follow = async () => {
      let next = await client.beginSignIn(id)
      if (isOver.current) { // the user has given up before anybody knew which one it is
        if (goesOn(next)) client.endSignIn(next.id).catch(() => {})
        return
      }
      while (!signal.aborted) {
        seen(next)
        if (next.state === 'done' || next.state === 'failed') return
        if (next.state === 'question') await new Promise((resolve) => setTimeout(resolve, lookAgain))
        if (!signal.aborted) next = await client.signInNow(next.id)
      }
    }
    follow().catch((err: unknown) => {
      if (!signal.aborted) failed(err)
    })
    return () => leaving.abort()
  }, [client, id])

  const send = async (step: number, answers: string[]) => {
    const { current } = last
    if (!current || sending) return
    setSending(true)
    try {
      const next = await client.answerSignIn(current.id, { step, answers })
      answered.current = step
      show(next)
    } catch (err) {
      const error = toEngineError(err)
      // Another window was faster, or the server has given up. The next look says which.
      if (error.code !== 'changed') setProblem(error)
    } finally {
      setSending(false)
    }
  }
  const close = () => {
    const { current } = last
    isOver.current = true
    // Nobody waits for the answer: without it, the server gives up by itself.
    if (current && goesOn(current)) client.endSignIn(current.id).catch(() => {})
    onClose()
  }

  const server = now?.server
  const name = visibleText(server?.label ?? label ?? 'the server')
  const title = `Sign in to ${name}`
  const error = problem ?? (now?.error ? fromPayload(now.error) : null)
  if (now?.state === 'question' && !problem) {
    return (
      <Question key={now.step} title={title} now={now} busy={sending} onSend={(answers) => void send(now.step, answers)} onClose={close}>
        {server && server.connection !== id && <p>This server is on the way to {label === undefined ? 'the one that you want' : `“${visibleText(label)}”`}.</p>}
      </Question>
    )
  }
  return (
    <Dialog
      title={title}
      onClose={close}
      footer={
        <>
          <Button onClick={close}>Cancel</Button>
          {error && (
            <Button variant="primary" icon="refresh" onClick={onAgain} data-autofocus>
              Try again
            </Button>
          )}
        </>
      }
    >
      {error ? (
        <p role="alert" className={styles['error']}>
          {sentence(error.message)}
        </p>
      ) : (
        <>
          <Loading>{now === null ? 'Asking the server…' : 'Waiting for the server…'}</Loading>
          {now?.said && <Said>{now.said}</Said>}
          {now !== null && <p>If your phone asks whether that is you, answer there. This goes on by itself then.</p>}
        </>
      )}
    </Dialog>
  )
}

/** Whether a sign-in still goes on by itself. */
const goesOn = ({ state }: ServerSignIn) => state === 'working' || state === 'question'

/** What the server says, in its own words and with its lines. */
function Said({ children }: { children: string }) {
  return (
    <blockquote className={styles['said']}>
      <div className="server-text">{children.split('\n').map((line, n) => <p key={n}>{visibleText(line)}</p>)}</div>
    </blockquote>
  )
}

function Question({
  title,
  now,
  busy,
  onSend,
  onClose,
  children,
}: {
  title: string
  now: ServerSignIn
  busy: boolean
  onSend: (answers: string[]) => void
  onClose: () => void
  children: ReactNode
}) {
  const [typed, setTyped] = useState(() => now.questions.map(() => ''))
  // An empty answer means a yes on the phone at some servers, and a wrong code at all others. A second Enter could send it by mistake.
  const [isUnsure, setIsUnsure] = useState(false)
  const first = useRef<HTMLInputElement>(null)
  // The dialog can be open already, while the server was asked.
  useEffect(() => first.current?.focus(), [])
  const menus = now.questions.map(menuOf)
  const above = [now.title, now.text, now.said, ...menus].filter((text) => text !== '').join('\n')
  return (
    <Dialog
      title={title}
      onClose={onClose}
      onSubmit={() => {
        const isEmpty = typed.every((answer) => answer === '')
        if (isEmpty && !isUnsure) setIsUnsure(true)
        else onSend(typed)
      }}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy}>
            Send
          </Button>
        </>
      }
    >
      {/* With the address, because two connections can have the same name. */}
      <p>{`The server ${now.server ? `${visibleText(now.server.address)} ` : ''}wants an answer that only you have. It goes to that server and nowhere else, and filebridge does not save it.`}</p>
      {children}
      {above !== '' && <Said>{above}</Said>}
      {now.questions.map((question, n) => {
        const props = {
          label: labelOf(question),
          value: typed[n] ?? '',
          error: isUnsure && n === 0 && 'Nothing is entered yet. If the server wants an empty answer, send it once more.',
          onChange: (value: string) => {
            setIsUnsure(false)
            setTyped(typed.map((old, at) => (at === n ? value : old)))
          },
          autoComplete: 'one-time-code',
          ...(n === 0 && { ref: first, 'data-autofocus': true }),
        }
        return question.echo ? <TextField key={n} {...props} /> : <PasswordField key={n} {...props} />
      })}
    </Dialog>
  )
}

/** The last line of a question is the one for the field. A menu can be above it, such as that of Duo. */
function labelOf({ text }: SignInQuestion): string {
  const line = text.slice(text.lastIndexOf('\n') + 1).trim()
  return visibleText(line === '' ? 'Answer' : line)
}

const menuOf = ({ text }: SignInQuestion): string => text.slice(0, Math.max(text.lastIndexOf('\n'), 0)).trim()
