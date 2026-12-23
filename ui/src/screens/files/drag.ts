import type { DragEvent } from 'react'
import type { Picked } from './requests'

/** What is being dragged. Only this page knows it: the browser gets a type and no names. */
export interface Drag extends Picked {
  type: string
}

let count = 0

/**
 * Begins to drag rows. Every drag has a type of its own, so that rows from another tab, or
 * something that another page calls by our type, are never taken for the ones of this drag.
 */
export function beginDrag({ dataTransfer }: DragEvent, picked: Picked, image: HTMLElement | null): Drag {
  const type = `application/x-filebridge.${++count}.${crypto.randomUUID()}`
  dataTransfer.setData(type, type)
  dataTransfer.effectAllowed = 'copy'
  if (image) dataTransfer.setDragImage(image, -12, -4)
  return { ...picked, type }
}

/** True if the event belongs to this drag. */
export function isDrag(event: DragEvent, drag: Drag | null): drag is Drag {
  return drag !== null && event.dataTransfer.types.includes(drag.type)
}

/** Keeps the browser from leaving the page for a file that is dropped from the desktop. */
export function refuseFiles(event: DragEvent): void {
  if (event.defaultPrevented || !event.dataTransfer.types.includes('Files')) return
  event.preventDefault()
  event.dataTransfer.dropEffect = 'none'
}
