import type { Connection, ErrorPayload, Location } from './types'

/** The types that filebridge can only read through, because a file there is in several places. They come from an import. */
const readOnly = ['chunker', 'compress', 'union']

/** The object stores, as in the table of the engine, internal/policy/tables.go. They count the bytes of a name, and not its characters. */
const objectStores = ['azureblob', 'b2', 'google cloud storage', 'internetarchive', 'memory', 'oracleobjectstorage', 'qingstor', 's3', 'storj', 'swift']

/** Whether a connection has no server of its own, because it is built on folders of others. */
export function isBuilt({ builds_on: bases }: Pick<Connection, 'builds_on'>): boolean {
  return bases.length > 0
}

/** Whether a connection is an encrypted folder, which has a password of its own. */
export function isEncrypted({ type, builds_on: bases }: Pick<Connection, 'type' | 'builds_on'>): boolean {
  return type === 'crypt' && bases.length > 0
}

/** Whether a connection is a vault of Cryptomator. */
export function isVault({ type, builds_on: bases }: Pick<Connection, 'type' | 'builds_on'>): boolean {
  return type === 'cryptomator' && bases.length > 0
}

/** Whether the names at the server are others than those that the user knows, so that only the engine can tell which is which. */
const hidesNames = (connection: Pick<Connection, 'type' | 'builds_on'>) => isEncrypted(connection) || isVault(connection)

/** The files that every vault of Cryptomator has, and nothing else. Older ones have only the second one. */
const vaultFiles = ['vault.cryptomator', 'masterkey.cryptomator']

/** Whether the names in a folder say that it is a vault of Cryptomator. */
export function looksLikeVault(names: Iterable<string>): boolean {
  for (const name of names) if (vaultFiles.includes(name)) return true
  return false
}

/** The vault in which a place is, through its connection or past it. */
export function vaultAt(at: Location, all: readonly Connection[]): Connection | undefined {
  return vaultsOnTheWay(at, all)[0] ?? encryptedAround(at, all, true)
}

const vaultsOnTheWay = (at: Location, all: readonly Connection[]) =>
  stepsBelow(at, all).flatMap(({ connection }) => all.find((each) => each.id === connection && isVault(each)) ?? [])

/** As in inVaults.canRename, through any aliases or parts of a combine. The engine checks the folder itself. */
export function canCreateVault(at: Location, all: readonly Connection[]): boolean {
  const server = stepsBelow(at, all).at(-1)
  const type = all.find(({ id }) => id === server?.connection)?.type
  return !!type && ['local', 'sftp', 'ftp', 'smb', 'webdav'].includes(type) && !vaultAt(at, all)
}

/** Only the engine knows whether the server can rename an entry in one step. Earlier engines never give this right. */
export const canWriteVault = (connection: Connection) => isVault(connection) && connection.can.includes('vault_write')

/** The encrypted files themselves stay protected even if the vault that shows their contents can be changed. */
export function vaultBarrier(at: Location, all: readonly Connection[]): { vault: Connection; why: 'past' | 'locked' | 'read_only' } | undefined {
  if (!all.some(isVault)) return undefined
  const around = encryptedAround(at, all, true)
  if (around) return { vault: around, why: 'past' }
  const [vault, outer] = vaultsOnTheWay(at, all)
  if (!vault) return undefined
  if (vault.vault?.locked) return { vault, why: 'locked' }
  if (!vault.vault || !canWriteVault(vault) || outer || isInObjectStore(at, all)) return { vault, why: 'read_only' }
  return undefined
}

/** Whether an encrypted folder leaves what is in the files as it is. Somebody can have set it up like that in rclone. */
export function leavesFiles({ options }: Pick<Connection, 'options'>): boolean {
  return /^(1|t|true)$/i.test(options['no_data_encryption']?.value ?? '')
}

/**
 * Whether something is encrypted there, and be it only the names, see leavesFiles. Names can also be readable or only disguised. The
 * engine goes by the same settings, see canTry in internal/rcl/look.go.
 */
export function encrypts(connection: Pick<Connection, 'type' | 'builds_on' | 'options'>): boolean {
  if (isVault(connection)) return true
  return isEncrypted(connection) && (!leavesFiles(connection) || ['', 'standard'].includes(connection.options['filename_encryption']?.value ?? ''))
}

/** Whether nobody can make a connection of this type here, although others can bring one along. */
export function isOnlyRead(type: string): boolean {
  return readOnly.includes(type)
}

/** The kinds of servers that have the files of a connection, each once. It is empty as long as nobody knows the connection. */
export function serverTypes(id: string | undefined, all: readonly Connection[] | null): string[] {
  const own = all?.find((each) => each.id === id)
  const servers = own?.servers.flatMap((server) => all?.find((each) => each.id === server)?.type ?? []) ?? []
  return servers.length > 0 ? [...new Set(servers)] : own ? [own.type] : []
}

/** Whether one server has the files of both. Then a move from one to the other can be a new name, and copy nothing. */
export function shareAServer(one: string, other: string, all: readonly Connection[] | null): boolean {
  const serversOf = (id: string) => all?.find((each) => each.id === id)?.servers ?? []
  return one === other || serversOf(one).some((id) => serversOf(other).includes(id))
}

/**
 * Whether one new name at the server can bring something from one place to another. The engine has the same rule, see Meet in
 * internal/rcl/lens/lens.go: one server has both, and they are encrypted with the same keys.
 */
export function canBeRenamed(from: Location, target: Location, all: readonly Connection[]): boolean {
  const wayOf = (at: Location) => {
    const steps = stepsBelow(at, all).map(({ connection }) => connection)
    return [steps.at(-1), ...steps.filter((id) => all.some((each) => each.id === id && hidesNames(each)))].join()
  }
  return wayOf(from) === wayOf(target)
}

/** A place, or with `isInside` something in it: the names in an encrypted folder are known only to the engine. */
interface Step extends Location {
  isInside?: true
}

/** No more are built on each other. A list that is read in the middle of a change could also look like a circle. */
const deepest = 10

const join = (folder: string, path: string) => [folder, path].filter(Boolean).join('/')

/** A place, and where that is in the connections below, one after the other. */
export function stepsBelow(at: Location, all: readonly Connection[]): Step[] {
  const steps: Step[] = [at]
  for (let next = below(at, all); next && steps.length <= deepest; next = below(next, all)) steps.push(next)
  return steps
}

function below({ connection: id, path, isInside }: Step, all: readonly Connection[]): Step | undefined {
  const connection = all.find((each) => each.id === id)
  if (!connection || isOnlyRead(connection.type)) return undefined
  const { type, builds_on: bases } = connection
  if (type === 'combine') {
    const [name, ...rest] = path.split('/')
    const part = bases.find((each) => each.name === name)
    return part && { connection: part.connection, path: join(part.path, rest.join('/')), ...(isInside && { isInside }) }
  }
  const [base] = bases
  if (!base) return undefined
  const folder = { connection: base.connection, path: base.path }
  if (hidesNames(connection) && path !== '') return { ...folder, isInside: true }
  return { ...folder, path: join(base.path, path), ...(isInside && { isInside }) }
}

/**
 * The places of the folders that a connection shows side by side in a folder, and nothing for every other folder. A list that is read in the
 * middle of a change could look as if such a connection were in itself.
 */
function partsIn(folder: Location, all: readonly Connection[]): Location[] {
  const steps = stepsBelow(folder, all)
  const last = steps.at(-1)
  const joined = last?.path === '' && all.find(({ id, type }) => id === last.connection && type === 'combine')
  if (!joined || steps.slice(0, -1).some(({ connection }) => connection === joined.id)) return []
  return joined.builds_on.flatMap(({ name }) => (name ? { connection: folder.connection, path: join(folder.path, name) } : []))
}

/** A place, and where the same thing has the same name in the connections below: not in an encrypted folder. */
function namedAlike(at: Location, all: readonly Connection[]): Step[] {
  const steps = stepsBelow(at, all)
  const sealed = steps.findIndex(({ connection }) => all.some((each) => each.id === connection && hidesNames(each)))
  return sealed < 0 ? steps : steps.slice(0, sealed + 1)
}

/**
 * Finds things that somebody has named through any connection: the result says which paths they have in the connection of a folder, if they
 * are in it or around it. What is around it has its own path, because it can be back while the folder is still gone. That path is empty for
 * what is around the whole connection, and what is around only one of several folders side by side counts as that one. For something else in
 * the same connection, it is its own path. What was named at the server of an encrypted folder is not found in that one, because nobody
 * here knows its name there.
 */
export function pathsIn(folder: Location, all: readonly Connection[]): (at: Location) => string[] {
  const shown = (here: Location): (Location & { here: string })[] => [
    ...namedAlike(here, all).map(({ connection, path }) => ({ connection, path, here: here.path })),
    ...partsIn(here, all).flatMap(shown),
  ]
  const places = shown(folder)
  return (at) => {
    const found = new Set(at.connection === folder.connection ? [at.path] : [])
    for (const thing of namedAlike(at, all)) {
      for (const { connection, path, here } of places) {
        if (thing.connection !== connection) continue
        if (isIn(path, thing.path)) found.add(join(here, thing.path.slice(path === '' ? 0 : path.length + 1)))
        else if (isIn(thing.path, path)) {
          const rest = `/${path.slice(thing.path === '' ? 0 : thing.path.length + 1)}`
          found.add(here.endsWith(rest) ? here.slice(0, -rest.length) : here === folder.path ? '' : here)
        }
      }
    }
    return [...found]
  }
}

/** Whether an object store has the files at a place. */
export function isInObjectStore(at: Location, all: readonly Connection[]): boolean {
  const server = stepsBelow(at, all).at(-1)
  return all.some(({ id, type }) => id === server?.connection && objectStores.includes(type))
}

const isIn = (folder: string, path: string) => folder === '' || path === folder || path.startsWith(`${folder}/`)

/** Where the folder of an encrypted one is, in every connection on the way to it. */
const foldersOf = ({ id }: Connection, all: readonly Connection[]) => stepsBelow({ connection: id, path: '' }, all).slice(1)

/** Whether files that go to a place are encrypted on their way, and not only their names. */
export function isSealed(at: Location, all: readonly Connection[]): boolean {
  const encrypted = new Set(all.filter((each) => hidesNames(each) && !leavesFiles(each)).map(({ id }) => id))
  return stepsBelow(at, all).some(({ connection }) => encrypted.has(connection))
}

/** Whether files that go somewhere into a folder can be encrypted on their way: also if only one of several that are side by side there does that. */
export function hasSealed(folder: Location, all: readonly Connection[]): boolean {
  return isSealed(folder, all) || partsIn(folder, all).some((part) => hasSealed(part, all))
}

/** Whether a place is in an encrypted folder in which the names of folders are not encrypted. The first one on the way down says what is foreign. */
export function showsFolderNames(at: Location, all: readonly Connection[]): boolean {
  const { options } = stepsBelow(at, all).flatMap((step) => all.find((each) => each.id === step.connection && isEncrypted(each)) ?? [])[0] ?? {}
  return options?.['filename_encryption']?.value === 'off' || /^(0|f|false)$/i.test(options?.['directory_name_encryption']?.value ?? '')
}

/** The encrypted folders that are directly in a folder, by the path that they have there. A list shows a lock at them. */
export function encryptedIn(folder: Location, all: readonly Connection[]): ReadonlyMap<string, Connection> {
  const found = new Map<string, Connection>()
  const here = stepsBelow(folder, all).filter(({ isInside }) => !isInside)
  for (const part of partsIn(folder, all)) {
    const steps = stepsBelow(part, all)
    const isAt = (at: Step) => !at.isInside && steps.some((step) => !step.isInside && step.connection === at.connection && step.path === at.path)
    const each = all.find((one) => encrypts(one) && !steps.some(({ connection }) => connection === one.id) && foldersOf(one, all).some(isAt))
    if (each) found.set(part.path, each)
  }
  for (const each of all.filter(encrypts)) {
    if (here.some(({ connection }) => connection === each.id)) continue
    for (const { connection, path, isInside } of foldersOf(each, all)) {
      const name = path.slice(path.lastIndexOf('/') + 1)
      const above = path.slice(0, Math.max(0, path.lastIndexOf('/')))
      if (!isInside && name !== '' && here.some((step) => step.connection === connection && step.path === above)) found.set(join(folder.path, name), each)
    }
  }
  return found
}

/**
 * The encrypted folder that a place is in without leading through it. The engine writes nothing there, and has the same rule, see Past in
 * internal/rcl/lens/lens.go: another connection to exactly the same folder counts as the same one, but not one to a folder in it.
 */
export function encryptedAround(at: Location, all: readonly Connection[], onlyVaults = false): Connection | undefined {
  const here = stepsBelow(at, all)
  const through = all.filter((each) => hidesNames(each) && here.some(({ connection }) => connection === each.id)).flatMap((each) => foldersOf(each, all))
  const isOnTheWay = ({ connection, path }: Location) => through.some((folder) => folder.connection === connection && folder.path === path)
  return all.filter(onlyVaults ? isVault : encrypts).find((each) =>
    foldersOf(each, all).some(
      (folder) => !folder.isInside && !isOnTheWay(folder) && here.some(({ connection, path }) => connection === folder.connection && isIn(folder.path, path)),
    ),
  )
}

/** Whether a place that has changed is a folder or around it, also through other connections. It can say yes too often. */
export function canChange(changed: Location, folder: Location, all: readonly Connection[]): boolean {
  const [ours, theirs] = [stepsBelow(folder, all), stepsBelow(changed, all)]
  return theirs.some((one) =>
    ours.some(({ connection, path, isInside }) => connection === one.connection && (isIn(one.path, path) || (isInside === true && isIn(path, one.path)))),
  )
}

/** "Backup server › photos/2024", for the folder on which something is built. */
export function baseText({ connection, path }: Location, all: readonly Connection[] | null): string {
  const label = all?.find(({ id }) => id === connection)?.label ?? 'Unknown connection'
  return path === '' ? label : `${label} › ${path}`
}

/** The encrypted folders and vaults that a wrong password or a lock can be about: the one that the error names, or else those among the connections that were `asked`. */
export function wrongPasswordOf(error: Pick<ErrorPayload, 'details'> & { code: string }, asked: Iterable<string>, all: readonly Connection[] | null): Connection[] {
  if (!['wrong_password', 'locked', 'wrong_vault'].includes(error.code)) return []
  const ids = error.details?.connection === undefined ? [...asked] : [error.details.connection]
  return (all ?? []).filter((each) => hidesNames(each) && ids.includes(each.id))
}
