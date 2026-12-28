import { expect, test, vi } from 'vitest'
import { askingTypes } from '../../engine/signin'
import type { Question } from '../../engine/types'
import { knownQuestions, labelledChoices, wordsFor } from './questions'
import goMod from '../../../../go.mod?raw'

const question = (name: string, change: Partial<Question> = {}): Question => ({
  name,
  kind: 'text',
  title: '',
  help: '',
  default: '',
  required: true,
  secret: false,
  only_choices: false,
  choices: [],
  ...change,
})

test('the same name means something else at another provider', () => {
  expect(wordsFor('onedrive', question('config_type')).title).toBe('Which files?')
  expect(wordsFor('jottacloud', question('config_type')).title).toBe('How do you want to sign in?')
  expect(wordsFor('iclouddrive', question('config_2fa')).help).toContain('sms')
  expect(wordsFor('internxt', question('config_2fa')).help).not.toContain('sms')
})

test('what only the service knows stays in the text, and nothing in it can hide', () => {
  const sms = question('config_2fa_sms', { title: 'Enter the verification code sent to •••• 12' })
  expect(wordsFor('iclouddrive', sms)).toMatchObject({ title: 'Which code did you get?', help: 'Enter the verification code sent to •••• 12', code: true })
  const unknown = question('config_new', { title: 'A\u202eB', help: 'one\ntwo\u202e' })
  expect(wordsFor('dropbox', unknown)).toEqual({
    title: 'A\\u202eB',
    help: 'one\ntwo\\u202e',
    field: 'Answer',
    choices: {},
    code: false,
  })
  expect(wordsFor('dropbox', question('config_new')).title).toBe('The service has a question')
})

test('choices have our words, or the first line of the service', () => {
  const labels = (type: string, asked: Question) => labelledChoices(asked, wordsFor(type, asked))
  const choices = [
    { value: 'a1', help: 'Photos' },
    { value: 'a2', help: 'Photos' },
    { value: 'a3', help: 'Videos\nOnly the new ones.' },
    { value: 'a4\u202e', help: '' },
    { value: 'a5', help: 'gpj\u202e.exe' },
  ]
  expect(labels('zoho', question('config_workspace', { kind: 'choice', choices }))).toEqual([
    { value: 'a1', label: 'Photos', help: 'a1' },
    { value: 'a2', label: 'Photos', help: 'a2' },
    { value: 'a3', label: 'Videos', help: 'Only the new ones.' },
    { value: 'a4\u202e', label: 'a4\\u202e' },
    { value: 'a5', label: 'gpj\\u202e.exe' },
  ])
  const drive = question('config_change_team_drive', { kind: 'yes_no', choices: [{ value: 'true', help: 'Yes' }, { value: 'false', help: 'No' }] })
  expect(labels('drive', drive).map(({ label }) => label)).toEqual(['A shared drive', 'My Drive'])
  // An answer to "yes_no" is always one of the two, also if the engine sends no choices.
  expect(labels('x', question('config_new', { kind: 'yes_no' })).map(({ value }) => value)).toEqual(['true', 'false'])
})

// The engine answers these by itself, or does the sign-in in another way than rclone.
const notAsked = ['config_is_local', 'config_refresh_token', 'config_token', 'config_verification_code']

interface Files {
  existsSync: (path: string) => boolean
  readdirSync: (path: string, options: { recursive: true; encoding: 'utf8' }) => string[]
  readFileSync: (path: string, encoding: 'utf8') => string
}
interface Process {
  env: Record<string, string | undefined>
}
const files = await vi.importActual<Files>('node:fs')
const { env } = await vi.importActual<Process>('node:process')
const cache = env['GOMODCACHE'] ?? `${env['GOPATH'] ?? `${env['HOME']}/go`}/pkg/mod`
const version = /github\.com\/rclone\/rclone (v\S+)/.exec(goMod)?.[1]
const rclone = `${cache}/github.com/rclone/rclone@${version}`

// It needs the source of rclone, which is there wherever the engine was built.
test.skipIf(!files.existsSync(rclone))('there are words for every question of rclone, and for no other', () => {
  const constants: Record<string, string> = { 'config.ConfigClientID': 'client_id', 'config.ConfigClientSecret': 'client_secret' }
  const read = (folder: string) =>
    files
      .readdirSync(`${rclone}/${folder}`, { recursive: true, encoding: 'utf8' })
      .filter((name) => name.endsWith('.go') && !name.endsWith('_test.go'))
      .map((name) => files.readFileSync(`${rclone}/${folder}/${name}`, 'utf8'))
  const asks = /fs\.Config(?:Input\w*|Password|Confirm|Choose\w*)\((?:newState\("[^"]*"\)|[^,()]+), (?:true, |false, )?("\w+"|config\.\w+),/g
  const sources = [...read('backend'), ...read('lib/oauthutil')]
  const asked = new Set(sources.flatMap((source) => [...source.matchAll(asks)].map(([, name = '']) => constants[name] ?? name.slice(1, -1))))
  const ours = new Set([...knownQuestions.map((name) => name.split(' ').at(-1) ?? ''), ...notAsked])
  expect([...ours].toSorted()).toEqual([...asked].toSorted())

  // The choices that are always the same.
  for (const type of ['onedrive', 'jottacloud']) {
    const [, list = ''] = /"config_type", [\s\S]*?\{\{([\s\S]*?)\}\}\)/.exec(read(`backend/${type}`).join('\n')) ?? []
    const values = [...list.matchAll(/Value: +"(\w+)"/g)].map(([, value = '']) => value)
    expect(values.length).toBeGreaterThan(2)
    expect(Object.keys(wordsFor(type, question('config_type')).choices).toSorted()).toEqual(values.toSorted())
  }

  // Every provider with questions, but for those that never ask in the end.
  const neverAsk = ['s3', 'storj', 'tardigrade']
  const types = sources.flatMap((source) => {
    const info = /fs\.Register(?:Info)?\(&fs\.RegInfo\{([\s\S]*?)\n\t\}\)|&fs\.RegInfo\{([\s\S]*?)\n\t\}/.exec(source)
    const text = info?.[1] ?? info?.[2] ?? ''
    const name = /^\t\tName: +"([^"]+)"/m.exec(text)?.[1]
    return name !== undefined && /^\t\tConfig: +(?! |nil)/m.test(text) ? [name] : []
  })
  expect(types.filter((type) => !neverAsk.includes(type)).toSorted()).toEqual([...askingTypes].toSorted())
})

test('a value with the name of something that every object has is like any other', () => {
  const asked = question('config_drive', { kind: 'choice', choices: ['constructor', 'toString', '__proto__'].map((value) => ({ value, help: `The ${value}` })) })
  expect(labelledChoices(asked, wordsFor('onedrive', asked)).map(({ label }) => label)).toEqual(['The constructor', 'The toString', 'The __proto__'])
  expect(wordsFor('onedrive', question('constructor', { title: 'Which one?' })).title).toBe('Which one?')
})
