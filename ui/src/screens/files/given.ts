import { type Given, keyOfName, type Lost, unreadable } from '../../engine/handover'
import type { Entry } from '../../engine/types'
import { formatCount, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { someOf } from '../connections/importWords'

/** What the browser gives to a page: something in a dropped folder, or a file by itself. */
export type Source = FileSystemEntry | File

/** The most that the engine takes at a time. */
const mostFiles = 100_000

/** What is dropped or pasted. It has to be taken in the event itself, because the browser gives nothing out afterwards. */
export const sourcesIn = (data: DataTransfer | null): Source[] =>
  Array.from(data?.items ?? []).flatMap((item) => (item.kind === 'file' ? (item.webkitGetAsEntry() ?? item.getAsFile() ?? []) : []))

/**
 * Reads what somebody has given to the page, with everything in the folders. `tell` hears how many files there are so far. The result is
 * a text if it cannot be used at all.
 */
export async function readGiven(sources: readonly Source[], signal: AbortSignal, tell: (files: number) => void): Promise<Given | string> {
  const files: { path: string; file: File }[] = []
  const folders: string[] = []
  const lost: Lost[] = []
  const add = (path: string, file: File | null) => (file ? files.push({ path, file }) : lost.push({ path, why: unreadable }))

  const read = async (folder: FileSystemDirectoryEntry, path: string): Promise<void> => {
    const reader = folder.createReader()
    const before = files.length + folders.length + lost.length
    // The browser gives at most 100 at a time, and nothing at the end.
    for (;;) {
      const part = await new Promise<FileSystemEntry[] | null>((resolve) => reader.readEntries(resolve, () => resolve(null)))
      if (part === null) lost.push({ path, why: 'its list cannot be read, or not all of it' })
      if (!part?.length || signal.aborted || files.length > mostFiles) break
      const found = await Promise.all(part.map(async (entry) => (isFolder(entry) ? entry : fileOf(entry))))
      for (const [n, each] of found.entries()) {
        const inside = `${path}/${part[n]?.name}`
        if (each === null || each instanceof File) add(inside, each)
        else await read(each, inside)
      }
      tell(files.length)
    }
    if (files.length + folders.length + lost.length === before) folders.push(path)
  }

  for (const source of sources) {
    if (source instanceof File) add(source.webkitRelativePath || source.name, source)
    else if (isFolder(source)) await read(source, source.name)
    else add(source.name, await fileOf(source))
  }
  if (files.length > mostFiles) {
    return `These are more than ${formatCount(mostFiles)} files, and a browser can hand over no more at a time. Open their folder in a pane and copy it from there, or choose a part of them.`
  }
  if (files.length + folders.length > 0) return { files, folders, lost }
  return lost.length === 0 ? 'There were no files in it. A browser does not say whether there are empty folders or links.' : lostText(lost)
}

const isFolder = (entry: FileSystemEntry): entry is FileSystemDirectoryEntry => entry.isDirectory
const isFile = (entry: FileSystemEntry): entry is FileSystemFileEntry => entry.isFile

const fileOf = (entry: FileSystemEntry) =>
  new Promise<File | null>((resolve) => {
    if (isFile(entry)) entry.file(resolve, () => resolve(null))
    else resolve(null)
  })

/** The names of what lies directly in it. */
export const namesIn = ({ files, folders }: Given): string[] => [
  ...new Set([...files.map(({ path }) => path), ...folders].map((path) => path.split('/', 1)[0] ?? '')),
]

/** What has these names in a folder already. Many servers do not tell "A.txt" from "a.txt", but one that has both replaces the one that is meant. */
export function takenBy(names: readonly string[], entries: readonly Entry[]): Entry[] {
  const same = new Map(entries.map((entry) => [entry.name, entry]))
  const alike = new Map(entries.map((entry) => [keyOfName(entry.name), entry]))
  return [...new Set(names.flatMap((name) => same.get(name) ?? alike.get(keyOfName(name)) ?? []))]
}

/** Some names in a sentence: `"a.txt", "b.txt" and 30 more`. */
export const namesText = (names: readonly string[]) => someOf(names.map((name) => `"${shortName(name)}"`), 10)

/** A name of hundreds of letters without its middle: what is said about it must not end up below the edge. */
function shortName(name: string): string {
  const letters = Array.from(name)
  return letters.length <= 80 ? name : `${letters.slice(0, 50).join('')}…${letters.slice(-20).join('')}`
}

/** What was not copied, by its reasons. */
export function lostText(lost: readonly Lost[]): string {
  const names = new Map(lost.map(({ why }): [string, string[]] => [why, []]))
  for (const { path, why } of lost) names.get(why)?.push(path)
  return [...names].map(([why, all]) => `${namesText(all)} ${all.length === 1 ? 'was' : 'were'} not copied: ${visibleText(why).replace(/\.$/, '')}.`).join(' ')
}

/** Which files have another name than before. */
export function renamedText(renamed: readonly { path: string; name: string }[]): string {
  if (renamed.length === 0) return ''
  const [first] = renamed
  if (renamed.length === 1 && first) return `There were two files called "${visibleText(first.path)}", so one is called "${visibleText(first.name)}".`
  return `${plural(renamed.length, 'file')} had the same names as others, so they are called ${namesText(renamed.map(({ name }) => name))}.`
}
