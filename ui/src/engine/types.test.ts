import { expect, test } from 'vitest'
import ours from './types.ts?raw'

// Compares types.ts with internal/wire, which is the contract. A field or a code that is
// added there must be added here too, or the screens would never learn about it.
const sources = import.meta.glob<string>('../../../internal/wire/*.go', { query: '?raw', import: 'default', eager: true })
const go = Object.values(sources).join('\n')
// The words of a plan are those of the rules.
const [rules = ''] = Object.values(import.meta.glob<string>('../../../internal/compare/decide.go', { query: '?raw', import: 'default', eager: true }))

// Types that only programs outside of the browser need, and one that is no JSON but a part of an address.
const notForBrowsers = ['RuntimeFile', 'NewTicket', 'Ticket', 'Error', 'Content', 'Seen', 'Front']

// Where this side says more than a plain "string".
const narrower: Record<string, string> = {
  'NewTransfer.on_conflict': 'OnConflict',
  'NewDrop.on_conflict': 'OnConflict',
  'Check.trash': "Way | ''",
  'Check.encryption': "LookState | ''",
  'FileVersions.kept': "'yes' | 'no' | ''",
  'VolumeSupport.drives': 'string[] | null',
  'Shown.active': "'left' | 'right'",
  'Shown.double_click': 'DoubleClick',
  'Edit.question': "EditQuestion | ''",
  'Preview.kind': "'picture' | 'text' | 'nothing'",
  'TrustDecision.decision': "'accept' | 'replace'",
  'Job.needs': "'waits' | 'stopped' | 'not_seen' | 'late' | 'empty' | 'entries' | ''",
  'SideFacts.sees': "'stamp' | 'time' | 'size'",
  'Run.result': "RunResult | ''",
  'GroupCount.group': 'RunGroup',
  'GroupCount.to': "Side | ''",
  'Brake.kind': 'BrakeKind',
  'Brake.side': 'Side',
  'RunEntry.group': "RunGroup | ''",
  'RunEntry.step': "'copy' | 'move' | 'delete' | 'both' | 'none' | ''",
  'RunEntry.to': "Side | ''",
  'RunEntry.choices': 'RunChoice[]',
  'RunEntry.choice': 'RunChoice',
  'RunEntry.state': "'open' | 'given' | 'done' | 'failed' | 'left'",
  'Choose.group': 'RunGroup',
  'Choose.to': 'Side',
  'Choose.choice': 'RunChoice',
  'StartRun.accept': 'BrakeKind[]',
  'StartRun.hold': 'BrakeKind[]',
}

const simple: Record<string, string> = {
  string: 'string',
  bool: 'boolean',
  int: 'number',
  int64: 'number',
  'time.Time': 'string',
}

function typeOf(goType: string, optional: boolean): string {
  if (goType.startsWith('*')) {
    const inner = typeOf(goType.slice(1), false)
    return optional ? inner : `${inner} | null`
  }
  const patch = /^Patch\[(.+)\]$/.exec(goType) // what a change of a job has, also as null
  if (patch?.[1]) return typeOf(patch[1], false)
  if (goType === '[]byte') return 'string' // encoding/json sends bytes as base64
  if (goType.startsWith('[]')) return `${typeOf(goType.slice(2), false)}[]`
  const map = /^map\[string\](.+)$/.exec(goType)
  if (map?.[1]) return `Record<string, ${typeOf(map[1], false)}>`
  return simple[goType] ?? goType
}

function goStructs(): Record<string, string[]> {
  const structs: Record<string, string[]> = {}
  for (const [, name = '', body = ''] of go.matchAll(/^type (\w+) struct \{\n([\s\S]*?)^\}/gm)) {
    if (notForBrowsers.includes(name)) continue
    const fields = [...body.matchAll(/^\t\w+\s+(\S+)\s+`json:"(\w+)(,omit(?:empty|zero))?"`/gm)].map(
      ([, type = '', field = '', empty]) => {
        const optional = empty !== undefined
        return `${field}${optional ? '?' : ''}: ${narrower[`${name}.${field}`] ?? typeOf(type, optional)}`
      },
    )
    // A structure without a name of its own has its fields in the one around it.
    structs[name] = [...[...body.matchAll(/^\t([A-Z]\w+)$/gm)].map(([, other]) => `extends ${other}`), ...fields]
  }
  return structs
}

function ourInterfaces(): Record<string, string[]> {
  const interfaces: Record<string, string[]> = {}
  for (const [, name = '', other, body = ''] of ours.matchAll(/^export interface (\w+)(?: (extends \w+))? \{\n([\s\S]*?)^\}/gm)) {
    const fields = [...body.matchAll(/^ {2}(\w+\??: .+)$/gm)].map(([, field = '']) => field)
    interfaces[name] = other === undefined ? fields : [other, ...fields]
  }
  return interfaces
}

test('every structure has the same fields as in Go', () => {
  const expected = goStructs()
  expect(Object.keys(expected).length).toBeGreaterThan(20)
  expect(ourInterfaces()).toEqual(expected)
})

test('the rules for a name that is taken are those of Go', () => {
  const [, block = ''] = /^\/\/ The answers to "the name exists already at the target"[\s\S]*?^const \(([\s\S]*?)^\)/m.exec(go) ?? []
  const expected = [...block.matchAll(/^\t\w+\s+= "(\w+)"/gm)].map((match) => match[1])
  expect(expected.length).toBeGreaterThan(3)
  const [, union = ''] = /^export type OnConflict = (.*)$/m.exec(ours) ?? []
  expect([...union.matchAll(/'(\w+)'/g)].map((match) => match[1])).toEqual(expected)
})

test.each([
  ['Code', 'Code'],
  ['Kind', 'Kind'],
  ['EntryKind', 'EntryKind'],
  ['Operation', 'Operation'],
  ['TransferState', 'TransferState'],
  ['ItemState', 'ItemState'],
  ['DraftState', 'DraftState'],
  ['QuestionKind', 'QuestionKind'],
  ['ImportState', 'ImportState'],
  ['Way', 'Way'],
  ['ObjectPhase', 'ObjectPhase'],
  ['VolumeState', 'VolumeState'],
  ['ChangeState', 'ChangeState'],
  ['WalkState', 'WalkState'],
  ['LookState', 'LookState'],
  ['Mode', 'Mode'],
  ['RunState', 'RunState'],
  ['RunResult', 'RunResult'],
  ['RunBy', 'RunBy'],
])('%s has the same values as in Go', (goName, name) => {
  const expected = [...go.matchAll(new RegExp(`^\\t\\w+\\s+${goName}\\s+= "(\\w+)"`, 'gm'))].map((match) => match[1])
  const union = new RegExp(`^export type ${name} =([^\\n]*(?:\\n  .*)*)`, 'm').exec(ours)?.[1] ?? ''
  expect(expected.length).toBeGreaterThan(1)
  expect([...union.matchAll(/'(\w+)'/g)].map((match) => match[1])).toEqual(expected)
})

test.each([
  ['BrakeKind', go, /^\tBrake\w+\s+= "(\w+)"/gm],
  ['RunGroup', rules, /^\tGroup\w+\s+Group = "(\w+)"/gm],
  ['RunChoice', rules, /^\tChoice\w+\s+Choice = "(\w*)"/gm],
])('%s has the same words as in Go', (name, source, words) => {
  const expected = [...source.matchAll(words)].map((match) => (match[1] === '' ? 'nothing' : match[1]))
  const union = new RegExp(`^export type ${name} =([^\\n]*(?:\\n {2}.*)*)`, 'm').exec(ours)?.[1] ?? ''
  expect(expected.length).toBeGreaterThan(5)
  expect([...union.matchAll(/'(\w+)'/g)].map((match) => match[1])).toEqual(expected)
})
