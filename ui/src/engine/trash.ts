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

/** Whether a path leads to a trash or into one. */
export function isInTrash(path: string): boolean {
  return path.split('/').some(isTrash)
}

/** Whether filebridge gives such a name to a file that it has not finished. */
export function isTemporary(name: string): boolean {
  return /^\.?fb-.+\.partial$/i.test(name)
}
