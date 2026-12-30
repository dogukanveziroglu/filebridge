import { plural } from '../lib/format'
import { sentence } from '../lib/text'

/** What the engine says about a folder that it could not read completely: the first warning, and the others for whoever wants them. */
export function FolderWarnings({ children: [first, ...more] }: { children: readonly string[] }) {
  return (
    <>
      {first !== undefined && sentence(first)}
      {more.length > 0 && (
        <details>
          <summary>{plural(more.length, 'more warning')}</summary>
          <ul>
            {more.map((warning) => (
              <li key={warning}>{sentence(warning)}</li>
            ))}
          </ul>
        </details>
      )}
    </>
  )
}
