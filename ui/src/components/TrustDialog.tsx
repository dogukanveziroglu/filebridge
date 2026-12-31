import { type ReactNode, useState } from 'react'
import { type EngineError, errorTitle, toEngineError } from '../engine/errors'
import { useEngine } from '../engine/hooks'
import { askedServer, isAnother } from '../engine/jump'
import type { Certificate, Challenge } from '../engine/types'
import { Icon } from '../icons/Icon'
import { certificateGroups, fingerprintGroups, keyTypeName } from '../lib/fingerprint'
import { formatTime } from '../lib/format'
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
 * one, so that nobody answers it out of habit. Give it the id of the challenge as `key`. A question about a certificate has the
 * words of the engine, which are those of the command line tool too.
 */
export function TrustDialog(props: TrustDialogProps) {
  const { certificate } = props.challenge
  if (certificate) return <AboutCertificate {...props} certificate={certificate} />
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
      <Fingerprint title={`${keyTypeName(challenge.key_type)} key of the server`} groups={fingerprintGroups(visibleText(challenge.fingerprint))} />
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
        <Fingerprint title="Key that you have trusted" groups={fingerprintGroups(visibleText(challenge.old_fingerprint ?? ''))} />
        <Fingerprint
          alarming
          title={`Key that the server shows now (${keyTypeName(challenge.key_type)})`}
          groups={fingerprintGroups(visibleText(challenge.fingerprint))}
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

function AboutCertificate({ challenge, certificate, onAnswered, onClose }: TrustDialogProps & { certificate: Certificate }) {
  const { refresh } = useEngine()
  const old = challenge.old_fingerprint
  const isAlarm = isAnother(challenge)
  const { busy, error, outdated, send } = useAnswer(challenge, isAlarm ? 'replace' : 'accept', () => {
    refresh() // the connection has it now
    onAnswered()
  })
  const isOwnClick = useOwnClick(!busy)
  const [typed, setTyped] = useState('')
  const confirmed = !isAlarm || typed.trim().toLowerCase() === word
  const { title = 'Is this your server?', text = [], advice = [], yes = 'Trust this certificate' } = certificate.question ?? {}
  return (
    <Dialog
      wide
      title={visibleText(title)}
      onClose={onClose}
      onSubmit={() => {
        // Only the dialog with the word has a field, in which Enter means it.
        if (isAlarm && confirmed && !busy && !outdated) void send()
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
            <Button
              variant={isAlarm ? 'danger' : 'primary'}
              busy={busy}
              disabled={!confirmed}
              onClick={(event) => {
                if (isOwnClick(event)) void send()
              }}
            >
              {yes}
            </Button>
          )}
        </>
      }
    >
      {text.map((each) => (
        <p key={each}>{visibleText(each)}</p>
      ))}
      <div className={styles['why']}>
        <h3>Why this computer does not trust it</h3>
        <ul>
          {(certificate.why ?? []).map((each) => (
            <li key={each}>{visibleText(each)}</li>
          ))}
        </ul>
      </div>
      {old !== undefined && <Fingerprint title="SHA-256 of the one that you have accepted" groups={certificateGroups(visibleText(old))} />}
      <Fingerprint
        alarming={isAlarm}
        title={isAlarm ? 'SHA-256 of the one that the server shows now' : 'SHA-256'}
        groups={certificateGroups(visibleText(challenge.fingerprint))}
      />
      {advice.map((each) => (
        <p key={each}>{visibleText(each)}</p>
      ))}
      {/* Last, because whoever shows the certificate writes the names. They must not push the SHA-256 and the advice out of sight. */}
      <dl className={styles['facts']}>
        <dt>For</dt>
        <dd>{certificate.names.length > 0 ? visibleText(certificate.names.join(', ')) + (certificate.more_names ? ` and ${certificate.more_names} more` : '') : 'It does not say that'}</dd>
        <dt>Signed by</dt>
        <dd>
          “{visibleText(certificate.signed_by)}”{certificate.self_signed && ', the server itself'}
        </dd>
        <dt>Valid</dt>
        <dd>
          from {formatTime(certificate.valid_from)} to {formatTime(certificate.valid_until)}
        </dd>
      </dl>
      {isAlarm && (
        <TextField
          label={`To trust ${old === undefined ? 'this' : 'the new'} certificate from now on, type "${word}"`}
          {...(old !== undefined && { hint: 'The old one is forgotten then.' })}
          value={typed}
          onChange={setTyped}
        />
      )}
      <Problem error={error} what="certificate" />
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

function Problem({ error, what = 'key' }: { error: EngineError | null; what?: string }): ReactNode {
  if (!error) return null
  return (
    <p role="alert" className={styles['error']}>
      {error.code === 'not_found'
        ? `This question is too old or was answered elsewhere. The ${what} has not been stored now.`
        : `${errorTitle(error)}. ${sentence(error.message)}`}
    </p>
  )
}

function Fingerprint({ title, groups, alarming = false }: { title: string; groups: string[]; alarming?: boolean }) {
  return (
    <figure className={styles['key']} data-alarming={alarming || undefined}>
      <figcaption>{title}</figcaption>
      {/* The gaps are only style, so a copy of the text is the real fingerprint. */}
      <code>
        {groups.map((group, n) => (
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
