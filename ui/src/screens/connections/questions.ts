import type { Choice, Question } from '../../engine/types'
import { visibleText } from '../../lib/text'

/** How a question is asked: with words of our own where there are some, and else with those of the provider. */
export interface Words {
  title: string
  help: string
  /** The name of the line for the answer. */
  field: string
  /** By the value of the choice. */
  choices: Record<string, Label>
  /** It works only once and for a short time, so it is shown while it is typed. */
  code: boolean
}

interface Label {
  label: string
  help?: string
}

interface Known {
  title: string
  help?: string
  field?: string
  choices?: Record<string, Label>
  code?: true
  /** The text of the provider has something in it that only it knows, such as a phone number. */
  quote?: true
}

const yesNo = (yes: string, no: string) => ({ true: { label: yes }, false: { label: no } })

const username: Known = { title: 'What is the user name of your account?', field: 'User name or e-mail address' }

// The questions that rclone knows today, by their name. Some names mean something else at another provider, and stand
// there with its type in front.
const known: Readonly<Record<string, Known>> = {
  // OneDrive and SharePoint
  'onedrive config_type': {
    title: 'Which files?',
    choices: {
      onedrive: { label: 'My OneDrive', help: 'Personal, or from work or school.' },
      sharepoint: { label: 'The main SharePoint site', help: 'The first site of your organisation.' },
      search: { label: 'Search for a SharePoint site', help: 'If you know a part of its name.' },
      url: { label: 'A SharePoint site with a name or address that I know' },
      driveid: { label: 'A drive with an id that I know', help: 'For experts.' },
      siteid: { label: 'A SharePoint site with an id that I know', help: 'For experts.' },
      path: { label: 'A path on the SharePoint server', help: 'For experts. An example is /teams/hr.' },
    },
  },
  config_driveid: { title: 'Which drive?', field: 'Id of the drive' },
  config_driveid_fixed: { title: 'What is the id of the drive?', field: 'Id of the drive' },
  config_search_term: { title: 'What is the site called?', help: 'A part of the name is enough.', field: 'Name of the site' },
  config_site: { title: 'Which site?', field: 'Id of the site' },
  config_siteid: { title: 'What is the id of the site?', field: 'Id of the site' },
  config_site_url: {
    title: 'What is the address of the site?',
    help: 'Its name is enough, such as mysite. The whole address begins with https:// and has sharepoint.com in it.',
    field: 'Name or address',
  },
  config_sharepoint_url: { title: 'What is the path of the site?', help: 'It begins with /, for example /teams/hr.', field: 'Path' },
  config_drive_ok: { title: 'Is this the right drive?', quote: true, choices: yesNo('Yes', 'No, choose again') },

  // Google
  config_shared_client_id: {
    title: 'Do you want to use the shared client id of rclone?',
    help: 'Google is switching it off. After that, this connection needs a client id of your own.',
    choices: yesNo('Yes, as long as it works', 'No, I have one of my own'),
  },
  client_id: { title: 'What is your client id?', help: 'You find it in the Google Cloud console, under “Clients”.', field: 'Client ID' },
  client_secret: { title: 'What is the secret of your client id?', help: 'You find it next to the client id.', field: 'Client secret' },
  config_change_team_drive: {
    title: 'Which files?',
    choices: { false: { label: 'My Drive' }, true: { label: 'A shared drive', help: 'You choose it next.' } },
  },
  config_team_drive: { title: 'Which shared drive?', field: 'Id of the shared drive' },
  config_warning: { title: 'Google has a limit here', quote: true, choices: yesNo('Go on', 'Stop') },

  // Zoho
  config_change_root: {
    title: 'Do you want to choose another folder to begin with?',
    choices: yesNo('Yes', 'No, keep the one that I have'),
  },
  config_team_drive_id: { title: 'Which team?', field: 'Id of the team' },
  config_workspace: { title: 'Which team folder?', field: 'Id of the team folder' },

  // Jottacloud
  'jottacloud config_type': {
    title: 'How do you want to sign in?',
    choices: {
      standard: { label: 'With a login token', help: 'You make one in the security settings of your account.' },
      traditional: {
        label: 'In the browser',
        help: 'This also works for services with another name, such as Elkjøp or Telia. Only one program can be signed in this way at a time.',
      },
      legacy: { label: 'With a password', help: 'No service that rclone knows takes this any more.' },
    },
  },
  config_login_token: {
    title: 'What is the login token?',
    help: 'Make a personal login token in the security settings of your account, and paste it here. It works only once.',
    field: 'Login token',
  },
  config_traditional: { title: 'Which service is it?' },
  config_machine_specific: { title: 'Do you want an own API key for this computer?', choices: yesNo('Yes', 'No') },
  config_non_standard: {
    title: 'Which files?',
    choices: {
      false: { label: 'The archive', help: 'This is right for most people.' },
      true: { label: 'Another device or folder', help: 'For example what the program of Jottacloud syncs or backs up.' },
    },
  },
  config_device: { title: 'Which device?', help: 'A name that is not in the list makes a new device.', field: 'Name of the device' },
  config_mountpoint: { title: 'Which folder of the device?', field: 'Name of the folder' },
  config_auth_code: { title: 'Which code did you get?', help: 'It comes with a text message.', field: 'Code', code: true },

  // Several others
  config_username: username,
  config_password: { title: 'What is the password of your account?', help: 'It is only needed to sign in and is not saved.', field: 'Password' },
  config_2fa: {
    title: 'What is the code of your second factor?',
    help: 'Your authenticator app shows it.',
    field: 'Code',
    code: true,
  },
  'iclouddrive config_2fa': {
    title: 'Which code do your Apple devices show?',
    help: 'If you have none at hand, write sms. Then you get a text message.',
    field: 'Code',
    code: true,
  },
  config_2fa_phone: { title: 'Which phone gets the text message?' },
  config_2fa_sms: { title: 'Which code did you get?', quote: true, field: 'Code', code: true },
  config_retry: { title: 'The sign-in did not work. Do you want to try again?', quote: true, choices: yesNo('Yes', 'No') },
  config_refresh: { title: 'Do you want to sign in again?', choices: yesNo('Yes', 'No') },
  consent_to_authorize: { title: 'Do you want to sign in again?', choices: yesNo('Yes', 'No') },
}

export const knownQuestions: readonly string[] = Object.keys(known)

/** The words for a question. One that is not known shows the text of the provider, so a new version of rclone works too. */
export function wordsFor(type: string, question: Question): Words {
  const { name, title, help } = question
  const own = entryOf(known, `${type} ${name}`) ?? entryOf(known, name)
  if (!own) {
    return { title: visibleText(title) || 'The service has a question', help: visibleLines(help), field: 'Answer', choices: {}, code: false }
  }
  const quoted = own.quote ? [title, help].filter(Boolean).map(visibleLines).join('\n') : ''
  return {
    title: own.title,
    help: [own.help, quoted].filter(Boolean).join('\n'),
    field: own.field ?? 'Answer',
    choices: own.choices ?? {},
    code: own.code === true,
  }
}

/** A choice with its words. Two of them with the same name can only be told apart by their value. */
export function labelledChoices({ kind, choices }: Question, words: Words): (Label & { value: string })[] {
  const all = choices.length > 0 || kind !== 'yes_no' ? choices : [choice('true', 'Yes'), choice('false', 'No')]
  const names = all.map(({ value, help }) => help.trim().split('\n', 1)[0] || value)
  return all.map(({ value, help }) => {
    const own = entryOf(words.choices, value)
    if (own) return { value, ...own }
    const [first = '', ...rest] = help.trim().split('\n')
    const twice = names.filter((name) => name === first).length > 1
    const more = [...rest, ...(twice ? [value] : [])].join(' ').trim()
    return { value, label: visibleText(first || value), ...(more && { help: visibleText(more) }) }
  })
}

const choice = (value: string, help: string): Choice => ({ value, help })

/** The key comes from a provider, and every object has something called "constructor". */
const entryOf = <T>(table: Readonly<Partial<Record<string, T>>>, key: string): T | undefined => (Object.hasOwn(table, key) ? table[key] : undefined)

/** Text of a provider with its own line breaks. */
const visibleLines = (text: string) => text.trim().split(/\r?\n/).map(visibleText).join('\n')
