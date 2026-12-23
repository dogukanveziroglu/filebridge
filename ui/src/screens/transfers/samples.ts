import type { Transfer, TransferItem } from '../../engine/types'

/** A finished transfer of two verified files, for tests. */
export function aTransfer(change: Partial<Transfer> = {}): Transfer {
  return {
    id: 't_1',
    sources: [{ connection: 'local', path: 'home/user/Documents/Contracts' }],
    target: { connection: 'c_1', path: 'photos' },
    on_conflict: 'keep_both',
    state: 'finished',
    reason: null,
    scanned: true,
    files: { total: 2, done: 2, skipped: 0, failed: 0 },
    bytes: { total: 3_000_000, done: 3_000_000 },
    speed: 0,
    eta: null,
    warnings: [],
    created_at: '2026-01-02T03:04:05Z',
    finished_at: '2026-01-02T03:05:05Z',
    ...change,
  }
}

/** A verified file of that transfer. */
export function anItem(change: Partial<TransferItem> = {}): TransferItem {
  return {
    id: 'i_1',
    source: { connection: 'local', path: 'home/user/Documents/Contracts/2024/a.pdf' },
    target: { connection: 'c_1', path: 'photos/Contracts/2024/a.pdf' },
    state: 'done',
    size: 2_000_000,
    bytes: 2_000_000,
    verified: 'hash:sha256',
    error: null,
    attempts: 1,
    ...change,
  }
}
