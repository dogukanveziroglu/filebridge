import { expect, test } from 'vitest'
import type { Check, Field, OptionValue } from '../../engine/types'
import { providers } from '../../fake/providers'
import { copyName, firstLine, helpOf, keepsText, labelOf, searchProviders, serverOf, shownValue } from './texts'

test('labels are words, and what they stand for keeps its capitals', () => {
  expect(['pass', 'secret_access_key', 'sse_kms_key_id', 'disable_tls13', '_auth_session'].map(labelOf)).toEqual([
    'Password',
    'Secret access key',
    'SSE KMS key ID',
    'Disable TLS13',
    'Auth session',
  ])
})

const field = (help: string, change: Partial<Field> = {}): Field => ({
  name: 'x',
  kind: 'text',
  help,
  default: '',
  required: false,
  advanced: false,
  class: 'plain',
  only_choices: false,
  ...change,
})

test('the first sentence of a help text is always there, the rest on demand', () => {
  expect(helpOf(field('The site to\nconnect to.\n\nE.g. "example.com".\n'))).toEqual({
    short: 'The site to connect to.',
    more: 'E.g. "example.com".',
  })
  expect(helpOf(field('Port.'))).toEqual({ short: 'Port.', more: '' })
  expect(helpOf(field('Levels:\n- one\n- two'))).toEqual({ short: 'Levels:', more: '- one\n- two' })
  expect(helpOf(field('Client secret\nLeave blank to use the shared one.')).short).toBe('Client secret')
  expect(helpOf(field('Cutoff.', { kind: 'size' })).short).toBe('Cutoff. A size such as 64Mi or 1.5Gi.')
  expect(helpOf(field('Key.', { class: 'file' })).short).toContain('on the computer it runs on')
})

test('nobody is told to leave a field of a saved connection blank, because that keeps the old value', () => {
  const saved = (help: string) => helpOf(field(help), true)
  expect(saved('SSH password, leave blank to use ssh-agent.')).toEqual({ short: 'Your password on the server.', more: '' })
  expect(saved('OAuth Client Secret.\n\nLeave blank normally.')).toEqual({ short: 'OAuth Client Secret.', more: '' })
  expect(saved('Client Secret\nLeave blank to use the shared one, or a service account.\nEnter it here.').more).toBe('Enter it here.')
  expect(saved('Key (Base64). If you leave it blank, it is calculated.').short).toBe('Key (Base64).')
  expect(saved('Password.')).toEqual({ short: 'Password.', more: '' })
})

test('providers are found by what people call them', () => {
  const found = (search: string) => searchProviders(providers, search).map((each) => each.type)
  expect(found('ssh')).toEqual(['sftp', 'ssh'])
  expect(found('jump server')).toEqual(['ssh'])
  expect(found('nextcloud')).toEqual(['webdav'])
  expect(found('MinIO')).toEqual(['s3'])
  expect(found('google drive')[0]).toBe('drive')
  // Three of the common ones can be on a NAS, and the first of them is offered first.
  expect(found('nas').slice(0, 3)).toEqual(['sftp', 'webdav', 'smb'])
  expect(found('undefined')).toEqual([])
})

test('the address says who and where', () => {
  const server = (values: Record<string, string>) => {
    const options: Record<string, OptionValue> = {}
    for (const [name, value] of Object.entries(values)) options[name] = { value }
    return serverOf({ options })
  }
  expect(server({ host: '192.0.2.10', user: 'backup', port: '2222' })).toBe('backup@192.0.2.10:2222')
  expect(server({ host: 'nas.example.com' })).toBe('nas.example.com')
  expect(server({ host: '2001:db8::1', port: '22' })).toBe('[2001:db8::1]:22')
  expect(server({ host: '[2001:db8::1]', port: '22' })).toBe('[2001:db8::1]:22') // as an address or another program writes it
  expect(server({ url: 'https://cloud.example.com/dav', user: 'team', vendor: 'nextcloud' })).toBe('https://cloud.example.com/dav')
  expect(server({ provider: 'AWS', region: 'eu-central-1' })).toBe('AWS')
  expect(server({ provider: 'Minio', endpoint: 's3.example.com' })).toBe('s3.example.com')
  expect(server({ email: 'me@example.com' })).toBe('me@example.com')
  expect(serverOf({ options: { token: { set: true } } })).toBe('')
})

test('a secret is only said to be there', () => {
  expect(shownValue({ set: true })).toBe('Saved, not shown')
  expect(shownValue({ value: '22' })).toBe('22')
  expect(shownValue({ value: 'https://me@example.com', set: true })).toMatch(/^https:\/\/me@example\.com \(the password/)
  expect(shownValue({})).toBe('Not set')
})

test('how a connection keeps what is deleted, and nothing where the trash says it', () => {
  const text = (trash: Check['trash'], days: number | null = null) => keepsText({ trash, days })
  expect(text('copy')).not.toContain('rules')
  expect(text('copy', 7)).toMatch(/it can charge for it\. The rules of the bucket delete what is there after 7 days\.$/)
  expect([text(''), text('folder', 0)]).toEqual([null, null])
  expect(text('versions', 1)).toBe('The bucket itself keeps what is deleted for 1 day.')
  expect(text('versions', 0)).toBe('The bucket itself keeps what is deleted, until you delete it for good.')
  expect(text('versions')).toContain('nobody could read them (s3:GetLifecycleConfiguration)')
  expect(text('copy')).toContain('it copies every file for that')
  expect(text('none')).toBe('filebridge can neither delete nor rename anything there.')
})

test('the list shows the first line of a note, and never very much of it', () => {
  expect(firstLine('')).toBe('')
  expect(firstLine('\n  \nIn the cellar  \nThe password of the door is')).toBe('In the cellar')
  expect(firstLine('🎞'.repeat(200))).toBe('🎞'.repeat(200))
  expect(firstLine('🎞'.repeat(201))).toBe(`${'🎞'.repeat(200)}…`)
})

test('a second connection gets a free name', () => {
  expect(copyName('NAS', ['NAS'])).toBe('NAS 2')
  expect(copyName('NAS', ['NAS', 'NAS 2', 'NAS 3'])).toBe('NAS 4')
  expect(copyName('NAS 2', ['NAS', 'NAS 2'])).toBe('NAS 3')
  // A number that belongs to the name.
  expect(copyName('Backup 2024', ['Backup 2024'])).toBe('Backup 2024 2')
  // No name can be longer than 100 characters.
  expect(copyName('a'.repeat(100), ['a'.repeat(100)])).toBe(`${'a'.repeat(98)} 2`)
})
