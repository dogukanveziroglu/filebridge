import type { Choice, Draft, DraftAddress, DraftAnswer, ErrorPayload, NewDraft, Question } from '../engine/types'
import { isOn, usesBrowser } from '../engine/signin'
import { toHex } from '../lib/hex'
import { Failure, payload } from './fail'

const minutes = 60_000
const returnsTo = 'http://localhost:53682/'

/** What a provider wants next: the page in the browser, or the answer to a question. */
export type Ask = 'sign_in' | (Partial<Question> & { name: string; title: string; note?: string })

/** The questions of a provider. It gets the answers, and returns what is saved besides the options of the form. A `note` stays with the draft. */
export type Script = Generator<Ask, Record<string, string>, string>

interface Open {
  draft: Draft
  /** With what the user has entered. */
  body: NewDraft
  script: Script
  ask: Ask | undefined
  /** Of the address that is out. */
  state: string
  /** Nobody has looked at it since the browser has brought the answer, and before that nothing is saved. */
  isUnseen?: boolean
  /** Saves it. Set while it waits for a look. */
  save?: (() => void) | undefined
}

export interface Saves {
  /** Refuses what the engine would refuse at once. */
  check: (body: NewDraft) => void
  save: (body: NewDraft, extra: Record<string, string>) => string
  /** What the service says about the client id of a new sign-in, if it does not take it. */
  refuses: (body: NewDraft) => ErrorPayload | undefined
  /** A connection has a new sign-in. */
  renew: (body: NewDraft) => void
  /** The connection that signs in again, with the new options. */
  saved: (body: NewDraft) => { type: string; label: string; options: Record<string, string> }
}

/** Setting up connections step by step. A person at the page of the service is played by `browser`. */
export class FakeDrafts {
  /** Milliseconds for what the engine asks the service. */
  pause = 0
  /** Another program has the port for the way back from the browser. */
  portTaken = false
  /** The page of the service. */
  page = 'http://127.0.0.1/fake-sign-in'
  readonly scripts: Record<string, (options: Record<string, string>) => Script> = { ...scripts }
  private readonly open = new Map<string, Open>()
  private readonly saves: Saves

  constructor(saves: Saves) {
    this.saves = saves
  }

  create(body: NewDraft): Draft {
    const again = body.connection
    if (again === undefined) this.saves.check(body)
    const { type, label, options } =
      again === undefined ? { type: body.type ?? '', label: body.label ?? '', options: body.options ?? {} } : this.saves.saved(body)
    if (this.open.size >= 8) {
      const over = [...this.open.values()].find(({ draft }) => draft.state === 'done' || draft.state === 'failed')
      if (!over) throw new Failure('in_use', '8 connections are being set up already; finish or cancel one of them')
      this.open.delete(over.draft.id)
    }
    const script = again !== undefined && usesBrowser(type) ? renew(options) : this.scripts[type]?.(options)
    const draft: Draft = {
      id: `d_${toHex(crypto.getRandomValues(new Uint8Array(6)))}`,
      state: 'working',
      step: 0,
      type,
      label,
      connection: again ?? null,
      question: null,
      sign_in: null,
      note: '',
      error: null,
      expires_at: '',
    }
    const open: Open = { draft, body, script: script ?? seafile({}), ask: undefined, state: '' }
    this.open.set(draft.id, open)
    this.next(open, '', 0)
    return shown(open)
  }

  get(id: string): Draft {
    const open = this.find(id)
    open.save?.()
    return shown(open)
  }

  answer(id: string, { step, answer }: DraftAnswer): Draft {
    const open = this.find(id, step, 'question')
    const { question } = open.draft
    if (question?.required && answer === '') throw new Failure('option_invalid', 'an answer is needed', { field: 'answer' })
    if (question?.only_choices && !question.choices.some(({ value }) => value === answer)) {
      throw new Failure('option_invalid', 'this is not one of the choices', { field: 'answer' })
    }
    this.next(open, answer)
    return shown(open)
  }

  paste(id: string, { step, address }: DraftAddress): Draft {
    const open = this.find(id, step, 'sign_in')
    const given = URL.parse(address)?.searchParams
    if (!address.startsWith(returnsTo) || given?.get('state') !== open.state) {
      throw new Failure('bad_request', 'this is not the address of this sign-in; copy it again', { field: 'address' })
    }
    if (given.has('code')) this.next(open, '')
    else this.fail(open, payload('remote_auth_failed', 'the user said no'))
    return shown(open)
  }

  retry(id: string, step: number): Draft {
    const open = this.find(id, step, 'failed')
    this.put(open)
    return shown(open)
  }

  remove(id: string): void {
    const { draft } = this.find(id)
    // It stays, so that the next try gets the same answer: this one can get lost.
    if (draft.state === 'done') throw new Failure('changed', 'the connection was saved a moment ago')
    this.open.delete(id)
  }

  /** What a person does at the page of the service. Without a state, it is that of the only sign-in. */
  browser(yes: boolean, state?: string): void {
    const waiting = [...this.open.values()].filter(({ draft }) => draft.state === 'sign_in')
    const open = state === undefined ? waiting[0] : waiting.find((each) => each.state === state)
    if (!open) return // as the real one, it ignores who does not know the state
    open.isUnseen = true
    if (yes) this.next(open, '')
    else this.fail(open, payload('remote_auth_failed', 'the user said no'))
  }

  /** The address at which the browser ends. */
  lastAddress(state = [...this.open.values()].at(-1)?.state ?? ''): string {
    return `${returnsTo}?code=fake&state=${state}`
  }

  /** Lets the time for an answer run out. */
  expire(): void {
    for (const open of this.open.values()) this.fail(open, payload('remote_timeout', 'nobody has answered for 15 minutes'))
  }

  /** The page of the service sends everybody back because it is too busy. */
  busy(): void {
    for (const open of this.open.values()) this.fail(open, payload('remote_unreachable', 'the service has no time at the moment; try again'))
  }

  /** What is left of them when the engine starts again. */
  forget(): void {
    this.open.clear()
  }

  /** Those that are open, the oldest first. */
  get ids(): string[] {
    return [...this.open.keys()]
  }

  private find(id: string, step?: number, state?: Draft['state']): Open {
    const open = this.open.get(id)
    if (!open) throw new Failure('not_found', 'there is no such sign-in, or it is over')
    if (step !== undefined && (step !== open.draft.step || state !== open.draft.state)) {
      throw new Failure('changed', 'this step is over')
    }
    open.isUnseen = false
    return open
  }

  private next(open: Open, answer: string, pause = this.pause): void {
    const go = () => {
      const refused = open.ask === 'sign_in' ? this.saves.refuses(open.body) : undefined
      if (refused) return this.fail(open, refused)
      const { value, done } = open.script.next(answer)
      if (done) {
        const { note = '', ...extra } = value
        const save = () => {
          open.save = undefined
          if (open.draft.connection === null) open.draft.connection = this.saves.save(open.body, extra)
          else this.saves.renew(open.body)
          Object.assign(open.draft, { ...empty, state: 'done', note })
        }
        if (!open.isUnseen) return save()
        open.save = save
        Object.assign(open.draft, { ...empty, state: 'working' })
      } else {
        open.ask = value
        this.put(open)
      }
    }
    if (pause === 0) return go()
    Object.assign(open.draft, { ...empty, state: 'working' })
    setTimeout(() => {
      if (this.open.get(open.draft.id) === open) go()
    }, pause)
  }

  /** Asks what is to be asked, or once more. */
  private put(open: Open): void {
    const { draft, ask } = open
    draft.step++
    draft.expires_at = new Date(Date.now() + 15 * minutes).toISOString()
    if (ask === undefined) return
    if (ask !== 'sign_in') {
      const { note = '', ...question } = ask
      Object.assign(draft, { ...empty, state: 'question', note, question: { ...plain, ...question } })
      return
    }
    if (this.portTaken) return this.fail(open, payload('in_use', portText))
    open.state = toHex(crypto.getRandomValues(new Uint8Array(16)))
    const url = `${this.page}?${new URLSearchParams({ service: draft.type, state: open.state })}`
    const own = ['auth_url', 'token_url'].map((name) => open.body.options?.[name]).filter((address) => address !== undefined)
    const page = {
      url,
      host: hosts[draft.type] ?? 'login.example.com',
      returns_to: returnsTo,
      own_servers: [...new Set(own.map((address) => new URL(address).host))],
    }
    Object.assign(draft, { ...empty, state: 'sign_in', sign_in: page })
  }

  private fail({ draft }: Open, error: ErrorPayload): void {
    Object.assign(draft, { ...empty, state: 'failed', error })
  }
}

const portText = 'the port 53682 is in use by another program, for example by rclone; end it and try again'
const empty = { question: null, sign_in: null, note: '', error: null } as const
const plain: Omit<Question, 'name' | 'title'> = {
  kind: 'text',
  help: '',
  default: '',
  required: true,
  secret: false,
  only_choices: false,
  choices: [],
}
const hosts: Record<string, string> = {
  onedrive: 'login.microsoftonline.com',
  drive: 'accounts.google.com',
  'google photos': 'accounts.google.com',
  dropbox: 'www.dropbox.com',
}

const shown = ({ draft }: Open): Draft => structuredClone(draft)

function choose(name: string, title: string, choices: Record<string, string>, more: Partial<Question> = {}): Ask {
  const list = Object.entries(choices).map(([value, help]): Choice => ({ value, help }))
  return { name, title, kind: 'choice', choices: list, default: list[0]?.value ?? '', ...more }
}

function confirm(name: string, title: string, yes: boolean, help = ''): Ask {
  const choices = [{ value: 'true', help: 'Yes' }, { value: 'false', help: 'No' }]
  return { name, title, help, kind: 'yes_no', default: String(yes), only_choices: true, choices }
}

function* signIn(): Script {
  yield 'sign_in'
  return { token: 'fake' }
}

/** A new sign-in ends after the page of the service, and the key of a service account needs none. */
function* renew(options: Record<string, string>): Script {
  if (!options['service_account_credentials']) yield 'sign_in'
  return {}
}

function* oneDrive(): Script {
  yield 'sign_in'
  let note = ''
  for (;;) {
    const kind = yield {
      ...(choose(
        'config_type',
        'Type of connection',
        {
          onedrive: 'OneDrive Personal or Business',
          sharepoint: 'Root Sharepoint site',
          url: 'Sharepoint site name or URL\nE.g. mysite or https://contoso.sharepoint.com/sites/mysite',
          search: 'Search for a Sharepoint site',
          driveid: 'Type in driveID (advanced)',
          siteid: 'Type in SiteID (advanced)',
          path: 'Sharepoint server-relative path (advanced)\nE.g. /teams/hr',
        },
        { only_choices: true },
      ) as Exclude<Ask, 'sign_in'>),
      note,
    }
    note = ''
    if (kind === 'search') {
      const words = yield { name: 'config_search_term', title: 'Search term' }
      if (!'marketing'.includes(words.toLowerCase())) {
        note = `search for "${words}" returned no results`
        continue
      }
      yield choose('config_site', 'Select the Site you want to use', {
        'contoso.example,1,a': 'Marketing (https://contoso.example/sites/marketing)',
        'contoso.example,2,b': 'Marketing archive (https://contoso.example/sites/marketing-archive)',
      })
    }
    const lines: Record<string, [name: string, title: string]> = {
      url: ['config_site_url', 'Site URL'],
      driveid: ['config_driveid_fixed', 'Drive ID'],
      siteid: ['config_siteid', 'Site ID'],
      path: ['config_sharepoint_url', 'Server-relative URL'],
    }
    const line = lines[kind]
    if (line) yield { name: line[0], title: line[1] }
    const drive = yield choose('config_driveid', 'Select drive you want to use', {
      'b!fake-1': 'Documents (business)',
      'b!fake-2': 'Documents (business)',
      'b!fake-3': 'Pictures (business)',
    })
    return { token: 'fake', drive_id: drive, drive_type: 'business' }
  }
}

function* googleDrive(options: Record<string, string>): Script {
  const own: Record<string, string> = {}
  if (options['service_account_file']) return {}
  if (!options['client_id']) {
    const shared = yield confirm('config_shared_client_id', "rclone's shared Google Drive client_id is being retired", false)
    if (shared === 'false') {
      own['client_id'] = yield { name: 'client_id', title: 'Google Application Client Id' }
      own['client_secret'] = yield { name: 'client_secret', title: 'Google Application Client Secret', secret: true }
    }
  }
  yield 'sign_in'
  const team = yield confirm('config_change_team_drive', 'Configure this as a Shared Drive (Team Drive)?', false)
  if (team === 'false') return { ...own, token: 'fake' }
  const id = yield choose('config_team_drive', 'Shared Drive', { '0AFake1': 'Accounting', '0AFake2': 'Projects 2026' })
  return { ...own, token: 'fake', team_drive: id }
}

/** The first code is always wrong. Without the second factor there is no question. */
function* seafile(options: Record<string, string>): Script {
  if (!isOn(options['2fa'])) return {}
  if (!options['pass']) yield { name: 'config_password', title: 'Two-factor authentication: please enter your password', secret: true }
  for (let first = true; ; first = false) {
    yield { name: 'config_2fa', title: 'Two-factor authentication: please enter your 2FA code', secret: true }
    if (!first) return { auth_token: 'fake' }
    const again = yield confirm('config_retry', 'Authentication failed: 400 Bad Request', true, 'Try Again?')
    if (again === 'false') return {}
  }
}

function* iCloud(): Script {
  const code = yield {
    name: 'config_2fa',
    title: "Two-factor authentication: enter your 2FA code or type 'sms' for a text message",
    secret: true,
  }
  if (code.toLowerCase() === 'sms') {
    yield choose('config_2fa_phone', 'Select phone number for SMS verification', { '1_sms': '•••• 12', '2_sms': '•••• 34' }, { only_choices: true })
    yield { name: 'config_2fa_sms', title: 'Enter the verification code sent to •••• 12', secret: true }
  }
  return { trust_token: 'fake' }
}

const scripts: Record<string, (options: Record<string, string>) => Script> = {
  onedrive: oneDrive,
  drive: googleDrive,
  seafile,
  iclouddrive: iCloud,
  ...Object.fromEntries(
    ['box', 'dropbox', 'google photos', 'hidrive', 'huaweidrive', 'kdrive', 'pcloud', 'premiumizeme', 'putio', 'sharefile', 'yandex', 'zoho'].map(
      (type) => [type, signIn],
    ),
  ),
}
