import { useEffect, useEffectEvent, useRef, useState } from 'react'
import { toast } from '../../components/Toast'
import { useConnections } from '../../engine/hooks'
import { readsOnly } from '../encrypted/words'
import { type Source, sourcesIn } from './given'
import { listText } from './listText'
import { useMoved } from './moved'
import type { Side } from './place'
import { type Picked, refusal } from './requests'
import type { Row } from './rows'

/** What was copied or cut in this tab. It counts only as long as the clipboard of the system still has it. */
export interface Clip {
  /** Tells it from the same names that another tab has copied somewhere else. */
  id: string
  operation: 'copy' | 'move'
  picked: Picked
  /** The names, for other programs. */
  text: string
}

// Other programs see only the text, and browsers keep this beside it.
const type = 'application/x-filebridge-files'

/**
 * Copies a text into the clipboard of the system. Without the id of a clip it has one of its own, so that nobody
 * takes it for files with the same names. It works only in the moment of a click or a key. False if the browser has
 * not allowed it.
 */
export function writeClipboard(text: string, id: string = crypto.randomUUID()): boolean {
  let isWritten = false
  const write = (event: ClipboardEvent) => {
    isWritten = fill(event, text, id)
    event.stopImmediatePropagation()
  }
  document.addEventListener('copy', write, true)
  // The newer way asks for a permission in some browsers, and cannot write a type of our own in others.
  document.execCommand('copy')
  document.removeEventListener('copy', write, true)
  return isWritten
}

function fill(event: ClipboardEvent, text: string, id: string): boolean {
  event.clipboardData?.setData('text/plain', text)
  event.clipboardData?.setData(type, id)
  event.preventDefault()
  return event.clipboardData !== null
}

/** Why the clipboard has nothing that can be pasted here, or null if it has this clip. */
function whyNot(clip: Clip | null, data: DataTransfer | null): string | null {
  const id = data?.getData(type) ?? ''
  if (!clip) return 'There is nothing to paste. Copy the files in this tab first. What was cut can be pasted only once.'
  // Windows has two characters for the end of a line, and some programs keep only the text.
  const isSame = id === '' ? data?.getData('text/plain').replaceAll('\r\n', '\n') === clip.text : id === clip.id
  return isSame ? null : 'Nothing was pasted, because something else was copied after these files. Copy them once more.'
}

/**
 * Cut, copy and paste. The keys work in the pane whose list has the focus, which `focused` tells, and if the user has
 * marked a text, that is copied. `pickedIn` is what is selected in a pane. The result of `onPaste` says whether all of
 * it has started, and with which rows. `onFiles` gets files that were copied in another program.
 */
export function useClipboard(
  focused: () => Side | undefined,
  pickedIn: (side: Side) => Picked | null,
  onPaste: (clip: Clip, side: Side) => Promise<{ isWhole: boolean; rows: readonly Row[] }>,
  onFiles: (sources: Source[], side: Side) => void,
) {
  const [clip, setClip] = useState<Clip | null>(null)
  const { data: connections } = useConnections()
  useMoved([clip?.picked.from.connection], () => setClip(null))
  /** Forgets a clip, unless there is another one by now. */
  const forget = (old: Clip) => setClip((now) => (now === old ? null : now))
  /** Leaves only what has not started, or the next try would end at the rows that are on their way. */
  const keepRest = (old: Clip, started: readonly Row[]) => {
    const gone = new Set(started)
    const rows = old.picked.rows.filter((row) => !gone.has(row))
    setClip((now) => (now === old ? { ...old, picked: { ...old.picked, rows } } : now))
  }

  // What was cut is pasted once. A second key finds it here, unless nothing of it has started.
  const moving = useRef(new WeakSet<Clip>())
  const paste = async (what: Clip, side: Side) => {
    if (what.operation === 'copy') {
      await onPaste(what, side)
      return
    }
    if (moving.current.has(what)) return
    moving.current.add(what)
    let hasStarted = false
    try {
      const { isWhole, rows } = await onPaste(what, side)
      hasStarted = isWhole || rows.length > 0
      if (isWhole) forget(what)
      else if (hasStarted) keepRest(what, rows)
    } finally {
      if (!hasStarted) moving.current.delete(what)
    }
  }

  const take = (operation: Clip['operation'], picked: Picked, write: (text: string, id: string) => boolean) => {
    const refused = (operation === 'move' ? readsOnly(picked.from, connections) : undefined) ?? refusal(picked, { operation })
    const made = { id: crypto.randomUUID(), operation, picked, text: listText(picked.rows, 'names') }
    if (refused === null && write(made.text, made.id)) setClip(made)
    else toast({ text: refused ?? 'The browser does not let filebridge use the clipboard.', tone: 'danger' })
  }

  const onKeys = useEffectEvent((event: ClipboardEvent) => {
    const side = focused()
    const picked = side && !event.defaultPrevented ? pickedIn(side) : null
    if (!side || !picked) return
    if (event.type === 'paste') {
      event.preventDefault()
      const sources = sourcesIn(event.clipboardData)
      if (sources.length > 0) {
        setClip(null) // something else was copied after it
        onFiles(sources, side)
        return
      }
      const why = whyNot(clip, event.clipboardData)
      if (why === null && clip) void paste(clip, side)
      else {
        setClip(null)
        toast({ text: why ?? '', tone: 'danger' })
      }
    } else if (picked.rows.length > 0 && (getSelection()?.toString() ?? '') === '') {
      take(event.type === 'cut' ? 'move' : 'copy', picked, (text, id) => fill(event, text, id))
    }
  })
  useEffect(() => {
    // Held down, every key for pasting would paste again and again. And on Linux the middle button of the mouse pastes
    // too, which is easily pressed by accident together with the wheel.
    let isMeant = true
    const onKey = (event: KeyboardEvent) => {
      isMeant = event.type === 'keyup' || !event.repeat
    }
    const onRelease = ({ button }: MouseEvent) => {
      if (button !== 1) return
      isMeant = false
      // The browser pastes before anything else happens.
      setTimeout(() => {
        isMeant = true
      })
    }
    // Browsers send these to the text that is marked, or to the page as a whole, and not to the list.
    const listen = (event: ClipboardEvent) => {
      if (isMeant || event.type !== 'paste') onKeys(event)
    }
    const names = ['copy', 'cut', 'paste'] as const
    const keys = ['keydown', 'keyup'] as const
    for (const name of names) document.addEventListener(name, listen)
    for (const name of keys) document.addEventListener(name, onKey, true)
    document.addEventListener('mouseup', onRelease, true)
    return () => {
      for (const name of names) document.removeEventListener(name, listen)
      for (const name of keys) document.removeEventListener(name, onKey, true)
      document.removeEventListener('mouseup', onRelease, true)
    }
  }, [])

  return {
    clip,
    /** For the menu. */
    take: (operation: Clip['operation'], picked: Picked) => take(operation, picked, writeClipboard),
    paste: (what: Clip, side: Side) => void paste(what, side),
    forget,
  }
}
