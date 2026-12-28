import type { Connection } from '../../engine/types'
import { isBuilt, isEncrypted, leavesFiles } from '../../engine/lens'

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
  if (isBuilt(connection)) return <p>filebridge forgets this connection{note !== '' && ' and your note about it'}. The files stay where they are.</p>
  return (
    <p>
      filebridge forgets the connection{note === '' ? ' and its password' : ', its password and your note about it'}. The files on the server stay
      as they are.
    </p>
  )
}
