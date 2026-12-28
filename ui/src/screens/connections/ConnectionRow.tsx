import { type ReactNode, useEffectEvent, useLayoutEffect, useRef } from 'react'
import { Badge } from '../../components/Badge'
import { Button, IconButton } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Name } from '../../components/Name'
import { canSignInAgain, hasPassword, lacksSignIn, needsOtherClient } from '../../engine/signin'
import type { Connection } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatTime } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { challengeIn, type Checked } from './checks'
import styles from './ConnectionRow.module.css'
import { labelOf, serverOf, shownValue } from './texts'

/** One connection: what it is, whether it works, and what can be done with it. */
export function ConnectionRow({
  connection,
  provider,
  checked,
  arrived,
  fresh = false,
  onSeen,
  onOpen,
  onCheck,
  onAsk,
  onDelete,
  onSignIn,
  onPassword,
  onChange,
}: {
  connection: Connection
  /** The name of its provider. */
  provider: string
  checked: Checked | undefined
  /** It was added just now, so the user is taken to it. `onSeen` ends that. */
  arrived: boolean
  /** It has just come from another program. */
  fresh?: boolean
  onSeen: () => void
  onOpen: () => void
  onCheck: () => void
  /** Shows the question about the server key. */
  onAsk: () => void
  onDelete: () => void
  /** Signs in again, for a service that has asked for that before. With `client`, it needs another client id for that. */
  onSignIn: (client: boolean) => void
  /** Enters a new password. */
  onPassword: () => void
  /** Enters the settings again. Only for a connection that has never worked. */
  onChange: (() => void) | undefined
}) {
  const row = useRef<HTMLLIElement>(null)
  const seen = useEffectEvent(onSeen)
  // In the same step as the dialog about the server key, which comes later and keeps the focus.
  useLayoutEffect(() => {
    if (!arrived) return
    row.current?.focus()
    seen()
  }, [arrived])

  const { label, root, built_in: builtIn } = connection
  const server = serverOf(connection)
  const name = visibleText(label)
  const again = canSignInAgain(connection)
  const password = !again || hasPassword(connection)
  const lacking = lacksSignIn(connection)
  // Google Cloud Storage can work with the sign-in of this computer.
  const unsigned = lacking && checked?.state !== 'works'
  const refused = !builtIn && checked?.state === 'failed' && checked.error.code === 'remote_auth_failed'
  const client = refused && needsOtherClient(checked.error, connection)
  return (
    <li ref={row} tabIndex={-1} aria-label={name} className={styles['row']}>
      <Icon name={builtIn ? 'computer' : 'server'} />
      <div className={styles['what']}>
        <h2>
          <Name>{label}</Name>
          {fresh && <Badge tone="accent">New</Badge>}
        </h2>
        <div className={styles['where']}>
          {!builtIn && <span>{provider}</span>}
          {server && <Name>{server}</Name>}
          {root && <Name>{root}</Name>}
        </div>
      </div>
      <div className={styles['state']} aria-live="polite">
        <LastCheck checked={checked} />
      </div>
      <div className={styles['actions']}>
        <Button icon="folder" onClick={onOpen} aria-label={`Open ${name} in Files`}>
          Open
        </Button>
        <IconButton icon="refresh" label={`Check ${name}`} busy={checked?.state === 'checking'} onClick={onCheck} />
        {again && <IconButton icon="key" label={`${lacking ? 'Sign in' : 'Sign in again'} to ${name}`} onClick={() => onSignIn(false)} />}
        {!builtIn && password && <IconButton icon="edit" label={`Change the sign-in of ${name}`} onClick={onPassword} />}
        {!builtIn && <IconButton icon="trash" label={`Delete ${name}`} onClick={onDelete} />}
      </div>
      <div className={styles['more']}>
        <Outcome checked={checked} onCheck={onCheck} onAsk={onAsk} />
        {(unsigned || refused || onChange) && (
          <div className={styles['again']}>
            {(unsigned || (refused && again)) && (
              <Button icon="key" onClick={() => onSignIn(client)}>
                {client ? 'Sign in with another client id' : lacking ? 'Sign in' : 'Sign in again'}
              </Button>
            )}
            {refused && password && (
              <Button icon="edit" onClick={onPassword}>
                Enter a new password
              </Button>
            )}
            {onChange && (
              <Button icon="edit" onClick={onChange}>
                Change the settings
              </Button>
            )}
            <span>
              {client
                ? 'The connection stays the same, and transfers that wait for it go on afterwards.'
                : unsigned
                  ? 'Nobody has signed in to this connection yet.'
                  : onChange
                    ? 'This connection has not worked yet.'
                    : again
                      ? 'The service has ended the sign-in, or somebody has withdrawn it.'
                      : 'For example if it was changed at the server.'}
            </span>
          </div>
        )}
        {!builtIn && <Settings connection={connection} provider={provider} />}
      </div>
    </li>
  )
}

function LastCheck({ checked }: { checked: Checked | undefined }) {
  if (!checked) return <span className={styles['muted']}>Not checked yet</span>
  if (checked.state === 'checking') return <Badge tone="accent">Checking…</Badge>
  const challenge = challengeIn(checked)
  return (
    <>
      {checked.state === 'works' ? (
        checked.complete ? (
          <Badge tone="ok" icon="ok">
            Works
          </Badge>
        ) : (
          <Badge tone="warn" icon="warning">
            Works, but not all is shown
          </Badge>
        )
      ) : challenge && challenge.old_fingerprint === undefined ? (
        <Badge tone="warn" icon="key">
          Server not approved
        </Badge>
      ) : (
        <Badge tone="danger" icon={challenge ? 'warning' : 'error'}>
          {challenge ? 'Server key has changed' : 'Does not work'}
        </Badge>
      )}
      <span className={styles['muted']}>Checked {formatTime(checked.at)}</span>
    </>
  )
}

/** What the last check has to say beyond its state. */
function Outcome({
  checked,
  onCheck,
  onAsk,
}: {
  checked: Checked | undefined
  onCheck: () => void
  onAsk: () => void
}) {
  if (checked?.state === 'works' && !checked.complete) {
    return (
      <Notice tone="warn" title="The first folder could not be read completely">
        <ul>
          {[...new Set(checked.warnings)].map((warning) => (
            <li key={warning}>{visibleText(warning)}</li>
          ))}
        </ul>
      </Notice>
    )
  }
  if (checked?.state !== 'failed') return null
  const challenge = challengeIn(checked)
  // ErrorPanel would ask about the key as well, but with the same question for both cases.
  if (!challenge) return <ErrorPanel error={checked.error} onRetry={onCheck} />
  const address = visibleText(challenge.address)
  return challenge.old_fingerprint === undefined ? (
    <Notice tone="warn" title={`filebridge does not know ${address} yet`}>
      <p>Compare the key of the server before you sign in for the first time.</p>
      <Button icon="key" onClick={onAsk}>
        Review the key
      </Button>
    </Notice>
  ) : (
    <Notice tone="danger" title={`${address} shows another key than before`}>
      <p>Somebody may be between you and the server. filebridge does not connect until you have decided.</p>
      <Button icon="warning" onClick={onAsk}>
        Review the change
      </Button>
    </Notice>
  )
}

function Notice({ tone, title, children }: { tone: 'warn' | 'danger'; title: string; children: ReactNode }) {
  return (
    <div role="alert" className={styles['notice']} data-tone={tone}>
      <h3>{title}</h3>
      {children}
    </div>
  )
}

function Settings({ connection, provider }: { connection: Connection; provider: string }) {
  const options = Object.entries(connection.options).toSorted(([a], [b]) => a.localeCompare(b, 'en'))
  return (
    <details className={styles['settings']}>
      <summary>Settings</summary>
      <dl>
        <dt>Type</dt>
        <dd>{provider}</dd>
        <dt>Folder</dt>
        <dd>{visibleText(connection.root) || 'The start that the provider sets'}</dd>
        {options.map(([name, option]) => (
          <div key={name}>
            <dt>{labelOf(name)}</dt>
            <dd>{visibleText(shownValue(option))}</dd>
          </div>
        ))}
        <dt>Added</dt>
        <dd>{formatTime(connection.created_at)}</dd>
      </dl>
    </details>
  )
}
