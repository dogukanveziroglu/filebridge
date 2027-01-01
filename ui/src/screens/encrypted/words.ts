import { encrypts, vaultBarrier } from '../../engine/lens'
import type { Connection, Location, Look, LookState } from '../../engine/types'
import { plural } from '../../lib/format'
import { visibleText } from '../../lib/text'

/** The engine asks for as many in a new folder, see docs/design/lenses.md, "Passwords". */
export const leastLetters = 12

/** Why a typed password cannot be that of a new folder, or null. */
export function passwordProblem(password: string): string | null {
  return Array.from(password).length < leastLetters ? `It needs at least ${leastLetters} characters.` : null
}

/** Why nothing new can be encrypted where files are that are not encrypted. */
export function plainText({ entries }: Pick<Look, 'entries'>, name: string): string {
  const are = entries === 1 ? 'There is 1 entry' : `There are ${plural(entries, 'entry', 'entries')}`
  // They can also be deeper.
  const what = entries === 0 ? 'There are files' : are
  return `${what} in “${visibleText(name)}”, and nothing there is encrypted. A new encrypted folder has to be empty. Make one beside it, and move the files there.`
}

/** What is said of the things that do not open in a folder whose password is right, or null if there are none. */
export function foreignText({ foreign, first }: Pick<Look, 'foreign' | 'first'>): string | null {
  if (foreign === 0) return null
  const [are, they, stay] = foreign === 1 ? ['is', 'It', 'stays as it is and is'] : ['are', 'They', 'stay as they are and are']
  const example = first === '' ? '' : foreign === 1 ? `, “${visibleText(first)}”` : `, such as “${visibleText(first)}”`
  return `${plural(foreign, 'entry', 'entries')} here ${are} not encrypted with this password${example}. ${they} ${stay} shown in grey.`
}

/** A question about a setting that a folder does not tell. The value of a choice is that of the option. */
export interface Unsure {
  question: string
  hint?: string
  choices: readonly { value: string; label: string; hint?: string }[]
}

/** The settings to ask for. If the names of files are readable, those of folders always are, and nobody has to say it. */
export function unsureOf({ unsure }: Pick<Look, 'unsure'>, answers: Readonly<Record<string, string>>): string[] {
  return unsure.filter((name) => name !== 'directory_name_encryption' || answers['filename_encryption'] !== 'off')
}

/** The question for a setting, or null for one that this page does not know. */
export function unsureText(name: string, { options, names }: Pick<Look, 'options' | 'names'>): Unsure | null {
  if (name === 'filename_encryption') {
    return {
      question: 'Are the names of files encrypted?',
      hint: 'Nothing that filebridge has seen there tells it.',
      choices: [
        { value: 'standard', label: 'Yes, they look like noise at the server' },
        { value: 'off', label: 'No, everybody can read them there' },
      ],
    }
  }
  if (name === 'directory_name_encryption') {
    return {
      question: 'Are the names of folders encrypted too?',
      hint: 'There is no folder in it from which filebridge could tell.',
      choices: [
        { value: 'true', label: 'Yes, as rclone does it if nobody says anything else' },
        { value: 'false', label: 'No, only the names of files' },
      ],
    }
  }
  const end = options['suffix']
  if (name !== 'suffix' || end === undefined) return null
  const file = names.find(({ written }) => written.endsWith(end))?.written
  const [shown, whole] = [visibleText(end), visibleText(file ?? '')]
  const called = (as: string) => (file === undefined ? {} : { hint: `“${whole}” is called “${as}” then.` })
  return {
    question: `Do these names end with “${shown}”?`,
    choices: [
      { value: 'none', label: `Yes, “${shown}” belongs to the names`, ...called(whole) },
      { value: end, label: `No, the encryption has added “${shown}”`, ...called(visibleText(file?.slice(0, -end.length) ?? '')) },
    ],
  }
}

/** What a check says about the password of an encrypted folder that somebody has to know, or null. `short` is for its badge. */
export function checkText(state: LookState | '', connection: Connection): { tone: 'warn' | 'danger'; short: string; title: string; text: string } | null {
  switch (state) {
    case 'wrong_password':
      return {
        tone: 'danger',
        short: 'Wrong password',
        title: 'Its password opens nothing there',
        text: 'So filebridge writes nothing new there. If the password was entered wrong, enter the right one.',
      }
    case 'other_settings':
      return {
        tone: 'danger',
        short: 'Other settings',
        title: 'The files were written with other settings',
        text: 'The password is right, but filebridge writes nothing there, because the names or the files are encrypted in another way. Remove the connection, and open the folder once more.',
      }
    case 'plain':
      if (!encrypts(connection)) {
        return {
          tone: 'warn',
          short: 'Not encrypted',
          title: 'Nothing is encrypted there',
          text: 'Its settings of rclone leave the files as they are. Everybody who can read that folder at the server can read them, also what you copy there.',
        }
      }
      return {
        tone: 'warn',
        short: 'No encrypted files',
        title: 'There are files in its folder, but none is encrypted',
        text: 'They stay as they are, and everybody who can read that folder at the server can read them. If a copy into it waits because of them, move them out of that folder.',
      }
    case 'unknown':
      return {
        tone: 'warn',
        short: 'Password not tried yet',
        title: 'No file was found yet on which its password could be tried',
        text: 'So nothing is written there. Check the connection once more to look further.',
      }
    default:
      return null
  }
}

/** What somebody has to know before the passphrase of a vault is saved, or not. */
export const rememberHint = 'Without that, you type it after each start of filebridge, and what needs the vault waits until then.'

/** Why a vault keeps somebody from changing something here, if it does. */
export function readsOnly(at: Location | null, all: readonly Connection[] | null): string | undefined {
  const blocked = at && all && vaultBarrier(at, all)
  if (!blocked) return undefined
  const name = `“${visibleText(blocked.vault.label)}”`
  if (blocked.why === 'past') return `A change here could damage a vault of Cryptomator. Open ${name} to see its files`
  if (blocked.why === 'locked') return `${name} is locked. Unlock it with its passphrase first`
  return `${name} is a vault of Cryptomator, and filebridge only reads there. You can copy out of it`
}
