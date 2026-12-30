import { expect, test } from 'vitest'
import { EngineClient } from '../engine/client'
import type { NewDraft } from '../engine/types'
import { FakeEngine } from './engine'

async function open() {
  const fake = new FakeEngine()
  let token: string | null = null
  const client = new EngineClient({ fetch: fake.fetch, token: () => token, prove: async () => {}, onRefused: () => {} })
  token = (await client.signIn({ ticket: fake.ticket() })).token
  return { fake, client }
}

const dropbox: NewDraft = { label: 'A', type: 'dropbox', root: '', options: {} }

test('a provider without questions is saved at once, and one with questions only takes a draft', async () => {
  const { client, fake } = await open()
  const draft = await client.createDraft({ label: 'A', type: 'smb', root: '', options: { host: 'nas.example.com' } })
  expect(draft).toMatchObject({ state: 'done', question: null, sign_in: null })
  expect(fake.connections.at(-1)?.id).toBe(draft.connection)
  await expect(client.createDraft({ label: 'A', type: 'smb', root: '', options: {} })).rejects.toMatchObject({ code: 'option_invalid' })
  await expect(client.createConnection({ label: 'A', type: 'dropbox', root: '', options: {} })).rejects.toMatchObject({ code: 'setup_required' })
})

test('there are at most eight, and only the present step can be answered', async () => {
  const { client, fake } = await open()
  const all = []
  for (let n = 0; n < 8; n++) all.push(await client.createDraft(dropbox))
  await expect(client.createDraft(dropbox)).rejects.toMatchObject({ code: 'in_use' })
  const [first] = all
  if (!first) throw new Error('there is no draft')
  await expect(client.answerDraft(first.id, { step: 1, answer: 'x' })).rejects.toMatchObject({ code: 'changed' })
  await expect(client.retryDraft(first.id, 1)).rejects.toMatchObject({ code: 'changed' })
  fake.drafts.browser(true, 'somebody else')
  expect((await client.draft(first.id)).state).toBe('sign_in')
  await client.deleteDraft(first.id)
  await expect(client.draft(first.id)).rejects.toMatchObject({ code: 'not_found' })
})

test('an answer that is not one of the choices is refused', async () => {
  const { client } = await open()
  const apple = { label: 'A', type: 'iclouddrive', root: '', options: { user: 'me', pass: 'x' } }
  const { id } = await client.createDraft(apple)
  await expect(client.answerDraft(id, { step: 1, answer: '' })).rejects.toMatchObject({ code: 'option_invalid', details: { field: 'answer' } })
  expect((await client.answerDraft(id, { step: 1, answer: 'sms' })).question?.name).toBe('config_2fa_phone')
  await expect(client.answerDraft(id, { step: 2, answer: '3_sms' })).rejects.toMatchObject({ code: 'option_invalid' })
  await client.answerDraft(id, { step: 2, answer: '1_sms' })
  expect(await client.answerDraft(id, { step: 3, answer: '123' })).toMatchObject({ state: 'done' })
})

test('whoever deletes a draft is told that its connection was saved, also if somebody has seen it', async () => {
  const { client, fake } = await open()
  const { id } = await client.createDraft(dropbox)
  fake.drafts.browser(true)
  expect((await client.draft(id)).state).toBe('done')
  for (let n = 0; n < 2; n++) await expect(client.deleteDraft(id)).rejects.toMatchObject({ code: 'changed' })
})

test('a sign-in is saved when somebody looks at it after its end, and never after it was given up', async () => {
  const { client, fake } = await open()
  const saved = () => fake.connections.some(({ label }) => label === dropbox.label)
  const { id } = await client.createDraft(dropbox)
  fake.drafts.browser(true)
  expect(saved()).toBe(false)
  await client.deleteDraft(id)
  expect(saved()).toBe(false)
  await client.createDraft(dropbox)
  fake.drafts.browser(true)
  await client.draft(fake.drafts.ids[0] ?? '')
  expect(saved()).toBe(true)
})

test('one that has failed makes room, but none that somebody can still answer', async () => {
  const { client, fake } = await open()
  const [first] = await Promise.all(Array.from({ length: 8 }, () => client.createDraft(dropbox)))
  fake.drafts.browser(false)
  await client.createDraft(dropbox)
  await expect(client.draft(first?.id ?? '')).rejects.toMatchObject({ code: 'not_found' })
  await expect(client.createDraft(dropbox)).rejects.toMatchObject({ code: 'in_use' })
})

test('a new sign-in takes new secrets and a client id, and another server only with everything that it needs', async () => {
  const { client, fake } = await open()
  const work = fake.connections.find(({ type }) => type === 'onedrive')
  if (!work) throw new Error('there is no OneDrive')
  const again = (options: Record<string, string>) => client.createDraft({ connection: work.id, options, where: work.where })
  const signIn = async (options: Record<string, string>) => {
    const before = { ...work.options }
    const { id } = await again(options)
    expect(work.options).toEqual(before)
    fake.drafts.browser(true)
    await client.draft(id)
  }
  await expect(again({ client_secret: '' })).rejects.toMatchObject({ code: 'option_invalid' })
  await expect(client.changeConnection(work.id, { options: { client_secret: 'x' }, where: work.where })).rejects.toMatchObject({ code: 'setup_required' })
  await expect(client.changeConnection(work.id, { options: { client_id: 'x' } })).rejects.toMatchObject({ code: 'setup_required' })
  await signIn({ client_id: 'mine', client_secret: 'x' })
  expect(work.options).toMatchObject({ client_id: { value: 'mine' }, client_secret: { set: true } })
  // The same id keeps its secret, and another one does not get it.
  await signIn({ client_id: 'mine' })
  expect(work.options).toHaveProperty('client_secret')
  await expect(again({ token_url: 'https://other.example' })).rejects.toMatchObject({ code: 'secrets_required', details: { fields: ['client_secret'] } })
  await signIn({ client_id: 'other' })
  expect(work.options).not.toHaveProperty('client_secret')
})

test('a service that refuses the client id refuses it until there is another one', async () => {
  const { client, fake } = await open()
  const refused = { code: 'remote_auth_failed', details: { field: 'client_id' } }
  const photos = fake.connections.find(({ type }) => type === 'drive')
  if (!photos) throw new Error('there is no Google Drive')
  await expect(client.check(photos.id)).rejects.toMatchObject(refused)
  const { id } = await client.createDraft({ connection: photos.id })
  fake.drafts.browser(true)
  expect(await client.draft(id)).toMatchObject({ state: 'failed', error: refused })
  expect(await client.retryDraft(id, 1)).toMatchObject({ state: 'sign_in' })
  fake.drafts.browser(true)
  expect(await client.draft(id)).toMatchObject({ state: 'failed', error: refused })
  const next = await client.createDraft({ connection: photos.id, options: { client_secret: 'new' }, where: photos.where })
  fake.drafts.browser(true)
  await client.draft(next.id)
  await client.check(photos.id)
})

test('Zoho needs its region and kDrive its drive before the sign-in', async () => {
  const { client } = await open()
  const draft = (type: string, options: Record<string, string>) => client.createDraft({ label: 'A', type, root: '', options })
  await expect(draft('zoho', {})).rejects.toMatchObject({ code: 'option_invalid', details: { field: 'region' } })
  await expect(draft('kdrive', {})).rejects.toMatchObject({ code: 'option_invalid', details: { field: 'drive_id' } })
  expect((await draft('zoho', { region: 'eu' })).state).toBe('sign_in')
  expect((await draft('kdrive', { drive_id: '1234' })).state).toBe('sign_in')
})
