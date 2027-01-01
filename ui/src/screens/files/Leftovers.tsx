import { useId, useState } from 'react'
import { Button } from '../../components/Button'
import { toastError } from '../../components/Toast'
import { toEngineError } from '../../engine/errors'
import { useEngine, useLeftovers } from '../../engine/hooks'
import { Icon } from '../../icons/Icon'
import { plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { straysText } from './editWords'
import styles from './Files.module.css'

/**
 * What is still on this computer from files that are not open any more. Nobody but a person can say whether it is needed, so nothing here deletes it. In the
 * file manager anybody can.
 */
export function Leftovers() {
  const { left, strays, has_desktop: hasDesktop } = useLeftovers()
  return (
    <>
      <Paths paths={left} hasDesktop={hasDesktop}>
        {plural(left.length, 'file')} {left.length === 1 ? 'is' : 'are'} still on this computer from files that are not open any more, such as a backup that a program has made. Look whether you
        need {left.length === 1 ? 'it' : 'them'}.
      </Paths>
      <Paths paths={strays} hasDesktop={hasDesktop}>
        {straysText(strays.length)}
      </Paths>
    </>
  )
}

function Paths({ paths, hasDesktop, children }: { paths: readonly string[]; hasDesktop: boolean; children: React.ReactNode }) {
  const engine = useEngine()
  const text = useId()
  const [busy, setBusy] = useState<string | null>(null)
  if (paths.length === 0) return null
  const show = async (path: string) => {
    if (busy !== null) return
    setBusy(path)
    try {
      await engine.client.showLeft({ file: path })
    } catch (err) {
      const error = toEngineError(err)
      toastError(error)
      if (error.code === 'not_found') engine.lookForLeftovers()
    }
    setBusy(null)
  }
  return (
    <div className={styles['leftovers']}>
      <p id={text} className={styles['below']}>
        <Icon name="info" />
        <span>{children}</span>
      </p>
      <ul aria-labelledby={text}>
        {paths.map((path) => (
          <li key={path}>
            <span>{visibleText(path)}</span>
            {hasDesktop && (
              <Button variant="quiet" busy={busy === path} onClick={() => void show(path)}>
                Show in folder
              </Button>
            )}
          </li>
        ))}
      </ul>
    </div>
  )
}
