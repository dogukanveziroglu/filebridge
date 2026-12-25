import { type MouseEvent, useEffect, useRef } from 'react'

/** Nobody has read a question in less time, and the second half of a double click comes sooner. */
const aMoment = 500

/**
 * Tells whether a click on the button that says yes was meant for this question, and not for what was at its place
 * before: the item of a menu, or a question with other numbers. A key always is, because the focus begins at the
 * other button. `isOpen` is false while nobody can answer. What comes after that counts as another question.
 */
export function useOwnClick(isOpen: boolean): (event: MouseEvent) => boolean {
  const since = useRef(0)
  useEffect(() => {
    if (isOpen) since.current = performance.now()
  }, [isOpen])
  // `detail` is 0 for a key, and 2 for the second half of a double click, however slow somebody has made that.
  return ({ detail, timeStamp }) => detail === 0 || (detail === 1 && timeStamp - since.current >= aMoment)
}
