import { expect, test } from 'vitest'
import type { Transfer } from '../engine/types'
import { summarise } from './activity'

function transfer(change: Partial<Transfer>): Transfer {
  return {
    id: 't',
    operation: 'copy',
    sources: [],
    target: { connection: 'local', path: '' },
    name: '',
    on_conflict: 'keep_both',
    folders: [],
    in_trash: 0,
    erased: 0,
    state: 'active',
    reason: null,
    scanned: true,
    files: { total: 0, done: 0, skipped: 0, failed: 0, replaced: 0, unchanged: 0 },
    bytes: { total: 100, done: 50 },
    speed: 10,
    eta: null,
    warnings: [],
    created_at: '',
    finished_at: null,
    ...change,
  }
}

const failed = { total: 9, done: 6, skipped: 0, failed: 3, replaced: 0, unchanged: 0 }

test('only running transfers count for the progress', () => {
  const activity = summarise([
    transfer({}),
    transfer({ bytes: { total: 300, done: 50 }, speed: 5 }),
    transfer({ state: 'paused' }),
    transfer({ state: 'finished', bytes: { total: 1, done: 1 }, files: failed }),
    transfer({ state: 'cancelled', files: failed }),
    transfer({ state: 'waiting', reason: { code: 'remote_unreachable', message: '', retryable: true } }),
    transfer({ state: 'waiting', reason: { code: 'trust_required', message: '', retryable: false } }),
  ])
  expect(activity).toEqual({ active: 2, waiting: 1, stuck: 1, paused: 1, failed: 3, warned: 0, progress: 0.25, speed: 15 })
})

test('a transfer that can have missed files is counted, but only once', () => {
  const warnings = ['a folder could not be read']
  const finished = { state: 'finished' as const, files: { total: 2, done: 2, skipped: 0, failed: 0, replaced: 0, unchanged: 0 } }
  const warned = (change: Partial<Transfer>) => summarise([transfer(change)]).warned
  expect(warned({ ...finished, warnings })).toBe(1)
  expect(warned({ ...finished, scanned: false })).toBe(1)
  expect(warned({ warnings })).toBe(1)
  expect(warned(finished)).toBe(0)
  expect(warned({ warnings, files: failed })).toBe(0) // it is in "failed"
  expect(warned({ warnings, state: 'cancelled' })).toBe(0)
})

test('a transfer that still verifies its last file is not at 100%', () => {
  expect(summarise([transfer({ bytes: { total: 100, done: 100 } })]).progress).toBe(0.99)
})

test('while a folder is still being read, there is no percentage', () => {
  expect(summarise([transfer({}), transfer({ scanned: false })]).progress).toBeNull()
  expect(summarise([transfer({ bytes: { total: 0, done: 0 } })]).progress).toBeNull()
  expect(summarise([]).progress).toBeNull()
})

test('what the server does by itself runs, but does not change the percentage of the copies', () => {
  const deletion = transfer({ operation: 'delete', target: null, bytes: { total: 0, done: 0 }, speed: 0 })
  expect(summarise([transfer({}), deletion])).toMatchObject({ active: 2, progress: 0.5, speed: 10 })
  expect(summarise([deletion])).toMatchObject({ active: 1, progress: null })
})
