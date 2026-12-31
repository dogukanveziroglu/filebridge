import { Button } from '../../components/Button'
import { ErrorPanel } from '../../components/ErrorPanel'
import { Select, Switch } from '../../components/Field'
import { formatCount, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { type AddressReader, isAddress } from './address'
import { type Order, orders } from './order'
import styles from './Toolbar.module.css'
import type { List } from './useList'

const orderNames: Record<Order, string> = { name: 'Name', server: 'Server', type: 'Kind', used: 'Last used' }

/**
 * Above the list of connections: what it shows, and in which order. Its field also takes the address of a place. `total` counts all
 * of them, and with `alone`, there is nothing to search yet. `isOver` shows where a link would go that is dragged above the page.
 */
export function Toolbar({ list, total, alone, address, isOver }: { list: List; total: number; alone: boolean; address: AddressReader; isOver: boolean }) {
  const { filter, setFilter, groups, order, setOrder, short, setShort, found } = list
  const isFiltered = filter.text !== '' || filter.group !== ''
  const type = (text: string) => {
    address.forget()
    setFilter({ ...filter, text })
  }
  const canConnect = isAddress(filter.text)
  return (
    <form
      role="search"
      aria-label="Connections"
      className={styles['toolbar']}
      onSubmit={(event) => {
        event.preventDefault()
        if (canConnect) void address.read(filter.text)
      }}
    >
      <input
        type="search"
        aria-label="Search, or enter an address"
        placeholder="Search, or enter an address"
        data-tip="Looks at names, servers, user names, kinds, groups and notes. An address is one like sftp://anna@nas.example/photos."
        aria-invalid={address.error?.details?.field === 'address' || undefined}
        autoComplete="off"
        spellCheck={false}
        className={styles['search']}
        data-over={isOver || undefined}
        value={filter.text}
        onChange={(event) => type(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === 'Escape') type('')
        }}
      />
      {groups.length > 0 && (
        <Select
          inline
          label="Group"
          value={filter.group}
          onChange={(group) => setFilter({ ...filter, group })}
          options={[{ value: '', label: 'All' }, ...groups.map((name) => ({ value: name, label: visibleText(name) }))]}
        />
      )}
      {!alone && (
        <>
          <Select
            inline
            label="Sort by"
            value={order}
            onChange={(next) => setOrder(orders.find((each) => each === next) ?? 'name')}
            options={orders.map((each) => ({ value: each, label: orderNames[each] }))}
          />
          <Switch label="Short rows" checked={short} onChange={setShort} />
          <p role="status" className={styles['count']}>
            {isFiltered && `${formatCount(found)} of ${plural(total, 'connection')}`}
          </p>
        </>
      )}
      {canConnect && (
        <div className={styles['address']}>
          <Button submit variant="primary" busy={address.busy}>
            Connect
          </Button>
          <p>Opens this place, or fills in the form for a new connection.</p>
        </div>
      )}
      {address.error && (
        <div className={styles['address']}>
          <ErrorPanel error={address.error} {...(address.error.details?.field !== undefined && { title: 'filebridge cannot use this address' })} />
        </div>
      )}
    </form>
  )
}
