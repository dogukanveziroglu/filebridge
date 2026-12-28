import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import { Name } from '../../components/Name'
import type { Ways } from '../../engine/jump'
import type { Address, Connection, Match } from '../../engine/types'
import { visibleText } from '../../lib/text'
import { fieldText } from '../files/place'
import { serverOf } from './texts'
import styles from './WhichConnection.module.css'

/**
 * Asks what an address means: several connections have the place, or none has it, but some lead to its server. A second one like
 * these has the same sign-in, so nobody types the password again.
 */
export function WhichConnection({
  address: { matches, other_root: others, types, root },
  connections,
  ways,
  onOpen,
  onAnother,
  onNew,
  onClose,
}: {
  address: Address
  connections: readonly Connection[]
  ways: ReadonlyMap<string, Ways>
  /** Without a path, it opens where it always does. */
  onOpen: (at: Pick<Match, 'connection'> & Partial<Match>) => void
  /** Makes a second connection like this one, with the root of the address. */
  onAnother: (like: Connection) => void
  onNew: () => void
  onClose: () => void
}) {
  const hasPlace = matches.length > 0
  const fromHome = root === '' && ['sftp', 'ftp'].includes(types[0] ?? '')
  return (
    <Dialog
      wide
      title={hasPlace ? 'Which connection is meant?' : 'No connection shows this folder yet'}
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          {types.length > 0 && <Button onClick={onNew}>New connection…</Button>}
        </>
      }
    >
      <p>
        {hasPlace
          ? 'The address fits all of these.'
          : `${others.length === 1 ? 'This one leads to the same server, but begins' : 'These lead to the same server, but begin'} somewhere else. Open it as it is, or add a second one ${
              fromHome ? 'for your home folder there' : types[0] === 's3' && root !== '' ? 'for this bucket' : 'that starts at the top'
            }: it has the same sign-in, so you do not enter a password again.`}
      </p>
      <ul className={styles['choices']}>
        {(hasPlace ? matches : others.map((connection) => ({ connection, path: undefined }))).map(({ connection: id, path }) => {
          const connection = connections.find((each) => each.id === id)
          if (!connection) return null // another window has deleted it
          const name = visibleText(connection.label)
          const way = ways.get(id)?.way ?? []
          const { options, root: from } = connection
          const folder = from.startsWith('/') ? fieldText(path ?? '', from) : [from, path].filter(Boolean).join('/')
          // An address of the web stands there as it is, without the user.
          const user = options['url'] && options['user']?.value
          return (
            <li key={id}>
              <div>
                <h3>
                  <Name>{connection.label}</Name>
                </h3>
                <Name>
                  {[serverOf(connection), user, folder, way.length > 0 && `through ${way.map(({ label }) => label).join(', then ')}`]
                    .filter(Boolean)
                    .join(' · ')}
                </Name>
              </div>
              <Button icon="folder" aria-label={`Open ${name}`} onClick={() => onOpen({ connection: id, ...(path !== undefined && { path }) })}>
                Open
              </Button>
              {!hasPlace && (
                <Button icon="copy" aria-label={`Add another one like ${name}`} onClick={() => onAnother(connection)}>
                  Add another…
                </Button>
              )}
            </li>
          )
        })}
      </ul>
    </Dialog>
  )
}
