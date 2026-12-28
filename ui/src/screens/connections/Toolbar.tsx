import { Select, Switch } from '../../components/Field'
import { formatCount, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import { type Order, orders } from './order'
import styles from './Toolbar.module.css'
import type { List } from './useList'

const orderNames: Record<Order, string> = { name: 'Name', server: 'Server', type: 'Kind', used: 'Last used' }

/** Above the list of connections: what it shows, and in which order. `total` counts all of them. */
export function Toolbar({ list, total }: { list: List; total: number }) {
  const { filter, setFilter, groups, order, setOrder, short, setShort, found } = list
  const isFiltered = filter.text !== '' || filter.group !== ''
  return (
    <div role="search" aria-label="Connections" className={styles['toolbar']}>
      <input
        type="search"
        aria-label="Search the connections"
        placeholder="Search"
        data-tip="Looks at names, servers, user names, kinds, groups and notes"
        autoComplete="off"
        spellCheck={false}
        className={styles['search']}
        value={filter.text}
        onChange={(event) => setFilter({ ...filter, text: event.target.value })}
        onKeyDown={(event) => {
          if (event.key === 'Escape') setFilter({ ...filter, text: '' })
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
    </div>
  )
}
