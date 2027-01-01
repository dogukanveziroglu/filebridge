import { type ReactNode, useState } from 'react'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { toast, toastError } from '../../components/Toast'
import { toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Entry } from '../../engine/types'
import { formatBytes } from '../../lib/format'
import { visibleText } from '../../lib/text'

/** From here on, somebody is asked first: all of it is fetched, and sent again with each save. */
const large = 100_000_000

interface Asked {
  connection: string
  entry: Entry
  isReadOnly: boolean
}

/** Opens a file in the usual program of the computer of the engine, to edit it or only to read. */
export function useOpenFile(): { open: (connection: string, entry: Entry, isReadOnly: boolean) => void; question: ReactNode } {
  const engine = useEngine()
  const [asked, setAsked] = useState<Asked | null>(null)
  const begin = async ({ connection, entry, isReadOnly }: Asked) => {
    try {
      await engine.newEdit({ connection, path: entry.path, read_only: isReadOnly, start: true })
    } catch (err) {
      const error = toEngineError(err)
      // Where nothing can be replaced, the file can still be looked at.
      if (error.code === 'cannot_write' && !isReadOnly) {
        toastError(error, { action: { label: 'Open to read', to: visibleText(entry.name), onSelect: () => void begin({ connection, entry, isReadOnly: true }) } })
      } else toastError(error)
    }
  }
  const open = (connection: string, entry: Entry, isReadOnly: boolean) => {
    const what = { connection, entry, isReadOnly }
    if ((entry.size ?? 0) > large && connection !== 'local') setAsked(what)
    else void begin(what)
  }
  const question = asked && (
    <ConfirmDialog
      title={`Open “${visibleText(asked.entry.name)}” with ${formatBytes(asked.entry.size)}?`}
      confirm="Open it"
      onConfirm={() => {
        void begin(asked)
        toast({ text: 'The file is fetched. Its program opens as soon as it is here, if that takes no longer than two minutes.' })
      }}
      onClose={() => setAsked(null)}
    >
      <p>It is fetched as a whole{asked.isReadOnly ? '.' : ', and each save sends all of it again.'}</p>
    </ConfirmDialog>
  )
  return { open, question }
}
