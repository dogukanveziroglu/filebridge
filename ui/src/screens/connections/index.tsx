import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { linkTo, navigate, type Query, reset, returnTo, useQuery } from '../../app/router'
import { Button } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { Dialog } from '../../components/Dialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { toast } from '../../components/Toast'
import { CodeDialog } from '../../components/CodeDialog'
import { TrustDialog } from '../../components/TrustDialog'
import { isUnsure, toEngineError } from '../../engine/errors'
import { useChanges, useConnections, useEdits, useEngine, useEngineState, useJobs, useTransfers, useVolumes } from '../../engine/hooks'
import { asksTheSame, dependentsOf, type Ways, waysOf } from '../../engine/jump'
import { isBuilt, isEncrypted, isVault, serverTypes } from '../../engine/lens'
import { untilText } from '../../engine/links'
import { lacksSignIn, repairAt } from '../../engine/signin'
import { canErase } from '../../engine/trash'
import type { Address, Connection, ConnectionCopy, Job, Match, Transfer } from '../../engine/types'
import { formatCount, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { placeText, startOf } from '../files/place'
import { PasswordDialog } from '../encrypted/PasswordDialog'
import { UnlockDialog } from '../encrypted/UnlockDialog'
import { useLock } from '../encrypted/useLock'
import { RemoveText } from '../encrypted/RemoveText'
import { isUnsent } from '../unsent/words'
import { isAddress, isServerAddress, useAddress, useDroppedLink, useHandedAddress } from './address'
import { BuiltForm } from './BuiltForm'
import type { Filled, Given } from './change'
import { challengeIn, type Checked, inTurn, reachedOf, signInFor, useChecks } from './checks'
import { ConnectionForm } from './ConnectionForm'
import { ConnectionRow } from './ConnectionRow'
import { DetailsPage } from './DetailsPage'
import { DuplicateDialog } from './DuplicateDialog'
import { ExportDialog } from './ExportDialog'
import { Imported, NoServers } from './Imported'
import { ImportPage } from './Import'
import { someOf } from './importWords'
import styles from './index.module.css'
import { noFilter } from './order'
import { ProviderChooser } from './ProviderChooser'
import { useRead } from './read'
import { SignInAgain } from './SignInAgain'
import { SignInDialog } from './SignInDialog'
import { providerName, shortName, usersOf } from './texts'
import { Toolbar } from './Toolbar'
import { lastUseOf, stillTrue } from './lastUse'
import { type DraftKeeper, useDraftKeeper } from './useDraftKeeper'
import { type List, useList } from './useList'
import { VolumeDialog } from './VolumeDialog'
import { GoesToo, useReading, Volumes } from './Volumes'
import { isOnlyHere, useThing, volumesOf } from './volumeWords'
import { WhichConnection } from './WhichConnection'

// At most so many checks at the same time that nobody has asked for one by one.
const atOnce = 4

/**
 * The addresses: "/connections" is the list, "?add=" the choice of a provider, "?add=sftp" its
 * form, and "&replace=" names the connection that never worked and is entered again. "?sign_in=" has the id of a
 * connection that signs in again, "&client=new" with another client id, and "&from=files" for who has come from there and
 * goes back afterwards. Both can have "&draft=", the id of a sign-in that is on its way. "?password=" has the id of a
 * connection that gets a new password, in a dialog above the list, and "?change=" that of one whose name, notes and
 * folders are changed. "?at=" has the id of one that the list has to show, whatever is typed in its search.
 * "?import=" is the choice of the settings of another program, and "?import=ID" what can be taken
 * over from them.
 */
export function ConnectionsScreen() {
  const engine = useEngine()
  const query = useQuery('connections')
  const type = query.get('add')
  const replaced = query.get('replace')
  const signingIn = query.get('sign_in')
  const importing = query.get('import')
  const entering = query.get('password')
  const changing = query.get('change')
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
  const [typed, setTyped] = useState<{ draft: string; given: Given } | null>(null)
  // What was typed for a connection that stays as it is, for the form of a new one beside it.
  const [filled, setFilled] = useState<{ type: string; form: Filled } | null>(null)
  // The connections that were added on this page and have not worked since.
  const [unproven, setUnproven] = useState<ReadonlySet<string>>(new Set())
  const [left, setArrived] = useState<string | null>(null)
  const arrived = query.get('at') ?? left
  const [asking, setAsking] = useState<string | null>(null)
  const [imported, setImported] = useState<{ ids: ReadonlySet<string>; seen: boolean } | null>(null)
  // A way to new connections was left without one, so the focus goes back to its button.
  const [returned, setReturned] = useState<'add' | 'import' | null>(null)
  // What the form begins with, if somebody has entered an address in the list.
  const [begun, setBegun] = useState<Address | null>(null)
  const ways = useMemo(() => waysOf(data ?? []), [data])
  const nameOf = useCallback((of: string) => providerName(of, providers.data), [providers.data])
  const previewIsOver = useEndOfPreview(importing)
  const list = useList(data, { nameOf, fresh: imported?.ids, arrived })

  const check = async (id: string, anew = false) => {
    due.current.delete(id)
    const shown = (engine.getState().volumes.data ?? []).filter((each) => each.connection === id && each.path !== '' && each.state !== 'off')
    const result = await checks.run(id, anew, shown.map(({ path }) => path))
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
    const result = await check(id, true)
    if (challengeIn(result) || signInFor(result) !== null) setAsking(id)
  }
  /**
   * Checks the others again that have failed for a reason that is settled now, but not before `first` has ended. A check that
   * is on its way can have met what was there before, so its end counts too.
   */
  const checkOthers = (id: string, isSettled: (result: Checked) => boolean, first?: Promise<unknown>) => {
    const again = async (other: string) => {
      const [result] = await Promise.all([checks.outcome(other), first])
      if (result && isSettled(result)) checkInTurn([other])
    }
    for (const other of data ?? []) if (other.id !== id) void again(other.id)
  }

  // From the list to another page. Where the focus goes afterwards is up to that way, and not to the one before.
  const leaveList = (to: Query, address: Address | null = null) => {
    setReturned(null)
    setFilled(null)
    setBegun(address)
    navigate('connections', to)
  }
  const backToAdd = () => {
    setReturned('add')
    toList()
  }

  /** The connection has another password, sign-in, user or server. */
  const changed = (id: string) => {
    // Those behind it have failed only because of it.
    const isBehind = (result: Checked) => result.state === 'failed' && result.error.details?.connection === id
    checkOthers(id, isBehind, few(() => checkAndAsk(id), true))
  }
  const asked = (id: string, draft: string, given: Given) => {
    if (drafts.isHere()) {
      setTyped({ draft, given })
      setReturned(null)
    } else tellLeft(`Not everything that is new for “${given.seen.label}” was saved`)
    drafts.opened(draft, false, { sign_in: id })
  }
  const copied = ({ connection, notes }: ConnectionCopy) => {
    for (const { message } of notes) toast({ text: `“${connection.label}”: ${sentence(message)}` })
    if (!lacksSignIn(connection)) void checkAndAsk(connection.id)
  }
  const fill = (of: string, form: Filled) => {
    if (!drafts.isHere()) return tellLeft(`“${form.draft.label}” was not saved`)
    setReturned(null)
    setBegun(null)
    setFilled({ type: of, form })
    reset('connections', { add: of }, { replace: false })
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
        typed={typed?.draft === drafts.id ? typed?.given : undefined}
        refused={query.get('client') === 'new'}
        onSaved={(label) => {
          changed(signingIn)
          // The list of connections would have said it.
          if (fromFiles) toast({ text: `You are signed in to “${label}”.`, tone: 'ok' })
          if (drafts.isHere()) goBack()
        }}
        onPassword={() => {
          setTyped(null)
          reset('connections', { password: signingIn })
        }}
        onCancel={goBack}
        onList={leave}
      />
    )
  }

  if (changing !== null) {
    const leave = (to = changing) => {
      setArrived(to)
      toList()
    }
    return (
      <OneConnection id={changing} title={() => 'Change'}>
        {(connection) => (
          <DetailsPage
            key={changing}
            connection={connection}
            onDone={leave}
            onChanged={() => changed(changing)}
            onAsked={(draft, given) => asked(changing, draft, given)}
            onCopied={copied}
            onFilled={(form) => fill(connection.type, form)}
          />
        )}
      </OneConnection>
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
          list.setFilter(noFilter)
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
        list={list}
        nameOf={(connection) => nameOf(connection.type)}
        ways={ways}
        head={
          imported &&
          data?.some(({ id }) => imported.ids.has(id)) && (
            <Imported
              connections={data.filter(({ id }) => imported.ids.has(id))}
              ways={ways}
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
        onSeen={() => {
          setArrived(null)
          if (query.has('at')) toList()
        }}
        asking={asking}
        onAsk={setAsking}
        onCheck={(id) => void check(id)}
        onCopied={(made) => {
          // Whoever has gone on keeps the focus, and what is typed in the search.
          if (drafts.isHere()) {
            setArrived(made.connection.id)
            toList()
          }
          copied(made)
        }}
        onFilled={fill}
        onReview={(id) => void checkAndAsk(id)}
        entering={entering}
        onEntered={() => {
          if (!drafts.isHere()) return
          setArrived(entering)
          toList()
        }}
        onChanged={changed}
        onAsked={asked}
        onAnswered={(id) => {
          setAsking(null)
          // The answer counts for the server. An import can bring many connections to one, and one can lead to many.
          const answered = challengeIn(checks.last[id])
          const signedIn = signInFor(checks.last[id])
          void few(() => checkAndAsk(id), true)
          if (signedIn !== null) checkOthers(id, (result) => signInFor(result) === signedIn)
          if (!answered) return
          checkOthers(id, (result) => {
            const open = challengeIn(result)
            return open !== null && asksTheSame(open, answered)
          })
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
          onChoose={(chosen) => leaveList({ add: chosen })} // without what an address has left, which can be old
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
      filled={filled?.type === type ? filled.form : null}
      begun={replaced === null && begun?.types.includes(type) ? begun : undefined}
      nameOf={nameOf}
      drafts={drafts}
      onCreated={(id) => {
        setUnproven((all) => new Set([...all, id]))
        void checkAndAsk(id)
      }}
      onAdded={(id) => setUnproven((all) => new Set([...all, id]))}
      onDone={(id) => {
        setFilled(null)
        setArrived(id)
        toList()
      }}
      onCancel={() => {
        setFilled(null)
        if (data?.some(({ id }) => id === replaced)) setArrived(replaced)
        else setReturned('add')
        toList()
      }}
    />
  )
}

/**
 * Shows the beginning of a connection, or another place in it. The other pane has its folder for downloads then, or stays where it
 * was, or shows this computer.
 */
function openInFiles(connection: Connection, local: Connection | undefined, path?: string) {
  const place = placeText(path === undefined ? startOf(connection) : { connection: connection.id, path })
  if (connection.built_in) return navigate('files', { left: place })
  const downloads = local && connection.download_to && placeText({ connection: local.id, path: connection.download_to.slice(1) })
  navigate('files', { ...(downloads && { left: downloads, side: 'right' }), right: place })
}

const toList = () => reset('connections')

/** Nobody has seen the question of the service, and without an answer it takes nothing. */
const tellLeft = (what: string) => toast({ text: `${what}: the service asks something first, and you have left the page.`, tone: 'danger' })

/** How long a dialog without a way out waits for an answer that comes at once from an engine that works, in milliseconds. */
const patience = 10_000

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
  typed: Given | undefined
  /** The service does not take its client id any more. */
  refused: boolean
  onSaved: (label: string) => void
  onPassword: () => void
  onCancel: () => void
  onList: () => void
}) {
  return (
    <OneConnection id={id} title={(connection) => (connection && lacksSignIn(connection) ? 'Sign in' : 'Sign in again')}>
      {(connection) => (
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
      )}
    </OneConnection>
  )
}

/** A page about one connection, or what there is to say if that is not in the list. This computer has no such page. */
function OneConnection({
  id,
  title,
  children,
}: {
  id: string
  /** What the user does here. It does not know yet whether there is such a connection. */
  title: (connection: Connection | undefined) => string
  children: (connection: Connection) => ReactNode
}) {
  const { data, error } = useConnections()
  const engine = useEngine()
  const connection = data?.find((each) => each.id === id && !each.built_in)
  if (connection) return <Screen title={`${title(connection)}: ${visibleText(connection.label)}`}>{children(connection)}</Screen>
  return (
    <Screen title={title(undefined)} actions={<Button onClick={toList}>All connections</Button>}>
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
  filled,
  begun,
  nameOf,
  drafts,
  onCreated,
  onAdded,
  onDone,
  onCancel,
}: {
  type: string
  name: string
  replaces: Connection | undefined
  replaced: string | null
  filled: Filled | null
  begun: Address | undefined
  nameOf: (type: string) => string
  drafts: DraftKeeper
  onCreated: (id: string) => void
  onAdded: (id: string) => void
  onDone: (id: string) => void
  onCancel: () => void
}) {
  const [{ data: form, error }, retry] = useRead((client, signal) => client.provider(type, signal))
  if (form?.builds_on) {
    return (
      <Screen title={`New connection: ${visibleText(name)}`} actions={<Button onClick={() => navigate('connections', { add: '' })}>Other provider</Button>}>
        <BuiltForm
          form={form}
          bases={form.builds_on}
          onCreated={onCreated}
          onDone={onDone}
          onCancel={onCancel}
        />
      </Screen>
    )
  }
  return (
    <Screen
      title={`New connection: ${visibleText(name)}`}
      actions={<Button onClick={() => navigate('connections', { add: '' })}>Other provider</Button>}
    >
      {drafts.id === null &&
        begun?.types.map(
          (other) =>
            other !== type && (
              <div key={other} className={styles['rest']}>
                <p>{other === 'http' ? 'Is this only a web page with a list of files?' : 'Can you also change files there?'}</p>
                <Button onClick={() => navigate('connections', { add: other }, { replace: true })}>Use {visibleText(shortName(nameOf(other)))}</Button>
              </div>
            ),
        )}
      {form ? (
        <ConnectionForm
          form={form}
          name={visibleText(name)}
          replaces={replaces}
          replaced={replaced}
          filled={filled}
          begun={begun}
          drafts={drafts}
          onCreated={onCreated}
          onAdded={onAdded}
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
  list,
  nameOf,
  ways,
  head,
  fresh,
  returned,
  onLeave,
  checks,
  unproven,
  arrived,
  onSeen,
  asking,
  onAsk,
  onCheck,
  onCopied,
  onFilled,
  onReview,
  entering,
  onEntered,
  onChanged,
  onAsked,
  onAnswered,
}: {
  list: List
  nameOf: (connection: Connection) => string
  ways: ReadonlyMap<string, Ways>
  /** What stands above the list. */
  head: ReactNode
  /** The ones that have just come from another program. */
  fresh: ReadonlySet<string> | undefined
  /** The user comes back from one of these pages without a new connection. */
  returned: 'add' | 'import' | null
  /** Goes to another page. With an address, that one is the form for it. */
  onLeave: (query: Query, address?: Address) => void
  checks: ReturnType<typeof useChecks>['last']
  unproven: ReadonlySet<string>
  arrived: string | null
  onSeen: () => void
  asking: string | null
  onAsk: (id: string | null) => void
  onCheck: (id: string) => void
  /** There is a second one like one of these. It closes the dialog that the address has opened. */
  onCopied: (made: ConnectionCopy) => void
  /** The second one needs the form of its kind, which has what was typed. */
  onFilled: (type: string, form: Filled) => void
  /** Checks a connection, and asks about the key of its server if that is new. */
  onReview: (id: string) => void
  /** The connection that gets a new password, because the user has come here for that. */
  entering: string | null
  /** The dialog for it is closed. */
  onEntered: () => void
  /** It has a new password. */
  onChanged: (id: string) => void
  /** The provider has a question about the new password. */
  onAsked: (id: string, draft: string, given: Given) => void
  onAnswered: (id: string) => void
}) {
  const engine = useEngine()
  const { data, error } = useConnections()
  const volumes = useVolumes()
  const thing = useThing()
  const gone = useEngineState((state) => state.gone)
  const alone = (volumes.data ?? []).filter(({ connection }) => gone.has(connection))
  const rows = useRef<HTMLUListElement>(null)
  const [deleting, setDeleting] = useState<Connection | null>(null)
  /** With an address, the second one has its root and opens there. */
  const [exporting, setExporting] = useState<Connection | null>(null)
  const [copying, setCopying] = useState<{ connection: Connection; root?: string; address?: string } | null>(null)
  // An address that can mean several connections.
  const [unclear, setUnclear] = useState<Address | null>(null)
  const [mounting, setMounting] = useState<Connection | null>(null)
  const [chosen, setChanging] = useState<Connection | null>(null)
  const { lock, question } = useLock()
  const changing = chosen ?? data?.find((each) => each.id === entering && !each.built_in)
  const endChange = () => {
    setChanging(null)
    if (entering !== null) onEntered()
  }

  // Nobody tells this page that a connection was used, so it asks whenever the user comes to the list.
  const { order } = list
  useEffect(() => {
    if (order === 'used' && !engine.getState().connections.error) engine.refresh()
  }, [order, engine])

  const search = (text: string) => list.setFilter((filter) => ({ ...filter, text }))
  const open = ({ connection: id, path }: Pick<Match, 'connection'> & Partial<Match>) => {
    setUnclear(null)
    // A password can be in it.
    search('')
    const all = engine.getState().connections.data // it can be newer than `data`, because this comes after an answer
    const connection = all?.find((each) => each.id === id)
    if (connection) openInFiles(connection, all?.find((each) => each.built_in), path)
    else navigate('files', { right: placeText({ connection: id, path: path ?? '' }) })
  }
  const begin = (address: Address) => {
    search('')
    onLeave({ add: address.types[0] }, address)
  }
  const address = useAddress((found) => {
    // Another window can have made one of them.
    const ids = [...found.matches.map(({ connection }) => connection), ...found.other_root]
    if (ids.some((id) => !engine.getState().connections.data?.some((each) => each.id === id))) engine.refresh()
    const [only, ...others] = found.matches
    if (only && others.length === 0) open(only)
    else if (only || found.other_root.length > 0) setUnclear(found)
    else begin(found)
  })
  const enter = (link: string) => {
    search(link)
    void address.read(link)
  }
  const isOver = useDroppedLink(enter)
  useHandedAddress(enter)
  /** Goes on with the address for which there is a second connection now. */
  const openCopy = async (made: ConnectionCopy, typed: string, isHere: () => boolean) => {
    // Only the engine knows where the place is in it.
    const found = await engine.client.address({ address: typed }, AbortSignal.timeout(patience)).catch(() => null)
    setCopying(null) // and not before, or this could take away what somebody types meanwhile
    const place = found?.matches.find(({ connection }) => connection === made.connection.id)
    if (place && isHere()) open(place)
    else onCopied(made)
  }

  const asked = data?.find((each) => each.id === asking)
  const challenge = asked && challengeIn(checks[asked.id])
  const signingIn = asked ? signInFor(checks[asked.id]) : null
  const isAnother = Boolean(changing || copying || exporting || unclear || mounting || deleting)
  const hasServers = data?.some((each) => !each.built_in) ?? false
  return (
    <Screen
      title="Connections"
      // The buttons that repair something go away when it works. When a whole row goes, the title gets the focus.
      nextFocus={(near) => near.parentElement?.closest<HTMLElement>('li[tabindex]')}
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
      {data && !error && volumes.error && (
        <ErrorPanel
          error={volumes.error}
          title={volumes.data ? `What is said here about ${thing}s may be out of date` : `The ${thing}s of this computer could not be read`}
          onRetry={engine.refresh}
        />
      )}
      {/* The store of the connections can be a new one, while the folders are still in the list. */}
      {data && !error && alone.length > 0 && (
        <>
          <p>
            {alone.length === 1
              ? `The connection of this ${thing} is gone, so nothing can be shown there. Remove it.`
              : `The connections of these ${thing}s are gone, so nothing can be shown there. Remove them.`}
          </p>
          <Volumes label="connections that are gone" volumes={alone} connections={data} />
        </>
      )}
      {head}
      {data && <Toolbar list={list} total={data.length} alone={!hasServers} address={address} isOver={isOver} />}
      {data && data.length > 0 && list.found === 0 && (
        <EmptyState
          icon="search"
          title={isServerAddress(list.filter.text) ? 'This is an address' : 'No connection fits'}
          action={
            <Button
              onClick={() => {
                address.forget()
                list.setFilter(noFilter)
              }}
            >
              Show all connections
            </Button>
          }
        >
          {isServerAddress(list.filter.text)
            ? 'Press Enter, or choose “Connect”, to open it.'
            : isAddress(list.filter.text) && 'This is about the search. If you have entered an address, choose “Connect”.'}
        </EmptyState>
      )}
      {data && list.rows.length > 0 && (
        <ul ref={rows} className={styles['list']}>
          {list.rows.map((connection) => {
            const { id } = connection
            const own = ways.get(id) ?? { way: [], dependents: [], below: [] }
            const use = lastUseOf(connection, data, own.dependents)
            const checked = stillTrue(checks[id], use)
            const failed = checked?.state === 'failed'
            const folders = volumesOf(id, volumes.data)
            return (
              <ConnectionRow
                key={id}
                connection={connection}
                ways={own}
                volumes={folders}
                isBelow={list.below.has(id)}
                short={list.short}
                provider={visibleText(nameOf(connection))}
                checked={checked}
                use={use}
                reached={reachedOf(own, checks)}
                arrived={id === arrived}
                fresh={fresh?.has(id) ?? false}
                onSeen={onSeen}
                onOpen={() => openInFiles(connection, data.find((each) => each.built_in))}
                onCheck={() => onCheck(id)}
                onAsk={() => onAsk(id)}
                onReview={() => onReview(id)}
                onFolder={() => setMounting(connection)}
                onDetails={() => onLeave({ change: id })}
                onDuplicate={() => setCopying({ connection })}
                onExport={() => setExporting(connection)}
                onDelete={() => setDeleting(connection)}
                onSignIn={(client) => onLeave({ sign_in: id, ...(client && { client: 'new' }) })}
                onPassword={() => setChanging(connection)}
                onLock={() => void lock(connection)}
                onRepair={(between, refusal) => {
                  const to = repairAt(between, refusal)
                  if ('sign_in' in to) onLeave(to)
                  else setChanging(between)
                }}
                onChange={
                  // Another one would take its place, and those that go through it would lose their way, and its folders their files.
                  unproven.has(id) && failed && !isBuilt(connection) && !challengeIn(checks[id]) && own.dependents.length === 0 && volumes.data && !volumes.error && folders.length === 0
                    ? () => onLeave({ add: connection.type, replace: id })
                    : undefined
                }
              />
            )
          })}
        </ul>
      )}
      {list.found > list.rows.length && (
        <div className={styles['rest']}>
          <p>These are the first {formatCount(list.rows.length)} of {formatCount(list.found)}.</p>
          <Button
            onClick={() => {
              // The button goes away, or moves below the new rows. The keys go on with the first of these.
              flushSync(list.showMore)
              const next = rows.current?.children[list.rows.length]
              if (next instanceof HTMLElement) next.focus()
            }}
          >
            Show more
          </Button>
        </div>
      )}
      {data && !hasServers && (
        <NoServers onAdd={() => onLeave({ add: '' })} onImport={() => onLeave({ import: '' })} />
      )}
      {/* It can come late, and must not take the keys of somebody who types in another dialog by then. */}
      {asked && challenge && !isAnother && (
        <TrustDialog
          key={challenge.id}
          challenge={challenge}
          onAnswered={() => onAnswered(asked.id)}
          onClose={() => onAsk(null)}
        />
      )}
      {asked && signingIn !== null && !isAnother && (
        <CodeDialog key={`${asked.id} ${signingIn}`} connection={signingIn} onSignedIn={() => onAnswered(asked.id)} onClose={() => onAsk(null)} />
      )}
      {changing && isEncrypted(changing) && (
        <PasswordDialog
          key={changing.id}
          connection={changing}
          onClose={endChange}
          onChanged={() => {
            endChange()
            onChanged(changing.id)
          }}
        />
      )}
      {question}
      {changing && isVault(changing) && (
        <UnlockDialog
          key={changing.id}
          connection={changing}
          onClose={endChange}
          onUnlocked={() => {
            endChange()
            onChanged(changing.id)
          }}
        />
      )}
      {changing && !isEncrypted(changing) && !isVault(changing) && (
        <SignInDialog
          key={changing.id}
          connection={changing}
          onClose={endChange}
          onChanged={() => {
            endChange()
            onChanged(changing.id)
          }}
          onAsked={(draft, given) => onAsked(changing.id, draft, given)}
          onCopied={(made) => {
            setChanging(null)
            onCopied(made)
          }}
          onFilled={(form) => onFilled(changing.type, form)}
        />
      )}
      {copying && (
        <DuplicateDialog
          key={copying.connection.id}
          connection={copying.connection}
          root={copying.root}
          onClose={() => setCopying(null)}
          onMade={(made, isHere) => {
            if (copying.address !== undefined) return void openCopy(made, copying.address, isHere)
            setCopying(null)
            onCopied(made)
          }}
        />
      )}
      {exporting && <ExportDialog key={exporting.id} connection={exporting} onClose={() => setExporting(null)} />}
      {unclear && data && (
        <WhichConnection
          address={unclear}
          connections={data}
          ways={ways}
          onOpen={open}
          onAnother={(connection) => {
            setUnclear(null)
            setCopying({ connection, root: unclear.root, address: list.filter.text })
          }}
          onNew={() => begin(unclear)}
          onClose={() => setUnclear(null)}
        />
      )}
      {mounting && (
        <VolumeDialog
          key={mounting.id}
          connection={data?.find(({ id }) => id === mounting.id) ?? mounting}
          onClose={() => setMounting(null)}
          // The server can have a question. The engine has asked it too, and sends it no wrong password twice.
          onMade={() => onReview(mounting.id)}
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
function DeleteDialog({ connection, onClose }: { connection: Connection; onClose: () => void }) {
  const { id, label } = connection
  const engine = useEngine()
  const { data } = useConnections()
  const [anyway, setAnyway] = useState(false)
  const all = dependentsOf(id, data ?? [])
  const { built, reached: dependents } = usersOf(all)
  const known = useVolumes()
  const thing = useThing()
  const volumes = volumesOf(id, known.data)
  const placesOf = (isOff: boolean) => volumes.filter(({ state }) => (state === 'off') === isOff).map(({ place }) => place)
  const [mounted, off] = [placesOf(false), placesOf(true)]
  const changes = useChanges().data?.filter((change) => change.connection === id) ?? null
  const unsent = changes?.filter(isUnsent).length ?? 0
  const open = useEdits().data?.filter((edit) => edit.connection === id).length ?? 0
  const { saved, atWork } = jobsWith(id, useJobs().data)
  const reading = useReading()
  if (all.length > 0 || mounted.length > 0 || open > 0 || unsent > 0 || saved.length > 0 || atWork) {
    return (
      <Dialog
        title={`“${visibleText(label)}” is still needed`}
        described
        onClose={onClose}
        footer={
          <Button onClick={onClose} data-autofocus>
            Close
          </Button>
        }
      >
        {dependents.length > 0 && (
          <p>
            {someOf(dependents)} {dependents.length === 1 ? 'is' : 'are'} reached through it. Delete{' '}
            {dependents.length === 1 ? someOf(dependents) : 'them'} first.
          </p>
        )}
        {built.length > 0 && (
          <p>
            {someOf(built)} {built.length === 1 ? 'needs' : 'need'} it to find the files. Remove {built.length === 1 ? someOf(built) : 'them'} first.
          </p>
        )}
        {mounted.length > 0 && (
          <p>
            {someOf(mounted)} {mounted.length === 1 ? `shows its files. Unmount this ${thing} first.` : `show its files. Unmount these ${thing}s first.`}
          </p>
        )}
        {open > 0 && (
          <p>
            {plural(open, 'file')} of it {open === 1 ? 'is open in a program' : 'are open in programs'}.{' '}
            <a {...linkTo('files', {}, onClose)}>Stop editing {open === 1 ? 'it' : 'them'}</a> first.
          </p>
        )}
        {unsent > 0 && (
          <p>
            {plural(unsent, 'file')} that programs have saved for it {unsent === 1 ? 'was' : 'were'} not sent yet.{' '}
            <a {...linkTo('unsent', {}, onClose)}>Look at {unsent === 1 ? 'it' : 'them'}</a> first.
          </p>
        )}
        {saved.length > 0 && (
          <p>
            {saved.length === 1 ? 'The job' : 'The jobs'} {someOf(saved.map((job) => job.name))} {saved.length === 1 ? 'compares' : 'compare'} a folder of it.{' '}
            <a {...linkTo('jobs', saved.length === 1 ? { id: saved[0]?.id } : {}, onClose)}>Remove {saved.length === 1 ? 'it' : 'them'}</a> first.
          </p>
        )}
        {atWork && saved.length === 0 && (
          <p>
            A comparison with a folder of it has not ended yet. <a {...linkTo('jobs', { id: atWork.id }, onClose)}>Look at it</a>, and end it or give up its plan first.
          </p>
        )}
      </Dialog>
    )
  }
  return (
    <ConfirmDialog
      danger
      title={`${isBuilt(connection) ? 'Remove' : 'Delete'} “${visibleText(label)}”?`}
      confirm={isBuilt(connection) ? (anyway ? 'Remove anyway' : 'Yes, remove it') : anyway ? 'Delete anyway' : 'Delete connection'}
      off={reading}
      onClose={onClose}
      onConfirm={async () => {
        try {
          await engine.deleteConnection(id, anyway)
        } catch (err) {
          const error = toEngineError(err)
          const { code, details } = error
          // Nothing gets past a transfer that has not ended, a connection that is reached through this one, a folder that shows it, a file that
          // is open in a program or was not sent, or files that a page is still handing over.
          const needed = details?.connections || details?.volumes || details?.edits || details?.changes || details?.jobs || details?.run
          if (code === 'in_use' && needed) engine.refresh()
          const canAsk = code === 'in_use' && !needed && details?.transfer === undefined && !details?.uses && usedBy(id, engine.getState().transfers.data) === 0
          // Only the warning about abandoning this vault names it. An active write refuses even a confirmed removal.
          if (connection.vault?.pending) setAnyway(canAsk && !anyway && details?.connection === id)
          else if (canAsk) setAnyway(true)
          // Another program was faster, so the list is old, or nobody knows whether it is. After an error of its own, the engine can have
          // deleted the connection all the same, but not its folders.
          if (code === 'not_found' || code === 'internal' || isUnsure(error)) engine.refresh()
          if (code !== 'not_found') throw err
        }
      }}
    >
      <RemoveText connection={connection} />
      <InUse id={id} />
      {(known.data === null || known.error) && (
        <p>It is not known at the moment whether {thing}s of this computer show it. filebridge also forgets those that are not mounted.</p>
      )}
      {off.length > 0 && (
        <p>
          It also forgets {off.length === 1 ? `the ${thing}` : `the ${thing}s`} {someOf(off)} on this computer, where programs have found these files.
        </p>
      )}
      <GoesToo files={changes && changes.filter(isOnlyHere)} />
      <StillShared id={id} />
      <InTrash id={id} types={serverTypes(id, data)} onLeave={onClose} />
    </ConfirmDialog>
  )
}

/** The saved jobs that have a side in a connection, and a comparison there that has not ended: also one whose plan still waits for somebody. */
function jobsWith(id: string, all: readonly Job[] | null): { saved: readonly Job[]; atWork: Job | undefined } {
  const using = (all ?? []).filter(({ a, b }) => a.connection === id || b.connection === id)
  return { saved: using.filter(({ name }) => name !== ''), atWork: using.find((job) => job.last_run !== null && job.last_run.state !== 'ended') }
}

/** Says that the links to its files go on working. Without the connection, no list has them. */
function StillShared({ id }: { id: string }) {
  const [{ data, error }] = useRead((client, signal) => client.links({ connection: id }, signal))
  if (error) return <p>It is not known at the moment whether links to files there still work. Those that do go on working.</p>
  if (!data) return <Loading>Looking for links to its files, which would go on working…</Loading>
  if (data.length === 0) return null
  return (
    <p>
      {data.length === 1
        ? `1 link to a file there goes on working ${untilText(data)}, and everybody who has it can open the file. It goes`
        : `${plural(data.length, 'link')} to files there go on working, the last one ${untilText(data)}, and everybody who has one can open its file. They go`}{' '}
      off the list “Shared”.
    </p>
  )
}

/** Says what becomes of the things that were deleted there. Without the connection, nobody can find them again. */
function InTrash({ id, types, onLeave }: { id: string; types: readonly string[]; onLeave: () => void }) {
  const [{ data, error }] = useRead((client, signal) => client.trash({ connection: id }, signal))
  if (!data && !error) return <Loading>Looking for what is still in its trash…</Loading>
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
        {what} on the server, in folders with “filebridge-trash” in their name{types.includes('s3') && ' or as old versions in the bucket'}, but filebridge can neither put {it} back any more
        nor delete {it} for good.
      </p>
      {canErase(types) ? (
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
