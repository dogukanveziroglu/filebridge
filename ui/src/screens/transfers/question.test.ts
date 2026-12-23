import { afterEach, expect, test, vi } from 'vitest'
import type { EngineStore } from '../../engine/store'
import type { Transfer } from '../../engine/types'
import { signedIn } from '../../test/engine'
import { openQuestion } from './question'

const newServer = 'c_a6n3g5z2wq7t'
const nas = 'c_z3m5x7c2h6fq' // does not answer
const source = { connection: 'local', path: 'home/user/Downloads/sources.tar.zst' }

let store: EngineStore
afterEach(() => store.stop())

/** A transfer that waits for a server, with the reason that the engine gave when it began. */
async function waiting(target: string) {
  const opened = await signedIn()
  store = opened.store
  const { id } = await store.startTransfer({ sources: [source], target: { connection: target, path: '' } })
  opened.fake.transfers.step(1)
  const transfer = opened.fake.transfers.get(id)
  expect(transfer.state).toBe('waiting')
  return { ...opened, transfer }
}

/** The same transfer some days later: its question is not valid any more. */
function old(transfer: Transfer): Transfer {
  const challenge = transfer.reason?.details?.challenge
  if (!transfer.reason || !challenge) throw new Error('the transfer has no question')
  const expired = { ...challenge, id: 'h_old', expires_at: '2020-01-01T00:00:00Z' }
  return { ...transfer, reason: { ...transfer.reason, details: { challenge: expired } } }
}

test('a question that is still valid is asked without another connection', async () => {
  const { transfer } = await waiting(newServer)
  const check = vi.spyOn(store.client, 'check')
  expect(await openQuestion(store.client, transfer, null)).toEqual(transfer.reason?.details?.challenge)
  expect(check).not.toHaveBeenCalled()
})

test('an old question, one without its details and one that was asked before are asked again', async () => {
  const { transfer } = await waiting(newServer)
  const valid = transfer.reason?.details?.challenge
  const without = { ...transfer, reason: { code: 'trust_required' as const, message: '', retryable: false } }
  expect(await openQuestion(store.client, old(transfer), null)).toEqual(valid)
  expect(await openQuestion(store.client, without, null)).toEqual(valid)
  const check = vi.spyOn(store.client, 'check')
  expect(await openQuestion(store.client, transfer, valid?.id ?? null)).toEqual(valid)
  expect(check).toHaveBeenCalled()
})

test('when the key is known by now, there is no question', async () => {
  const { transfer } = await waiting(newServer)
  await store.client.trust(transfer.reason?.details?.challenge?.id ?? '', { decision: 'accept' })
  expect(await openQuestion(store.client, old(transfer), null)).toBeNull()
})

test('a server that does not answer is an error and not an answer', async () => {
  const { transfer } = await waiting(nas)
  await expect(openQuestion(store.client, transfer, null)).rejects.toMatchObject({ code: 'remote_unreachable' })
})
