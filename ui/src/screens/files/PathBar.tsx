import { type KeyboardEvent, useLayoutEffect, useRef, useState } from 'react'
import { Breadcrumb } from '../../components/Breadcrumb'
import { IconButton } from '../../components/Button'
import type { Location } from '../../engine/types'
import { isServerAddress, openAddress } from '../connections/address'
import styles from './Files.module.css'
import { fieldText, nameOf, outsideText, readField, stepsTo } from './place'

/** Where the pane is, as steps to click on or as a path to type. */
export function PathBar({
  place,
  server,
  root,
  home,
  typing,
  onTyping,
  onGo,
}: {
  place: Location
  server: string
  /** The root of the connection, which the typed path can begin with. */
  root: string
  /** The home folder of this computer. A server has none. */
  home: string | undefined
  typing: boolean
  onTyping: (typing: boolean) => void
  onGo: (path: string) => void
}) {
  if (typing) return <PathField path={place.path} root={root} home={home} onGo={onGo} onClose={() => onTyping(false)} />
  return (
    <div className={styles['path']}>
      <Breadcrumb
        label="Folder"
        crumbs={[
          { label: server, onSelect: () => onGo('') },
          ...stepsTo(place.path).map((path) => ({ label: nameOf(path), onSelect: () => onGo(path) })),
        ]}
      />
      <IconButton icon="edit" label="Type a path ( / )" onClick={() => onTyping(true)} />
    </div>
  )
}

function PathField({
  path,
  root,
  home,
  onGo,
  onClose,
}: {
  path: string
  root: string
  home: string | undefined
  onGo: (path: string) => void
  onClose: () => void
}) {
  const input = useRef<HTMLInputElement>(null)
  const [text, setText] = useState(() => fieldText(path, root))
  const [outside, setOutside] = useState(false)
  useLayoutEffect(() => {
    input.current?.focus()
    input.current?.select() // which does not take the focus in every browser
  }, [])

  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key !== 'Escape') return
    event.preventDefault()
    onClose()
  }
  return (
    <form
      className={styles['path']}
      onSubmit={(event) => {
        event.preventDefault()
        // Somebody has sent it, and this is where the place stands in every browser and every file manager.
        if (isServerAddress(text)) {
          onClose()
          openAddress(text)
          return
        }
        const next = readField(text, root, home)
        if (next === null) setOutside(true)
        else onGo(next)
      }}
    >
      <input
        ref={input}
        type="text"
        aria-label="Path"
        aria-invalid={outside || undefined}
        aria-describedby={outside ? 'files-path-note' : undefined}
        autoComplete="off"
        autoCapitalize="off"
        autoCorrect="off"
        spellCheck={false}
        className={styles['input']}
        value={text}
        onChange={(event) => {
          setText(event.target.value)
          setOutside(false)
        }}
        onKeyDown={onKeyDown}
        onBlur={() => {
          // The field keeps the focus of the page while the user copies a path in another window.
          if (document.activeElement !== input.current) onClose()
        }}
      />
      {outside && (
        <p id="files-path-note" role="alert" className={styles['pathNote']}>
          {outsideText(root)}
        </p>
      )}
    </form>
  )
}
