import { Failure } from './fail'

// The patterns of internal/compare/patterns.go.

const ofSystems = [/^\.DS_Store$/i, /^\._/, /^Thumbs\.db$/i, /^desktop\.ini$/i, /^~\$/]

/** Files that each computer makes by itself, and that nobody misses. */
export const isOneOfSystems = (name: string) => ofSystems.some((each) => each.test(name))

/** Tells which line leaves something out, counted from 0, or -1. What is in a folder that is left out never comes here. */
export function readPatterns(lines: readonly string[]): (path: string, isFolder: boolean) => number {
  const all = lines.map((line, n) => (line.trim() === '' ? null : { ...read(line, n + 1), isForFolders: line.endsWith('/') }))
  return (path, isFolder) => all.findIndex((each) => each !== null && (isFolder || !each.isForFolders) && each.fits.test(path))
}

function read(line: string, number: number): { fits: RegExp } {
  const wrong = (why: string) => new Failure('bad_request', `line ${number}, "${line}": ${why}`, { field: 'leave_out', line: number })
  const text = line.replace(/^\//, '').replace(/\/$/, '')
  if (text === '') throw wrong('it names nothing')
  const parts = text.split('/').map((part) => {
    if (part === '') throw wrong('there is no name between two slashes')
    if (part === '.' || part === '..') throw wrong('no file or folder has the name "." or ".."')
    if (part === '**') return '(?:[^/]+/)*'
    if (/(^|[^\\])(\\\\)*\\$/.test(part)) throw wrong('nothing follows the last \\')
    return `${part.replace(/\\(.)|([*?])|([.+^${}()|[\]])/g, (_, plain?: string, wild?: string, other?: string) => (plain ? `\\${plain}` : wild ? (wild === '*' ? '[^/]*' : '[^/]') : `\\${other}`))}/`
  })
  return { fits: new RegExp(`^${line.startsWith('/') ? '' : '(?:[^/]+/)*'}${parts.join('')}`.replace(/\/$/, '$'), 'i') }
}

/** The pattern that stands for exactly one path. */
export const patternOf = (path: string) => `/${path.replace(/[*?\\]/g, String.raw`\$&`)}`
