/** Whether the browser runs on a Mac, where the usual keys go with Cmd. The engine can be on another computer. */
export const isMac = (): boolean => navigator.platform.startsWith('Mac')

const signs: readonly [RegExp, string][] = [
  [/Ctrl\+/, '⌘'],
  [/Alt\+/, '⌥'],
  [/Shift\+/, '⇧'],
  [/Enter$/, '↩'],
  [/Del$/, '⌘⌫'], // the keyboard of a Mac has no such key
]

/** Keys such as "Ctrl+Enter", as the menus of this computer write them. */
export function keysText(keys: string): string {
  return isMac() ? signs.reduce((text, [name, sign]) => text.replace(name, sign), keys) : keys
}
