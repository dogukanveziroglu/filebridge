import { plural } from '../lib/format'
import type { FileVersion, FileVersions } from './types'

// The command line says the same: whatVersion and versionNotes in cmd/filebridge/versions.go, and lib/versions.cases.json is for the
// tests of both.

/** What a version is, in one or two words. */
export function whatVersion({ deleted, current, trash }: FileVersion): string {
  if (deleted) return 'Deleted'
  if (current) return 'Current'
  return trash === '' ? 'Old version' : 'Replaced by filebridge'
}

/** Says what a list of versions does not show. */
export function versionNotes({ versions, complete, kept, days, refused }: FileVersions): string[] {
  const hasOld = versions.some(({ current, trash }) => !current && trash === '')
  const notes = versions.length === 0 && !refused ? ['There is no old version of this file.'] : []
  if (refused && versions.length === 0) {
    // It can be that the service has some.
    notes.push(`filebridge itself has replaced nothing here, and it does not know what the service has: ${refused.message}.`)
  } else if (refused) notes.push(`This list has only what filebridge itself has replaced: ${refused.message}.`)
  else if (kept === 'no' && hasOld) {
    notes.push('The service does not keep old versions of this file any more, so what somebody replaces from now on is gone.')
  } else if (kept === 'no') notes.push('The service keeps no old versions of this file.')
  else if (kept === '') notes.push('The service does not say whether it keeps old versions of this file.')
  else if (!hasOld && complete) notes.push('The service keeps old versions of this file, and there is none now.')
  if (days !== null && days > 0 && (hasOld || kept === 'yes')) {
    notes.push(`The service can delete an old version after ${plural(days, 'day')}.`)
  }
  if (!complete) notes.push('There are older ones, which are not in this list.')
  return notes
}
