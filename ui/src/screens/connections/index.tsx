import { type ReactNode, useCallback, useEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { linkTo, navigate, type Query, reset, returnTo, useQuery } from '../../app/router'
import { Button } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { toast } from '../../components/Toast'
import { TrustDialog } from '../../components/TrustDialog'
import { isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import { lacksSignIn } from '../../engine/signin'
import { canErase } from '../../engine/trash'
import type { Connection, Transfer } from '../../engine/types'
import { plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { challengeIn, inTurn, useChecks } from './checks'
import { ConnectionForm } from './ConnectionForm'
import { ConnectionRow } from './ConnectionRow'
import { Imported, NoServers } from './Imported'
import { ImportPage } from './Import'
import styles from './index.module.css'
import { ProviderChooser } from './ProviderChooser'
import { useRead } from './read'
import { SignInAgain } from './SignInAgain'
import { SignInDialog } from './SignInDialog'
import { providerName, shortName } from './texts'
import { type DraftKeeper, useDraftKeeper } from './useDraftKeeper'

// At most so many checks at the same time that nobody has asked for one by one.
const atOnce = 4

/**
 * The addresses: "/connections" is the list, "?add=" the choice of a provider, "?add=sftp" its
 * form, and "&replace=" names the connection that never worked and is entered again. "?sign_in=" has the id of a
 * connection that signs in again, "&client=new" with another client id, and "&from=files" for who has come from there and
 * goes back afterwards. Both can have "&draft=", the id of a sign-in that is on its way. "?import=" is the choice of the
 * settings of another program, and "?import=ID" what can be taken over from them.
 */
export function ConnectionsScreen() {
  const query = useQuery('connections')
  const type = query.get('add')
  const replaced = query.get('replace')
  const signingIn = query.get('sign_in')
  const importing = query.get('import')
  const { data } = useConnections()
  const [providers, readProviders] = useRead((client, signal) => client.providers(signal))
  const checks = useChecks()
  const [few] = useState(() => inTurn(atOnce))
  // Those that are checked in turn. That goes on while the user looks at another page of the connections.
  const [inLine, setInLine] = useState<ReadonlySet<string>>(new Set())
  // Those whose turn has not come. Any other check takes its place, so that a wrong password is not sent a second time.
  const due = useRef(new Set<string>())
  const drafts = useDraftKeeper(query)
  // What was entered for a draft before the page of the sign-in has opened.
  const [typed, setTyped] = useState<{ draft: string; options: Record<string, string> } | null>(null)
  // The connections that were added on this page and have not worked since.
  const [unproven, setUnproven] = useState<ReadonlySet<string>>(new Set())
  const [arrived, setArrived] = useState<string | null>(null)
  // The connection for which the list opens the dialog for a new password at once.
  const [entering, setEntering] = useState<string | null>(null)
  const [asking, setAsking] = useState<string | null>(null)
  const [imported, setImported] = useState<{ ids: ReadonlySet<string>; seen: boolean } | null>(null)
  // A way to new connections was left without one, so the focus goes back to its button.
  const [returned, setReturned] = useState<'add' | 'import' | null>(null)
  const nameOf = useCallback((of: string) => providerName(of, providers.data), [providers.data])
  const previewIsOver = useEndOfPreview(importing)

  const check = async (id: string, anew = false) => {
    due.current.delete(id)
    const result = await checks.run(id, anew)
    if (result.state === 'works') setUnproven((all) => new Set([...all].filter((each) => each !== id)))
    return result
  }
  const checkInTurn = (ids: readonly string[]) => {
    setInLine((all) => new Set([...all, ...ids]))
    for (const id of ids) {
      due.current.add(id)
      void few(async () => due.current.has(id) && check(id)).then(() => setInLine((all) => new Set([...all].filter((each) => each !== id))))
    }
  }
  /** After something has changed: a new connection, another password, or an answer about the server. */
  const checkAndAsk = async (id: string) => {
    if (challengeIn(await check(id, true))) setAsking(id)
  }

  // From the list to another page. Where the focus goes afterwards is up to that way, and not to the one before.
  const leaveList = (to: Query) => {
    setReturned(null)
    navigate('connections', to)
  }
  const backToAdd = () => {
    setReturned('add')
    toList()
  }

  if (signingIn !== null) {
    const fromFiles = query.get('from') === 'files'
    const leave = () => {
      setTyped(null)
      setArrived(signingIn)
      toList()
    }
    const goBack = () => {
      // Before Files is there: the effects of a hidden screen wait, and with them the end of a sign-in that is cancelled.
      flushSync(leave)
      if (fromFiles) returnTo('files', 'connections')
    }
    return (
      <SignInPage
        key={signingIn}
        id={signingIn}
        nameOf={(connection) => shortName(providerName(connection.type, providers.data))}
        drafts={drafts}
        typed={typed?.draft === drafts.id ? typed?.options : undefined}
        refused={query.get('client') === 'new'}
        onSaved={(label) => {
          void checkAndAsk(signingIn)
          // The list of connections would have said it.
          if (fromFiles) toast({ text: `You are signed in to “${label}”.`, tone: 'ok' })
          if (drafts.isHere()) goBack()
        }}
        onPassword={() => {
          setEntering(signingIn)
          leave()
        }}
        onCancel={goBack}
        onList={leave}
      />
    )
  }

  if (importing !== null) {
    return (
      <ImportPage
        id={importing}
        nameOf={nameOf}
        onImported={(connections) => {
          previewIsOver(importing)
          setImported({ ids: new Set(connections.map(({ id }) => id)), seen: false })
          setUnproven((all) => new Set([...all, ...connections.map(({ id }) => id)]))
        }}
        onDone={toList}
        onCancel={() => {
          setReturned('import')
          toList()
        }}
      />
    )
  }

  if (type === null) {
    return (
      <ConnectionList
        nameOf={(connection) => nameOf(connection.type)}
        head={
          imported &&
          data?.some(({ id }) => imported.ids.has(id)) && (
            <Imported
              connections={data.filter(({ id }) => imported.ids.has(id))}
              checks={checks.last}
              arrived={!imported.seen}
              onSeen={() => setImported({ ...imported, seen: true })}
              onCheck={checkInTurn}
              running={data.some(({ id }) => imported.ids.has(id) && inLine.has(id))}
              onClose={() => setImported(null)}
            />
          )
        }
        fresh={imported?.ids}
        returned={returned}
        onLeave={leaveList}
        checks={checks.last}
        unproven={unproven}
        arrived={arrived}
        entering={entering}
        onSeen={() => {
          setArrived(null)
          setEntering(null)
        }}
        asking={asking}
        onAsk={setAsking}
        onCheck={(id) => void check(id)}
        onChanged={(id) => void checkAndAsk(id)}
        onAsked={(id, draft, options) => {
          if (drafts.isHere()) {
            setTyped({ draft, options })
            setReturned(null)
          }
          drafts.opened(draft, false, { sign_in: id })
        }}
        onAnswered={(id) => {
          setAsking(null)
          // The answer counts for the server, and an import can bring many connections to one.
          const server = challengeIn(checks.last[id])?.address
          const waiting = data?.filter((each) => each.id !== id && server && challengeIn(checks.last[each.id])?.address === server) ?? []
          void few(() => checkAndAsk(id), true)
          checkInTurn(waiting.map((each) => each.id))
        }}
      />
    )
  }

  if (type === '') {
    return (
      <Screen title="New connection" actions={<Button onClick={backToAdd}>Cancel</Button>}>
        <ProviderChooser
          providers={providers}
          onRetry={readProviders}
          onChoose={(chosen) => navigate('connections', { add: chosen })}
        />
      </Screen>
    )
  }
  return (
    <FormPage
      // Another provider is another form, and nothing typed may move from one to the other.
      key={`${type} ${replaced}`}
      type={type}
      name={providerName(type, providers.data)}
      // An address alone must not be enough to have a working connection deleted.
      replaces={data?.find((each) => each.id === replaced && unproven.has(each.id))}
      replaced={replaced}
      drafts={drafts}
      onCreated={(id) => {
        setUnproven((all) => new Set([...all, id]))
        setArrived(id)
        void checkAndAsk(id)
      }}
      onDone={toList}
      onCancel={() => {
        if (data?.some(({ id }) => id === replaced)) setArrived(replaced)
        else setReturned('add')
        toList()
      }}
    />
  )
}

/** Shows the beginning of a connection. The other pane stays where it was, or shows this computer. */
function openInFiles({ id, built_in: builtIn, home = '' }: Connection) {
  navigate('files', { [builtIn ? 'left' : 'right']: `${id}:${home}` })
}

const toList = () => reset('connections')

/** A new sign-in for a connection that has one already. */
function SignInPage({
  id,
  nameOf,
  drafts,
  typed,
  refused,
  onSaved,
  onPassword,
  onCancel,
  onList,
}: {
  id: string
  nameOf: (connection: Connection) => string
  drafts: DraftKeeper
  typed: Record<string, string> | undefined
  /** The service does not take its client id any more. */
  refused: boolean
  onSaved: (label: string) => void
  onPassword: () => void
  onCancel: () => void
  onList: () => void
}) {
  const { data, error } = useConnections()
  const engine = useEngine()
  const connection = data?.find((each) => each.id === id)
  if (connection) {
    return (
      <Screen title={`${lacksSignIn(connection) ? 'Sign in' : 'Sign in again'}: ${visibleText(connection.label)}`}>
        <SignInAgain
          connection={connection}
          name={visibleText(nameOf(connection))}
          typed={typed}
          refused={refused}
          drafts={drafts}
          onSaved={() => onSaved(connection.label)}
          onPassword={onPassword}
          onCancel={onCancel}
          onList={onList}
        />
      </Screen>
    )
  }
  return (
    <Screen title="Sign in again" actions={<Button onClick={toList}>All connections</Button>}>
      {data ? (
        <EmptyState icon="server" title="This connection does not exist any more" />
      ) : error ? (
        <ErrorPanel error={error} onRetry={engine.refresh} />
      ) : (
        <Loading>Reading the connections…</Loading>
      )}
    </Screen>
  )
}

/**
 * Ends a preview when its page is left, because it holds passwords. It would end by itself some minutes later.
 * The result is for one that has ended already, because everything was saved. The user can have opened another one meanwhile.
 */
function useEndOfPreview(importing: string | null): (id: string) => void {
  const { client } = useEngine()
  const last = useRef(importing)
  useEffect(() => {
    const before = last.current
    last.current = importing
    // Nothing depends on the answer.
    if (before && before !== importing) client.deleteImport(before).catch(() => {})
  }, [client, importing])
  return (id) => {
    if (last.current === id) last.current = null
  }
}

function FormPage({
  type,
  name,
  replaces,
  replaced,
  drafts,
  onCreated,
  onDone,
  onCancel,
}: {
  type: string
  name: string
  replaces: Connection | undefined
  replaced: string | null
  drafts: DraftKeeper
  onCreated: (id: string) => void
  onDone: () => void
  onCancel: () => void
}) {
  const [{ data: form, error }, retry] = useRead((client, signal) => client.provider(type, signal))
  return (
    <Screen
      title={`New connection: ${visibleText(name)}`}
      actions={<Button onClick={() => navigate('connections', { add: '' })}>Other provider</Button>}
    >
      {form ? (
        <ConnectionForm
          form={form}
          name={visibleText(name)}
          replaces={replaces}
          replaced={replaced}
          drafts={drafts}
          onCreated={onCreated}
          onDone={onDone}
          onCancel={onCancel}
        />
      ) : error ? (
        <ErrorPanel error={error} onRetry={retry} />
      ) : (
        <Loading>Reading the form…</Loading>
      )}
    </Screen>
  )
}

function ConnectionList({
  nameOf,
  head,
  fresh,
  returned,
  onLeave,
  checks,
  unproven,
  arrived,
  entering,
  onSeen,
  asking,
  onAsk,
  onCheck,
  onChanged,
  onAsked,
  onAnswered,
}: {
  nameOf: (connection: Connection) => string
  /** What stands above the list. */
  head: ReactNode
  /** The ones that have just come from another program. */
  fresh: ReadonlySet<string> | undefined
  /** The user comes back from one of these pages without a new connection. */
  returned: 'add' | 'import' | null
  /** Goes to another page. */
  onLeave: (query: Query) => void
  checks: ReturnType<typeof useChecks>['last']
  unproven: ReadonlySet<string>
  arrived: string | null
  /** The one that arrives needs another password. */
  entering: string | null
  onSeen: () => void
  asking: string | null
  onAsk: (id: string | null) => void
  onCheck: (id: string) => void
  /** It has a new password. */
  onChanged: (id: string) => void
  /** The provider has a question about the new password. */
  onAsked: (id: string, draft: string, options: Record<string, string>) => void
  onAnswered: (id: string) => void
}) {
  const engine = useEngine()
  const { data, error } = useConnections()
  const [deleting, setDeleting] = useState<Connection | null>(null)
  const [changing, setChanging] = useState(() => data?.find(({ id }) => id === entering) ?? null)

  const asked = data?.find((each) => each.id === asking)
  const challenge = asked && challengeIn(checks[asked.id])
  return (
    <Screen
      title="Connections"
      actions={
        <>
          {/* oxlint-disable-next-line jsx-a11y/no-autofocus */}
          <Button autoFocus={returned === 'import'} onClick={() => onLeave({ import: '' })}>
            Import
          </Button>
          {/* oxlint-disable-next-line jsx-a11y/no-autofocus */}
          <Button variant="primary" icon="plus" autoFocus={returned === 'add'} onClick={() => onLeave({ add: '' })}>
            Add connection
          </Button>
        </>
      }
    >
      {error && (
        <ErrorPanel
          error={error}
          title={data ? 'This list may be out of date' : 'The connections could not be read'}
          onRetry={engine.refresh}
        />
      )}
      {data === null && !error && <Loading>Reading the connections…</Loading>}
      {head}
      {data && data.length > 0 && (
        <ul className={styles['list']}>
          {/* The new ones first: in a long list, nobody would see that they have come. */}
          {data.toSorted((a, b) => Number(fresh?.has(b.id) ?? false) - Number(fresh?.has(a.id) ?? false)).map((connection) => {
            const { id } = connection
            const failed = checks[id]?.state === 'failed'
            return (
              <ConnectionRow
                key={id}
                connection={connection}
                provider={visibleText(nameOf(connection))}
                checked={checks[id]}
                arrived={id === arrived}
                fresh={fresh?.has(id) ?? false}
                onSeen={onSeen}
                onOpen={() => openInFiles(connection)}
                onCheck={() => onCheck(id)}
                onAsk={() => onAsk(id)}
                onDelete={() => setDeleting(connection)}
                onSignIn={(client) => onLeave({ sign_in: id, ...(client && { client: 'new' }) })}
                onPassword={() => setChanging(connection)}
                onChange={
                  unproven.has(id) && failed && !challengeIn(checks[id])
                    ? () => onLeave({ add: connection.type, replace: id })
                    : undefined
                }
              />
            )
          })}
        </ul>
      )}
      {data && data.every((each) => each.built_in) && (
        <NoServers onAdd={() => onLeave({ add: '' })} onImport={() => onLeave({ import: '' })} />
      )}
      {asked && challenge && (
        <TrustDialog
          key={challenge.id}
          challenge={challenge}
          onAnswered={() => onAnswered(asked.id)}
          onClose={() => onAsk(null)}
        />
      )}
      {changing && (
        <SignInDialog
          key={changing.id}
          connection={changing}
          onClose={() => setChanging(null)}
          onChanged={() => {
            setChanging(null)
            onChanged(changing.id)
          }}
          onAsked={(draft, options) => onAsked(changing.id, draft, options)}
        />
      )}
      {deleting && <DeleteDialog key={deleting.id} connection={deleting} onClose={() => setDeleting(null)} />}
    </Screen>
  )
}

/**
 * Asks before a connection is deleted. The engine refuses if something is left there that only it
 * knows of. Then the dialog shows the reason, and the same button deletes the connection anyway.
 */
function DeleteDialog({ connection: { id, label, type }, onClose }: { connection: Connection; onClose: () => void }) {
  const engine = useEngine()
  const [anyway, setAnyway] = useState(false)
  return (
    <ConfirmDialog
      danger
      title={`Delete “${visibleText(label)}”?`}
      confirm={anyway ? 'Delete anyway' : 'Delete connection'}
      onClose={onClose}
      onConfirm={async () => {
        try {
          await engine.deleteConnection(id, anyway)
        } catch (err) {
          const error = toEngineError(err)
          const { code, details } = error
          // Nothing gets past a transfer that has not ended.
          if (code === 'in_use' && details?.transfer === undefined && usedBy(id, engine.getState().transfers.data) === 0) setAnyway(true)
          // Another program was faster, so the list is old, or nobody knows whether it is.
          if (code === 'not_found' || isUnsure(error)) engine.refresh()
          if (code !== 'not_found') throw err
        }
      }}
    >
      <p>filebridge forgets the connection and its password. The files on the server stay as they are.</p>
      <InUse id={id} />
      <InTrash id={id} type={type} onLeave={onClose} />
    </ConfirmDialog>
  )
}

/** Says what becomes of the things that were deleted there. Without the connection, nobody can find them again. */
function InTrash({ id, type, onLeave }: { id: string; type: string; onLeave: () => void }) {
  const [{ data, error }] = useRead((client, signal) => client.trash({ connection: id }, signal))
  if (!data && !error) return null
  const count = data?.totals ? data.totals.things + data.totals.left : undefined
  if (count === 0) return null
  // The engine counts the old versions only among what can go now. What it leaves out can be of both kinds, and so
  // can everything as long as there is no answer.
  const { things = 0, replaced = 0, left = 1 } = data?.totals ?? {}
  const [hasDeleted, hasOld] = [things > replaced || left > 0, replaced > 0 || left > 0]
  const source = `you have ${hasDeleted ? (hasOld ? 'deleted, moved away or replaced' : 'deleted or moved away') : 'replaced'} there`
  const what =
    count === undefined
      ? `If something that ${source} is still in the trash, it stays`
      : `${plural(count, 'entry', 'entries')} that ${source} ${count === 1 ? 'is still in the trash. It stays' : 'are still in the trash. They stay'}`
  const it = count === undefined || count === 1 ? 'it' : 'them'
  return (
    <>
      <p>
        {what} on the server, in folders with “filebridge-trash” in their name, but filebridge can neither put {it} back any more
        nor delete {it} for good.
      </p>
      {canErase(type) ? (
        <p>
          {/* Whoever comes back would see old numbers in this dialog. */}
          If you do not need {it},{' '}
          {hasDeleted && <a {...linkTo('trash', { connection: id }, onLeave)}>empty the trash of this connection</a>}
          {hasDeleted && hasOld && ' and '}
          {hasOld && <a {...linkTo('trash', { connection: id, show: 'replaced' }, onLeave)}>delete its old versions</a>} first.
        </p>
      ) : (
        <p>
          filebridge cannot delete things for good on this kind of server yet. If you do not need {it}, delete these folders
          with another program.
        </p>
      )}
    </>
  )
}

/** How many transfers that have not ended need a connection. */
function usedBy(id: string, transfers: readonly Transfer[] | null): number | undefined {
  return transfers?.filter(
    ({ state, sources, target }) =>
      state !== 'finished' && state !== 'cancelled' && [target, ...sources].some((place) => place?.connection === id),
  ).length
}

/** Warns when transfers still need the connection, or when nobody can tell. */
function InUse({ id }: { id: string }) {
  const { data, error } = useTransfers()
  const open = usedBy(id, data)
  if (open) {
    return <p>{plural(open, 'unfinished transfer')} still {open === 1 ? 'needs' : 'need'} it, so it cannot be deleted yet.</p>
  }
  if (open === undefined || error) return <p>It is not known at the moment whether transfers still need it.</p>
  return null
}
