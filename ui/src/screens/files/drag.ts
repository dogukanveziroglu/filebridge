import { type DragEvent, useEffect, useEffectEvent, useRef } from 'react'
import type { Location } from '../../engine/types'
import type { Side, Trail } from './place'
import { areIn, type Picked, refusal } from './requests'

/** What is being dragged. Only this page knows it: the browser gets a type and no names. */
export interface Drag extends Picked {
  type: string
  /** The panes that have opened a folder below the pointer, and where they were before. A pane that got the drop is not in it. */
  opened: Map<Side, Trail>
  /** Where the pointer is, and whether it is still where it was when the last folder has opened. */
  pointer: { at: string; isStill: boolean }
}

let count = 0

/**
 * Begins to drag rows. Every drag has a type of its own, so that rows from another tab, or
 * something that another page calls by our type, are never taken for the ones of this drag.
 */
export function beginDrag({ dataTransfer, currentTarget: row }: DragEvent, picked: Picked, image: HTMLElement | null, onEnd: () => void): Drag {
  const type = `application/x-filebridge.${++count}.${crypto.randomUUID()}`
  dataTransfer.setData(type, type)
  dataTransfer.effectAllowed = 'copyMove'
  if (image) dataTransfer.setDragImage(image, -12, -4)
  whenOver(row, onEnd)
  return { ...picked, type, opened: new Map(), pointer: { at: '', isStill: false } }
}

/**
 * Calls `onEnd` when the drag that has begun with a row is over. The browser tells it only to the row, which is
 * not in the page any more if its pane has opened another folder. But there are no moves of the pointer before.
 */
function whenOver(row: Element, onEnd: () => void): void {
  const listening = new AbortController()
  const end = () => {
    listening.abort()
    onEnd()
  }
  const { signal } = listening
  row.addEventListener('dragend', end, { signal })
  document.addEventListener('pointermove', () => !row.isConnected && end(), { signal, capture: true })
}

/** Something from another program. Only the drop itself says which files these are, and until then it has no rows. */
export const fromOutside = (): Drag => ({ type: 'Files', from: { connection: '', path: '' }, rows: [], opened: new Map(), pointer: { at: '', isStill: false } })

/**
 * Calls `begin` when files from another program are over the page, again and again, and `end` when they have left it without a drop. The
 * browser never says that the user has given up. Some also say in the middle of the page that nothing comes next, so it is
 * only over if the next event stays away.
 */
export function useOutside(begin: () => void, end: () => void): void {
  const onOver = useEffectEvent(begin)
  const onEnd = useEffectEvent(end)
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    const over = ({ dataTransfer }: globalThis.DragEvent) => {
      clearTimeout(timer)
      if (dataTransfer?.types.includes('Files')) onOver()
    }
    const leave = ({ relatedTarget }: globalThis.DragEvent) => {
      clearTimeout(timer)
      if (!relatedTarget) timer = setTimeout(onEnd, 600)
    }
    const drop = () => clearTimeout(timer)
    window.addEventListener('dragover', refuseFiles)
    // Before the rows and the panes, which ask what is being dragged.
    window.addEventListener('dragover', over, true)
    window.addEventListener('dragleave', leave, true)
    window.addEventListener('drop', drop, true)
    return () => {
      clearTimeout(timer)
      window.removeEventListener('dragover', refuseFiles)
      window.removeEventListener('dragover', over, true)
      window.removeEventListener('dragleave', leave, true)
      window.removeEventListener('drop', drop, true)
    }
  }, [])
}

/** With Shift, a drop moves. What comes from another program is only copied: nobody here knows where it is. */
export const dropFor = ({ shiftKey, dataTransfer }: DragEvent): 'copy' | 'move' => (shiftKey && !dataTransfer.types.includes('Files') ? 'move' : 'copy')

/** Whether a drop can go to a folder. In its own folder it is a slip of the hand, and not a wish for a second copy. */
export function canDrop(drag: Drag, operation: 'copy' | 'move', target: Location): boolean {
  return !areIn(drag, target) && refusal(drag, { operation, target }) === null
}

/** Whether something can be meant for a place below a folder: not if that folder is dragged itself. */
export const canLead = (drag: Drag, target: Location) => areIn(drag, target) || canDrop(drag, 'copy', target)

/** So long something is held over a folder until that opens. */
const patience = 800

/**
 * Opens a folder when something is held over it. Call the result for every event of a drag: with the folder below
 * the pointer, or with null. In a folder that has just opened, the pointer has to move before the next one opens.
 */
export function useSpring() {
  const held = useRef<{ key: string; timer: ReturnType<typeof setTimeout> } | null>(null)
  useEffect(() => () => clearTimeout(held.current?.timer), [])
  return (pointer: Drag['pointer'], { clientX, clientY }: Pick<DragEvent, 'clientX' | 'clientY'>, folder: { key: string; open: () => void } | null) => {
    const at = `${clientX} ${clientY}`
    if (pointer.isStill && pointer.at === at) return
    Object.assign(pointer, { at, isStill: false })
    if (folder?.key === held.current?.key) return
    clearTimeout(held.current?.timer)
    const open = () => {
      held.current = null
      pointer.isStill = true
      folder?.open()
    }
    held.current = folder && { key: folder.key, timer: setTimeout(open, patience) }
  }
}

/** True if the event belongs to this drag. */
export function isDrag(event: DragEvent, drag: Drag | null): drag is Drag {
  return drag !== null && event.dataTransfer.types.includes(drag.type)
}

/** Keeps the browser from leaving the page for a file that is dropped where it cannot go, also beside the panes. */
function refuseFiles(event: globalThis.DragEvent): void {
  if (event.defaultPrevented || !event.dataTransfer?.types.includes('Files')) return
  event.preventDefault()
  event.dataTransfer.dropEffect = 'none'
}
