import type { Transfer } from '../engine/types'
import type { FakeEngine } from './engine'
import { payload } from './fail'
import { nameOf, parentOf } from './moves'
import { sealed } from './sealed'
import { daysAgo, type FakeNode, file, files, find, folder, other } from './tree'

const documents = 'home/user/Documents'
const pictures = 'home/user/Pictures'
const local = (path: string) => ({ connection: 'local', path })
const backup = 'c_k3v7m2q9ab4x'
const media = 'c_w5t2hn6p3rzd'
const website = 'c_h8d3k6v9n2qs'
const webServer = 'c_a6n3g5z2wq7t'
const nas = 'c_z3m5x7c2h6fq'
const team = 'c_7yq4d2xj5mce'
const work = 'c_d4s8n2k6v9xr'
const customers = 'c_f3s6w8b5h2kp' // behind a server that refuses the sign-in

/** Gives the fake engine one transfer in every state that the screens have to show. */
export function addTransfers({ transfers, trash, connections }: FakeEngine): void {
  // Things that are only there to be moved and deleted at once.
  const put = (connection: string, path: string, node: FakeNode) => {
    const tree = connections.find(({ id }) => id === connection)?.tree
    const above = tree && find(tree, parentOf(path))
    if (above?.kind === 'folder') above.children.set(nameOf(path), node)
  }
  const finish = (id: string) => {
    for (let n = 0; n < 500 && transfers.get(id).state === 'active'; n++) transfers.step(1)
  }
  const started = (id: string, age: number, ended: number | null = null) =>
    transfers.editTransfer(id, { created_at: daysAgo(age), finished_at: ended === null ? null : daysAgo(ended) })

  // What copies have replaced: very many files at once, and one file every night.
  for (const [name, node] of Object.entries(files(10_000, (n) => `preview_${String(n).padStart(5, '0')}.webp`, 21_000))) {
    trash.put(backup, `photos/previews/${name}`, node, daysAgo(400), true)
  }
  for (let night = 310; night > 10; night--) {
    trash.put('local', 'srv/backup/Budget 2026.xlsx', file(47_000 - 30 * night, night), daysAgo(night), true)
  }

  // What the page "Trash" has to say about single entries, the oldest first.
  const locked = folder({}, { fails: ['remote_denied', 'permission denied'] })
  const phone = folder({ ...files(420, (n) => `PXL_${n}.jpg`, 3_900_000), 'app data': locked })
  const inPart = trash.put('local', `${pictures}/Old phone`, phone, daysAgo(9))
  const missing = trash.put('local', 'media/card/holiday.mov', file(2_100_000_000, 60), daysAgo(8))
  const draft = trash.put('local', `${documents}/draft.odt`, file(31_000, 60), daysAgo(7))
  const raw = trash.put(backup, 'photos/2019 Raw', folder(files(60_000, (n) => `DSC_${n}.arw`, 24_000_000)), daysAgo(6))
  trash.put(team, 'Drafts 2025', folder(files(12, (n) => `Draft ${n}.md`, 9_000)), daysAgo(5.5))
  const unclear = trash.put(backup, 'photos/2021 Spring.zip', file(740_000_000, 90), daysAgo(5.4))
  trash.edit(({ id }) => (id === unclear ? { unclear: true } : {}))
  // Somebody has taken the card out.
  put('local', 'media/card', folder({}))
  // It goes along with its folder, which is deleted below.
  trash.put('local', `${documents}/Offer/report.docx`, file(312_000, 50), daysAgo(5.3))

  // One bucket keeps what is deleted itself, and the other one has a folder of filebridge for it.
  const campaign = files(240, (n) => `banner-${n}.webp`, 180_000, null)
  trash.put(website, 'old campaign', folder(Object.fromEntries(Object.entries(campaign).map(([name, node]) => [name, { ...node, earlier: 13 }])), {}, null), daysAgo(5.2))
  trash.put(media, 'first cuts', folder(files(36, (n) => `cut-${n}.mov`, 2_100_000_000, null), {}, null), daysAgo(5.15))

  // Each one is brought to its state before the next one begins, because steps move them all.
  put('local', 'home/user/Downloads/old plans', folder({ 'garage.pdf': file(1_900_000, 900) }))
  const moved = transfers.create({ operation: 'move', sources: [local('home/user/Downloads/old plans')], target: local('srv') })
  finish(moved.id)
  started(moved.id, 5.1, 5.1)

  // A move to another connection. Somebody has gone on writing in one of the two folders, so that one has stayed.
  put('local', `${pictures}/2021 Island`, folder(files(80, (n) => `IMG_${n}.jpg`, 5_400_000)))
  put('local', `${pictures}/Drawings`, folder(files(12, (n) => `drawing ${n}.kra`, 38_000_000)))
  const away = [local(`${pictures}/2021 Island`), local(`${pictures}/Drawings`)]
  const movedAway = transfers.create({ operation: 'move', sources: away, target: { connection: backup, path: 'photos' } }, 90_000_000_000)
  const isCopied = ({ files: { total, done } }: Transfer) => total > 0 && done === total
  for (let n = 0; n < 50 && !isCopied(transfers.get(movedAway.id)); n++) transfers.step(1)
  put('local', `${pictures}/Drawings/drawing 13.kra`, file(41_000_000, 0))
  finish(movedAway.id)
  started(movedAway.id, 4.9, 4.89)

  put(backup, 'photos/2022 Harbour', folder({ 'IMG_00001.jpg': file(5_000_000, 400) }))
  put(backup, 'photos/blurred.jpg', file(4_700_000, 95))
  put('local', `${documents}/Notes from last year.txt`, file(6_100, 380))
  for (const [connection, paths, age] of [
    [backup, ['photos/2022 Harbour', 'photos/blurred.jpg'], 4.2],
    ['local', [`${documents}/Notes from last year.txt`], 2.4],
    ['local', [`${documents}/Offer`], 2.1],
  ] as const) {
    const { id } = transfers.create({ operation: 'delete', sources: paths.map((path) => ({ connection, path })) })
    finish(id)
    started(id, age, age)
  }

  // An update of very many files, of which hardly any has changed.
  const scan = (n: number) => `scan_${String(n).padStart(5, '0')}.tif`
  const scans = files(9_997, scan, 900_000)
  put(backup, 'photos/Scans', folder({ ...scans }))
  for (let n = 1; n <= 9; n++) scans[scan(n * 1000)] = file(870_000 + n, 1)
  put('local', `${pictures}/Scans`, folder({ ...scans, [scan(9_998)]: file(910_000, 1), [scan(9_999)]: file(880_000, 1), 'index.txt': file(64_000, 1) }))
  const updated = transfers.create({
    sources: [local(`${pictures}/Scans`)],
    target: { connection: backup, path: 'photos' },
    on_conflict: 'update',
  })
  finish(updated.id)
  started(updated.id, 1.9, 1.89)

  // What a transfer has put into the trash was put there when it ran.
  trash.edit(({ transfer, deleted_at: at }) => ({ deleted_at: transfer === '' ? at : transfers.get(transfer).created_at }))
  const erased = transfers.eraseTrash({ ids: [inPart, missing, draft] })
  finish(erased.id)
  started(erased.id, 1.6, 1.6)

  const done = transfers.create({ sources: [local(`${documents}/Contracts`)], target: { connection: backup, path: '' } })
  finish(done.id)
  started(done.id, 3.2, 3.19)

  const partly = transfers.create({
    sources: [local(`${pictures}/2024 Lisbon`)],
    target: { connection: backup, path: 'photos' },
  }, 90_000_000_000)
  finish(partly.id)
  transfers.edit(partly.id, (_, n) => {
    if (n === 40 || n === 41) return { state: 'skipped', bytes: 0, verified: '' }
    if (n % 401 !== 400) return null
    const error =
      n === 400
        ? payload('remote_error', 'the copy on the server is not the same as the source; it was removed again')
        : payload('remote_denied', 'the server refused to write the file')
    return { state: 'failed', bytes: 0, verified: '', error, attempts: 3 }
  })
  started(partly.id, 1.1, 1.08)

  const cancelled = transfers.create({
    sources: [local('home/user/Downloads/driver-package.zip')],
    target: { connection: media, path: '' },
  })
  transfers.step(5)
  transfers.control(cancelled.id, 'cancel')
  started(cancelled.id, 0.9, 0.89)

  const paused = transfers.create({ sources: [{ connection: media, path: 'masters' }], target: local('media/usb') }, 45_000_000_000)
  for (let n = 0; n < 12; n++) transfers.step(1)
  transfers.control(paused.id, 'pause')
  started(paused.id, 0.5)

  const blocked = transfers.create({
    sources: [local(`${documents}/Projects/website`)],
    target: { connection: webServer, path: '' },
  })
  const offline = transfers.create({
    sources: [local(`${documents}/Budget 2026.xlsx`), local(`${documents}/Contracts`)],
    target: { connection: nas, path: '' },
  })
  const signedOut = transfers.create({ sources: [local(`${documents}/Budget 2026 (2).xlsx`)], target: { connection: work, path: 'Offers' } })
  const behind = transfers.create({ sources: [local(`${documents}/Budget 2026.xlsx`)], target: { connection: customers, path: 'Orders' } })
  transfers.step(1)
  started(blocked.id, 0.02)
  started(offline.id, 0.015)
  started(signedOut.id, 0.014)
  started(behind.id, 0.013)

  const running = transfers.create({
    sources: [
      local('home/user/Downloads/recording.mkv'),
      local('home/user/Downloads/debian-13.2.0-amd64-netinst.iso'),
      local('home/user/Downloads/sources.tar.zst'),
    ],
    target: { connection: backup, path: 'daily' },
  }, 82_000_000)
  for (let n = 0; n < 40; n++) transfers.step(1)
  started(running.id, 0.001)

  transfers.create({
    sources: [local(`${documents}/Projects`), local(`${pictures}/2025 Mountains`)],
    target: { connection: media, path: '' },
  }, 11_000_000)

  transfers.eraseTrash({ ids: [raw] })

  // An object store has to copy every file for a new name.
  put(media, 'renders', folder(files(60_000, (n) => `frame-${String(n).padStart(5, '0')}.exr`, 11_000_000, null), {}, null))
  const root = { connection: media, path: '' }
  transfers.create({ operation: 'move', sources: [{ connection: media, path: 'renders' }], target: root, name: 'frames', on_conflict: 'fail' })
}

/** Gives it some links to files. */
export function addLinks({ links }: FakeEngine): void {
  const [hour, day] = [3_600_000, 86_400_000]
  const add = (connection: string, path: string, works: number) =>
    links.make(connection, { path, kind: 'file', opens: 'anyone', ends: new Date(Date.now() + works).toISOString() })
  add(website, 'press kit.zip', 7 * day)
  add(media, 'catalogue.sqlite', 5 * hour)
}

/** Puts a folder there that somebody has encrypted with rclone, with the password "open sesame", and beside that something that is not. */
export function addEncrypted({ connections }: FakeEngine): void {
  const letters = folder({ 'To the bank.odt': file(18_400, 40), 'Çalışma belgesi.pdf': file(212_000, 12), Drafts: folder({ 'a poem.txt': file(900, 3) }) })
  const made = sealed(letters, { password: 'open sesame', password2: '', options: {} })
  if (made.kind === 'folder') made.children.set('holiday plans.docx', file(61_480, 2))
  connections.find(({ id }) => id === team)?.tree.children.set('Letters', made)
}

/** Puts a vault of Cryptomator there, with the passphrase "open sesame". */
export function addVault({ connections }: FakeEngine): void {
  const inside = folder({
    'Passport scan.pdf': file(1_840_000, 210),
    Contracts: folder({ 'Flat 2024.pdf': file(612_000, 400), 'Çalışma sözleşmesi.pdf': file(233_000, 90), 'signed copy': other('link') }),
    'Family photos': folder(files(180, (n) => `IMG_${String(n).padStart(4, '0')}.jpg`, 4_200_000)),
    'recovery codes.txt': file(1_200, 14),
  })
  const place = () => folder({ KDIZKNPG6EZRWIEE5XX2MPEVWUNUIZ: folder({ '1ApQKcO4QFOjomCFm76C1bMxEoc=.c9r': file(1_304, 14) }) })
  const vault = folder({ d: folder({ '3Z': place(), J7: place(), NR: place() }), 'masterkey.cryptomator': file(388, 420), 'vault.cryptomator': file(283, 420) })
  connections.find(({ id }) => id === team)?.tree.children.set('Private vault', { ...vault, vault: { passphrase: 'open sesame', inside } })
}

/** Gives it some folders of this computer that show a connection. */
export async function addVolumes({ volumes }: FakeEngine): Promise<void> {
  const add = async (connection: string, path: string, atStart: boolean) => {
    const { id } = volumes.create({ connection, path, read_only: true, at_start: atStart })
    await volumes.mount(id)
    return id
  }
  const minutes = await add(team, 'Minutes', true)
  volumes.users.set('Minutes', [{ pid: 4711, name: 'LibreOffice' }])
  volumes.warn(minutes, 'the folder "2025" could not be read completely: 2 entries have no properties')
  volumes.eject(await add(team, 'Templates', false))
  await add(nas, '', false)
}

/** Gives it files that programs have saved in such folders and that no server has, one in each state that needs something. */
export function addUnsent({ changes, volumes }: FakeEngine): void {
  const idOf = (name: string) => volumes.list().find((each) => each.name === name)?.id ?? ''
  const minutes = idOf('Minutes')
  changes.add(team, 'Minutes/Week 52.md', {
    volume: minutes,
    state: 'failed',
    reason: payload('remote_error', 'the server has refused the file: the quota of this account is exceeded'),
    size: 9_400,
    since: daysAgo(0.2),
  })
  changes.add(team, 'Minutes/Budget of the whole team.ods', { volume: minutes, state: 'interrupted', closed_at: null, size: 88_000, since: daysAgo(1.1) })
  changes.add(team, 'Minutes/tasks.db', { volume: minutes, state: 'open', version: 0, is_written: true, closed_at: null, size: 1_300_000, since: daysAgo(0.4) })
  changes.add(nas, 'Offers/Quote 118.odt', { volume: idOf('Office NAS'), size: 51_000, since: daysAgo(0.1) })
  changes.add(team, 'Minutes/draft.md', { volume: minutes, state: 'deleted', size: 2_100, since: daysAgo(2) })
}

/**
 * Adds two folders that differ, and returns the names of two panes with them. Two saved jobs are there too, one of which has run and needs
 * somebody.
 */
export function addJobs(fake: FakeEngine): Record<'left' | 'right', string> {
  const { jobs, connections } = fake
  jobs.pace = { folders: 3, things: 14, bytes: 900_000_000 }
  jobs.room.set(backup, 212_000_000_000)
  const tree = (id: string, path: string) => {
    const at = find(connections.find((each) => each.id === id)?.tree ?? folder(), path)
    if (at?.kind !== 'folder') throw new Error(`there is no folder "${path}"`)
    return at.children
  }
  const album = () => files(40, (n) => `IMG_${n}.jpg`, 4_200_000, 90)
  const both = album()
  tree('local', pictures).set('Album', folder({ ...both, ...files(9, (n) => `new ${n}.jpg`, 5_100_000, 3), 'cover.png': file(640_000, 2), 'latest.jpg': { kind: 'link', size: null, mtime: null } }))
  tree(backup, 'photos').set('Album', folder({ ...both, ...files(4, (n) => `old ${n}.jpg`, 3_900_000, 300), 'cover.png': file(610_000, 40) }))

  const asked = { mode: 'copy', leave_out: ['*.tmp', 'cache/'], with_system_files: false, keep_both: false, may_delete: null, schedule: null, keep: null } as const
  const job = (name: string, a: string, to: string, mode: 'copy' | 'mirror' = 'copy') => jobs.add({ ...asked, leave_out: [...asked.leave_out], name, mode, a: local(a), b: { connection: backup, path: to } })
  tree(backup, '').set('contracts', folder({ 'Contract 2020-002.pdf': file(1, 1) }))
  const done = job('Contracts', `${documents}/Contracts`, 'contracts')
  const run = jobs.compare(done.id)
  const plan = jobs.finish(run.id)
  jobs.startNow(plan.id)
  jobs.finish(run.id)
  job('Garden', `${pictures}/2025 Mountains`, 'photos/2023 Garden', 'mirror')
  return { left: `local:${pictures}/Album`, right: `${backup}:photos/Album` }
}
