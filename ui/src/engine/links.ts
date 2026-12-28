import { formatMoment } from '../lib/format'
import type { LinkOffer } from './types'

/**
 * Says who can open a file through a link, and what nobody can undo. The command line says the same: linkTerms in
 * cmd/filebridge/share.go, and lib/links.cases.json is for the tests of both.
 */
export function linkTerms({ removable, key_ends: keyEnds, pays }: LinkOffer, ends: string): string[] {
  return [
    `Everybody who has this link can open the file, without signing in, until ${formatMoment(ends)}.`,
    ...(removable
      ? []
      : [
          'Nobody can take this link back before that. It only ends earlier if you delete the key of this connection at the service.',
          'The link is for the name: who opens it gets the file that has this name by then, also a new one after you have replaced, renamed or deleted this one.',
        ]),
    ...(keyEnds ? ['The key of this connection is a temporary one. The link ends with it, and nobody knows when that is.'] : []),
    ...(pays ? ['The service can charge you for each download.'] : []),
  ]
}

/** Until when the last one of some links works: "until 4 January 2027, 10:30". */
export function untilText(links: readonly { ends: string | null }[]): string {
  const last = links.reduce((latest, { ends }) => Math.max(latest, ends === null ? Infinity : Date.parse(ends)), 0)
  return last === Infinity ? 'without an end' : `until ${formatMoment(new Date(last).toISOString())}`
}
