import { useRef } from 'react'
import { Button, Spinner } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Loading } from '../../components/States'
import type { EngineError } from '../../engine/errors'
import type { ImportSource } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { visibleText } from '../../lib/text'
import styles from './Import.module.css'
import { programName } from './importWords'
import { useRead } from './read'

/** The first step: which settings. */
export function ImportSources({
  opening,
  error,
  onOpen,
}: {
  /** The source that is being read, or "file". */
  opening: string | null
  error: EngineError | null
  onOpen: (source: string, file: File | null) => void
}) {
  const [{ data, error: unread }, retry] = useRead((client, signal) => client.importSources(signal))
  const input = useRef<HTMLInputElement>(null)
  if (data === null) {
    return unread ? <ErrorPanel error={unread} onRetry={retry} /> : <Loading>Looking for settings of other programs…</Loading>
  }
  const first = data.find(({ found }) => found)
  return (
    <div className={styles['sources']}>
      <p>
        filebridge can take over the connections that other programs on this computer know. The file stays as it is, and
        nothing is saved before you choose.
      </p>
      <ul>
        {data.map((each) => (
          <li key={each.source}>
            <Source
              source={each}
              busy={opening === each.source}
              // The user has just asked for this page, and this is where it goes on.
              focus={each === first}
              onOpen={() => {
                if (opening === null) onOpen(each.source, null)
              }}
            />
          </li>
        ))}
      </ul>
      {error && <ErrorPanel error={error} />}
      <section>
        <h2>Is the file somewhere else?</h2>
        <p className={styles['muted']}>
          The command <code>rclone config file</code> says where rclone has it. Folders that begin with a dot can be hidden
          when you choose a file: Ctrl+H shows them on Linux, and Cmd+Shift+Period on a Mac.
        </p>
        <input
          ref={input}
          hidden
          type="file"
          aria-label="File with the settings of rclone"
          onChange={(event) => {
            const [file] = event.target.files ?? []
            event.target.value = '' // so that the same file can be chosen again after a change
            if (file) onOpen('rclone', file)
          }}
        />
        <Button
          icon="file"
          busy={opening === 'file'}
          // oxlint-disable-next-line jsx-a11y/no-autofocus
          autoFocus={!first}
          onClick={() => input.current?.click()}
        >
          Another rclone file…
        </Button>
      </section>
    </div>
  )
}

function Source({
  source: { source, path, found, encrypted },
  busy,
  focus,
  onOpen,
}: {
  source: ImportSource
  busy: boolean
  focus: boolean
  onOpen: () => void
}) {
  const name = programName(source)
  if (!found) {
    return (
      <div className={styles['source']}>
        <Icon name="file" />
        <strong>{name}</strong>
        <span>There is no file {visibleText(path)}</span>
      </div>
    )
  }
  return (
    <button
      type="button"
      className={styles['source']}
      // oxlint-disable-next-line jsx-a11y/no-autofocus
      autoFocus={focus}
      aria-busy={busy || undefined}
      onClick={onOpen}
    >
      {busy ? <Spinner /> : <Icon name={encrypted ? 'lock' : 'file'} />}
      <strong>{name}</strong>
      <span>{visibleText(path)}</span>
      {encrypted && <span>Protected with a password</span>}
    </button>
  )
}
