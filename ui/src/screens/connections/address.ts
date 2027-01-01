import { useEffect, useEffectEvent, useRef, useState } from 'react'
import { navigate, stay } from '../../app/router'
import { type EngineError, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Address } from '../../engine/types'

/** Whether a text in the field can be an address, and not only a search. Only the engine can read it. */
export function isAddress(text: string): boolean {
  return /^(~$|~?\/|\\\\)|\S[:@]|^[^\s/]+\.[^\s/.]+(\/|$)/.test(text.trim())
}

/** Whether a text is the address of a server for certain, such as "sftp://nas.example.com/photos". A path with "//" in it leads nowhere. */
export function isServerAddress(text: string): boolean {
  return /^[a-z][a-z0-9+.-]*:\/\/[^/\s]/i.test(text.trim())
}

// One that was entered on another screen. It never gets into the address of the page, because a password can be in it.
let handed: string | null = null
const waiting = new Set<() => void>()

/** Goes to the list of the connections with an address, which opens it or begins a new connection there. */
export function openAddress(text: string): void {
  handed = text.trim()
  navigate('connections', {})
  for (const take of waiting) take()
}

/** Takes the address of `openAddress`, also if it has come before the list was there. */
export function useHandedAddress(onAddress: (text: string) => void): void {
  const take = useEffectEvent(() => {
    const text = handed
    handed = null
    if (text !== null) onAddress(text)
  })
  useEffect(() => {
    const look = () => take()
    waiting.add(look)
    look()
    return () => {
      waiting.delete(look)
    }
  }, [])
}

/**
 * Takes a link that is dropped anywhere on the page while the caller is visible. True while one is above it. The browser would leave
 * the page for a link, and for a file too, which nobody takes here.
 */
export function useDroppedLink(onLink: (link: string) => void): boolean {
  const [isOver, setOver] = useState(false)
  const take = useEffectEvent(onLink)
  useEffect(() => {
    const move = (event: DragEvent) => {
      const { types = [] } = event.dataTransfer ?? {}
      const isFile = types.includes('Files')
      if (!event.dataTransfer || !(isFile || types.includes('text/uri-list'))) return
      event.preventDefault()
      const isFree = !isFile && document.querySelector('dialog[open]') === null
      if (!isFree) event.dataTransfer.dropEffect = 'none'
      setOver(isFree)
    }
    const leave = (event: DragEvent) => {
      if (event.relatedTarget === null) setOver(false)
    }
    const drop = (event: DragEvent) => {
      setOver(false)
      const link = event.dataTransfer
        ?.getData('text/uri-list')
        .split(/\r?\n/)
        .find((line) => line !== '' && !line.startsWith('#'))
      if (link === undefined || document.querySelector('dialog[open]')) return
      event.preventDefault()
      // One of filebridge itself, such as those of the navigation, leads to no server.
      if (!link.startsWith(`${window.location.origin}/`)) take(link)
    }
    document.addEventListener('dragover', move)
    document.addEventListener('dragleave', leave)
    document.addEventListener('drop', drop)
    return () => {
      setOver(false)
      document.removeEventListener('dragover', move)
      document.removeEventListener('dragleave', leave)
      document.removeEventListener('drop', drop)
    }
  }, [])
  return isOver
}

export interface AddressReader {
  busy: boolean
  /** Why the last address cannot be used. */
  error: EngineError | null
  read: (text: string) => Promise<void>
  /** There is another text, so nobody waits for the answer about the last one. */
  forget: () => void
}

/** Asks the engine what an address means. `onRead` gets the answer if the user still waits for it. */
export function useAddress(onRead: (address: Address) => void): AddressReader {
  const { client } = useEngine()
  const [error, setError] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const last = useRef<AbortController | null>(null)
  const forget = () => {
    last.current?.abort()
    last.current = null
    setBusy(false)
    setError(null)
  }
  return {
    busy,
    error,
    forget,
    read: async (text) => {
      forget()
      const attempt = new AbortController()
      last.current = attempt
      const isHere = stay()
      setBusy(true)
      try {
        const address = await client.address({ address: text }, attempt.signal)
        if (attempt.signal.aborted) return
        setBusy(false)
        if (isHere()) onRead(address)
      } catch (err) {
        if (attempt.signal.aborted) return
        setBusy(false)
        setError(toEngineError(err))
      }
    },
  }
}
