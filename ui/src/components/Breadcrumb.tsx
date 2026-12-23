import { visibleText } from '../lib/text'
import styles from './Breadcrumb.module.css'
import { MenuButton } from './Menu'
import { Name } from './Name'

export interface Crumb {
  label: string
  onSelect: () => void
}

/** Where the user is. The last one is the current place; in a long path, a menu holds the middle. */
export function Breadcrumb({ label, crumbs }: { label: string; crumbs: readonly Crumb[] }) {
  const long = crumbs.length > 4
  const hidden = long ? crumbs.slice(1, -2) : []
  const shown = long ? [...crumbs.slice(0, 1), ...crumbs.slice(-2)] : crumbs
  const items = shown.map((crumb, index) => {
    const current = index === shown.length - 1
    return (
      // The same folder name can be there twice, so only the place in the path is unique.
      <li key={index} className={styles['crumb']}>
        <button type="button" aria-current={current ? 'page' : undefined} onClick={crumb.onSelect}>
          <Name>{crumb.label}</Name>
        </button>
      </li>
    )
  })
  if (long) {
    items.splice(
      1,
      0,
      <li key="hidden" className={styles['more']}>
        <MenuButton
          iconOnly
          label="Folders in between"
          items={hidden.map((crumb) => ({ label: visibleText(crumb.label), icon: 'folder', onSelect: crumb.onSelect }))}
        />
      </li>,
    )
  }
  return (
    <nav aria-label={label} className={styles['breadcrumb']}>
      <ol>{items}</ol>
    </nav>
  )
}
