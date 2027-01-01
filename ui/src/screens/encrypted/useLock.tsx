import { type ReactNode, useState } from 'react'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { toast } from '../../components/Toast'
import { errorTitle, toEngineError } from '../../engine/errors'
import { useEngine } from '../../engine/hooks'
import type { Connection } from '../../engine/types'
import { visibleText } from '../../lib/text'

const done = ({ label }: Connection) => toast({ text: `“${visibleText(label)}” is locked.`, tone: 'ok' })

/** Locks a vault of Cryptomator. If something is at work there, `question` asks first. */
export function useLock(): { lock: (vault: Connection) => Promise<void>; question: ReactNode } {
  const engine = useEngine()
  const [asked, setAsked] = useState<{ vault: Connection; why: string } | null>(null)
  const lock = async (vault: Connection) => {
    try {
      await engine.lock(vault.id)
      done(vault)
    } catch (err) {
      const failure = toEngineError(err)
      if (failure.code === 'in_use' && failure.details?.field === 'anyway') {
        toast({ text: visibleText(failure.message), tone: 'danger' })
      } else if (failure.code === 'in_use') setAsked({ vault, why: failure.message })
      else toast({ text: `“${visibleText(vault.label)}” was not locked. ${errorTitle(failure)}.`, tone: 'danger' })
    }
  }
  const question = asked && (
    <ConfirmDialog
      title={`Lock “${visibleText(asked.vault.label)}” anyway?`}
      confirm="Lock anyway"
      onConfirm={async () => {
        await engine.lock(asked.vault.id, true)
        done(asked.vault)
      }}
      onClose={() => setAsked(null)}
    >
      <p>{visibleText(asked.why)}</p>
      <p>Transfers wait until you unlock it. Programs can read no more of the files that they have open there.</p>
    </ConfirmDialog>
  )
  return { lock, question }
}
