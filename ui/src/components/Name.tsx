import { visibleText } from '../lib/text'
import styles from './Name.module.css'

/**
 * A name from a server or a user: a file, a path, a connection. It takes one line, is cut off
 * where there is no room, and then has the whole text in a tooltip. Names that try to look
 * like others are shown as they are, and a name in Arabic does not reorder the text around it.
 */
export function Name({ children }: { children: string }) {
  const text = visibleText(children)
  return (
    <bdi className={styles['name']} data-tip={text} data-tip-when="cut">
      {text}
    </bdi>
  )
}
