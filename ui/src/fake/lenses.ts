import { baseText, canCreateVault, encryptedAround, isBuilt, isEncrypted, isOnlyRead, isVault, leavesFiles, stepsBelow, vaultBarrier } from '../engine/lens'
import { newPassword } from '../engine/passphrase'
import { isTrash } from '../engine/trash'
import type { Look, Location, NewConnection, NewLook, NewTransfer, Provider, Recovery, Reference, Unlock } from '../engine/types'
import { Failure } from './fail'
import { join, nameOf } from './moves'
import { lookAt, type Secret, unsealed } from './sealed'
import { type FakeFolder, file, find, folder } from './tree'
import type { FakeConnection } from './world'

/** What the connections that are built on others need from the rest of the fake engine. */
interface Around {
  connections: readonly FakeConnection[]
  /** Goes to a server, and fails as it does. */
  reach: (connection: FakeConnection) => void
}

const quote = (label: string) => `“${label}”`

/** A ZIP with “Demo only” in both masterkey.cryptomator and vault.cryptomator. */
const demoBackup = 'UEsDBBQAAAAAAAAAIQCYu+PuCQAAAAkAAAAVAAAAbWFzdGVya2V5LmNyeXB0b21hdG9yRGVtbyBvbmx5UEsDBBQAAAAAAAAAIQCYu+PuCQAAAAkAAAARAAAAdmF1bHQuY3J5cHRvbWF0b3JEZW1vIG9ubHlQSwECFAMUAAAAAAAAACEAmLvj7gkAAAAJAAAAFQAAAAAAAAAAAAAAgAEAAAAAbWFzdGVya2V5LmNyeXB0b21hdG9yUEsBAhQDFAAAAAAAAAAhAJi74+4JAAAACQAAABEAAAAAAAAAAAAAAIABPAAAAHZhdWx0LmNyeXB0b21hdG9yUEsFBgAAAAACAAIAggAAAHQAAAAAAA=='

/** Connections that are built on folders of others. It follows internal/engine/through.go, internal/connection/bases.go and docs/design/lenses.md. */
export class FakeLenses {
  private readonly around: Around

  constructor(around: Around) {
    this.around = around
  }

  /** As in inVaults.canRename: the server has to rename a folder in one request, and no vault can be below this one. */
  canWriteVault(base: Reference): boolean {
    const all = this.around.connections
    const way = stepsBelow(base, all).map(({ connection }) => all.find(({ id }) => id === connection))
    return !way.some((one) => !one || isVault(one)) && ['local', 'sftp', 'ftp', 'smb', 'webdav'].includes(way.at(-1)?.type ?? '')
  }

  /** The connections that have the files of one. */
  serversOf({ id, type, builds_on: bases }: Pick<FakeConnection, 'id' | 'type' | 'builds_on'>): FakeConnection[] {
    const own = this.around.connections.filter((each) => each.id === id)
    if (bases.length === 0 || isOnlyRead(type)) return own
    return [...new Set(bases.flatMap(({ connection }) => this.around.connections.filter((each) => each.id === connection).flatMap((each) => this.serversOf(each))))]
  }

  /** Gives a connection the files of the folders on which it is built, as they are at any moment. */
  withFiles<T extends Omit<FakeConnection, 'tree'>>(connection: T): T & { tree: FakeFolder } {
    const tree = () => this.treeOf(connection)
    return Object.defineProperty(connection, 'tree', { get: tree, enumerable: true, configurable: true }) as T & { tree: FakeFolder }
  }

  private treeOf({ type, builds_on: bases, secret }: Omit<FakeConnection, 'tree'>): FakeFolder {
    if (type === 'combine') return folder(Object.fromEntries(bases.map((base) => [base.name ?? '', this.folderAt(base) ?? missing(base)])), {}, null)
    const [base] = bases
    const below = base && this.folderAt(base)
    if (!below) return missing(base)
    if (type === 'cryptomator') return below.vault?.inside ?? missing(base)
    return secret ? unsealed(below, secret) : below
  }

  private folderAt({ connection, path }: Location): FakeFolder | undefined {
    const tree = this.around.connections.find(({ id }) => id === connection)?.tree
    const there = tree && find(tree, path)
    return there?.kind === 'folder' ? there : undefined
  }

  /** Goes to the server of a place. The error names it, because the user has asked for another connection. Without a path, it goes to all of them. */
  reachAt(at: Location): void {
    const target = stepsBelow(at, this.around.connections).at(-1)?.connection
    for (const each of this.around.connections.filter(({ id }) => id === target && id !== at.connection)) this.reach(each)
  }

  reach(server: FakeConnection): void {
    try {
      this.around.reach(server)
    } catch (err) {
      if (!(err instanceof Failure)) throw err
      const { code, message, details, retryable } = err.payload
      throw new Failure(code, message, { connection: server.id, ...details }, retryable)
    }
  }

  /** Throws if the password of an encrypted folder on the way to a place opens nothing there. */
  mustOpen(at: Location): void {
    for (const { connection: id } of stepsBelow(at, this.around.connections)) {
      const each = this.around.connections.find((one) => one.id === id)
      if (each?.vault?.locked) {
        const text = `${quote(each.label)} is locked. Unlock it with its passphrase, and everything that waits for it goes on.`
        throw new Failure('locked', text, id === at.connection ? undefined : { connection: id })
      }
      if (each?.secret === undefined || this.stateOf(each) !== 'wrong_password') continue
      const text = `This is not the password of ${quote(each.label)}, or its second password is missing or wrong. Nothing was written. Enter the right one, and everything that waits goes on.`
      throw new Failure('wrong_password', text, id === at.connection ? undefined : { connection: id })
    }
  }

  /** What a look with the saved password finds, or "" for a connection that is not encrypted. */
  stateOf({ builds_on: [base], secret }: FakeConnection): Look['state'] | '' {
    return base && secret ? lookAt(this.folderAt(base), secret, secret.options).state : ''
  }

  look({ connection, path, password, password2 = '', options }: NewLook): Look {
    this.mustBeThere({ connection, path })
    if (this.folderAt({ connection, path })?.vault) {
      return { state: 'vault', format: 8, options: {}, names: [], entries: 0, foreign: 0, first: '', unsure: [], ours: false }
    }
    return lookAt(this.folderAt({ connection, path }), password === undefined ? undefined : { password, password2 }, options)
  }

  private mustBeThere(at: Location): void {
    if (!this.around.connections.some(({ id }) => id === at.connection)) throw new Failure('not_found', 'no such connection')
    this.reachAt(at)
    const own = this.around.connections.find(({ id }) => id === at.connection)
    if (own && !isBuilt(own)) this.around.reach(own)
    this.mustOpen(at)
    const { fails } = this.folderAt(at)?.trouble ?? {}
    if (fails) throw new Failure(...fails)
  }

  /** What a new connection of this kind has beside its name, once everything about it is right. */
  make({ type = '', root = '', options = {}, builds_on: bases = [], make_password: makes = false, remember = true, new_vault: create = false }: Partial<NewConnection>, form: Provider): Pick<FakeConnection, 'builds_on' | 'options' | 'secret' | 'vault'> & { recovery?: Recovery } {
    this.checkBases(type, root, bases, form)
    if (isOnlyRead(type)) throw new Failure('not_supported', `filebridge cannot build a connection of the type ${type} on another one yet`)
    if (type === 'cryptomator') {
      const [base = { connection: '', path: '' }] = bases
      this.mustBeThere(base)
      const name = quote(nameOf(base.path) || this.labelOf(base.connection))
      if (makes) throw new Failure('option_invalid', 'Choose a passphrase before creating a vault.')
      if (create) this.createVault(base, options['password'] ?? '')
      if (!this.folderAt(base)?.vault) throw new Failure('path_not_found', `There is no vault of Cryptomator in ${name}: it has neither vault.cryptomator nor masterkey.cryptomator.`)
      this.mustFit(base, options['password'], `This is not the passphrase of the vault in ${name}. Nothing was changed.`)
      return {
        builds_on: bases, options: remember ? { password: { set: true } } : {}, vault: { locked: false, remembered: remember },
        ...(create && { recovery: { password: '', sheet: '', vault_backup: demoBackup } }),
      }
    }
    if (type !== 'crypt') return { builds_on: bases, options: Object.fromEntries(Object.entries(options).map(([name, value]) => [name, { value }])) }
    const [base = { connection: '', path: '' }] = bases
    const { password: typed, password2 = '', ...settings } = options
    if (makes === (typed !== undefined)) throw new Failure('option_invalid', 'either a password is needed, or one that filebridge makes', { field: 'password' })
    const secret: Secret = { password: typed ?? newPassword(), password2, options: settings }
    const state = this.mustTake(base, secret, makes)
    const shown = Object.entries(settings).map(([name, value]) => [name, { value }] as const)
    return {
      builds_on: bases,
      options: { ...Object.fromEntries(shown), password: { set: true }, ...(password2 !== '' && { password2: { set: true } }) },
      secret: { ...secret, isSettled: makes || state === 'fits' },
      recovery: { password: secret.password, ...(password2 !== '' && { password2 }), sheet: this.sheet(base, secret) },
    }
  }

  private createVault(base: Reference, passphrase: string): void {
    if (Array.from(passphrase).length < 12) throw new Failure('option_invalid', 'The passphrase needs at least 12 characters.', { field: 'password' })
    if (!canCreateVault(base, this.around.connections)) throw new Failure('cannot_write', 'A new vault cannot be created here.')
    this.mustNotBePast('builds_on', base)
    const raw = this.folderAt(base)
    if (!raw) throw new Failure('path_not_found', 'Make the folder first.')
    if (raw.children.size || raw.vault || raw.trouble.warnings?.length) throw new Failure('exists', 'A new vault needs an empty folder with a complete listing.')
    raw.children.set('d', folder())
    raw.children.set('masterkey.cryptomator', file(388))
    raw.children.set('vault.cryptomator', file(283))
    raw.vault = { passphrase, inside: folder() }
  }

  private mustFit(base: Reference, passphrase: string | undefined, text: string): void {
    if (this.folderAt(base)?.vault?.passphrase !== passphrase) throw new Failure('wrong_password', text, { field: 'password' })
  }

  unlock(connection: FakeConnection, { password, remember, finish_new: finish = false }: Unlock): void {
    const { builds_on: [base], label } = connection
    if (!base || !connection.vault) throw new Failure('bad_request', `${quote(label)} is no vault, so nothing can be unlocked there`)
    if (!finish && connection.vault.pending) throw new Failure('locked', 'Finish creating this vault before unlocking it.')
    if (finish && !connection.vault.pending) throw new Failure('bad_request', 'There is no unfinished vault for this connection.', { field: 'finish_new' })
    this.mustFit(base, password, `This is not the passphrase of ${quote(label)}. Nothing was changed.`)
    connection.vault = { locked: false, remembered: remember }
    connection.options = remember ? { password: { set: true } } : {}
  }

  /** Refuses a folder in which something is that does not open with the password. */
  private mustTake(base: Reference, secret: Secret, makes: boolean): Look['state'] {
    this.mustBeThere(base)
    const found = lookAt(this.folderAt(base), secret, makes ? undefined : secret.options)
    const name = quote(nameOf(base.path) || this.labelOf(base.connection))
    if (found.state === 'missing') throw new Failure('path_not_found', `there is no ${name}; make the folder first`)
    if (found.state === 'plain') {
      throw new Failure('exists', `There are ${found.entries} files in ${name}, and none is encrypted. A new encrypted folder has to be empty. Make one beside it, and move them there.`)
    }
    if (found.state === 'empty') {
      const steps = stepsBelow(base, this.around.connections)
      const other = this.around.connections.filter(isEncrypted).find(({ id }) => stepsBelow({ connection: id, path: '' }, this.around.connections).slice(1).some((one) => steps.some((step) => step.connection === one.connection && step.path === one.path)))
      if (other) throw new Failure('exists', `${quote(other.label)} is the encrypted folder there already. Use that one, or make a folder beside it.`, { field: 'builds_on', connection: other.id })
      if (found.ours) throw new Failure('exists', `The trash in ${name} still has files that everybody there can read. Delete them for good first, or make the folder beside it.`)
      if (secret.password.length < 12) throw new Failure('option_invalid', 'the password of a new encrypted folder needs at least 12 characters', { field: 'password' })
      return found.state
    }
    if (makes) throw new Failure('exists', `There are encrypted files in ${name} already. Open it with their password.`)
    if (found.state !== 'fits') throw new Failure('wrong_password', `This is not the password of ${name}, or a second password is missing or wrong. Nothing was changed.`, { field: 'password' })
    return found.state
  }

  private checkBases(type: string, root: string, bases: readonly Reference[], { builds_on: need }: Provider): void {
    const refuse = (text: string, field = 'builds_on') => new Failure('option_invalid', text, { field })
    if (!need) throw refuse(`a connection of the type ${type} has files of its own, and is built on no other one`)
    if (root !== '') throw refuse('this connection begins at the folder on which it is built; leave the root out', 'root')
    if (bases.length === 0) throw refuse('choose the folder of another connection on which this one is built')
    if (bases.length < need.least) throw refuse(`a connection of the type ${type} is built on ${need.least} folders or more, and here is only one`)
    if (need.most > 0 && bases.length > need.most) throw refuse(`a connection of the type ${type} is built on one folder, and these are ${bases.length}`)
    const names = new Set<string>()
    for (const { connection, path, name = '' } of bases) {
      if (need.named && (name === '' || /[/\\]/.test(name) || isTrash(name))) throw refuse(`"${name}": ${name === '' ? 'each folder needs a name' : 'this cannot be the name of a folder'}`)
      if (!need.named && name !== '') throw refuse('only the folders of a combine have names of their own')
      if (need.named && names.has(name.toLowerCase())) throw refuse(`two of the folders have the name "${name}"`)
      names.add(name.toLowerCase())
      const base = this.around.connections.find(({ id }) => id === connection)
      if (!base) throw refuse(`no connection has the id "${connection}", so nothing can be built on it`)
      if (base.type === 'ssh') throw refuse(`Nothing can be built on ${quote(base.label)}, because it has no files.`)
      if (path.split('/').some(isTrash)) throw refuse(`"${path}" is in a trash, and what is there can be deleted at any time`)
      if (type === 'crypt' && base.type === 's3' && join(base.root, path) === '') throw refuse('Choose a bucket or a folder in it: at the top, the names of the buckets would be encrypted.')
      if (type === 'crypt' && base.type === 'combine' && path === '') throw refuse('Choose one of the folders in it: at the top, their names would be encrypted.')
    }
  }

  /** Another password for an encrypted folder. One with which something was written stays. */
  correct(connection: FakeConnection, { password, password2 }: Record<string, string>): void {
    const { secret, label, builds_on: [base] } = connection
    if (!secret || !base) return
    if (secret.isSettled) {
      throw new Failure(
        'option_denied',
        `The password of ${quote(label)} stays, because files were written or opened with it, or filebridge has made it. If the folder looks empty, its disk may not be there. For files with another password, add the folder once more.`,
        { field: 'password' },
      )
    }
    const next = { ...secret, ...(password !== undefined && { password }), ...(password2 !== undefined && { password2 }) }
    const { state } = lookAt(this.folderAt(base), next, next.options)
    if (state === 'empty') throw new Failure('option_denied', `${quote(label)} is empty, so no password can be tried there. Remove the connection and make it again.`, { field: 'password' })
    if (state !== 'fits') throw new Failure('wrong_password', `This is not the password of ${quote(label)}, or its second password is missing or wrong. Nothing was changed.`)
    connection.secret = { ...next, isSettled: true }
    connection.options['password'] = { set: true }
    if (next.password2 === '') delete connection.options['password2']
    else connection.options['password2'] = { set: true }
  }

  /** Refuses a place in an encrypted folder that does not lead through the connection that would encrypt it. */
  mustNotBePast(field: string, at: Location): void {
    this.checkVault(at)
    const around = encryptedAround(at, this.around.connections)
    if (!around) return
    const label = quote(around.label)
    const why = leavesFiles(around)
      ? `This folder belongs to ${label}, which cannot open what comes there directly. Use ${label}.`
      : `This folder is encrypted. Use ${label}, or the files can be read there by everybody.`
    throw new Failure('bad_request', why, { field, connection: around.id })
  }

  /** A write needs the unlocked connection. The files behind it can only be read. */
  checkVault(at: Location): void {
    const blocked = vaultBarrier(at, this.around.connections)
    if (!blocked) return
    const { vault, why } = blocked
    if (why === 'locked') throw new Failure('locked', `${quote(vault.label)} is locked. Unlock it with its passphrase.`, { connection: vault.id })
    if (why === 'read_only') throw new Failure('cannot_write', `filebridge only reads in ${quote(vault.label)}. You can copy out of it.`)
    throw new Failure('cannot_write', `This folder belongs to ${quote(vault.label)}, a vault of Cryptomator. A change in it past the vault could damage it, so filebridge only reads there.`, { connection: vault.id })
  }

  mayGoTo({ operation = 'copy', sources, target, name, unencrypted = false }: NewTransfer): void {
    if (operation !== 'copy') for (const source of sources) this.checkVault(source)
    if (!target) return
    this.checkVault(target)
    const own = this.around.connections.find(({ id }) => id === target.connection)
    if (own?.type === 'combine' && target.path === '') {
      throw new Failure('bad_request', 'nothing can be beside the folders that this connection shows side by side; choose one of them', { field: 'target' })
    }
    if (unencrypted) {
      for (const { path } of sources) this.checkVault({ ...target, path: join(target.path, name ?? nameOf(path)) })
      return
    }
    this.mustNotBePast('target', target)
    // The folder of a source can be joined with an encrypted one.
    for (const { path } of sources) this.mustNotBePast('target', { ...target, path: join(target.path, name ?? nameOf(path)) })
  }

  private labelOf = (id: string) => this.around.connections.find((each) => each.id === id)?.label ?? id

  private sheet(base: Reference, { password, password2, options }: Secret): string {
    const settings = Object.entries(options).map(([name, value]) => `${name} = ${value}`)
    return [
      'Recovery sheet of an encrypted folder',
      `Folder: ${baseText(base, this.around.connections)}`,
      `Password: ${password}`,
      ...(password2 === '' ? [] : [`Second password: ${password2}`]),
      'Whoever has this sheet and the files can read them.',
      '',
      '[vault]',
      'type = crypt',
      `remote = server:${base.path}`,
      ...settings,
      '',
    ].join('\n')
  }
}

const missing = (base: Reference | undefined) => folder({}, { fails: ['path_not_found', `there is no "${base?.path ?? ''}"`] })
