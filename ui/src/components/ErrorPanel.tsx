import { useState } from 'react'
import { type EngineError, errorTitle } from '../engine/errors'
import { useConnections } from '../engine/hooks'
import { isAnother } from '../engine/jump'
import { Icon } from '../icons/Icon'
import { sentence, visibleText } from '../lib/text'
import { Button } from './Button'
import styles from './ErrorPanel.module.css'
import { TrustDialog } from './TrustDialog'

/**
 * Shows an error where the missing thing would have been. For the code "trust_required" it
 * offers to look at the server key, or at its certificate, and calls `onRetry` when that question is settled.
 */
export function ErrorPanel({
  error,
  title,
  onRetry,
}: {
  error: EngineError
  title?: string
  onRetry?: () => void
}) {
  const [asking, setAsking] = useState(false)
  const challenge = error.code === 'trust_required' ? error.details?.challenge : undefined
  const isNew = challenge !== undefined && !isAnother(challenge)
  return (
    <>
      <div role="alert" className={styles['panel']} data-tone={isNew ? 'warn' : 'danger'}>
        <Icon name={isNew ? 'key' : 'error'} />
        <div className={styles['text']}>
          <h3>{title ?? (error.details?.connection === undefined ? errorTitle(error) : <TitleWithName error={error} />)}</h3>
          <p className="server-text">{sentence(error.message)}</p>
          <details>
            <summary>Details</summary>
            <dl>
              <dt>Code</dt>
              <dd>
                <code>{error.code}</code>
              </dd>
              {error.details?.field && (
                <>
                  <dt>Setting</dt>
                  <dd>
                    <code>{visibleText(error.details.field)}</code>
                  </dd>
                </>
              )}
              <dt>Can work later without a change</dt>
              <dd>{error.retryable ? 'Yes' : 'No'}</dd>
            </dl>
          </details>
          {(challenge || onRetry) && (
            <div className={styles['actions']}>
              {challenge && <Button onClick={() => setAsking(true)}>{challenge.certificate ? 'Review the certificate' : 'Review the server key'}</Button>}
              {onRetry && (
                <Button icon="refresh" onClick={onRetry}>
                  Try again
                </Button>
              )}
            </div>
          )}
        </div>
      </div>
      {asking && challenge && (
        <TrustDialog
          key={challenge.id}
          challenge={challenge}
          onClose={() => setAsking(false)}
          onAnswered={() => {
            setAsking(false)
            onRetry?.()
          }}
        />
      )}
    </>
  )
}

/** The error is about a server on the way, and only the list of the connections has its name. */
function TitleWithName({ error }: { error: EngineError }) {
  return errorTitle(error, useConnections().data)
}
