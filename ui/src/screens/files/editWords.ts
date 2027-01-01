import type { Connection, Edit, EditChoice, EditQuestion, Entry, ErrorPayload } from '../../engine/types'
import { formatBytes, formatPercent, formatTime, plural } from '../../lib/format'
import { sentence, visibleText } from '../../lib/text'
import { waitsFor } from '../connections/volumeWords'

// What is said about files of servers that are open in programs. One rule stands above the others: nothing here may sound as if a save were at
// the server while it is not. The command line says the same, see cmd/filebridge/edit.go.

export const nameOfEdit = ({ path }: Pick<Edit, 'path'>): string => visibleText(path.slice(path.lastIndexOf('/') + 1))

/** Whether the last save is not at the server. */
export function isUnsentEdit({ state, question, file }: Edit): boolean {
  if (state === 'asks') return question !== 'missing' && file !== ''
  return file !== '' && (state === 'saved' || state === 'sending' || state === 'waiting')
}

/** About folders with copies that no edit has. */
export const straysText = (count: number): string =>
  `${plural(count, 'folder')} ${count === 1 ? 'has a copy' : 'have copies'} of which nobody knows any more where ${count === 1 ? 'it belongs' : 'they belong'}. A save can be in there that no server has.`

/** How an edit is, if it asks nothing. */
export function editText(edit: Edit, connections: readonly Connection[]): string {
  const { state, bytes, saved_at: savedAt, sent_at: sentAt, reason, read_only: isReadOnly, file } = edit
  const saved = savedAt ? `saved at ${formatTime(savedAt)}` : 'saved'
  switch (state) {
    case 'fetching':
      return bytes.total > 0 && bytes.done < bytes.total ? `being fetched, ${formatPercent(bytes.done / bytes.total)}` : 'being fetched'
    case 'saved':
    case 'sending':
      return `${saved}, and on its way to the server`
    case 'waiting':
      if (file === '') return `not fetched yet: ${reason ? waitsFor(reason, connections) : 'the server does not answer'}`
      return `${saved}, and not at the server yet: ${reason ? waitsFor(reason, connections) : 'it waits'}`
    default:
      if (isReadOnly) return 'open to read'
      return sentAt ? `open. The version of ${formatTime(sentAt)} is at the server` : 'open. Each save goes to the server'
  }
}

/** The same for a screen reader, which would read each new percentage aloud. Only the word "saved" would sound as if the server had it. */
export const spokenText = (edit: Edit, connections: readonly Connection[]): string => (edit.state === 'fetching' ? 'being fetched' : editText(edit, connections))

/** Whether a save from before the last one is not at the server either. */
const isBehind = ({ saved_at: savedAt, sent_at: sentAt }: Edit) => savedAt !== null && (sentAt === null || Date.parse(savedAt) > Date.parse(sentAt))

/** Both versions, so that somebody can tell them apart. */
const version = (of: Entry | null) => (of === null || of.size === null ? 'nobody knows more yet' : `${formatBytes(of.size)}${of.mtime ? `, saved at ${formatTime(of.mtime)}` : ''}`)

export function questionText(edit: Edit, connections: readonly Connection[]): string {
  const { question, theirs, mine, reason } = edit
  const name = `“${nameOfEdit(edit)}”`
  switch (question) {
    case 'changed':
      return `${name} was changed at the server while you edited it. At the server: ${version(theirs)}. Yours: ${version(mine)}.`
    case 'gone':
      return `${name} is not at its place any more. Somebody has moved or deleted it, or its disk is not there.`
    case 'empty':
      return `${name} is empty since the last save. ${isBehind(edit) ? 'The version before that is not at the server yet.' : 'The server has the version before that.'}`
    case 'missing':
      return `The copy of ${name} on this computer is gone. The server has the last version that was sent.`
    case 'read_only':
      return `You have changed a copy of ${name} that was only for reading. It is not at the server.`
    default:
      return `${name} was not ${edit.file === '' ? 'fetched' : 'sent'}. ${reasonText(reason, connections)}`
  }
}

const reasonText = (reason: ErrorPayload | null, connections: readonly Connection[]) =>
  reason === null ? 'The engine gave no reason.' : sentence(visibleText(reason.message === '' ? waitsFor(reason, connections) : reason.message))

const labels: Partial<Record<EditQuestion, Partial<Record<EditChoice, string>>>> = {
  gone: { mine: 'Put mine there' },
  empty: { mine: 'Send the empty file', theirs: 'Get the last version back' },
  read_only: { mine: 'Send it' },
  missing: { again: 'Open it again' },
}
const usual: Record<EditChoice, string> = {
  both: 'Keep both',
  mine: 'Use mine',
  theirs: 'Use theirs',
  again: 'Try again',
  retry: 'Try again',
  keep: 'Keep it only here…',
  stop: 'Stop editing',
}
export const choiceLabel = (question: EditQuestion, choice: EditChoice): string => labels[question]?.[choice] ?? usual[choice]

/** What an answer does with the other version, for those who ask the button. */
export function choiceTip(question: EditQuestion, choice: EditChoice): string | undefined {
  if (question === 'changed' && choice === 'mine') return 'The version at the server goes to the trash there'
  if (question === 'changed' && choice === 'theirs') return 'Yours can be put back for seven days, under “Not sent”'
  if (choice === 'both') return 'Yours gets another name at the server, and you go on with that'
  return undefined
}
