import { type RefObject, useEffect, useEffectEvent } from 'react'

/** Gives the focus to the title that can be seen. The list of transfers stays below an open one, hidden with its title. */
export function focusTitle(box: HTMLElement | null): void {
  const titles = [...(box?.querySelectorAll('h1') ?? [])]
  titles.find((title) => title.checkVisibility())?.focus()
}

/**
 * Finds a new place for the focus when the element that has it goes away. It would fall to the
 * page as a whole otherwise, and whoever works with the keys would have to start from the top.
 * `next` gets the element that is now where the old one was.
 */
export function useKeptFocus(box: RefObject<HTMLElement | null>, next: (near: Element) => HTMLElement | null | undefined): void {
  const moveOn = useEffectEvent((near: Element) => next(near)?.focus())
  useEffect(() => {
    const element = box.current
    if (!element) return
    let held: Node | null = null
    const remember = ({ target }: FocusEvent) => {
      held = target instanceof Node ? target : null
    }
    const observer = new MutationObserver((changes) => {
      if (held === null || held.isConnected || document.activeElement !== document.body) return
      const lost = held
      held = null
      const change = changes.findLast(({ removedNodes }) => [...removedNodes].some((node) => node.contains(lost)))
      const near = [change?.nextSibling, change?.previousSibling, change?.target].find(
        (node) => node instanceof Element && node.isConnected,
      )
      moveOn(near instanceof Element ? near : element)
    })
    element.addEventListener('focusin', remember)
    observer.observe(element, { childList: true, subtree: true })
    return () => {
      element.removeEventListener('focusin', remember)
      observer.disconnect()
    }
  }, [box])
}
