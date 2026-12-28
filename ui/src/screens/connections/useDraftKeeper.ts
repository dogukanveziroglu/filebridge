import { useEffect, useMemo, useRef, useState } from 'react'
import { type Query, reset } from '../../app/router'
import { useEngine } from '../../engine/hooks'
import type { Draft } from '../../engine/types'
import { giveUp } from './giveUp'

export interface DraftKeeper {
  /** The draft that the address names, or null. */
  id: string | null
  /**
   * There is a new draft on this page. With `replace`, the back button does not lead to the page as it was before. `to` is
   * what the address gets besides, if another page asks the questions.
   */
  opened: (id: string, replace?: boolean, to?: Query) => void
  /** Whether the user is still on this page, and not once more. For the end of something that has begun on it. */
  isHere: () => boolean
  /** Its connection is saved. */
  closed: () => void
  /** Goes back to where it was made. */
  leave: () => void
  /** The same, to enter another client id. */
  changeClient: () => void
}

/**
 * Keeps the id of the open draft of a page in its address, as "draft=". So a page that is loaded again goes on with it, and
 * so does one that the user comes back to. When the address has another id or none, nobody wants the draft any more, and it
 * is given up: a sign-in that ends in another tab would still save the connection. A visit to another screen changes nothing.
 */
export function useDraftKeeper(query: URLSearchParams): DraftKeeper {
  const engine = useEngine()
  const id = query.get('draft')
  const address = new URLSearchParams([...query].filter(([name]) => name !== 'draft')).toString()
  // Another object for each visit, because whoever leaves a page and comes back begins anew.
  const [page, setPage] = useState({ address })
  if (page.address !== address) setPage({ address })
  const visible = useRef(page)
  const open = useRef(id)
  const saved = useRef<string | null>(null)

  useEffect(() => {
    visible.current = page
    const before = open.current
    open.current = id
    if (before !== null && before !== id && before !== saved.current) void giveUp(engine, before)
  }, [page, id, engine])

  return useMemo(() => {
    const here = Object.fromEntries(new URLSearchParams(page.address))
    // Somebody can also have gone back from a draft to the settings, which have the same address but for the draft.
    const isHere = () => visible.current === page && open.current === id
    return {
      id,
      isHere,
      opened: (draft, replace = false, to = {}) => {
        // The user has left while the engine was still making it.
        if (isHere()) reset('connections', { ...here, ...to, draft }, { replace })
        else void giveUp(engine, draft)
      },
      closed: () => {
        saved.current = id
      },
      leave: () => reset('connections', here),
      changeClient: () => reset('connections', { ...here, client: 'new' }),
    }
  }, [page, id, engine])
}

/** A draft of which only the id is known, before the first look at it. */
export function unseen(id: string, type: string): Draft {
  return {
    id,
    state: 'working',
    step: 0,
    type,
    label: '',
    connection: null,
    question: null,
    sign_in: null,
    note: '',
    error: null,
    expires_at: '',
  }
}
