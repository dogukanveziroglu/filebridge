import { isTemporary, isTrash } from '../engine/trash'
import type { Look, LookName } from '../engine/types'
import type { FakeFile, FakeFolder, FakeNode } from './tree'

// Encrypted folders. Nothing here protects anything: it only looks as if it did, and like the real thing it opens with one password.

/** With what a folder is encrypted: both passwords, and the settings that are not the default. */
export interface Secret {
  password: string
  password2: string
  options: Record<string, string>
}

const letters = '0123456789abcdefghijklmnopqrstuv'
const block = 65_536

/** FNV-1a: the same text always gives the same number, and that is all it has to do here. */
function numberOf(text: string): number {
  let sum = 0x811c9dc5
  for (const byte of new TextEncoder().encode(text)) sum = Math.imul(sum ^ byte, 0x01000193) >>> 0
  return sum
}

/** Says with which password a file was written. */
const seal = ({ password, password2 }: Secret) => `${password}\0${password2}`

function hide(name: string, secret: Secret): string {
  const bytes = new TextEncoder().encode(name)
  const check = numberOf(`${seal(secret)}\0${name}`)
  const all = [check & 0xff, (check >> 8) & 0xff, (check >> 16) & 0xff, ...bytes].map((byte, n) => byte ^ (numberOf(`${seal(secret)}\0${n}`) & 0xff))
  let text = ''
  for (let bit = 0; bit < all.length * 8; bit += 5) {
    const [here = 0, next = 0] = all.slice(bit >> 3, (bit >> 3) + 2)
    text += letters[(((here << 8) | next) >> (11 - (bit % 8))) & 31]
  }
  return text
}

/** The name behind a hidden one, or null if this password has not made it. */
function show(text: string, secret: Secret): string | null {
  const bytes: number[] = []
  let [held, bits] = [0, 0]
  for (const letter of text) {
    const value = letters.indexOf(letter)
    if (value < 0) return null
    held = ((held << 5) | value) & 0xfff
    bits += 5
    if (bits < 8) continue
    bits -= 8
    bytes.push((held >> bits) & 0xff)
  }
  const plain = bytes.map((byte, n) => byte ^ (numberOf(`${seal(secret)}\0${n}`) & 0xff))
  const name = new TextDecoder().decode(new Uint8Array(plain.slice(3)))
  return hide(name, secret) === text ? name : null
}

const suffixOf = ({ options }: Secret) => (options['suffix'] === 'none' ? '' : (options['suffix'] ?? '.bin'))
const isReadable = ({ options }: Secret) => options['filename_encryption'] === 'off'
/** What the engine has made keeps its name, so that its trash is one there too. */
const isOurs = (name: string) => isTrash(name) || isTemporary(name)

/** How a name is written at the server. */
export function written(name: string, kind: FakeNode['kind'], secret: Secret): string {
  if (isOurs(name)) return name
  if (kind === 'folder') return isReadable(secret) || secret.options['directory_name_encryption'] === 'false' ? name : hide(name, secret)
  return isReadable(secret) ? name + suffixOf(secret) : hide(name, secret)
}

/** The name behind one at the server, or null if it is that of somebody else. */
function opened(name: string, node: FakeNode, secret: Secret): string | null {
  if (node.kind === 'folder' && isTrash(name)) return name
  if (isOurs(name)) return null
  if (node.kind === 'folder') return isReadable(secret) || secret.options['directory_name_encryption'] === 'false' ? name : show(name, secret)
  if (!isReadable(secret)) return show(name, secret)
  const end = suffixOf(secret)
  return node.kind === 'file' && node.sealed !== undefined && name.endsWith(end) ? name.slice(0, name.length - end.length) : null
}

/** How many bytes a file of this size has when it is encrypted: a head of 32, and 16 more for each block that has begun. */
export const sealedSize = (size: number) => 32 + size + 16 * Math.ceil(size / block)

/** The size of the file in it, or null if no encrypted file has this size. */
function plainSize(size: number): number | null {
  const [blocks, rest] = [Math.floor((size - 32) / (block + 16)), (size - 32) % (block + 16)]
  if (size < 32 || (rest > 0 && rest <= 16)) return null
  return blocks * block + (rest === 0 ? 0 : rest - 16)
}

/** What lies at the server behind the things that a list shows, so that a move within the folder does not make anything twice. */
const behind = new WeakMap<FakeNode, { node: FakeNode; seal: string }>()

/** Something as it is at the server, with everything in it. */
export function sealed(node: FakeNode, secret: Secret): FakeNode {
  const known = behind.get(node)
  if (known?.seal === seal(secret)) return known.node
  if (node.kind === 'file') return { ...node, size: node.size === null ? null : sealedSize(node.size), sealed: seal(secret) }
  if (node.kind !== 'folder') return node
  const { mtime, trouble, marker } = node
  return { kind: 'folder', mtime, trouble, marker, children: new Map([...node.children].map(([name, child]) => [written(name, child.kind, secret), sealed(child, secret)])) }
}

/**
 * An encrypted folder as its password shows it. What is changed in one of the two is changed in the other: there is only the folder at
 * the server.
 */
export function unsealed(at: FakeFolder, secret: Secret, inTrash = false): FakeFolder {
  const shown = {
    kind: 'folder' as const,
    children: new Opened(at.children, secret, inTrash),
    get mtime() {
      return at.mtime
    },
    set mtime(time) {
      at.mtime = time
    },
    get marker() {
      return at.marker
    },
    set marker(is) {
      at.marker = is
    },
    get trouble() {
      return at.trouble
    },
  }
  behind.set(shown, { node: at, seal: seal(secret) })
  return shown
}

function open(name: string, node: FakeNode, secret: Secret): FakeNode {
  if (node.kind === 'folder') return unsealed(node, secret, isTrash(name))
  if (node.kind !== 'file') return node
  const { sealed: _, ...file } = node
  const shown: FakeFile = { ...file, size: node.size === null ? null : plainSize(node.size) }
  behind.set(shown, { node, seal: seal(secret) })
  return shown
}

/** The things in an encrypted folder by their names. Only who goes through all of them sees those of others too, in the kind `foreign`. */
class Opened extends Map<string, FakeNode> {
  readonly #at: Map<string, FakeNode>
  readonly #secret: Secret
  /** The folders of the operations in a trash keep their names. */
  readonly #inTrash: boolean

  constructor(at: Map<string, FakeNode>, secret: Secret, inTrash: boolean) {
    super()
    this.#at = at
    this.#secret = secret
    this.#inTrash = inTrash
  }

  #find(name: string): string | undefined {
    const forms = this.#inTrash ? [name] : [written(name, 'folder', this.#secret), written(name, 'file', this.#secret)]
    return forms.find((each) => {
      const node = this.#at.get(each)
      return node !== undefined && (this.#inTrash || opened(each, node, this.#secret) === name)
    })
  }

  override get size(): number {
    return this.#at.size
  }
  override has(name: string): boolean {
    return this.#find(name) !== undefined
  }
  override get(name: string): FakeNode | undefined {
    const own = this.#find(name)
    const node = own === undefined ? undefined : this.#at.get(own)
    return node && open(name, node, this.#secret)
  }
  override set(name: string, node: FakeNode): this {
    this.delete(name)
    this.#at.set(this.#inTrash ? name : written(name, node.kind, this.#secret), sealed(node, this.#secret))
    return this
  }
  override delete(name: string): boolean {
    const own = this.#find(name)
    return own !== undefined && this.#at.delete(own)
  }
  override *entries(): MapIterator<[string, FakeNode]> {
    for (const [name, node] of this.#at) {
      const own = this.#inTrash ? name : opened(name, node, this.#secret)
      if (own !== null) yield [own, open(own, node, this.#secret)]
      else yield [name, { kind: 'foreign', size: node.kind === 'file' ? node.size : null, mtime: node.mtime }]
    }
  }
  override *keys(): MapIterator<string> {
    for (const [name, { kind }] of this.entries()) if (kind !== 'foreign') yield name
  }
  override *values(): MapIterator<FakeNode> {
    for (const [, node] of this.entries()) if (node.kind !== 'foreign') yield node
  }
  override [Symbol.iterator](): MapIterator<[string, FakeNode]> {
    return this.entries()
  }
}

/** Whether something looks as if somebody had encrypted it. */
const looksSealed = (name: string, node: FakeNode) => (node.kind === 'file' && node.sealed !== undefined) || (/^[0-9a-v]{10,}$/.test(name) && /\d/.test(name))

/** Files that programs leave everywhere. They say nothing about a folder. */
const isNothing = (name: string) => ['.DS_Store', 'Thumbs.db', 'desktop.ini'].includes(name) || name.startsWith('._')

/** Looks at a folder as the engine does, see docs/design/lenses.md, "The look for a wrong password". Without a password, it only says whether it is encrypted. */
export function lookAt(folder: FakeFolder | undefined, given?: Pick<Secret, 'password' | 'password2'>, options?: Record<string, string>): Look {
  const ours = [...(folder?.children ?? [])].some(([name, node]) => isOurs(name) && (node.kind !== 'folder' || node.children.size > 0))
  const nothing: Look = { state: 'missing', options: {}, names: [], entries: 0, foreign: 0, first: '', unsure: [], ours }
  if (!folder) return nothing
  const entries = [...folder.children].filter(([name]) => !isOurs(name) && !isNothing(name))
  const found: Look = { ...nothing, entries: entries.length }
  const files = filesIn(folder)
  if (files.length === 0) return { ...found, state: 'empty' }
  const isSealed = files.some(([name, node]) => looksSealed(name, node)) || entries.some(([name, node]) => looksSealed(name, node))
  if (!isSealed) return { ...found, state: 'plain' }
  if (given === undefined) return { ...found, state: 'encrypted' }
  const secret = { ...given, options: options ?? {} }
  if (!files.some(([, node]) => node.kind === 'file' && node.sealed === seal(secret))) return { ...found, state: 'wrong_password' }
  const settings = options === undefined ? settingsOf(entries, files, given) : { options, unsure: [] }
  if (settings === null) return { ...found, state: 'other_settings' }
  const right = { ...given, options: settings.options }
  // The name of a folder that is not hidden says nothing.
  const hidden = entries.filter(([name, node]) => node.kind !== 'folder' || written(name, 'folder', right) !== name)
  const names = entries.flatMap(([name, node]): LookName[] => {
    const shown = opened(name, node, right)
    return shown === null ? [] : [{ written: name, shown }]
  })
  if (hidden.length > 0 && hidden.every(([name, node]) => opened(name, node, right) === null)) return { ...found, state: 'other_settings' }
  const all = [...folder.children].filter(([name]) => !isOurs(name))
  const others = all.filter(([name, node]) => opened(name, node, right) === null).map(([name]) => name)
  return { ...found, state: 'fits', ...settings, names: names.slice(0, 5), foreign: others.length, first: others[0] ?? '' }
}

/** All files below a folder that say something, without those in a trash. */
function filesIn(folder: FakeFolder): [string, FakeNode][] {
  return [...folder.children].flatMap(([name, node]): [string, FakeNode][] => {
    if (isOurs(name) || isNothing(name)) return []
    return node.kind === 'folder' ? filesIn(node) : [[name, node]]
  })
}

/** The settings with which a folder was written, and those that nobody can tell from it. Null if none that is known opens a name. */
function settingsOf(entries: readonly [string, FakeNode][], files: readonly [string, FakeNode][], given: Pick<Secret, 'password' | 'password2'>): Pick<Look, 'options' | 'unsure'> | null {
  const opens = (node: [string, FakeNode], options: Record<string, string>) => opened(...node, { ...given, options }) !== null
  const folders = entries.filter(([, node]) => node.kind === 'folder')
  if (files.some((each) => opens(each, {}))) {
    if (folders.some((each) => opens(each, {}))) return { options: {}, unsure: [] }
    // A folder of a NAS or a trash says nothing. They have no file whose name opens, or their own names begin with a sign.
    const hasReadable = ([name, node]: [string, FakeNode]): boolean =>
      node.kind === 'folder' && /^[\p{L}\p{N}]/u.test(name) && [...node.children].some((each) => hasReadable(each) || (each[1].kind === 'file' && opens(each, {})))
    return folders.some(hasReadable) ? { options: { directory_name_encryption: 'false' }, unsure: [] } : { options: {}, unsure: ['directory_name_encryption'] }
  }
  const own = files.filter(([, node]) => node.kind === 'file' && node.sealed !== undefined).map(([name]) => name)
  const readable = { filename_encryption: 'off' }
  if (own.some((name) => name.endsWith('.bin'))) return { options: readable, unsure: [] }
  const [first = ''] = own
  const end = first.slice(first.lastIndexOf('.'))
  if (!end.startsWith('.') || !own.every((name) => name.endsWith(end))) return { options: { ...readable, suffix: 'none' }, unsure: [] }
  return { options: { ...readable, suffix: end }, unsure: ['suffix'] }
}

/** A password as the engine makes them: 125 bits, in five groups. */
export function newPassword(): string {
  const [all, group] = ['23456789ABCDEFGHJKLMNPQRSTUVWXYZ', 5]
  const random = [...crypto.getRandomValues(new Uint8Array(25))].map((byte) => all[byte & 31] ?? '')
  return Array.from({ length: group }, (_, n) => random.slice(n * group, (n + 1) * group).join('')).join('-')
}
