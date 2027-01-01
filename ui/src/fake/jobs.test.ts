import { expect, test } from 'vitest'
import type { NewJob, Run } from '../engine/types'
import { FakeEngine } from './engine'
import { newJob, newRun } from './jobs'
import { type FakeFolder, file, find, folder } from './tree'

const asked: NewJob = {
  name: 'Photos',
  a: { connection: 'local', path: 'Photos' },
  b: { connection: 'c_k3v7m2q9ab4x', path: 'backup' },
  mode: 'mirror',
  leave_out: [],
  with_system_files: false,
  keep_both: false,
  may_delete: null,
  schedule: null,
  keep: null,
}

function world(a: Parameters<typeof folder>[0], b: Parameters<typeof folder>[0]) {
  const fake = new FakeEngine()
  const tree = (id: string) => fake.connections.find((each) => each.id === id)?.tree as FakeFolder
  const [sideA, sideB] = [folder(a), folder(b)]
  tree('local').children.set('Photos', sideA)
  tree(asked.b.connection).children.set('backup', sideB)
  return { fake, a: sideA, b: sideB, tree }
}

const groups = ({ groups: all }: Run) => all.map(({ group, to, files, undone }) => `${group} ${to} ${files}/${undone}`)

test('a new job has never run, and a new run has read nothing', () => {
  const now = new Date('2026-12-31T04:00:00Z')
  const job = newJob('j_1', asked, now)
  expect(job).toMatchObject({ name: 'Photos', seen: false, last_run: null, created_at: '2026-12-31T04:00:00.000Z' })
  expect(newRun('r_1', job, 'person', now)).toMatchObject({ rows: [], shown: { state: 'looking', result: '', look: { folders: 0 } } })
})

test('a mirror copies, replaces and deletes what the plan says, and the next plan is empty', () => {
  const [old, same] = [file(5, 100), file(7, 50)]
  const { fake, b } = world({ 'a.txt': file(3, 1), 'b.txt': file(6, 1), 'c.txt': same, sub: folder({ 'd.txt': file(9, 2) }) }, { 'b.txt': old, 'c.txt': same, 'x.txt': file(1, 3), gone: folder({ 'y.txt': file(2, 3) }) })
  const job = fake.jobs.add(asked)
  const plan = fake.jobs.finish(fake.jobs.compare(job.id).id)
  expect(plan.state).toBe('ready')
  expect(groups(plan)).toEqual(['new b 2/0', 'changed b 1/0', 'only_there b 2/0'])
  expect(plan.look.equal).toBe(1)
  fake.jobs.startNow(plan.id)
  const end = fake.jobs.finish(plan.id)
  expect(end).toMatchObject({ state: 'ended', result: 'done', steps: { failed: 0 } })
  expect([...b.children.keys()].filter((name) => !name.startsWith('.')).toSorted()).toEqual(['a.txt', 'b.txt', 'c.txt', 'sub'])
  expect(fake.trash.page({ run: plan.id, replaced: false }, null).entries.map(({ path }) => path).toSorted()).toEqual(['backup/gone', 'backup/x.txt'])
  expect(fake.jobs.finish(fake.jobs.compare(job.id).id)).toMatchObject({ state: 'ended', result: 'done', groups: [] })
  expect(find(b, 'sub/d.txt')).toMatchObject({ size: 9 })
})

/** What the engine answers to a request about jobs. */
async function ask(fake: FakeEngine, route: string, body?: object): Promise<{ status: number; body: Record<string, never> }> {
  const [method = '', path = ''] = route.split(' ')
  const session = await (await fake.fetch('/v1/ui/session', { method: 'POST', body: JSON.stringify({ ticket: fake.ticket() }) })).json()
  const answer = await fake.fetch(`/v1${path}`, { method, headers: { Authorization: `Bearer ${session.token}` }, ...(body && { body: JSON.stringify(body) }) })
  return { status: answer.status, body: await answer.json().catch(() => ({})) }
}
const refusal = async (...request: Parameters<typeof ask>) => {
  const { status, body } = await ask(...request)
  const { error } = body as unknown as { error?: { code: string; message: string; details?: object } }
  return { status, ...error }
}

test('it refuses what the engine refuses, with the field', async () => {
  const { fake } = world({}, {})
  const wrong = async (change: Partial<NewJob>) => refusal(fake, 'POST /jobs', { ...asked, ...change })
  expect(await wrong({ mode: 'both' })).toMatchObject({ code: 'bad_request', details: { field: 'mode' } })
  expect(await wrong({ schedule: { every: 60 } })).toMatchObject({ details: { field: 'schedule' } })
  expect(await wrong({ keep: { days: 30, versions: 3 } })).toMatchObject({ details: { field: 'keep' } })
  expect(await wrong({ keep_both: true })).toMatchObject({ details: { field: 'keep_both' } })
  expect(await wrong({ may_delete: 0 })).toMatchObject({ details: { field: 'may_delete' } })
  expect(await wrong({ leave_out: ['ok', 'a//b'] })).toMatchObject({ details: { field: 'leave_out', line: 2 } })
  expect(await wrong({ name: ' x' })).toMatchObject({ details: { field: 'name' } })
  expect(await wrong({ b: asked.a })).toMatchObject({ code: 'bad_request', details: { field: 'b' } })
  expect(await wrong({ b: { ...asked.a, path: 'Photos/2019' } })).toMatchObject({ details: { field: 'b' }, message: '“Photos” and “2019” are the same folder, or one is inside of the other' })
  expect(await wrong({ b: { connection: 'c_j5v8w2n4t6yk', path: '' } })).toMatchObject({ details: { field: 'b' } })
  fake.jobs.add(asked)
  expect(await wrong({ name: 'PHOTOS' })).toMatchObject({ code: 'exists', details: { field: 'name' } })
})

test('a plan is begun only by whoever has seen it, and has answered each brake that it has', async () => {
  const many = Object.fromEntries(Array.from({ length: 30 }, (_, n) => [`${n}`, file(n, 9)]))
  const { fake } = world({ 'a.txt': file(1, 1) }, many)
  const job = fake.jobs.add(asked)
  const { id } = fake.jobs.finish(fake.jobs.compare(job.id).id)
  const seen = `${id}.0`
  const start = (body: object) => refusal(fake, `POST /runs/${id}/start`, body)
  expect(await start({})).toMatchObject({ code: 'bad_request', details: { field: 'seen' } })
  expect(await start({ seen: `${id}.7` })).toMatchObject({ code: 'changed' })
  expect(await start({ seen })).toMatchObject({ status: 409, code: 'needs_answer', details: { brakes: [{ kind: 'many_deleted', files: 30, of: 30 }] } })
  expect(await start({ seen, accept: ['empty'] })).toMatchObject({ code: 'bad_request', details: { field: 'accept' } })
  expect(await start({ seen, accept: ['many_deleted'], hold: ['many_deleted'] })).toMatchObject({ details: { field: 'hold' } })
  expect(await ask(fake, `POST /runs/${id}/start`, { seen, hold: ['many_deleted'] })).toMatchObject({ status: 200, body: { state: 'working', groups: [{ group: 'new', undone: 0 }, { group: 'only_there', undone: 30 }], steps: { total: 31 } } })
  expect(await refusal(fake, `POST /jobs/${job.id}/compare`, { unseen: false })).toMatchObject({ code: 'in_use', details: { run: id } })
  expect(await refusal(fake, `PATCH /jobs/${job.id}`, { mode: 'copy' })).toMatchObject({ code: 'in_use' })
  expect(await refusal(fake, `DELETE /jobs/${job.id}`)).toMatchObject({ code: 'in_use' })
  expect(fake.jobs.finish(id)).toMatchObject({ result: 'needs_you' })
})

test('a choice is one that the entry has, and one for a folder is for all that is in it', async () => {
  const { fake } = world({}, { old: folder({ 'x.txt': file(1, 1), 'y.txt': file(2, 1) }), 'z.txt': file(3, 1) })
  const { id } = fake.jobs.finish(fake.jobs.compare(fake.jobs.add(asked).id).id)
  const rows = async () => ((await ask(fake, `GET /runs/${id}/entries`)).body as unknown as { entries: { id: string; path: string; step: string; choice: string; files: number }[] }).entries
  const [first] = await rows()
  expect(first).toMatchObject({ path: 'old', step: 'delete', files: 2 })
  const choose = (body: object) => refusal(fake, `POST /runs/${id}/choose`, body)
  expect(await choose({ ids: [first?.id] })).toMatchObject({ code: 'bad_request', details: { field: 'choice' } })
  expect(await choose({ ids: [first?.id], choice: 'never' })).toMatchObject({ code: 'bad_request', details: { field: 'choice' } })
  expect(await choose({ ids: ['e_0'], choice: 'do' })).toMatchObject({ details: { field: 'ids' } })
  expect(await choose({ choice: 'do' })).toMatchObject({ code: 'bad_request' })
  await choose({ ids: [first?.id], choice: 'leave' })
  expect((await rows()).map(({ path, choice }) => `${path} ${choice}`)).toEqual(['old leave', 'z.txt do', 'old/x.txt leave', 'old/y.txt leave'])
  await choose({ ids: [first?.id], choice: 'do' })
  expect((await rows()).every(({ choice }) => choice === 'do')).toBe(true)
  expect(await refusal(fake, `GET /runs/${id}/entries?group=nothing`)).toMatchObject({ code: 'bad_request', details: { field: 'group' } })
})

test('a file that got another name is renamed there, and is no new copy', () => {
  const [x, y] = [file(500, 3), file(700, 4)]
  const { fake, a, b } = world({ 'x.jpg': x, 'y.jpg': y }, { 'x.jpg': x, 'y.jpg': y })
  const job = fake.jobs.add({ ...asked, mode: 'copy' })
  fake.jobs.finish(fake.jobs.compare(job.id).id)
  a.children.delete('x.jpg')
  a.children.set('x 2.jpg', x)
  const plan = fake.jobs.finish(fake.jobs.compare(job.id).id)
  expect(groups(plan)).toEqual(['moved b 1/0'])
  fake.jobs.startNow(plan.id)
  fake.jobs.finish(plan.id)
  expect([...b.children.keys()].toSorted()).toEqual(['x 2.jpg', 'y.jpg'])
})

test('what somebody has left as it is does not come up again, until it changes or somebody asks', () => {
  const { fake, b } = world({ 'a.txt': file(1, 1) }, { 'x.txt': file(1, 9) })
  const job = fake.jobs.add(asked)
  const again = () => groups(fake.jobs.finish(fake.jobs.compare(job.id).id))
  again()
  const run = fake.jobs.runs.at(-1)
  const leave = run?.rows.find(({ shown }) => shown.path === 'x.txt')
  if (!run || !leave) throw new Error('no such row')
  leave.shown.choice = 'leave'
  leave.shown.step = 'none'
  fake.jobs.startNow(run.shown.id)
  fake.jobs.finish(run.shown.id)
  expect(again()).toEqual([])
  b.children.set('x.txt', file(2, 0))
  expect(again()).toEqual(['only_there b 1/0'])
})

test('patterns leave out names, folders and single places, and count what they have left out', () => {
  const { fake } = world({ 'a.tmp': file(1, 1), sub: folder({ 'B.TMP': file(1, 1), cache: folder({ x: file(1, 1) }), 'k.txt': file(1, 1) }), docs: folder({ drafts: file(1, 1) }), cache: file(3, 1) }, {})
  const job = fake.jobs.add({ ...asked, leave_out: ['*.tmp', 'cache/', '/docs/drafts', 's?b/k*'] })
  const plan = fake.jobs.finish(fake.jobs.compare(job.id).id)
  expect(plan.look.left_out).toEqual([{ pattern: '*.tmp', names: 2 }, { pattern: 'cache/', names: 1 }, { pattern: '/docs/drafts', names: 1 }, { pattern: 's?b/k*', names: 1 }])
  expect(groups(plan)).toEqual(['new b 1/0'])
})
