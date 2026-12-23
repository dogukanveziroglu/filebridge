import type { FakeEngine } from './engine'
import { payload } from './fail'
import { daysAgo } from './tree'

const documents = 'home/user/Documents'
const pictures = 'home/user/Pictures'
const local = (path: string) => ({ connection: 'local', path })
const backup = 'c_k3v7m2q9ab4x'
const media = 'c_w5t2hn6p3rzd'
const webServer = 'c_a6n3g5z2wq7t'
const nas = 'c_z3m5x7c2h6fq'

/** Gives the fake engine one transfer in every state that the screens have to show. */
export function addTransfers({ transfers }: FakeEngine): void {
  const finish = (id: string) => {
    for (let n = 0; n < 500 && transfers.get(id).state === 'active'; n++) transfers.step(1)
  }
  const started = (id: string, age: number, ended: number | null = null) =>
    transfers.editTransfer(id, { created_at: daysAgo(age), finished_at: ended === null ? null : daysAgo(ended) })

  // Each one is brought to its state before the next one begins, because steps move them all.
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
  transfers.step(1)
  started(blocked.id, 0.02)
  started(offline.id, 0.015)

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
}
