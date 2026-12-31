import type { Code } from '../engine/types'

/** What makes a folder of the fake engine difficult. */
export interface Trouble {
  /** Seconds until it answers. */
  slow?: number
  fails?: [code: Code, message: string]
  /** Makes the listing incomplete. */
  warnings?: string[]
  /** Why nothing can be taken out of this folder, and it cannot go away itself. A disk can be mounted there, for example. */
  stays?: [code: Code, message: string]
  /** Why the server does not let it go. Nobody can see that before the rename. */
  refuses?: string
}

export interface FakeFile {
  kind: 'file'
  size: number | null
  mtime: string | null
  /** How many earlier versions a bucket or a Nextcloud has of it. */
  earlier?: number
  /** Until when the bucket lets nobody delete it for good. */
  locked?: string
  /** What is in it, if that matters. Otherwise its name says what a preview shows, see contents.ts. */
  content?: string | Uint8Array
  /** With which password it was encrypted, see sealed.ts. */
  sealed?: string
}

export interface FakeFolder {
  kind: 'folder'
  mtime: string | null
  children: Map<string, FakeNode>
  trouble: Trouble
  /** Only in an object store: somebody has made this folder. Every other one goes with the last thing in it. */
  marker: boolean
  /** Only for a vault of Cryptomator: what its passphrase shows. */
  vault?: { passphrase: string; inside: FakeFolder }
}

/** Something that a list shows, but that nobody can open or copy. */
export interface FakeOther {
  kind: 'link' | 'special' | 'foreign'
  size: number | null
  mtime: string | null
}

export type FakeNode = FakeFile | FakeFolder | FakeOther

const day = 86_400_000

/** A time in the past, the same distance from now at every start. */
export function daysAgo(days: number): string {
  return new Date(Date.now() - days * day).toISOString().replace(/\.\d+Z$/, 'Z')
}

export function file(size: number | null, age: number | null = 30): FakeFile {
  return { kind: 'file', size, mtime: age === null ? null : daysAgo(age) }
}

export function other(kind: FakeOther['kind']): FakeOther {
  return { kind, size: null, mtime: null }
}

/** One in which nothing is can only be there because somebody has made it. */
export function folder(
  children: Record<string, FakeNode> = {},
  trouble: Trouble = {},
  age: number | null = 12,
): FakeFolder {
  return {
    kind: 'folder',
    mtime: age === null ? null : daysAgo(age),
    children: new Map(Object.entries(children)),
    trouble,
    marker: Object.keys(children).length === 0,
  }
}

/** Many files with sizes that look random and are the same every time. */
export function files(count: number, name: (n: number) => string, middle: number, age: number | null = 200) {
  const children: Record<string, FakeNode> = {}
  let seed = 7
  for (let n = 1; n <= count; n++) {
    seed = (seed * 16_807) % 2_147_483_647
    const part = seed / 2_147_483_647
    children[name(n)] = file(Math.round(middle * (0.4 + part * 1.2)), age === null ? null : age * part)
  }
  return children
}

/**
 * Deletes something with everything in it, as long as there is work left. What is in a folder with trouble
 * stays, and so do the folders above it: `stuck` gets the paths, which begin with the name.
 */
export function remove(parent: FakeFolder, name: string, work: { left: number; stuck: string[] }, path = name): void {
  const node = parent.children.get(name)
  if (node?.kind === 'folder') {
    if (node.trouble.fails) work.stuck.push(path)
    else for (const child of node.children.keys()) if (work.left > 0) remove(node, child, work, `${path}/${child}`)
    if (node.trouble.fails || node.children.size > 0) return
  }
  if (work.left <= 0) return
  parent.children.delete(name)
  work.left--
}

/** The node at a path, or null. The empty path is the root. */
export function find(root: FakeFolder, path: string): FakeNode | null {
  let node: FakeNode = root
  for (const name of path === '' ? [] : path.split('/')) {
    const next: FakeNode | undefined = node.kind === 'folder' ? node.children.get(name) : undefined
    if (!next) return null
    node = next
  }
  return node
}
