import { memo, useId, useState } from 'react'
import { IconButton } from '../../components/Button'
import { Checkbox, PasswordField, TextField } from '../../components/Field'
import { Name } from '../../components/Name'
import type { Import, ImportEntry } from '../../engine/types'
import { Icon } from '../../icons/Icon'
import { keyTypeName } from '../../lib/fingerprint'
import { plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import styles from './Import.module.css'
import { againOf, canChoose, canUseAgent, choose, type Choices, hasCertificate, lockedKeyOf, ownNeedsOf, serverKeyOf, withEntry, withMember, worthSeeing } from './imports'
import { fileName, foldersOf, hintOf, notesOf, plain, sameText, wordsOf } from './importWords'
import { firstLine, labelOf, serverOf, shownValue } from './texts'

// What an entry can lack and may be read by others. Everything else is typed like a password.
const open = new Set(['host', 'share_name', 'user', 'username', 'email', 'account', 'url', 'endpoint', 'region', 'provider', 'port'])

/** One connection of the other program. A long list has a thousand of them, so it is only drawn again when it changes. */
export const ImportRow = memo(function ImportRow({
  entry,
  preview,
  provider,
  chosen,
  asked,
  label,
  secrets,
  withAgent,
  trusted,
  opened,
  sameAs,
  problems,
  onChange,
}: {
  entry: ImportEntry
  preview: Import
  provider: string
  chosen: boolean
  /** What it lacks has to be filled in. */
  asked: boolean
  /** The new name, if the user wants another one. */
  label: string | undefined
  secrets: Readonly<Record<string, string>> | undefined
  withAgent: boolean
  trusted: boolean
  /** There is an answer to the question about its key file. */
  opened: boolean
  /** The name of the connection that is there already. */
  sameAs: string | undefined
  problems: Readonly<Record<string, string>> | undefined
  onChange: (about: { entry: string }, update: (all: Choices) => Choices) => void
}) {
  const { key, type, root, state, server_key: serverKey } = entry
  const [renaming, setRenaming] = useState(false)
  const change = (update: (all: Choices) => Choices) => onChange({ entry: key }, update)
  const name = visibleText(label?.trim() || entry.label)
  const server = serverOf(entry)
  const where = [type && provider, server, root].filter(Boolean).map(visibleText).concat(foldersOf(entry) || [])
  const file = lockedKeyOf(entry)
  const wrong = problems?.['']
  const message = useId()
  const { addresses, notes, more } = notesOf(entry, chosen)
  const agent = canUseAgent(preview, entry)
  return (
    <li className={styles['entry']} aria-label={name}>
      {canChoose(entry) ? (
        <Checkbox
          label={name}
          hint={
            <>
              {where.join(' · ')}
              {addresses.map((note) => (
                <span key={note} className={styles['address']}>
                  <Icon name="warning" />
                  <span>{note}</span>
                </span>
              ))}
            </>
          }
          checked={chosen}
          aria-invalid={wrong ? true : undefined}
          aria-errormessage={wrong ? message : undefined}
          onChange={(on) => change((all) => choose(preview, all, [entry], on))}
        />
      ) : (
        <div className={styles['blocked']}>
          <Icon name="close" />
          <h3>
            <Name>{entry.label}</Name>
          </h3>
          {where.length > 0 && <p>{where.join(' · ')}</p>}
        </div>
      )}
      {canChoose(entry) && label === undefined && (
        <IconButton
          icon="edit"
          label={`Change the name of ${name}`}
          onClick={() => {
            setRenaming(true)
            change((all) => ({ ...all, labels: withEntry(all.labels, key, entry.label) }))
          }}
        />
      )}
      <div className={styles['more']}>
        {wrong && (
          <p id={message} role="alert" className={styles['wrong']}>
            <Icon name="error" />
            <span>{plain(wrong)}</span>
          </p>
        )}
        {state === 'known' && <p>{sameText(entry, sameAs)}</p>}
        {label !== undefined && (
          <TextField
            // The user has just asked for this field.
            // oxlint-disable-next-line jsx-a11y/no-autofocus
            autoFocus={renaming}
            label="Name in filebridge"
            value={label}
            error={problems?.['label'] && plain(problems['label'])}
            onChange={(value) => change((all) => ({ ...all, labels: withEntry(all.labels, key, value) }))}
          />
        )}
        {asked &&
          ownNeedsOf(entry).flatMap((need) => [[need, labelOf(need)], [againOf(entry, need), `The same ${labelOf(need).toLowerCase()} again,`]] as const).map(([field, title]) => {
            if (field === null) return null
            const Control = open.has(field) ? TextField : PasswordField
            const off = agent && withAgent && field === 'pass'
            return (
              <Control
                key={field}
                // With the name of the entry, because the button that shows the value is named after it.
                label={`${title} of ${name}`}
                // For SSH, the box below says already what else is possible.
                hint={preview.source === 'ssh' && field === 'pass' ? undefined : hintOf(entry, field)}
                error={problems?.[field] && plain(problems[field])}
                disabled={off}
                value={off ? '' : (secrets?.[field] ?? '')}
                onChange={(value) =>
                  change((all) => ({
                    ...all,
                    secrets: withEntry(all.secrets, key, { ...all.secrets.get(key), [field]: value }),
                    // The agent can come back later, and this is the last word.
                    withAgent: withMember(all.withAgent, key, false),
                  }))
                }
              />
            )
          })}
        {asked && agent && (
          <Checkbox
            label="Use the SSH agent"
            aria-label={`Use the SSH agent for ${name}`}
            checked={withAgent}
            onChange={(on) => change((all) => ({ ...all, withAgent: withMember(all.withAgent, key, on) }))}
          />
        )}
        {asked && file !== null && (
          <p>
            {opened
              ? `It uses your answer for the key ${fileName(file)}.`
              : preview.agent && hasCertificate(entry)
                ? `It has a certificate, so it needs the passphrase of the key ${fileName(file)}. The SSH agent is not enough.`
                : `The passphrase of the key ${fileName(file)} is missing. Enter it above.`}
          </p>
        )}
        {notes.map((note) => (
          <p key={note}>{note}</p>
        ))}
        {more.length > 0 && (
          <details className={styles['settings']}>
            <summary aria-label={`More that is left out of ${name}`}>{plural(more.length, 'more setting is', 'more settings are')} left out</summary>
            {more.map((note) => (
              <p key={note}>{note}</p>
            ))}
          </details>
        )}
        {wordsOf(entry) !== '' && <p className={styles['muted']}>{wordsOf(entry)}</p>}
        {entry.note !== '' && <p className={styles['muted']}>Note: {visibleText(firstLine(entry.note))}</p>}
        {worthSeeing(entry).map(([option, value]) => (
          <p key={option} className={styles['muted']}>
            {labelOf(option)}: {visibleText(shownValue(value))}
          </p>
        ))}
        {serverKey && chosen && (
          <Checkbox
            label="Trust the known key of the server"
            aria-label={`Trust the known key of the server ${name}`}
            hint={
              <>
                {keyTypeName(serverKey.key_type)} key of {visibleText(serverKey.address)}: <code>{visibleText(serverKey.fingerprint)}</code>
              </>
            }
            checked={trusted}
            onChange={(on) => change((all) => ({ ...all, distrusted: withMember(all.distrusted, serverKeyOf(entry) ?? '', !on) }))}
          />
        )}
        <Settings entry={entry} />
      </div>
    </li>
  )
})

/** Everything that the entry has, for those who want to know. */
function Settings({ entry: { key, options } }: { entry: ImportEntry }) {
  const all = Object.entries(options).toSorted(([a], [b]) => a.localeCompare(b, 'en'))
  if (all.length === 0) return null
  return (
    <details className={styles['settings']}>
      <summary aria-label={`Settings of ${visibleText(key)}`}>Settings</summary>
      <dl>
        {all.map(([name, option]) => (
          <div key={name}>
            <dt>{labelOf(name)}</dt>
            <dd>{visibleText(shownValue(option))}</dd>
          </div>
        ))}
      </dl>
    </details>
  )
}
