import { stepsBelow } from '../engine/lens'
import type { Change, ChangeState, Entry, ErrorPayload, Location, RetryChange } from '../engine/types'
import { Failure, payload } from './fail'
import { freeName, isWithin, join, nameOf, parentOf } from './moves'
import { type FakeFile, file, find } from './tree'
import type { FakeConnection } from './world'

/** What the changes need from the rest of the fake engine. */
interface Around {
  connections: readonly FakeConnection[]
  /** Goes to a server, and fails as it does. */
  reach: (connection: FakeConnection) => void
  emit: (event: string, data: object) => void
}

const needPeople: readonly ChangeState[] = ['failed', 'incomplete', 'interrupted', 'deleted']
const waits = (state: ChangeState) => ['settling', 'queued', 'sending'].includes(state)

/** What programs have saved in volumes and what is not at the servers yet. It follows internal/volume/unsent.go. */
export class FakeChanges {
  /** The folders of servers that look like other ones than before, as "connection:path". */
  readonly strange = new Set<string>()
  private readonly around: Around
  private held: Change[] = []
  /** Those of which the user says that their folder is the right one. */
  private readonly forced = new Set<string>()
  /** What the last event has said of each one. */
  private readonly told = new Map<string, string>()
  private count = 0

  constructor(around: Around) {
    this.around = around
  }

  list(): Change[] {
    return this.held.map((each) => this.shown(each))
  }

  get(id: string): Change {
    return this.shown(this.find(id))
  }

  /** A program has saved a file, which waits to be sent. `more` makes something else of it. */
  add(connection: string, path: string, more: Partial<Change> = {}): Change {
    const now = new Date().toISOString()
    const change: Change = {
      id: `w_new${(++this.count).toString(36).padStart(9, '0')}`,
      volume: '',
      connection,
      path,
      state: 'settling',
      version: this.count,
      size: 48_220,
      is_new: false,
      is_written: false,
      since: now,
      closed_at: now,
      transfer: '',
      reason: null,
      ...more,
    }
    this.held.push(change)
    this.announce(change)
    return this.shown(change)
  }

  /** A program or the queue has gone on with one. */
  edit(id: string, what: Partial<Change>): void {
    this.announce(Object.assign(this.find(id), what))
  }

  retry(id: string, { path = '', force = false }: Partial<RetryChange>): Change {
    const change = this.find(id)
    if (change.state === 'kept') throw new Failure('bad_request', `"${change.path}" stays on this computer, because of its name`)
    if (change.version === 0) throw new Failure('bad_request', `a program is still writing to "${change.path}", and has not closed it`)
    const place = path || change.path
    if (change.state === 'sending' && place === change.path && (!force || this.forced.has(id))) return this.shown(change)
    const other = this.held.find((each) => each !== change && each.connection === change.connection && each.path === place && !hasLeft(each))
    if (other) throw new Failure('exists', `another file that was not sent yet is at "${place}"`)
    Object.assign(change, { path: place, state: 'settling', reason: null, transfer: '' })
    if (force) this.forced.add(id)
    else this.forced.delete(id)
    this.announce(change)
    return this.shown(change)
  }

  send(id: string): Change {
    const change = this.find(id)
    if (change.state === 'kept') throw new Failure('bad_request', `"${change.path}" stays on this computer, because of its name`)
    if (needPeople.includes(change.state)) {
      throw new Failure('bad_request', `"${change.path}" is not sent by itself; let filebridge try it again`)
    }
    if (change.version === 0) Object.assign(change, { version: ++this.count, state: 'settling' })
    this.announce(change)
    return this.shown(change)
  }

  save(id: string, { connection: target = '', path: folder = '' }: Partial<Location>): Entry {
    const change = this.find(id)
    const connection = this.around.connections.find((each) => each.id === target)
    if (connection?.type !== 'local') throw new Failure('bad_request', 'choose a folder of this computer for the copy', { field: 'connection' })
    const there = find(connection.tree, folder)
    if (!there) throw new Failure('path_not_found', `there is no folder "/${folder}"`, { field: 'path' })
    if (there.kind !== 'folder') throw new Failure('not_a_folder', `"/${folder}" is not a folder`, { field: 'path' })
    if (there.trouble.fails) throw new Failure('bad_request', `you may not write in "/${folder}"`, { field: 'path' })
    const name = freeName(nameOf(change.path), there)
    const copy = file(change.size, 0)
    there.children.set(name, copy)
    return { name, path: join(folder, name), kind: 'file', size: copy.size, mtime: copy.mtime }
  }

  giveUp(id: string, version: number): void {
    const change = this.find(id)
    if (change.is_written) throw new Failure('in_use', `a program is writing to "${change.path}"; close the file first`)
    if (change.version !== version) throw new Failure('changed', `"${change.path}" was saved again since you have looked`)
    this.drop(change)
  }

  /**
   * Refuses work at places where a file that was not sent has its own, above it or below it, as refuseUnsent in internal/queue/volumes.go.
   * Whoever makes a folder may do that above it. A place can have several names, through connections that are built on others.
   */
  mustNotMeet(places: readonly Location[], isNewFolder = false): void {
    const all = this.around.connections
    const isIn = (folder: Location, thing: Location) =>
      stepsBelow(folder, all).some((one) => !one.isInside && stepsBelow(thing, all).some((other) => other.connection === one.connection && isWithin(one.path, other.path)))
    const met = this.held.find(
      (change) => !hasLeft(change) && change.state !== 'kept' && places.some((at) => isIn(change, at) || (!isNewFolder && isIn(at, change))),
    )
    if (!met) return
    const text = `a program has saved "${met.path}" in a mounted folder, and that is not at the server yet; wait until it was sent, or look at what was not sent and decide there`
    throw new Failure('in_use', text, { changes: [met.id] })
  }

  /** Refuses that something goes as long as a file for it was not sent. */
  mustBeNone(what: string, is: (change: Change) => boolean): void {
    const changes = this.held.filter((each) => each.state !== 'deleted' && each.state !== 'kept' && is(each)).map(({ id }) => id)
    if (changes.length === 0) return
    const files = changes.length === 1 ? '1 file that programs have written there was' : `${changes.length} files that programs have written there were`
    throw new Failure('in_use', `“${what}” has to stay: ${files} not sent yet. Send or give up each of them first.`, { changes })
  }

  /** What stays on this computer goes with the last volume that shows it, and with its connection. `from` is the place that goes. */
  forgetKept(from: Location, volumes: readonly Location[]): void {
    const isIn = (place: Location, { connection, path }: Change) => place.connection === connection && isWithin(place.path, path)
    const goes = (change: Change) => change.state === 'kept' && isIn(from, change) && !volumes.some((each) => isIn(each, change))
    for (const change of this.held.filter(goes)) this.drop(change)
  }

  /** The queue goes one step further with everything that waits. */
  step(): void {
    for (const change of this.held.filter(({ state }) => waits(state))) {
      if (this.outage(change)) continue
      if (change.state !== 'sending') {
        change.state = 'sending'
        continue
      }
      const folder = this.folderOf(change)
      if (!folder || (this.strange.has(`${change.connection}:${parentOf(change.path)}`) && !this.forced.has(change.id))) {
        const text = folder ? 'nothing is there of what was in this folder before' : `there is no "${parentOf(change.path)}"`
        Object.assign(change, { state: 'queued', reason: payload('path_not_found', text) })
        continue
      }
      folder.children.set(nameOf(change.path), { kind: 'file', size: change.size, mtime: change.closed_at } satisfies FakeFile)
      if (change.is_written) Object.assign(change, { state: 'open', version: 0, closed_at: null })
      else this.drop(change)
    }
    this.tell()
  }

  /** Tells what has changed, also at a server. */
  tell(): void {
    for (const change of this.held) this.announce(change)
  }

  private announce(change: Change): void {
    const shown = this.shown(change)
    const text = JSON.stringify(shown)
    if (text === this.told.get(change.id)) return
    this.told.set(change.id, text)
    this.around.emit('change', shown)
  }

  private drop(change: Change): void {
    this.held = this.held.filter((each) => each !== change)
    this.around.emit('change_removed', { id: change.id })
  }

  private find(id: string): Change {
    const change = this.held.find((each) => each.id === id)
    if (!change) throw new Failure('not_found', 'this file is not in the list any more: it was sent, given up, or deleted by a program')
    return change
  }

  private folderOf({ connection: id, path }: Location) {
    const tree = this.around.connections.find((each) => each.id === id)?.tree
    const above = tree && find(tree, parentOf(path))
    return above?.kind === 'folder' ? above : null
  }

  /** As clients see it. That a server is away is only looked up, and is the first reason for everything that waits. */
  private shown(change: Change): Change {
    return structuredClone({ ...change, reason: (waits(change.state) ? this.outage(change) : null) ?? change.reason })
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
}

/** What was not whole and what was deleted has left its place. */
const hasLeft = ({ state }: Change) => ['incomplete', 'interrupted', 'deleted'].includes(state)
