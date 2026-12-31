import { expect, test } from 'vitest'
import type { Change, ErrorPayload } from '../engine/types'
import { aTransfer } from '../screens/transfers/samples'
import { reasonOf, statusOf } from '../screens/transfers/words'
import { explain, groupsOf, statusOf as statusOfFile } from '../screens/unsent/words'

const reason: ErrorPayload = { code: 'paused', message: 'everything is paused', retryable: true }

// What waits only for the end of the pause needs nobody, and says so once.
test('a transfer and a file that wait for the end of the pause', () => {
  const transfer = aTransfer({ state: 'waiting', reason })
  expect(statusOf(transfer)).toEqual({ tone: 'neutral', icon: 'pause', text: 'Everything is paused' })
  expect(reasonOf(transfer)).toEqual({ title: 'Everything is paused', message: '', next: 'It goes on by itself after that, where it was.' })
  const change: Change = {
    id: 'w_1', volume: 'v_1', connection: 'c_1', path: 'a', state: 'queued', version: 1, size: 1, is_new: true, is_written: false,
    since: '2026-12-31T10:00:00Z', closed_at: '2026-12-31T10:00:00Z', transfer: '', reason,
  }
  expect(statusOfFile(change, [])).toEqual({ tone: 'neutral', icon: 'pause', text: 'Everything is paused' })
  expect(explain(change)).toEqual([])
  expect(groupsOf([change]).waiting).toEqual([change])
})
