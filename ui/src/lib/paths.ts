/** Whether `path` is the folder itself or something below it. */
export function isWithin(folder: string, path: string): boolean {
  return folder === '' || path === folder || path.startsWith(`${folder}/`)
}

/** A folder of this computer as people write it. The engine writes a slash in front, also before a drive of Windows. */
export function folderText(folder: string): string {
  if (/^\/[a-z]:$/i.test(folder)) return `${folder.slice(1)}/` // without the slash, a command would take the folder in which that drive was left
  return /^\/[a-z]:\//i.test(folder) ? folder.slice(1) : folder
}
