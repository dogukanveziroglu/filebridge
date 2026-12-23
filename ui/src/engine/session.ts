import { toHex } from '../lib/hex'
import { readSetting, writeSetting } from '../lib/storage'

// How this page gets its key. "filebridge ui" opens it with a one-time ticket in the part of
// the address after "#", which browsers never send. The page exchanges the ticket for a
// session and keeps it in sessionStorage, so the tab forgets it when it closes; the engine ends
// a session that nobody has used for an hour. Not in a cookie: every port of this computer
// shares those.

const storageKey = 'filebridge.session'
const ticketForm = /^#ticket=([^&]+)$/

/** Returns the ticket and removes it from the address of this tab at once. */
export function takeTicket(
  location: Pick<Location, 'hash' | 'pathname' | 'search'> = window.location,
  history: Pick<History, 'replaceState'> = window.history,
): string | null {
  const match = ticketForm.exec(location.hash)
  if (!match?.[1]) return null
  history.replaceState(null, '', location.pathname + location.search)
  try {
    return decodeURIComponent(match[1])
  } catch {
    return match[1]
  }
}

// The list of visited pages of a browser can still have the address with the ticket, and
// opening it again would look like a theft to the engine and end the session. So this browser
// remembers which tickets it has sent, for all tabs, and does not send one twice. Hashes are
// enough for that.
const usedKey = 'tickets'
const mostUsed = 100

export async function wasUsed(ticket: string): Promise<boolean> {
  return usedTickets().includes(await hashOf(ticket))
}

export async function markUsed(ticket: string): Promise<void> {
  const hash = await hashOf(ticket)
  writeSetting(usedKey, [...usedTickets(), hash].slice(-mostUsed).join(' '))
}

const usedTickets = (): string[] => readSetting(usedKey)?.split(' ') ?? []

async function hashOf(ticket: string): Promise<string> {
  return toHex(new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(ticket))))
}

/** What the answer to the ticket gives to this page. */
export interface HeldSession {
  token: string
  // The name and the key for the proof of the engine (proof.ts). Without them, the page cannot
  // know the engine again after a break; a session from before an update has none.
  client?: string
  proof_key?: string
}

/** Where the session is kept. */
export interface SessionStore {
  get(): HeldSession | null
  set(session: HeldSession | null): void
}

export const tabSession: SessionStore = {
  get: () => {
    try {
      const held: HeldSession | null = JSON.parse(sessionStorage.getItem(storageKey) ?? 'null')
      return typeof held?.token === 'string' ? held : null
    } catch {
      return null
    }
  },
  set: (session) => {
    if (session === null) sessionStorage.removeItem(storageKey)
    else sessionStorage.setItem(storageKey, JSON.stringify(session))
  },
}
