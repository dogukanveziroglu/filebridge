import { Fragment, type ReactNode, useEffectEvent, useLayoutEffect, useRef } from 'react'
import { Badge } from '../../components/Badge'
import { Button, IconButton } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { MenuButton } from '../../components/Menu'
import { Name } from '../../components/Name'
import { toast } from '../../components/Toast'
import { type EngineError, errorTitle, fromPayload, isUnsure, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import { askedServer, isAnother, isOnlyAWay, type Ways } from '../../engine/jump'
import { baseText, canWriteVault, encrypts, isBuilt, isEncrypted, isVault as isOfCryptomator, leavesFiles } from '../../engine/lens'
import { canSignInAgain, hasKey, hasOnlyPassword, hasPassword, lacksSignIn, needsOtherClient, repairOf } from '../../engine/signin'
import type { Challenge, Connection, Volume } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { formatTime } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { checkText } from '../encrypted/words'
import { challengeIn, type Checked, isStillAWay, signInFor } from './checks'
import styles from './ConnectionRow.module.css'
import { someOf } from './importWords'
import { firstLine, ignoresConditions, keepsText, labelOf, serverOf, shownValue, usersOf } from './texts'
import { Volumes } from './Volumes'
import type { LastUse } from './lastUse'
import { blockedOf, canBeFolder, useThing } from './volumeWords'

/** One connection: what it is, whether it works, and what can be done with it. */
export function ConnectionRow({
  connection,
  ways,
  volumes,
  isBelow = false,
  provider,
  checked,
  use,
  reached,
  arrived,
  fresh = false,
  short = false,
  onSeen,
  onOpen,
  onCheck,
  onAsk,
  onReview,
  onFolder,
  onDetails,
  onDuplicate,
  onExport,
  onDelete,
  onSignIn,
  onPassword,
  onLock,
  onRepair,
  onChange,
}: {
  connection: Connection
  /** Those on the way to it, and those that are reached through it. */
  ways: Ways
  /** Its folders on this computer. */
  volumes: readonly Volume[]
  /** It stands right below the connection that has its files. */
  isBelow?: boolean
  /** The name of its provider. */
  provider: string
  checked: Checked | undefined
  /** How it was the last time that anything has used it. */
  use: LastUse
  /** Those whose last check has shown that this one leads to them. */
  reached: readonly Connection[]
  /** It was added just now, so the user is taken to it. `onSeen` ends that. */
  arrived: boolean
  /** It has just come from another program. */
  fresh?: boolean
  /** On one line, with nothing but what needs the user below it. */
  short?: boolean
  onSeen: () => void
  onOpen: () => void
  onCheck: () => void
  /** Shows the question about the server key. */
  onAsk: () => void
  /** Checks it, and shows the question about the server key if there is one. */
  onReview: () => void
  /** Makes a folder of this computer from it. */
  onFolder: () => void
  /** Changes its name, its notes and what else a person has chosen for it. */
  onDetails: () => void
  /** Makes a second one like it. */
  onDuplicate: () => void
  /** Writes it into a file, for another computer or another person. */
  onExport: () => void
  onDelete: () => void
  /** Signs in again, for a service that has asked for that before. With `client`, it needs another client id for that. */
  onSignIn: (client: boolean) => void
  /** Enters a new password, or unlocks a vault. */
  onPassword: () => void
  /** Locks a vault of Cryptomator. */
  onLock: () => void
  /** Repairs a connection on the way to this one, which has refused the sign-in. */
  onRepair: (between: Connection, refusal: EngineError) => void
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

  const { label, root, groups, note, built_in: builtIn } = connection
  const server = serverOf(connection)
  const name = visibleText(label)
  const isOnOthers = isBuilt(connection)
  const isVault = isEncrypted(connection)
  const isSealed = encrypts(connection)
  const ofCryptomator = isOfCryptomator(connection)
  const isLocked = connection.vault?.locked === true
  const unlock = connection.vault?.pending ? 'Finish creating…' : 'Unlock…'
  const vaultText = isLocked || canWriteVault(connection) ? 'vault of Cryptomator' : 'vault of Cryptomator, only to read'
  const again = canSignInAgain(connection)
  const password = !isOnOthers && (!again || hasPassword(connection))
  const lacking = lacksSignIn(connection)
  // Google Cloud Storage can work with the sign-in of this computer.
  const unsigned = lacking && checked?.state !== 'works'
  const { way } = ways
  const { built, reached: through } = usersOf(ways.dependents)
  const onlyAWay = isOnlyAWay(connection)
  // The last check knows what is wrong, or a folder that waits for the user.
  const failure = checked?.state === 'failed' ? checked.error : null
  // Without a check, the last use has found the same. For one that is built on others, that is in their rows.
  const refusedUse = checked === undefined && use.state === 'refused' && !isOnOthers ? use.failure : null
  const blocked = blockedOf(volumes) ?? refusedUse
  const refusal = [failure, blocked && fromPayload(blocked)].find((error) => isRefusal(error)) ?? null
  const lookedAt = checked?.state === 'works' ? checkText(checked.encryption, connection) : null
  // Who has refused the sign-in: this one, or a server on the way.
  const refusing = refusal ? (refusal.details?.connection ?? connection.id) : null
  const refused = !builtIn && refusing === connection.id && !isOnOthers
  const between = [...way, ...ways.below].find(({ id }) => id === refusing)
  const isWrong = (isVault || ofCryptomator) && (refusing === connection.id || (checked?.state === 'works' && checked.encryption === 'wrong_password'))
  const stillAWay = isStillAWay(checked, ways)
  const client = refused && refusal !== null && needsOtherClient(refusal, connection)
  // Not twice: the check has the same question.
  const question = challengeIn(checked) === null ? blocked?.details?.challenge : undefined
  // For example the store of the connections is locked, and a check asks for its key again. Or the server has asked for a code.
  const thing = useThing()
  const isStuck = blocked !== null && !blocked.details?.challenge && !isRefusal(fromPayload(blocked)) && failure === null
  return (
    <li ref={row} tabIndex={-1} aria-label={name} className={styles['row']} data-short={short || undefined} data-below={isBelow || undefined}>
      <Icon name={builtIn ? 'computer' : isSealed ? (ofCryptomator && !isLocked ? 'unlock' : 'lock') : isOnOthers ? 'folder' : 'server'} />
      <div className={styles['what']}>
        <h2>
          <Name>{label}</Name>
          {fresh && <Badge tone="accent">New</Badge>}
          {onlyAWay && <Badge>Only a way</Badge>}
          {ofCryptomator && isLocked && <Badge tone="warn">{connection.vault?.pending ? 'Creation interrupted' : 'Locked'}</Badge>}
        </h2>
        <div className={styles['where']}>
          {!builtIn && <span>{ofCryptomator ? vaultText : isSealed ? (leavesFiles(connection) ? 'only the names are encrypted' : 'encrypted') : isVault ? 'not encrypted' : provider}</span>}
          {isOnOthers && <Name>{placeOf(connection, ways.below, isBelow)}</Name>}
          {server && <Name>{server}</Name>}
          {root && <Name>{root}</Name>}
          {connection.asks_person && <span>asks you at each sign-in</span>}
          {way.length > 0 && <Name>{`through ${way.map((hop) => hop.label).join(', then ')}`}</Name>}
        </div>
        {!short && (groups.length > 0 || note !== '') && (
          <div className={styles['chosen']}>
            {groups.map((group) => (
              <Badge key={group}>
                <Name>{group}</Name>
              </Badge>
            ))}
            {note !== '' && <Name>{firstLine(note)}</Name>}
          </div>
        )}
      </div>
      <div className={styles['state']} aria-live="polite">
        <LastCheck checked={checked} stillAWay={stillAWay} lookedAt={lookedAt} use={builtIn ? null : use} />
      </div>
      <div className={styles['actions']}>
        {!onlyAWay && (
          <Button icon="folder" onClick={onOpen} aria-label={`Open ${name} in Files`}>
            Open
          </Button>
        )}
        {canBeFolder(connection) && (
          <Button onClick={onFolder} aria-label={`Use as a ${thing}: ${name}`}>
            Use as a {thing}…
          </Button>
        )}
        <IconButton icon="refresh" label={`Check ${name}`} busy={checked?.state === 'checking'} onClick={onCheck} />
        {again && <IconButton icon="key" label={`${lacking ? 'Sign in' : 'Sign in again'} to ${name}`} onClick={() => onSignIn(false)} />}
        {!builtIn && password && <IconButton icon="edit" label={`Change the sign-in of ${name}`} onClick={onPassword} />}
        {!builtIn && (
          <MenuButton
            iconOnly
            label={`More for ${name}`}
            items={[
              { label: 'Change…', icon: 'edit', onSelect: onDetails },
              ...(ofCryptomator
                ? [isLocked ? { label: unlock, icon: 'unlock' as const, onSelect: onPassword } : { label: 'Lock', icon: 'lock' as const, onSelect: onLock }]
                : []),
              ...(isVault ? [{ label: 'Enter another password…', icon: 'key' as const, onSelect: onPassword }] : []),
              { label: 'Duplicate…', icon: 'copy', onSelect: onDuplicate },
              ...(connection.address === '' ? [] : [{ label: 'Copy address', icon: 'link', onSelect: () => void copyAddress(connection.address) } as const]),
              { label: 'Export…', icon: 'file', onSelect: onExport },
              'separator',
              { label: isOnOthers ? 'Remove…' : 'Delete…', icon: 'trash', danger: true, onSelect: onDelete },
            ]}
          />
        )}
      </div>
      <div className={styles['more']}>
        <Outcome checked={checked} way={way} stillAWay={stillAWay} onCheck={onCheck} onAsk={onAsk} />
        <Volumes label={label} volumes={volumes} connections={way} />
        {question && <KeyNotice challenge={question} way={way} busy={checked?.state === 'checking'} onAsk={onReview} />}
        {!short && checked?.state === 'works' && keepsText(checked) !== null && <p className={styles['muted']}>{keepsText(checked)}</p>}
        {checked?.state === 'works' && checked.conditions === false && (
          <Notice tone="warn" title="This server does not protect files that somebody writes meanwhile">
            <p>{ignoresConditions}</p>
          </Notice>
        )}
        {lookedAt && (
          <Notice tone={lookedAt.tone} title={lookedAt.title}>
            <p>{lookedAt.text}</p>
          </Notice>
        )}
        {/* A folder waits for the user, and no check has said it. */}
        {isStuck && blocked.code === 'code_required' && <ErrorPanel error={fromPayload(blocked)} onRetry={onCheck} />}
        {isStuck && blocked.code !== 'code_required' && (
          <div className={styles['again']}>
            <Button icon="refresh" busy={checked?.state === 'checking'} onClick={onCheck}>
              Try again
            </Button>
          </div>
        )}
        {(unsigned || refused || isWrong || isLocked || between || onChange) && (
          <div className={styles['again']}>
            {(unsigned || (refused && again)) && (
              <Button icon="key" onClick={() => onSignIn(client)}>
                {client ? 'Sign in with another client id' : lacking ? 'Sign in' : 'Sign in again'}
              </Button>
            )}
            {(isWrong || isLocked) && (
              <Button icon="key" onClick={onPassword}>
                {ofCryptomator ? unlock : 'Enter another password'}
              </Button>
            )}
            {refused && password && (
              <Button icon="edit" onClick={onPassword}>
                {hasOnlyPassword(connection) ? 'Enter a new password' : 'Change the sign-in'}
              </Button>
            )}
            {between && refusal && (
              <Button icon="edit" onClick={() => onRepair(between, refusal)}>
                {repairOf(between)}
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
                : isWrong || isLocked
                  ? 'Transfers that wait for it go on afterwards.'
                  : unsigned
                    ? 'Nobody has signed in to this connection yet.'
                    : between
                      ? 'Afterwards, everything that goes through it goes on.'
                      : onChange
                        ? 'This connection has not worked yet.'
                        : again
                          ? 'The service has ended the sign-in, or somebody has withdrawn it.'
                          : hasKey(connection)
                            ? 'The passphrase of its key can be entered there too.'
                            : 'For example if it was changed at the server.'}
            </span>
          </div>
        )}
        {!short && (onlyAWay || through.length > 0) && (
          <p className={styles['muted']}>
            {stillAWay
              ? leading(reached.map(quoted), ways.dependents.filter((each) => !isBuilt(each) && !reached.includes(each)).map(quoted))
              : through.length > 0
                ? `${someOf(through)} ${through.length === 1 ? 'is' : 'are'} reached through it.`
                : 'No other connection goes through it yet. Choose it in the form of a new SFTP connection.'}
          </p>
        )}
        {!short && built.length > 0 && (
          <p className={styles['muted']}>
            {someOf(built)} {built.length === 1 ? 'needs' : 'need'} it.
          </p>
        )}
        {!builtIn && !short && <Settings connection={connection} way={way} below={ways.below} provider={provider} />}
      </div>
    </li>
  )
}

const quoted = ({ label }: Connection) => `“${label}”`

/** What a server without files is still good for: one can lead to some servers and not to others. */
function leading(reached: readonly string[], open: readonly string[]): string {
  return [
    reached.length > 0 && `${someOf(reached)} can still be reached through it.`,
    open.length > 0 && `${someOf(open)} ${open.length === 1 ? 'goes' : 'go'} through it${reached.length > 0 ? ' too' : ''}, but no check shows yet that this still works.`,
  ]
    .filter(Boolean)
    .join(' ')
}

/** For somebody else, or for another program. */
async function copyAddress(address: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(address)
    toast({ text: 'The address was copied. It has no password in it.', tone: 'ok' })
  } catch {
    toast({ text: `The browser does not let filebridge copy it. The address is ${address}`, tone: 'danger' })
  }
}

/** Nobody can answer a question of the server that filebridge does not know, so a new password does not help then. */
const isRefusal = (error: EngineError | null) => (error !== null && ['wrong_password', 'locked', 'wrong_vault'].includes(error.code)) || (error?.code === 'remote_auth_failed' && error.details?.asked === undefined)

/** Where the folders are on which a connection is built. Right below its server, the path is enough. */
function placeOf({ builds_on: bases, servers }: Connection, below: readonly Connection[], isBelow: boolean): string {
  const [first] = bases
  if (first?.name !== undefined) return bases.map(({ name = '' }) => name).join(', ')
  if (!first) return ''
  return isBelow && first.connection === servers[0] && first.path !== '' ? first.path : baseText(first, below)
}

function LastCheck({
  checked,
  stillAWay,
  lookedAt,
  use,
}: {
  checked: Checked | undefined
  stillAWay: boolean
  lookedAt: ReturnType<typeof checkText>
  /** The last use, which everything goes by if nobody has checked it. Null for this computer. */
  use: LastUse | null
}) {
  if (!checked) return use && <AfterUse use={use} />
  if (checked.state === 'checking') return <Badge tone="accent">Checking…</Badge>
  const challenge = challengeIn(checked)
  return (
    <>
      {lookedAt ? (
        <Badge tone={lookedAt.tone} icon={lookedAt.tone === 'danger' ? 'error' : 'warning'}>
          {lookedAt.short}
        </Badge>
      ) : checked.state === 'works' ? (
        use?.state === 'silent' ? (
          <Badge tone="warn" icon="warning">
            Does not answer now
          </Badge>
        ) : checked.complete ? (
          <Badge tone="ok" icon="ok">
            Works
          </Badge>
        ) : (
          <Badge tone="warn" icon="warning">
            Works, but not all is shown
          </Badge>
        )
      ) : challenge && !isAnother(challenge) ? (
        <Badge tone="warn" icon="key">
          {challenge.certificate ? 'Certificate not approved' : 'Server not approved'}
        </Badge>
      ) : signInFor(checked) !== null ? (
        <Badge tone="warn" icon="key">
          Waits for your sign-in
        </Badge>
      ) : stillAWay ? (
        <Badge tone="warn" icon="warning">
          Gives no files
        </Badge>
      ) : (
        <Badge tone="danger" icon={challenge ? 'warning' : 'error'}>
          {!challenge ? 'Does not work' : !challenge.certificate ? 'Server key has changed' : challenge.old_fingerprint === undefined ? 'Certificate not trusted any more' : 'Certificate has changed'}
        </Badge>
      )}
      <span className={styles['muted']}>Checked {formatTime(checked.at)}</span>
    </>
  )
}

const says = (text: string) => <span className={styles['muted']}>{text}</span>

/** What stands in the place of a check that nobody has made. */
function AfterUse({ use }: { use: LastUse }) {
  switch (use.state) {
    case 'answered':
      return (
        <>
          <Badge tone="ok" icon="ok">
            Works
          </Badge>
          {says(`Last answer ${formatTime(use.at)}`)}
        </>
      )
    case 'silent':
      return (
        <>
          <Badge tone="warn" icon="warning">
            Does not answer now
          </Badge>
          {says(`Tried ${formatTime(use.at)}`)}
        </>
      )
    case 'refused': {
      const { code, details } = use.failure
      const wants = code === 'trust_required' ? (details?.challenge?.certificate ? 'Certificate not approved' : 'Server not approved') : code === 'code_required' ? 'Waits for your sign-in' : null
      return (
        <>
          <Badge tone={wants === null ? 'danger' : 'warn'} icon={wants === null ? 'error' : 'key'}>
            {wants ?? 'Does not work'}
          </Badge>
          {says(`Tried ${formatTime(use.at)}`)}
        </>
      )
    }
    case 'used':
      return says(`Last used ${formatTime(use.at)}`)
    case 'never':
      return says('Not used yet')
  }
}

/** What the last check has to say beyond its state. */
function Outcome({
  checked,
  way,
  stillAWay,
  onCheck,
  onAsk,
}: {
  checked: Checked | undefined
  /** The connections through which this one is reached. */
  way: readonly Connection[]
  /** It gives no files, but others are reached through it. */
  stillAWay: boolean
  onCheck: () => void
  onAsk: () => void
}) {
  if (checked?.state === 'works' && (!checked.complete || checked.warnings.length > 0)) {
    return (
      <Notice tone="warn" title={checked.complete ? 'What you should know about this connection' : 'The first folder could not be read completely'}>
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
  if (stillAWay) {
    return (
      <Notice tone="warn" title="This server gives no files">
        <p className="server-text">{sentence(checked.error.message)}</p>
      </Notice>
    )
  }
  // ErrorPanel would ask about the key as well, but with the same question for both cases.
  if (!challenge) return <ErrorPanel error={checked.error} onRetry={onCheck} />
  return <KeyNotice challenge={challenge} way={way} onAsk={onAsk} />
}

/** The server has a key that the user has to look at. */
function KeyNotice({
  challenge,
  way,
  busy = false,
  onAsk,
}: {
  challenge: Challenge
  way: readonly Connection[]
  busy?: boolean
  onAsk: () => void
}) {
  const address = visibleText(askedServer(challenge))
  // The servers are asked one after the other, and this one is still on the way.
  const isBetween = (challenge.via?.length ?? 0) < way.length
  if (challenge.certificate) {
    const isAlarm = isAnother(challenge)
    const { title = `This computer does not trust the certificate of ${address}`, text = [] } = challenge.certificate.question ?? {}
    return (
      <Notice tone={isAlarm ? 'danger' : 'warn'} title={visibleText(title)}>
        {text.slice(0, 1).map((each) => (
          <p key={each}>{visibleText(each)}</p>
        ))}
        <Button icon={isAlarm ? 'warning' : 'key'} busy={busy} onClick={onAsk}>
          Review the certificate
        </Button>
      </Notice>
    )
  }
  return challenge.old_fingerprint === undefined ? (
    <Notice tone="warn" title={`filebridge does not know ${address} yet`}>
      <p>
        {isBetween && 'This server is on the way to the connection. '}Compare the key of the server before you sign in for the first time.
      </p>
      <Button icon="key" busy={busy} onClick={onAsk}>
        Review the key
      </Button>
    </Notice>
  ) : (
    <Notice tone="danger" title={`${address} shows another key than before`}>
      <p>
        {isBetween && 'This server is on the way to the connection. '}Somebody may be between you and the server. filebridge does not
        connect until you have decided.
      </p>
      <Button icon="warning" busy={busy} onClick={onAsk}>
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

/** The certificates that the user has accepted for a connection, one for each address, and the way to take all of that back. */
function Accepted({ connection }: { connection: Connection }) {
  const all = connection.certificates
  const addresses = all.map(({ address }) => visibleText(address)).join(', ')
  const isOne = all.length === 1
  const engine = useEngine()
  const takeBack = async () => {
    try {
      await engine.distrust(connection.id)
      const what = isOne ? 'the certificate' : `all ${all.length} certificates`
      toast({ text: `filebridge has forgotten ${what} of “${connection.label}”${isOne ? '' : `: ${addresses}`}. The next use of the connection asks again.`, tone: 'ok' })
    } catch (err) {
      const failure = toEngineError(err)
      const isGone = failure.code === 'not_found' // somebody else was faster
      if (isGone || isUnsure(failure)) engine.refresh()
      const still = isOne ? 'The certificate still counts' : 'The certificates still count'
      const now = isGone ? 'Nothing is accepted for this connection any more' : isUnsure(failure) ? 'It may be taken back all the same, so look at the settings again' : still
      toast({ text: `${errorTitle(failure)}. ${now}.`, tone: 'danger' })
    }
  }
  return (
    <div className={styles['certificate']}>
      <h4>{isOne ? 'Certificate that you have accepted' : 'Certificates that you have accepted'}</h4>
      {all.map((certificate) => (
        <Fragment key={certificate.address}>
          <p>
            This computer does not trust the certificate of {visibleText(certificate.address)}, and you have accepted it
            {certificate.accepted_at && ` on ${formatTime(certificate.accepted_at)}`}, for this connection only. It says that “
            {visibleText(certificate.signed_by)}” has signed it, and that it is valid until {formatTime(certificate.valid_until)}.
          </p>
          <p>
            SHA-256: <code>{visibleText(certificate.fingerprint)}</code>
          </p>
        </Fragment>
      ))}
      {!isOne && <p>You can only take all of them back at once: those for {addresses}.</p>}
      <Button onClick={() => void takeBack()}>{isOne ? 'Take it back' : `Take all ${all.length} back`}</Button>
    </div>
  )
}

function Settings({ connection, way, below, provider }: { connection: Connection; way: readonly Connection[]; below: readonly Connection[]; provider: string }) {
  const options = Object.entries(connection.options).toSorted(([a], [b]) => a.localeCompare(b, 'en'))
  return (
    <details className={styles['settings']}>
      <summary>Settings</summary>
      <dl>
        <dt>Type</dt>
        <dd>{provider}</dd>
        {connection.builds_on.map((base) => (
          <div key={base.name ?? ''}>
            <dt>{base.name === undefined ? 'Folder' : visibleText(base.name)}</dt>
            <dd>{visibleText(baseText(base, below))}</dd>
          </div>
        ))}
        {!isOnlyAWay(connection) && !isBuilt(connection) && (
          <>
            <dt>Folder</dt>
            <dd>{visibleText(connection.root) || 'The start that the provider sets'}</dd>
          </>
        )}
        {options.map(([name, option]) => (
          <div key={name}>
            <dt>{labelOf(name)}</dt>
            <dd>{visibleText((name === 'jump' && way.at(-1)?.label) || shownValue(option))}</dd>
          </div>
        ))}
        <dt>Added</dt>
        <dd>{formatTime(connection.created_at)}</dd>
      </dl>
      {connection.certificates.length > 0 && <Accepted connection={connection} />}
    </details>
  )
}
