import { isSealed } from '../engine/lens'
import type { Edit, EditAnswer, EditChoice, EditQuestion, Edits, EndedEdit, Location, NewEdit } from '../engine/types'
import { Failure } from './fail'
import { nameOf } from './moves'
import { find } from './tree'
import type { FakeConnection } from './world'

interface Around {
  connections: readonly FakeConnection[]
  checkVault: (at: Location) => void
  /** Goes to a server, and fails as it does. */
  reach: (connection: FakeConnection) => void
  emit: (event: string, data: object) => void
}

const choices: Record<EditQuestion, EditChoice[]> = {
  changed: ['both', 'mine', 'theirs', 'keep'],
  gone: ['mine', 'keep'],
  empty: ['mine', 'theirs'],
  missing: ['again', 'stop'],
  refused: ['retry', 'both', 'keep'],
  read_only: ['mine', 'keep'],
}

/** The files of servers that are open in programs. It follows internal/edits, and nobody writes in its copies but `save`. */
export class FakeEdits {
  /** Whether the one who looks at the page sits in front of the desktop of the engine. */
  hasDesktop = true
  /** Whether nobody can delete a copy, such as on a disk that fails. */
  isHeld = false
  /** What was opened in a program, or in the file manager. */
  readonly opened: string[] = []
  /** What is still on this computer from files that are not open any more, and what the file manager has shown of it. */
  left: string[] = []
  strays: string[] = []
  readonly shown: string[] = []
  private readonly around: Around
  private held: Edit[] = []
  private count = 0

  constructor(around: Around) {
    this.around = around
  }

  list(): Edit[] {
    return [...this.held]
  }

  all(): Edits {
    return { edits: this.list(), strays: [...this.strays], left: [...this.left], has_desktop: this.hasDesktop }
  }

  show(file: unknown): void {
    if (![...this.left, ...this.strays].includes(String(file))) throw new Failure('not_found', 'this file is not there any more')
    this.shown.push(String(file))
  }

  /** Without the connection, nobody could send what is saved next. */
  mustBeNone({ id, label }: FakeConnection): void {
    const edits = this.held.filter((each) => each.connection === id).map((each) => each.id)
    if (edits.length === 0) return
    const files = edits.length === 1 ? '1 file of it is open in a program. Stop editing it' : `${edits.length} files of it are open in programs. Stop editing them`
    throw new Failure('in_use', `“${label}” has to stay: ${files} first.`, { edits })
  }

  get(id: string): Edit {
    const edit = this.held.find((each) => each.id === id)
    if (!edit) throw new Failure('not_found', 'this file is not open any more')
    return edit
  }

  create({ connection: id = '', path = '', read_only: isReadOnly = false, start = false }: Partial<Record<keyof NewEdit, unknown>>): Edit {
    const connection = this.around.connections.find((each) => each.id === id)
    if (!connection) throw new Failure('not_found', `no connection has the id "${String(id)}"`)
    const name = nameOf(String(path))
    if (start && !this.hasDesktop) {
      throw new Failure('cannot_open', 'filebridge runs on another computer than the one in front of you, or has no desktop here, so it cannot open a program. In a terminal, use: filebridge edit', { missing: ['desktop'] })
    }
    if (/\.(exe|msi|jar|lnk|url|app|deb)$/i.test(name)) throw new Failure('cannot_open', `“${name}” is a program, or leads to one, and filebridge starts none. You can copy it to this computer and look at it there.`)
    const at = { connection: connection.id, path: String(path) }
    if (!isReadOnly) this.around.checkVault(at)
    if (connection.counts && !isReadOnly) throw new Failure('cannot_write', 'Files in an object store cannot be replaced by a save.')
    const known = this.held.find((each) => each.connection === id && each.path === path && each.read_only === isReadOnly)
    if (known) return known
    this.around.reach(connection)
    const entry = find(connection.tree, String(path))
    if (entry?.kind !== 'file') throw new Failure('path_not_found', `"${String(path)}" does not exist`)
    const edit: Edit = {
      id: `e_${(++this.count).toString(36).padStart(4, '0')}`,
      connection: String(id),
      path: String(path),
      file: '',
      read_only: isReadOnly === true,
      state: 'fetching',
      bytes: { total: entry.size ?? 0, done: 0 },
      saved_at: null,
      sent_at: null,
      question: '',
      choices: [],
      mine: null,
      theirs: null,
      reason: null,
      is_encrypted: isSealed(at, this.around.connections),
      created_at: new Date().toISOString(),
    }
    this.held.unshift(edit)
    this.around.emit('edit', edit)
    return edit
  }

  /** Something has happened with one: its copy has come, or a program has saved it. */
  change(id: string, what: Partial<Edit>): Edit {
    const edit = { ...this.get(id), ...what }
    if (what.question !== undefined) Object.assign(edit, { choices: what.question === '' ? [] : choices[what.question], state: what.question === '' ? (what.state ?? 'open') : 'asks' })
    this.held = this.held.map((each) => (each.id === id ? edit : each))
    this.around.emit('edit', edit)
    return edit
  }

  /** What was fetching has arrived, and what was saved goes on. */
  step(): void {
    for (const { id, state, path, bytes } of this.held) {
      if (state === 'fetching') {
        this.opened.push(path)
        this.change(id, { state: 'open', file: `/home/ada/filebridge/Open files/${id}/${nameOf(path)}`, bytes: { ...bytes, done: bytes.total } })
      } else if (state === 'saved') this.change(id, { state: 'sending' })
      else if (state === 'sending') this.change(id, { state: 'open', sent_at: new Date().toISOString() })
    }
  }

  /** A program has saved the copy. */
  save(id: string): void {
    this.change(id, { state: 'saved', saved_at: new Date().toISOString() })
  }

  open(id: string): void {
    const { path } = this.get(id)
    if (!this.hasDesktop) throw new Failure('cannot_open', 'there is no desktop on which a program could appear', { missing: ['desktop'] })
    this.opened.push(path)
  }

  answer(id: string, { question, choice, seen }: Partial<Record<keyof EditAnswer, unknown>>): Edit {
    const edit = this.get(id)
    if (edit.question === '' || question !== edit.question) throw new Failure('changed', 'this is not the question any more; look at the file again')
    if (!edit.choices.includes(choice as EditChoice)) throw new Failure('bad_request', 'this is no answer to the question', { field: 'choice' })
    if (question === 'changed' && choice === 'mine' && JSON.stringify(seen ?? null) !== JSON.stringify(edit.theirs)) {
      throw new Failure('changed', `"${edit.path}" was changed at the server once more. Look at it again.`)
    }
    if (choice === 'theirs' || choice === 'again') {
      this.drop(id)
      return this.create({ connection: edit.connection, path: edit.path, read_only: edit.read_only, start: true })
    }
    const path = choice === 'both' ? edit.path.replace(/(\.[^./]*)?$/, ' (conflict 2026-12-26 18.04)$1') : edit.path
    return this.change(id, { question: '', state: 'saved', path, theirs: null, mine: null, reason: null, read_only: false })
  }

  end(id: string, keep: string | null): EndedEdit {
    const { state, question, saved_at: savedAt, path, file } = this.get(id)
    const isSafe = state === 'open' || state === 'fetching' || question === 'missing'
    if (keep === null && !isSafe) throw new Failure('changed', `The save of ${savedAt ?? 'now'} is not at the server yet. Wait until it is there, or keep the copy only on this computer.`)
    if (this.isHeld) this.left.push(file)
    this.drop(id)
    return { file: keep === null || file === '' ? '' : `/${keep}/${nameOf(path)}`, copy: this.isHeld ? file : '', stays: [] }
  }

  private drop(id: string): void {
    this.held = this.held.filter((each) => each.id !== id)
    this.around.emit('edit_removed', { id })
  }
}
