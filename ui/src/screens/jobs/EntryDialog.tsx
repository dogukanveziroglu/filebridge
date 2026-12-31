import { Button } from '../../components/Button'
import { Dialog } from '../../components/Dialog'
import type { RunEntry } from '../../engine/types'
import { formatBytes, plural } from '../../lib/format'
import { visibleText } from '../../lib/text'
import styles from './Jobs.module.css'
import { groupNames, lastName, type Names, sideText, stepText } from './words'

/** Everything about one row, where long names and reasons have room: a narrow window has no columns for the two sides. */
export function EntryDialog({ entry, names, onClose }: { entry: RunEntry; names: Names; onClose: () => void }) {
  const { path, from, a, b, group, files, bytes, trash } = entry
  const what = stepText(entry, names)
  const facts: [name: string, text: string][] = [
    ['Place', visibleText(path)],
    ...(from === '' ? [] : ([[`Its name in ${names.b}`, visibleText(from)]] as [string, string][])),
    [`In ${names.a}`, sideText(a)],
    [`In ${names.b}`, sideText(b)],
    ...(files > 0 ? ([['In this folder', `${plural(files, 'file')}, ${formatBytes(bytes)}`]] as [string, string][]) : []),
    ...(group === '' ? [] : ([['Group', groupNames[group]]] as [string, string][])),
    ...(what === '' ? [] : ([['What happens', what]] as [string, string][])),
    ...(trash === '' ? [] : ([['The old one', `In the trash of ${names.b}`]] as [string, string][])),
  ]
  return (
    <Dialog
      title={visibleText(lastName(path)) || names.a}
      onClose={onClose}
      footer={
        <Button onClick={onClose} data-autofocus>
          Close
        </Button>
      }
    >
      <dl className={styles['facts']}>
        {facts.map(([name, text]) => (
          <div key={name}>
            <dt>{name}</dt>
            <dd>{text}</dd>
          </div>
        ))}
      </dl>
    </Dialog>
  )
}
