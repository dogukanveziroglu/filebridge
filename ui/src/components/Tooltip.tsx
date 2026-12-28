import { useEffect, useRef } from 'react'
import styles from './Tooltip.module.css'

const wait = 450

/**
 * One tooltip for the whole page. Any element gets one with the attribute `data-tip`; with
 * `data-tip-when="cut"`, only while its text does not fit. A list of 20,000 files needs no
 * component for each of its names this way.
 *
 * The tooltip is not read out, so whatever it says must be in the name of the element too:
 * IconButton does that, and a cut text is complete for screen readers anyway. What only explains the
 * element can also be in its aria-description.
 */
export function Tooltips() {
  const tip = useRef<HTMLDivElement>(null)

  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    let owner: Element | null = null

    const hide = () => {
      clearTimeout(timer)
      if (owner !== null) tip.current?.hidePopover()
      owner = null
    }
    const show = (element: Element) => {
      const box = tip.current
      const text = element.getAttribute('data-tip')
      if (!box || !text || !element.isConnected) return
      if (element.getAttribute('data-tip-when') === 'cut' && element.scrollWidth <= element.clientWidth) return
      owner = element
      box.textContent = text
      box.showPopover()
      const at = element.getBoundingClientRect()
      const left = at.left + at.width / 2 - box.offsetWidth / 2
      const below = at.bottom + 6
      const fits = below + box.offsetHeight + 4 <= window.innerHeight
      box.style.left = `${Math.max(4, Math.min(left, window.innerWidth - box.offsetWidth - 4))}px`
      box.style.top = `${fits ? below : at.top - box.offsetHeight - 6}px`
    }
    const enter = (event: Event, delay: number) => {
      const element = event.target instanceof Element ? ownerOf(event.target) : null
      if (element === owner && owner !== null) return
      hide()
      if (element) timer = setTimeout(() => show(element), delay)
    }

    const over = (event: PointerEvent) => event.pointerType !== 'touch' && enter(event, wait)
    const focus = (event: FocusEvent) => {
      if (event.target instanceof Element && event.target.matches(':focus-visible')) enter(event, 0)
      else hide()
    }
    const key = (event: KeyboardEvent) => event.key === 'Escape' && hide()
    document.addEventListener('pointerover', over)
    document.addEventListener('focusin', focus)
    document.addEventListener('focusout', hide)
    document.addEventListener('pointerdown', hide)
    document.addEventListener('keydown', key)
    document.addEventListener('input', hide) // it can cover what appears below a field
    document.addEventListener('scroll', hide, true)
    return () => {
      hide()
      document.removeEventListener('pointerover', over)
      document.removeEventListener('focusin', focus)
      document.removeEventListener('focusout', hide)
      document.removeEventListener('pointerdown', hide)
      document.removeEventListener('keydown', key)
      document.removeEventListener('input', hide)
      document.removeEventListener('scroll', hide, true)
    }
  }, [])

  return <div ref={tip} popover="manual" aria-hidden="true" className={styles['tip']} />
}

/** The element whose tip is meant. A name that fits has nothing to say, and what is around it may have. */
function ownerOf(target: Element): Element | null {
  const element = target.closest('[data-tip]')
  const fits = element?.getAttribute('data-tip-when') === 'cut' && element.scrollWidth <= element.clientWidth
  return fits && element?.parentElement ? ownerOf(element.parentElement) : element
}
