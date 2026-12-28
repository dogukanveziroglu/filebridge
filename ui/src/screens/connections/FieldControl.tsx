import { type ClipboardEvent, memo, type ReactNode, useState } from 'react'
import { Checkbox, Field as Labelled, PasswordField, Select, TextField } from '../../components/Field'
import type { Choice, Field } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { choicesOf, isSecret } from './form'
import styles from './FieldControl.module.css'
import { helpOf, labelOf } from './texts'

interface FieldControlProps {
  field: Field
  /** The chosen variant, on which the choices depend. */
  variant: string
  /** Other values than the choices make no sense, although the engine would take them. */
  onlyChoices?: boolean
  required: boolean
  /** What the user has entered. Without it, the default counts. */
  value: string | undefined
  problem: string | undefined
  /** Something that this form has to say about the field, before the help. */
  note?: string | undefined
  /** It belongs to a saved connection, where an empty field changes nothing. */
  keeps?: boolean
  onChange: (field: Field, value: string) => void
}

/** One option of a provider as the control that its kind asks for. An unknown kind is a line of text. */
export const FieldControl = memo(function FieldControl(props: FieldControlProps) {
  const { field, variant, required, value = '', problem, note, keeps = false } = props
  const onChange = (next: string) => props.onChange(field, next)
  const label = labelOf(field.name)
  const hint = <Help field={field} note={note} keeps={keeps} />
  const common = { label, hint, value, onChange, required, error: problem }

  if (isSecret(field)) return <PasswordField {...common} onPaste={(event) => pasteKey(event, onChange)} />
  switch (field.kind) {
    case 'bool':
      return (
        <Checkbox
          label={label}
          hint={problem ? <ProblemNote>{problem}</ProblemNote> : hint}
          aria-invalid={problem ? true : undefined}
          checked={(value || field.default) === 'true'}
          onChange={(on) => onChange(String(on))}
        />
      )
    case 'tristate':
      return (
        <Select
          {...common}
          options={[
            { value: '', label: 'Automatic' },
            { value: 'true', label: 'Yes' },
            { value: 'false', label: 'No' },
          ]}
        />
      )
    case 'multi_choice':
      return <Several {...common} value={props.value ?? field.default} field={field} />
    default:
  }
  const choices = choicesOf(field, variant)
  if (choices.some((choice) => choice.value !== '')) {
    const only = field.only_choices || props.onlyChoices === true
    return <OneOf {...common} field={field} choices={choices} only={only} />
  }
  return <Line {...common} field={field} />
})

interface Common {
  field: Field
  label: string
  hint: ReactNode
  error: string | undefined
  required: boolean
  value: string
  onChange: (value: string) => void
}

/** One line of text, with the default where nothing has been entered. */
function Line({ field, ...rest }: Common) {
  const mode = field.kind === 'int' ? 'numeric' : field.kind === 'float' ? 'decimal' : undefined
  return <TextField {...rest} placeholder={field.default} inputMode={mode} />
}

const another = ' another' // a leading space, so that it can never be a real choice

/** A list of choices, and a line for a value that is not in it, where the provider takes one. */
function OneOf({ field, choices, only, ...rest }: Common & { choices: Choice[]; only: boolean }) {
  const { label, value, onChange, error, required } = rest
  const [writing, setWriting] = useState(false)
  const chosen = choices.find((choice) => choice.value === value)
  const own = !only && (writing || (value !== '' && !chosen))
  const unset = choices.find((choice) => choice.value === '')
  const start = field.default
    ? `Default: ${choiceLabel(choices.find((choice) => choice.value === field.default) ?? { value: field.default, help: '' })}`
    : required
      ? 'Choose…'
      : unset
        ? ['Not set', firstLine(unset.help)].filter(Boolean).join(' – ')
        : 'Not set'
  // The rest of the help of a choice often says what else has to be set.
  const more = chosen && restOf(chosen.help)
  return (
    <div className={styles['oneOf']}>
      <Select
        {...rest}
        error={own ? undefined : error}
        hint={more ? <span className={styles['lines']}>{more}</span> : rest.hint}
        value={own ? another : value === field.default ? '' : value}
        onChange={(next) => {
          setWriting(next === another)
          onChange(next === another ? '' : next)
        }}
        options={[
          { value: '', label: start },
          ...choices
            .filter((choice) => choice.value !== '' && choice.value !== field.default)
            .map((choice) => ({ value: choice.value, label: choiceLabel(choice) })),
          ...(only ? [] : [{ value: another, label: 'Another value…' }]),
        ]}
      />
      {own && (
        <TextField
          label={`${label}: another value`}
          value={value}
          onChange={(next) => {
            setWriting(true) // the line has to stay when it is empty for a moment
            onChange(next)
          }}
          error={error}
          placeholder={field.default}
          // Only when the user has just asked for this line, and not when the form opens with it.
          ref={writing && value === '' ? focus : undefined}
        />
      )}
    </div>
  )
}

function focus(input: HTMLInputElement | null) {
  input?.focus()
}

/** Several of the choices together, which rclone writes with commas. */
function Several({ field, label, hint, error, value, onChange }: Common) {
  const choices = field.choices ?? []
  const picked = new Set(value.split(',').filter(Boolean))
  return (
    <Labelled label={label} hint={hint} error={error}>
      {({ id, 'aria-describedby': note }) => (
        <div id={id} role="group" aria-label={label} aria-describedby={note} className={styles['several']}>
          {choices.map((choice) => (
            <Checkbox
              key={choice.value}
              label={choice.help ? `${choice.value} – ${firstLine(choice.help)}` : choice.value}
              aria-invalid={error ? true : undefined}
              checked={picked.has(choice.value)}
              onChange={(on) => {
                const next = choices.filter((each) => (each === choice ? on : picked.has(each.value)))
                onChange(next.map((each) => each.value).join(','))
              }}
            />
          ))}
        </div>
      )}
    </Labelled>
  )
}

function Help({ field, note, keeps }: { field: Field; note: string | undefined; keeps: boolean }) {
  const [open, setOpen] = useState(false)
  const { short, more } = helpOf(field, keeps)
  return (
    <>
      {note && <strong className={styles['note']}>{note} </strong>}
      {short}
      {more && (
        <>
          {' '}
          <button type="button" className={styles['more']} aria-expanded={open} onClick={() => setOpen(!open)}>
            {open ? 'Less' : 'More'}
            <span className="visually-hidden"> about: {labelOf(field.name)}</span>
          </button>
          {open && <span className={styles['lines']}>{more}</span>}
        </>
      )}
    </>
  )
}

/** A checkbox has no place of its own for an error. */
function ProblemNote({ children }: { children: ReactNode }) {
  return (
    <span className={styles['problem']}>
      <Icon name="error" />
      <span>{children}</span>
    </span>
  )
}

const firstLine = (text: string) => text.trim().split('\n', 1)[0] ?? ''
const restOf = (text: string) => text.trim().split('\n').slice(1).join('\n').trim()

function choiceLabel({ value, help }: Pick<Choice, 'value' | 'help'>): string {
  const text = firstLine(help)
  if (!text || text === value) return value
  return `${value} – ${text.length > 90 ? `${text.slice(0, 89)}…` : text}`
}

/**
 * Browsers drop the line breaks of a text that is pasted into one line, which destroys a private
 * key without a word. rclone takes such a key with "\n" in the place of each line break.
 */
function pasteKey(event: ClipboardEvent, onChange: (value: string) => void) {
  const text = event.clipboardData.getData('text').trim()
  if (!text.startsWith('-----BEGIN ') || !/[\r\n]/.test(text)) return
  event.preventDefault()
  onChange(text.replaceAll(/\r\n|\r|\n/g, String.raw`\n`))
}
