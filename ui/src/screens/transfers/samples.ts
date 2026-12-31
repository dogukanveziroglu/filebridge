import type { FileCounts, Originals, Transfer, TransferItem } from '../../engine/types'

/** The numbers of the files of a transfer. */
export const counts = (total: number, done: number, skipped = 0, failed = 0, more: Partial<FileCounts> = {}): FileCounts => ({
  total,
  done,
  skipped,
  failed,
  replaced: 0,
  unchanged: 0,
  ...more,
})

/** A finished transfer of two verified files, for tests. */
export function aTransfer(change: Partial<Transfer> = {}): Transfer {
  return {
    id: 't_1',
    operation: 'copy',
    origin: '',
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
    files: counts(2, 2),
    bytes: { total: 3_000_000, done: 3_000_000 },
    originals: null,
    objects: null,
    speed: 0,
    eta: null,
    speed_limit: 0,
    warnings: [],
    notes: [],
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
    resumed_at: null,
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

/** Three things that have gone to another connection, with 40 files in them. */
export function aMoveAway(change: Partial<Transfer> = {}, originals: Partial<Originals> = {}): Transfer {
  const target = { connection: 'c_2', path: 'archive' }
  return aTransfer({
    operation: 'move',
    sources: ['a', 'b', 'c'].map(inPhotos),
    target,
    folders: [target, { connection: 'c_1', path: 'photos' }],
    in_trash: 3,
    files: counts(40, 40),
    bytes: { total: 48_200_000_000, done: 48_200_000_000 },
    originals: { total: 3, done: 3, failed: 0, unclear: 0, bytes: 48_200_000_000, ...originals },
    ...change,
  })
}

/** The original of one of them that has stayed. */
export function anOriginal(change: Partial<TransferItem> = {}): TransferItem {
  return anItem({
    id: 'i_4',
    kind: 'folder',
    source: inPhotos('b'),
    target: null,
    state: 'failed',
    size: null,
    bytes: 0,
    verified: '',
    error: { code: 'not_copied', message: '1 of the 40 files in "photos/b" was not copied', retryable: false },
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
    files: counts(1, 1),
    ...change,
  })
}

/** Two things that are in the trash. */
export function aDelete(change: Partial<Transfer> = {}): Transfer {
  return aMove({ operation: 'delete', target: null, on_conflict: '', folders: [{ connection: 'c_1', path: 'photos' }], in_trash: 2, ...change })
}

/** A copy that has given nine of twelve files the names of older ones. */
export function aReplacing(change: Partial<Transfer> = {}): Transfer {
  return aTransfer({ on_conflict: 'replace', files: counts(12, 12, 0, 0, { replaced: 9 }), ...change })
}

/** The way back of the same two. */
export function aRestore(change: Partial<Transfer> = {}): Transfer {
  return aDelete({ operation: 'restore', in_trash: 0, ...change })
}

/** The same two are gone for good. */
export function anErase(change: Partial<Transfer> = {}): Transfer {
  return aDelete({ operation: 'erase', in_trash: 0, folders: [], ...change })
}
