import { ErrorPanel } from '../../components/ErrorPanel'
import { type EngineError, isUnsure } from '../../engine/errors'
import styles from './SaveError.module.css'

/** Why a new connection was not saved, and what has become of what the user has typed. */
export function SaveError({ error }: { error: EngineError }) {
  return (
    <div ref={show} className={styles['failure']}>
      <ErrorPanel error={error} title={error.code === 'in_use' ? 'The sign-in cannot begin' : undefined} />
      <p>
        {isUnsure(error)
          ? 'It is not certain whether the connection was saved. Look at the list before you try again.'
          : 'Nothing was saved, and what you have entered is still here.'}
      </p>
    </div>
  )
}

/** A long form can be scrolled so far that the answer to the button would be out of sight. */
function show(element: HTMLElement | null) {
  element?.scrollIntoView({ block: 'nearest' })
}
