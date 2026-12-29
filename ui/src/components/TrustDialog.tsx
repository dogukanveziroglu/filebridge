import { type ReactNode, useState } from 'react'
import { type EngineError, errorTitle, toEngineError } from '../engine/errors'
import { useEngine } from '../engine/hooks'
import { askedServer } from '../engine/jump'
import type { Challenge } from '../engine/types'
import { Icon } from '../icons/Icon'
import { fingerprintGroups, keyTypeName } from '../lib/fingerprint'
import { sentence, visibleText } from '../lib/text'
import { Button } from './Button'
import { Dialog } from './Dialog'
import { TextField } from './Field'
import { useOwnClick } from './ownClick'
import styles from './TrustDialog.module.css'

/** What has to be typed before a key is replaced. The command line tool asks for the same word. */
const word = 'replace'

interface TrustDialogProps {
  challenge: Challenge
  /** The question is settled, or too old. Do again what has failed before: it can ask a new one. */
  onAnswered: () => void
  onClose: () => void
}

/**
 * The servers on the way to the one that is asked about: “gate” (gate.example.com:22) and then “lab” (lab:22). Two of them can
 * have the same name, so their addresses belong to it. Empty if it is reached directly.
 */
const wayOf = ({ via = [] }: Challenge) =>
  via.map(({ label, address }) => `“${visibleText(label)}” (${visibleText(address)})`).join(' and then ')

/**
 * Asks about the key of an SSH server. A key that has changed gets another dialog than a new
 * one, so that nobody answers it out of habit. Give it the id of the challenge as `key`.
 */
export function TrustDialog(props: TrustDialogProps) {
  return props.challenge.old_fingerprint === undefined ? <NewKey {...props} /> : <ChangedKey {...props} />
}

function NewKey({ challenge, onAnswered, onClose }: TrustDialogProps) {
  const { busy, error, outdated, send } = useAnswer(challenge, 'accept', onAnswered)
  const isOwnClick = useOwnClick(!busy)
  const way = wayOf(challenge)
  return (
    <Dialog
      title={`Is this ${visibleText(askedServer(challenge))}?`}
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose} data-autofocus>
            Do not connect
          </Button>
          {outdated ? (
            <Button icon="refresh" onClick={onAnswered}>
              Ask the server again
            </Button>
          ) : (
            <Button
              variant="primary"
              busy={busy}
              onClick={(event) => {
                if (isOwnClick(event)) void send()
              }}
            >
              Trust this key
            </Button>
          )}
        </>
      }
    >
      {way ? (
        // The first contact goes through a server that could show a key of its own.
        <p>
          filebridge has reached this server through {way} and has not seen it before. Compare its fingerprint with the one that you
          got from the person who runs <em>this</em> server. No password for it has been sent yet.
        </p>
      ) : (
        <p>
          filebridge has not seen this server before. Compare its fingerprint with the one that you got from the person who
          runs the server. No password has been sent yet.
        </p>
      )}
      <Fingerprint title={`${keyTypeName(challenge.key_type)} key of the server`} value={challenge.fingerprint} />
      <HowToCompare type={challenge.key_type} />
      <p>If you trust it, filebridge remembers the key and warns you when the server shows another one.</p>
      <Problem error={error} />
    </Dialog>
  )
}

function ChangedKey({ challenge, onAnswered, onClose }: TrustDialogProps) {
  const { busy, error, outdated, send } = useAnswer(challenge, 'replace', onAnswered)
  const [typed, setTyped] = useState('')
  const confirmed = typed.trim().toLowerCase() === word
  const way = wayOf(challenge)
  return (
    <Dialog
      wide
      title={`Do not connect to ${visibleText(askedServer(challenge))} yet`}
      onClose={onClose}
      onSubmit={() => {
        if (confirmed && !busy && !outdated) void send()
      }}
      footer={
        <>
          <Button onClick={onClose} data-autofocus>
            Do not connect
          </Button>
          {outdated ? (
            <Button icon="refresh" onClick={onAnswered}>
              Ask the server again
            </Button>
          ) : (
            <Button variant="danger" submit busy={busy} disabled={!confirmed}>
              Replace the key
            </Button>
          )}
        </>
      }
    >
      <div role="alert" className={styles['alarm']}>
        <Icon name="warning" />
        <div>
          <h3>The key of this server has changed</h3>
          <p>
            Somebody may be between you and the server, and would get your password and your files. filebridge has stopped
            before the sign-in{way ? ` there, which it has reached through ${way}. No password for it has been sent.` : ', so nothing has been sent.'}
          </p>
        </div>
      </div>
      <div className={styles['both']}>
        <Fingerprint title="Key that you have trusted" value={challenge.old_fingerprint ?? ''} />
        <Fingerprint
          alarming
          title={`Key that the server shows now (${keyTypeName(challenge.key_type)})`}
          value={challenge.fingerprint}
        />
      </div>
      <p>
        A new key is only right if the server was installed again or its keys were renewed. Ask the person who runs it, and
        not through this server.
      </p>
      <HowToCompare type={challenge.key_type} />
      <TextField
        label={`To trust the new key from now on, type "${word}"`}
        hint="The old key is forgotten then."
        value={typed}
        onChange={setTyped}
      />
      <Problem error={error} />
    </Dialog>
  )
}

function useAnswer(challenge: Challenge, decision: 'accept' | 'replace', onAnswered: () => void) {
  const { client } = useEngine()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<EngineError | null>(null)

  const send = async () => {
    setBusy(true)
    setError(null)
    try {
      await client.trust(challenge.id, { decision })
    } catch (err) {
      setBusy(false)
      setError(toEngineError(err))
      return
    }
    onAnswered()
  }
  // The engine keeps a question for ten minutes. "trust_required" means that the key has changed
  // meanwhile, which only a new question can show.
  const outdated = error?.code === 'not_found' || error?.code === 'trust_required'
  return { busy, error, outdated, send }
}

function Problem({ error }: { error: EngineError | null }): ReactNode {
  if (!error) return null
  return (
    <p role="alert" className={styles['error']}>
      {error.code === 'not_found'
        ? 'This question is too old or was answered elsewhere. The key has not been stored now.'
        : `${errorTitle(error)}. ${sentence(error.message)}`}
    </p>
  )
}

function Fingerprint({ title, value, alarming = false }: { title: string; value: string; alarming?: boolean }) {
  return (
    <figure className={styles['key']} data-alarming={alarming || undefined}>
      <figcaption>{title}</figcaption>
      {/* The gaps are only style, so a copy of the text is the real fingerprint. */}
      <code>
        {fingerprintGroups(visibleText(value)).map((group, n) => (
          <span key={n}>{group}</span>
        ))}
      </code>
    </figure>
  )
}

function HowToCompare({ type }: { type: string }) {
  const file = { ED25519: 'ed25519', ECDSA: 'ecdsa', RSA: 'rsa' }[keyTypeName(type)]
  if (!file) return null
  return (
    <p className={styles['how']}>
      On the server itself, this command prints it: <code>ssh-keygen -lf /etc/ssh/ssh_host_{file}_key.pub</code>
    </p>
  )
}
