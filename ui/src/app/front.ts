import { useEffect } from 'react'
import { useEngine } from '../engine/hooks'

/** How often a page says that it is in front. The engine forgets it after 45 seconds, so that a browser that was killed keeps nothing quiet. */
const every = 30_000

/** Tells the engine whether somebody looks at this page. Then the icon makes no notification: the page shows all that. */
export function useFront(pause = every): void {
  const { client } = useEngine()
  useEffect(() => {
    const page = crypto.randomUUID()
    let timer: ReturnType<typeof setInterval> | undefined
    let was = false
    const tell = (front: boolean) => void client.setFront({ page, front }).catch(() => {}) // nothing depends on it
    const look = () => {
      const is = document.visibilityState === 'visible' && document.hasFocus()
      if (is === was) return
      was = is
      tell(is)
      clearInterval(timer)
      if (is) timer = setInterval(() => tell(true), pause)
    }
    look()
    window.addEventListener('focus', look)
    window.addEventListener('blur', look)
    document.addEventListener('visibilitychange', look)
    return () => {
      clearInterval(timer)
      window.removeEventListener('focus', look)
      window.removeEventListener('blur', look)
      document.removeEventListener('visibilitychange', look)
      if (was) tell(false)
    }
  }, [client, pause])
}
