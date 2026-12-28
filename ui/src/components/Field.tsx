import { type ComponentPropsWithRef, type ReactNode, useEffect, useId, useRef, useState } from 'react'
import { Icon } from '../icons/Icon'
import { cx } from '../lib/cx'
import { IconButton } from './Button'
import styles from './Field.module.css'

interface Labelled {
  label: string
  hint?: ReactNode
  /** What is wrong with the value. It takes the place of the hint. */
  error?: ReactNode
}

interface Control {
  id: string
  className: string
  'aria-describedby': string | undefined
  'aria-invalid': true | undefined
}

/** A label, a control and its hint or error. Use it directly for a control that is not below. */
export function Field({
  label,
  hint,
  error,
  required = false,
  inline = false,
  children,
}: Labelled & {
  required?: boolean | undefined
  /** The label stands beside the control, for a toolbar. */
  inline?: boolean
  children: (control: Control) => ReactNode
}) {
  const id = useId()
  const note = error || hint
  return (
    <div className={cx(styles['field'], inline && styles['inline'])}>
      <label htmlFor={id}>
        {label}
        {required && <span className={styles['required']}> (required)</span>}
      </label>
      {children({
        id,
        className: cx(styles['control']),
        'aria-describedby': note ? `${id}-note` : undefined,
        'aria-invalid': error ? true : undefined,
      })}
      {note && (
        <p id={`${id}-note`} className={error ? styles['error'] : styles['hint']}>
          {error && <Icon name="error" />}
          <span>{note}</span>
        </p>
      )}
    </div>
  )
}

type Value = { value: string; onChange: (value: string) => void }
type Without = 'value' | 'onChange' | 'id' | 'className'

export type TextFieldProps = Labelled & Value & Omit<ComponentPropsWithRef<'input'>, Without>

export function TextField({ label, hint, error, value, onChange, ...rest }: TextFieldProps) {
  return (
    <Field label={label} hint={hint} error={error} required={rest.required}>
      {(control) => (
        <input
          type="text"
          autoComplete="off"
          autoCapitalize="off"
          autoCorrect="off"
          spellCheck={false}
          {...rest}
          {...control}
          value={value}
          onChange={(event) => onChange(event.target.value)}
        />
      )}
    </Field>
  )
}

export function TextArea({ label, hint, error, value, onChange, ...rest }: Labelled & Value & Omit<ComponentPropsWithRef<'textarea'>, Without>) {
  return (
    <Field label={label} hint={hint} error={error} required={rest.required}>
      {(control) => (
        <textarea
          autoComplete="off"
          spellCheck={false}
          rows={4}
          {...rest}
          {...control}
          value={value}
          onChange={(event) => onChange(event.target.value)}
        />
      )}
    </Field>
  )
}

/** A password that can be shown. It never leaves the page before the form is sent. */
export function PasswordField({ label, hint, error, value, onChange, ...rest }: Omit<TextFieldProps, 'type'>) {
  const [shown, setShown] = useState(false)
  return (
    <Field label={label} hint={hint} error={error} required={rest.required}>
      {(control) => (
        <span className={styles['withButton']}>
          <input
            // Browsers offer to save a password unless it is called a new one.
            autoComplete="new-password"
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            {...rest}
            {...control}
            type={shown ? 'text' : 'password'}
            value={value}
            onChange={(event) => onChange(event.target.value)}
          />
          <IconButton
            icon={shown ? 'eyeOff' : 'eye'}
            label={shown ? `Hide: ${label}` : `Show: ${label}`}
            onClick={() => setShown(!shown)}
          />
        </span>
      )}
    </Field>
  )
}

export interface SelectOption {
  value: string
  label: string
}

export function Select({
  label,
  hint,
  error,
  value,
  onChange,
  options,
  inline = false,
  ...rest
}: Labelled & Value & { options: readonly SelectOption[]; inline?: boolean } & Omit<ComponentPropsWithRef<'select'>, Without | 'children'>) {
  return (
    <Field label={label} hint={hint} error={error} required={rest.required} inline={inline}>
      {(control) => (
        <span className={styles['select']}>
          <select {...rest} {...control} value={value} onChange={(event) => onChange(event.target.value)}>
            {options.map((option) => (
              <option key={option.value} value={option.value}>
                {option.label}
              </option>
            ))}
          </select>
          <Icon name="chevronDown" />
        </span>
      )}
    </Field>
  )
}

export interface RadioOption {
  value: string
  label: string
  hint?: string | undefined
}

/** One of several, all of them in sight. `labelledBy` is the id of the question. */
export function RadioGroup({
  labelledBy,
  describedBy,
  required = false,
  options,
  value,
  onChange,
}: {
  labelledBy: string
  describedBy?: string | undefined
  required?: boolean
  options: readonly RadioOption[]
  value: string
  onChange: (value: string) => void
}) {
  const id = useId()
  return (
    <div role="radiogroup" aria-labelledby={labelledBy} aria-describedby={describedBy} aria-required={required} className={styles['radios']}>
      {options.map((option, n) => (
        <div key={option.value} className={styles['toggle']}>
          <input
            type="radio"
            name={id}
            id={`${id}-${n}`}
            className={styles['checkbox']}
            aria-describedby={option.hint ? `${id}-${n}-note` : undefined}
            checked={option.value === value}
            onChange={() => onChange(option.value)}
          />
          <label htmlFor={`${id}-${n}`}>{option.label}</label>
          {option.hint && (
            <p id={`${id}-${n}-note`} className={styles['hint']}>
              {option.hint}
            </p>
          )}
        </div>
      ))}
    </div>
  )
}

interface ToggleProps extends Omit<ComponentPropsWithRef<'input'>, 'type' | 'checked' | 'onChange' | 'id' | 'className' | 'ref'> {
  label: string
  hint?: ReactNode
  checked: boolean
  onChange: (checked: boolean) => void
}

/** A choice that counts when its form is sent. `mixed` is for "some of them". */
export function Checkbox({ mixed = false, ...rest }: ToggleProps & { mixed?: boolean }) {
  const input = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (input.current) input.current.indeterminate = mixed
  }, [mixed])
  return <Toggle {...rest} ref={input} className={styles['checkbox']} />
}

/** Something that is switched on or off at once, without a form. */
export function Switch(props: ToggleProps) {
  // Browsers know themselves whether it is on.
  // oxlint-disable-next-line jsx-a11y/role-has-required-aria-props
  return <Toggle {...props} role="switch" className={styles['switch']} />
}

function Toggle({
  label,
  hint,
  onChange,
  ...rest
}: ToggleProps & { className: string | undefined; ref?: React.Ref<HTMLInputElement> }) {
  const id = useId()
  return (
    <div className={styles['toggle']}>
      <input
        {...rest}
        type="checkbox"
        id={id}
        aria-describedby={hint ? `${id}-note` : undefined}
        onChange={(event) => onChange(event.target.checked)}
      />
      <label htmlFor={id}>{label}</label>
      {hint && (
        <p id={`${id}-note`} className={styles['hint']}>
          {hint}
        </p>
      )}
    </div>
  )
}
