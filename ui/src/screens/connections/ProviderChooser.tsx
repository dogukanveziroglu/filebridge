import { useDeferredValue, useState } from 'react'
import { ErrorPanel } from '../../components/ErrorPanel'
import { TextField } from '../../components/Field'
import { EmptyState, Loading } from '../../components/States'
import type { Loaded } from '../../engine/store'
import type { ProviderSummary } from '../../engine/types'
import { Icon, type IconName } from '../../icons/Icon'
import { plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import styles from './ProviderChooser.module.css'
import { common, searchProviders, special } from './texts'

/** The first step of a new connection: what kind of server or service it is. */
export function ProviderChooser({
  providers,
  onRetry,
  onChoose,
}: {
  providers: Loaded<ProviderSummary[]>
  onRetry: () => void
  onChoose: (type: string) => void
}) {
  const [typed, setTyped] = useState('')
  const search = useDeferredValue(typed)
  const { data, error } = providers

  if (data === null) {
    return error ? <ErrorPanel error={error} onRetry={onRetry} /> : <Loading>Reading the providers…</Loading>
  }
  const searching = search.trim() !== ''
  const found = searching ? searchProviders(data, search) : data
  return (
    <form
      className={styles['chooser']}
      onSubmit={(event) => {
        event.preventDefault()
        const [first] = searchProviders(data, typed)
        if (typed.trim() !== '' && first) onChoose(first.type)
      }}
    >
      <TextField
        // The user has just asked for this page, and searching is the fastest way through it.
        // oxlint-disable-next-line jsx-a11y/no-autofocus
        autoFocus
        label="Search"
        type="search"
        hint="A provider, a service or a protocol. Enter takes the first one."
        value={typed}
        onChange={setTyped}
      />
      {!searching && <Cards title="Common" icon="server" cards={common} providers={data} onChoose={onChoose} />}
      {!searching && <Cards title="Special" icon="folder" cards={special} providers={data} onChoose={onChoose} />}
      <section aria-labelledby="all-providers">
        <h2 id="all-providers">{searching ? 'Found' : 'All'}</h2>
        <p role="status" className="visually-hidden">
          {searching && plural(found.length, 'provider')}
        </p>
        {found.length === 0 ? (
          <EmptyState icon="search" title={`No provider fits “${visibleText(search.trim())}”`}>
            Many services can also be reached with S3 or WebDAV. Their help pages say so and name the address.
          </EmptyState>
        ) : (
          <ul className={styles['all']}>
            {found.map(({ type, title }) => (
              <li key={type}>
                <button type="button" onClick={() => onChoose(type)}>
                  {visibleText(title)}
                </button>
              </li>
            ))}
          </ul>
        )}
      </section>
    </form>
  )
}

function Cards({
  title,
  icon,
  cards,
  providers,
  onChoose,
}: {
  title: string
  icon: IconName
  cards: typeof common
  providers: readonly ProviderSummary[]
  onChoose: (type: string) => void
}) {
  const id = `${title.toLowerCase()}-providers`
  return (
    <section aria-labelledby={id}>
      <h2 id={id}>{title}</h2>
      <ul className={styles['cards']}>
        {cards
          .filter(({ type }) => providers.some((each) => each.type === type))
          .map(({ type, name, about }) => (
            <li key={type}>
              <button type="button" onClick={() => onChoose(type)}>
                <Icon name={type === 'crypt' || type === 'cryptomator' ? 'lock' : icon} />
                <strong>{name}</strong>
                <span>{about}</span>
              </button>
            </li>
          ))}
      </ul>
    </section>
  )
}
