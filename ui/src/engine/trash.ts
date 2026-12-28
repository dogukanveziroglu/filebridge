/** The two names of a trash. The second one is for servers that do not take a dot in front. */
const names = ['.filebridge-trash', 'filebridge-trash']

/**
 * Whether a folder has the name of a trash of filebridge. It is beside the things that were
 * deleted, and has a hyphen and more at the end where several accounts share a folder.
 */
export function isTrash(name: string): boolean {
  const lower = name.toLowerCase()
  return names.some((each) => lower === each || lower.startsWith(`${each}-`))
}

/**
 * Whether things can be deleted for good from the trash of a connection whose files are on servers of these types, see
 * `serverTypes`. Some of them can stay all the same, such as folders over WebDAV; then the reason says so.
 */
export function canErase(types: readonly string[]): boolean {
  return types.some(canEraseAt)
}

function canEraseAt(type: string): boolean {
  return ['local', 'sftp', 'smb', 'ftp', 'webdav', 's3'].includes(type)
}

/** Whether a path leads to a trash or into one. */
export function isInTrash(path: string): boolean {
  return path.split('/').some(isTrash)
}

/**
 * The folder that something in a trash was in, which the place of the trash says. That of the operation is
 * inside of the trash, or its name is a part of that of the trash.
 */
export function folderBefore(place: string): string {
  const parts = place.split('/').slice(0, -1)
  return parts
    .filter((part, n) => !isTrash(part) && !names.includes(parts[n - 1]?.toLowerCase() ?? ''))
    .join('/')
}

/**
 * The outermost thing in a trash that has something in it, by the place of that, or null if nothing is around it. Whoever
 * deletes the outer one for good deletes both.
 */
export function thingAround(place: string): string | null {
  const parts = place.split('/')
  const trash = parts.findIndex(isTrash)
  // The name of the operation is between them, or a part of the name of the trash.
  const thing = trash + (names.includes(parts[trash]?.toLowerCase() ?? '') ? 2 : 1)
  return trash < 0 || thing >= parts.length - 1 ? null : parts.slice(0, thing + 1).join('/')
}

/** Whether filebridge gives such a name to a file that it has not finished. */
export function isTemporary(name: string): boolean {
  return /^\.?fb-.+\.partial$/i.test(name)
}
