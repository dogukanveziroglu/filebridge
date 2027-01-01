import type { Connection } from '../../engine/types'
import { isBuilt, isEncrypted, isVault, leavesFiles } from '../../engine/lens'

/** What becomes of the files, the password and the note when a connection goes that is deleted here. */
export function RemoveText({ connection }: { connection: Connection }) {
  const { note } = connection
  if (isEncrypted(connection)) {
    return (
      <p>
        The files stay on the server.{' '}
        {leavesFiles(connection) ? 'What is in them is not encrypted, but their names can need the password.' : 'Without the password nobody can read them.'}{' '}
        Do you have it? As long as this connection is there, the command line on this computer shows it: filebridge connections recovery {connection.id}.
        {note !== '' && ' filebridge also forgets your note.'}
      </p>
    )
  }
  if (isVault(connection)) {
    return (
      <p>
        {connection.vault?.pending
          ? 'The unfinished vault files stay where they are, unchanged. If you remove this connection, filebridge can no longer finish creating this vault.'
          : 'The vault stays where it is, and Cryptomator opens it as before.'}{' '}
        filebridge forgets this connection{connection.vault?.remembered && ', the passphrase'}
        {note !== '' && ' and your note about it'}.
      </p>
    )
  }
  if (isBuilt(connection)) return <p>filebridge forgets this connection{note !== '' && ' and your note about it'}. The files stay where they are.</p>
  return (
    <p>
      filebridge forgets the connection{note === '' ? ' and its password' : ', its password and your note about it'}. The files on the server stay
      as they are.
    </p>
  )
}
