import type { Code } from '../engine/types'

/** What makes a folder of the fake engine difficult. */
export interface Trouble {
  /** Seconds until it answers. */
  slow?: number
  fails?: [code: Code, message: string]
  /** Makes the listing incomplete. */
  warnings?: string[]
}

export interface FakeFile {
  kind: 'file'
  size: number | null
  mtime: string | null
}

export interface FakeFolder {
  kind: 'folder'
  mtime: string | null
  children: Map<string, FakeNode>
  trouble: Trouble
}

/** Something that the local disk shows, but that nobody can open or copy. */
export interface FakeOther {
  kind: 'link' | 'special'
  size: null
  mtime: null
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
