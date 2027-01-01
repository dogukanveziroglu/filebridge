import type { ErrorPayload, Location, NewVolume, Program, Volume, VolumeChange, VolumeState, VolumeSupport } from '../engine/types'
import { Failure, payload } from './fail'
import { isWithin, nameOf } from './moves'
import { find } from './tree'
import type { FakeConnection } from './world'

interface Held extends Omit<Volume, 'state' | 'space'> {
  state: Exclude<VolumeState, 'waiting'>
}

/** What the volumes need from the rest of the fake engine. */
interface Around {
  connections: readonly FakeConnection[]
  support: VolumeSupport
  /** Those that have the files of a connection. */
  serversOf: (connection: FakeConnection) => FakeConnection[]
  checkVault: (at: Location) => void
  /** Goes to a server, and fails as it does. */
  reach: (connection: FakeConnection) => void
  emit: (event: string, data: object) => void
}

/** Refuses a connection that cannot keep the old version of a file, see internal/rcl/transfer/writable.go. */
function mayWrite(servers: readonly FakeConnection[]) {
  if (servers.length > 0 && servers.every(({ type }) => type === 's3')) {
    const why = 'programs can only read there: this storage cannot rename files, so it cannot put the old version into the trash'
    throw new Failure('cannot_write', why, { field: 'read_only' })
  }
}

/** The folders of connections that the fake engine shows. It follows internal/volume and docs/design/volumes.md. */
export class FakeVolumes {
  /** Milliseconds that a mount and an unmount take. */
  pause = 0
  /** The programs that use a folder, by the name of the volume. With an empty list, something uses it that nobody can name. */
  readonly users = new Map<string, Program[]>()
  /** What else has the letter of a drive by now, by the drive. */
  readonly taken = new Map<string, string>()
  /** Why the system refuses the next mounts, although it has everything for them. */
  refuses: ErrorPayload | null = null
  private readonly around: Around
  private held: Held[] = []
  /** What the last event has said of each one. */
  private readonly told = new Map<string, string>()
  private count = 0

  constructor(around: Around) {
    this.around = around
  }

  list(): Volume[] {
    return this.held.toSorted((a, b) => a.name.localeCompare(b.name, 'en')).map((each) => this.shown(each))
  }

  get(id: string): Volume {
    return this.shown(this.find(id))
  }

  create({ connection: id = '', path = '', name = '', place = '', read_only: readOnly, at_start: atStart = false }: Partial<NewVolume>): Volume {
    const connection = this.around.connections.find((each) => each.id === id)
    if (!connection) throw new Failure('not_found', 'no such connection')
    if (connection.type === 'local') throw new Failure('bad_request', 'These files are on this computer already.', { field: 'connection' })
    if (connection.type === 'ssh') {
      throw new Failure('bad_request', `"${connection.label}" only leads to other servers, and filebridge can use no files there`, { field: 'connection' })
    }
    if (readOnly !== true) {
      this.around.checkVault({ connection: id, path })
      mayWrite(this.around.serversOf(connection))
    }
    const own = name || this.freeName(nameOf(path) || connection.label)
    this.checkName(own)
    const free = this.around.support.drives?.find((drive) => !this.taken.has(drive) && !this.held.some((other) => other.place === drive))
    const at = place || (free ?? `${this.around.support.folder}/${own}`)
    this.checkPlace(at)
    const volume: Held = {
      id: `v_new${(++this.count).toString(36).padStart(9, 'a')}`,
      connection: id,
      path,
      name: own,
      place: at,
      read_only: readOnly === true,
      at_start: atStart,
      state: 'off',
      reason: null,
      warnings: [],
      created_at: new Date().toISOString(),
    }
    this.held.push(volume)
    this.tell()
    return this.shown(volume)
  }

  change(id: string, { name = null, place = null, read_only: readOnly = null, at_start: atStart = null }: Partial<VolumeChange>): Volume {
    const volume = this.find(id)
    if (name !== null || place !== null || (readOnly !== null && readOnly !== volume.read_only)) this.mustBeOff(volume)
    const connection = this.around.connections.find((each) => each.id === volume.connection)
    if (readOnly === false && connection) {
      this.around.checkVault(volume)
      mayWrite(this.around.serversOf(connection))
    }
    if (name !== null) this.checkName(name, volume)
    if (place !== null) this.checkPlace(place, volume)
    Object.assign(volume, { ...(name !== null && { name }), ...(place !== null && { place }), ...(readOnly !== null && { read_only: readOnly }), ...(atStart !== null && { at_start: atStart }) })
    this.tell()
    return this.shown(volume)
  }

  remove(id: string): void {
    this.mustBeOff(this.find(id))
    this.held = this.held.filter((each) => each.id !== id)
    this.around.emit('volume_removed', { id })
  }

  async mount(id: string): Promise<Volume> {
    const volume = this.find(id)
    if (volume.state === 'on') return this.shown(volume)
    const { problem } = this.around.support
    this.set(volume, 'starting')
    await new Promise((resolve) => setTimeout(resolve, this.pause))
    try {
      if (problem ?? this.refuses) throw asFailure(problem ?? this.refuses)
      this.checkPlace(volume.place, volume)
    } catch (err) {
      this.set(volume, 'off', (err as Failure).payload)
      throw err
    }
    volume.warnings = []
    this.set(volume, 'on')
    return this.shown(volume)
  }

  async unmount(id: string, force: boolean): Promise<Volume> {
    const volume = this.find(id)
    if (volume.state === 'off') return this.shown(volume)
    const users = this.users.get(volume.name)
    if (users && !force) {
      const who = users.map(({ name, pid }) => `${name} (${pid})`).join(', ')
      throw new Failure('in_use', users.length > 0 ? `${who} uses this folder` : 'something uses this folder, and nobody can say what', {
        ...(users.length > 0 && { programs: users }),
      })
    }
    this.set(volume, 'stopping')
    await new Promise((resolve) => setTimeout(resolve, this.pause))
    this.set(volume, 'off')
    return this.shown(volume)
  }

  /** Another program unmounts a folder, such as a file manager with "Eject". */
  eject(id: string): void {
    this.set(this.find(id), 'off', payload('changed', 'Another program has unmounted this folder.'))
  }

  /** Something is wrong with what programs see there. */
  warn(id: string, ...warnings: string[]): void {
    this.find(id).warnings.push(...warnings)
    this.tell()
  }

  /** The ids of those of a connection that are not off. */
  using(connection: string): string[] {
    return this.held.filter((each) => each.connection === connection && each.state !== 'off').map(({ id }) => id)
  }

  /** Those of a connection that was deleted go with it. */
  forget(connection: string): void {
    for (const { id } of this.held.filter((each) => each.connection === connection)) this.remove(id)
  }

  /** Tells what has changed, also at a server: the real engine tries it again and again. */
  tell(): void {
    for (const volume of this.held) {
      const shown = this.shown(volume)
      const text = JSON.stringify(shown)
      if (text === this.told.get(volume.id)) continue
      this.told.set(volume.id, text)
      this.around.emit('volume', shown)
    }
  }

  private find(id: string): Held {
    const volume = this.held.find((each) => each.id === id)
    if (!volume) throw new Failure('not_found', 'no such volume')
    return volume
  }

  private set(volume: Held, state: Held['state'], reason: ErrorPayload | null = null): void {
    Object.assign(volume, { state, reason })
    this.tell()
  }

  /** As clients see it. Whether it waits is only looked up: the engine asks the server right after a mount, before it answers. */
  private shown(volume: Held): Volume {
    const reason = volume.state === 'on' ? this.outage(volume) : null
    const network = volume.state === 'on' && isDrive(volume.place) && { network_path: `\\\\filebridge\\${volume.name}` }
    return structuredClone({ ...volume, ...(reason && { state: 'waiting', reason }), ...network, space: null })
  }

  private outage({ connection: id }: Location): ErrorPayload | null {
    const connection = this.around.connections.find((each) => each.id === id)
    try {
      if (connection) this.around.reach(connection)
      return null
    } catch (err) {
      return (err as Failure).payload
    }
  }

  private mustBeOff({ name, state }: Held): void {
    if (state !== 'off') throw new Failure('in_use', `"${name}" is mounted; unmount it first`)
  }

  private isTaken(name: string, except?: Held): boolean {
    return this.held.some((each) => each !== except && each.name.toLowerCase() === name.toLowerCase())
  }

  private freeName(wanted: string): string {
    const name = wanted.replaceAll(/[/\p{Cc}]|^\./gu, '-').slice(0, 100)
    let free = name
    for (let n = 2; this.isTaken(free); n++) free = `${name} ${n}`
    return free
  }

  private checkName(name: string, except?: Held): void {
    if (name === '' || name.length > 100 || /^\.|[/\p{Cc}]/u.test(name)) {
      const text = 'The name must have 1 to 100 characters, with no slash, no control character and no dot in front.'
      throw new Failure('bad_request', text, { field: 'name' })
    }
    if (this.isTaken(name, except)) throw new Failure('exists', `Another folder is called “${name}” already.`, { field: 'name' })
  }

  private checkPlace(place: string, except?: Held): void {
    const refuse = (text: string) => new Failure('bad_request', text, { field: 'place' })
    if (this.around.support.drives) {
      if (!isDrive(place)) throw refuse(`${place} is not the letter of a drive, such as S:.`)
      if (this.taken.has(place)) throw refuse(`${place} is ${this.taken.get(place)}. Choose another letter.`)
    } else if (!place.startsWith('/')) throw refuse('The place must be a whole path, which begins with a slash.')
    for (const other of this.held) {
      if (other === except) continue
      if (other.place === place) throw new Failure('exists', `“${other.name}” is at ${place} already.`, { field: 'place' })
      if (isWithin(other.place, place) || isWithin(place, other.place)) throw refuse(`${place} is in the way of “${other.name}”, which is at ${other.place}.`)
    }
    if (isDrive(place)) return
    const disk = this.around.connections.find((each) => each.type === 'local')?.tree
    const there = disk && find(disk, place.slice(1))
    if (there?.kind === 'file') throw refuse(`${place} is a file. Choose an empty folder.`)
    if (there?.kind === 'folder' && there.children.size > 0) {
      throw refuse(`There are files in ${place} already, which are on this computer and not at the server. Choose an empty folder.`)
    }
    const above = place.slice(0, place.lastIndexOf('/'))
    if (disk && !there && above !== this.around.support.folder && !find(disk, above.slice(1))) {
      throw refuse(`There is no folder ${above}, so nothing can be made in it.`)
    }
  }
}

const isDrive = (place: string) => /^[A-Z]:$/u.test(place)

const asFailure = (reason: ErrorPayload | null) =>
  reason ? new Failure(reason.code, reason.message, reason.details, reason.retryable) : new Failure('internal', 'no reason')
