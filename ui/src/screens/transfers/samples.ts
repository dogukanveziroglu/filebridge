import type { Transfer, TransferItem } from '../../engine/types'

/** A finished transfer of two verified files, for tests. */
export function aTransfer(change: Partial<Transfer> = {}): Transfer {
  return {
    id: 't_1',
    operation: 'copy',
    sources: [{ connection: 'local', path: 'home/user/Documents/Contracts' }],
    target: { connection: 'c_1', path: 'photos' },
    name: '',
    on_conflict: 'keep_both',
    folders: [{ connection: 'c_1', path: 'photos' }],
    in_trash: 0,
    erased: 0,
    state: 'finished',
    reason: null,
    scanned: true,
    files: { total: 2, done: 2, skipped: 0, failed: 0, replaced: 0, unchanged: 0 },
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
    kind: 'file',
    source: { connection: 'local', path: 'home/user/Documents/Contracts/2024/a.pdf' },
    target: { connection: 'c_1', path: 'photos/Contracts/2024/a.pdf' },
    trashed: null,
    state: 'done',
    size: 2_000_000,
    bytes: 2_000_000,
    verified: 'hash:sha256',
    error: null,
    attempts: 1,
    ...change,
  }
}

const inPhotos = (path: string) => ({ connection: 'c_1', path: `photos/${path}` })

/** Two things that were moved to another folder of the same connection. */
export function aMove(change: Partial<Transfer> = {}): Transfer {
  const target = { connection: 'c_1', path: 'archive' }
  return aTransfer({
    operation: 'move',
    sources: [inPhotos('a.jpg'), inPhotos('2024')],
    target,
    folders: [target, { connection: 'c_1', path: 'photos' }],
    bytes: { total: 0, done: 0 },
    ...change,
  })
}

/** A file that has got the new name "b.jpg". */
export function aRename(change: Partial<Transfer> = {}): Transfer {
  const folder = { connection: 'c_1', path: 'photos' }
  return aMove({
    sources: [inPhotos('a.jpg')],
    target: folder,
    name: 'b.jpg',
    on_conflict: 'fail',
    folders: [folder],
    files: { total: 1, done: 1, skipped: 0, failed: 0, replaced: 0, unchanged: 0 },
    ...change,
  })
}

/** Two things that are in the trash. */
export function aDelete(change: Partial<Transfer> = {}): Transfer {
  return aMove({ operation: 'delete', target: null, on_conflict: '', folders: [{ connection: 'c_1', path: 'photos' }], in_trash: 2, ...change })
}

/** The way back of the same two. */
export function aRestore(change: Partial<Transfer> = {}): Transfer {
  return aDelete({ operation: 'restore', in_trash: 0, ...change })
}

/** The same two are gone for good. */
export function anErase(change: Partial<Transfer> = {}): Transfer {
  return aDelete({ operation: 'erase', in_trash: 0, folders: [], ...change })
}
