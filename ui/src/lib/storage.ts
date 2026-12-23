// Small settings of this browser, such as the theme. A browser can forbid the storage, and
// then a setting simply lasts as long as the page.
const prefix = 'filebridge.'

export function readSetting(name: string): string | null {
  try {
    return localStorage.getItem(prefix + name)
  } catch {
    return null
  }
}

export function writeSetting(name: string, value: string): void {
  try {
    localStorage.setItem(prefix + name, value)
  } catch {
    // see above
  }
}
