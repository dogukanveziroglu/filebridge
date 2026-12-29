import { type RefObject, useEffect, useEffectEvent } from 'react'

/** Gives the focus to the title that can be seen. The list of transfers stays below an open one, hidden with its title. */
export function focusTitle(box: HTMLElement | null): void {
  const titles = [...(box?.querySelectorAll('h1') ?? [])]
  titles.find((title) => title.checkVisibility())?.focus()
}

/**
 * Whether somebody works elsewhere by now than at `place`. A late answer must not take the focus from there, or the rest of what
 * is typed ends up in another field. The title has the focus only because what had it before has gone away.
 */
export function isElsewhere(place: Element | null | undefined): boolean {
  const focused = document.activeElement
  return !isNowhere(focused) && (isNowhere(place) || !place.contains(focused))
}

function isNowhere(element: Element | null | undefined): element is null | undefined {
  return !element || element === document.body || element.tagName === 'H1'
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

/**
 * Brings what the keys have reached into sight once more when the rows around it have their real height. A row that was out of sight only
 * has the height that the style sheet expects (`content-visibility`), and the browser scrolls to where it would be with that.
 */
export function useFocusInSight(box: RefObject<HTMLElement | null>): void {
  useEffect(() => {
    const element = box.current
    if (!element) return
    let frame = 0
    const follow = ({ target }: FocusEvent) => {
      cancelAnimationFrame(frame)
      let left = 3 // that can bring other rows into sight, which get another height too
      const look = () => {
        if (!(target instanceof HTMLElement) || target !== document.activeElement || !target.matches(':focus-visible')) return
        target.scrollIntoView({ block: 'nearest' })
        left -= 1
        if (left > 0) frame = requestAnimationFrame(look)
      }
      frame = requestAnimationFrame(look)
    }
    element.addEventListener('focusin', follow)
    return () => {
      cancelAnimationFrame(frame)
      element.removeEventListener('focusin', follow)
    }
  }, [box])
}
