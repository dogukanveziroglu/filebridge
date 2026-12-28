import { useState } from 'react'
import { linkTo, navigate, reset, useQuery } from '../../app/router'
import { Button } from '../../components/Button'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Screen } from '../../components/Screen'
import { EmptyState, Loading } from '../../components/States'
import { TrustDialog } from '../../components/TrustDialog'
import { isUnsure, toEngineError } from '../../engine/errors'
import { useConnections, useEngine, useTransfers } from '../../engine/hooks'
import { canErase } from '../../engine/trash'
import type { Connection, Transfer } from '../../engine/types'
import { plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { challengeIn, useChecks } from './checks'
import { ConnectionForm } from './ConnectionForm'
import { ConnectionRow } from './ConnectionRow'
import styles from './index.module.css'
import { ProviderChooser } from './ProviderChooser'
import { useRead } from './read'
import { SignInDialog } from './SignInDialog'
import { providerName } from './texts'

/**
 * The addresses: "/connections" is the list, "?add=" the choice of a provider, "?add=sftp" its
 * form, and "&replace=" names the connection that never worked and is entered again.
 */
export function ConnectionsScreen() {
  const query = useQuery('connections')
  const type = query.get('add')
  const replaced = query.get('replace')
  const { data } = useConnections()
  const [providers, readProviders] = useRead((client, signal) => client.providers(signal))
  const checks = useChecks()
  // The connections that were added on this page and have not worked since.
  const [unproven, setUnproven] = useState<ReadonlySet<string>>(new Set())
  const [arrived, setArrived] = useState<string | null>(null)
  const [asking, setAsking] = useState<string | null>(null)

  const check = async (id: string) => {
    const result = await checks.run(id)
    if (result.state === 'works') setUnproven((all) => new Set([...all].filter((each) => each !== id)))
    return result
  }
  const checkAndAsk = async (id: string) => {
    if (challengeIn(await check(id))) setAsking(id)
  }

  if (type === null) {
    return (
      <ConnectionList
        nameOf={(connection) => providerName(connection.type, providers.data)}
        checks={checks.last}
        unproven={unproven}
        arrived={arrived}
        onSeen={() => setArrived(null)}
        asking={asking}
        onAsk={setAsking}
        onCheck={(id) => void check(id)}
        onChanged={(id) => void checkAndAsk(id)}
        onAnswered={(id) => {
          setAsking(null)
          void checkAndAsk(id)
        }}
      />
    )
  }

  if (type === '') {
    return (
      <Screen title="New connection" actions={<Button onClick={toList}>Cancel</Button>}>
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
      onCreated={(created) => {
        setUnproven((all) => new Set([...all, created.id]))
        setArrived(created.id)
        void checkAndAsk(created.id)
      }}
      onDone={toList}
    />
  )
}

/** Shows the beginning of a connection. The other pane stays where it was, or shows this computer. */
function openInFiles({ id, built_in: builtIn, home = '' }: Connection) {
  navigate('files', { [builtIn ? 'left' : 'right']: `${id}:${home}` })
}

const toList = () => reset('connections')

function FormPage({
  type,
  name,
  replaces,
  onCreated,
  onDone,
}: {
  type: string
  name: string
  replaces: Connection | undefined
  onCreated: (connection: Connection) => void
  onDone: () => void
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
          onCreated={onCreated}
          onDone={onDone}
          onCancel={onDone}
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
  checks,
  unproven,
  arrived,
  onSeen,
  asking,
  onAsk,
  onCheck,
  onChanged,
  onAnswered,
}: {
  nameOf: (connection: Connection) => string
  checks: ReturnType<typeof useChecks>['last']
  unproven: ReadonlySet<string>
  arrived: string | null
  onSeen: () => void
  asking: string | null
  onAsk: (id: string | null) => void
  onCheck: (id: string) => void
  /** It has a new password. */
  onChanged: (id: string) => void
  onAnswered: (id: string) => void
}) {
  const engine = useEngine()
  const { data, error } = useConnections()
  const [deleting, setDeleting] = useState<Connection | null>(null)
  const [changing, setChanging] = useState<Connection | null>(null)

  const asked = data?.find((each) => each.id === asking)
  const challenge = asked && challengeIn(checks[asked.id])
  return (
    <Screen
      title="Connections"
      actions={
        <Button variant="primary" icon="plus" onClick={() => navigate('connections', { add: '' })}>
          Add connection
        </Button>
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
      {data && data.length > 0 && (
        <ul className={styles['list']}>
          {data.map((connection) => {
            const { id } = connection
            const failed = checks[id]?.state === 'failed'
            return (
              <ConnectionRow
                key={id}
                connection={connection}
                provider={visibleText(nameOf(connection))}
                checked={checks[id]}
                arrived={id === arrived}
                onSeen={onSeen}
                onOpen={() => openInFiles(connection)}
                onCheck={() => onCheck(id)}
                onAsk={() => onAsk(id)}
                onDelete={() => setDeleting(connection)}
                onSignIn={() => setChanging(connection)}
                onChange={
                  unproven.has(id) && failed && !challengeIn(checks[id])
                    ? () => navigate('connections', { add: connection.type, replace: id })
                    : undefined
                }
              />
            )
          })}
        </ul>
      )}
      {data && data.every((each) => each.built_in) && (
        <EmptyState
          icon="server"
          title="No servers yet"
          action={
            <Button icon="plus" onClick={() => navigate('connections', { add: '' })}>
              Add the first one
            </Button>
          }
        >
          Add a server or a cloud service to see its files next to those of this computer.
        </EmptyState>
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
