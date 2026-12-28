import { type ReactNode, useMemo, useState } from 'react'
import { ThemeMenu } from '../app/ThemeMenu'
import { Badge } from '../components/Badge'
import { Breadcrumb } from '../components/Breadcrumb'
import { Button, IconButton } from '../components/Button'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Dialog } from '../components/Dialog'
import { ErrorPanel } from '../components/ErrorPanel'
import { Checkbox, PasswordField, RadioGroup, Select, Switch, TextArea, TextField } from '../components/Field'
import { MenuButton, type MenuItem, useContextMenu } from '../components/Menu'
import { Name } from '../components/Name'
import { ProgressBar } from '../components/Progress'
import { SplitPane } from '../components/SplitPane'
import { EmptyState, Loading } from '../components/States'
import { Tabs } from '../components/Tabs'
import { toast, Toasts } from '../components/Toast'
import { Tooltips } from '../components/Tooltip'
import { type Column, type Sort, VirtualList } from '../components/VirtualList'
import { EngineError } from '../engine/errors'
import { useFolder } from '../engine/folder'
import { useEngineState } from '../engine/hooks'
import type { Entry } from '../engine/types'
import { Icon, type IconName } from '../icons/Icon'
import { formatBytes, formatTime, plural } from '../lib/format'
import styles from './Gallery.module.css'

const icons: IconName[] = [
  'file', 'folder', 'transfers', 'server', 'computer', 'panes', 'plus', 'refresh', 'search', 'close', 'more', 'copy',
  'edit', 'trash', 'pause', 'play', 'stop', 'up', 'left', 'right', 'chevronUp', 'chevronDown', 'chevronRight', 'check',
  'ok', 'warning', 'error', 'info', 'waiting', 'key', 'lock', 'eye', 'eyeOff', 'sun', 'moon',
]

const denied = new EngineError({
  code: 'remote_denied',
  message: 'the server refused access to the folder "private"',
  retryable: false,
})

/** Every component once, to look at and to try. Only in the fake mode, at /gallery. */
export function Gallery() {
  return (
    <div className={styles['gallery']}>
      <header>
        <h1>Components</h1>
        <ThemeMenu />
      </header>
      <Buttons />
      <Fields />
      <Overlays />
      <States />
      <Lists />
      <Toasts />
      <Tooltips />
    </div>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section>
      <h2>{title}</h2>
      <div className={styles['row']}>{children}</div>
    </section>
  )
}

function Buttons() {
  const [pressed, setPressed] = useState(true)
  return (
    <Section title="Buttons, icons and badges">
      <Button variant="primary" icon="plus">Add connection</Button>
      <Button>Check</Button>
      <Button icon="refresh">Try again</Button>
      <Button variant="quiet">Quiet</Button>
      <Button variant="danger">Delete</Button>
      <Button busy>Checking</Button>
      <Button disabled>Not now</Button>
      <Button off="This comes later.">Not yet</Button>
      <IconButton icon="panes" label="Two panes" pressed={pressed} onClick={() => setPressed(!pressed)} />
      <IconButton icon="trash" label="Delete" disabled />
      <div className={styles['icons']}>
        {icons.map((name) => (
          <span key={name} data-tip={name}>
            <Icon name={name} />
          </span>
        ))}
      </div>
      <Badge>Queued</Badge>
      <Badge tone="accent" icon="transfers">Copying</Badge>
      <Badge tone="ok" icon="ok">Verified</Badge>
      <Badge tone="warn" icon="waiting">Waiting</Badge>
      <Badge tone="danger" icon="error">Failed</Badge>
    </Section>
  )
}

function Fields() {
  const [files, setFiles] = useState('mine')
  const [text, setText] = useState('')
  const [password, setPassword] = useState('')
  const [region, setRegion] = useState('eu')
  const [on, setOn] = useState(true)
  return (
    <Section title="Fields">
      <div className={styles['form']}>
        <TextField label="Host" hint="A name or an address." placeholder="files.example.com" required value={text} onChange={setText} />
        <TextField label="Port" error="The port must be a number from 1 to 65535." value="99999" onChange={() => {}} />
        <PasswordField label="Password" value={password} onChange={setPassword} />
        <Select
          label="Region"
          value={region}
          onChange={setRegion}
          options={[
            { value: 'eu', label: 'Europe' },
            { value: 'us', label: 'North America' },
          ]}
        />
        <TextArea label="Private key" value={text} onChange={setText} />
        <TextField label="Not available" disabled value="read only" onChange={() => {}} />
        <Checkbox label="Encrypt the connection" hint="Without it, the password can be read on the way." checked={on} onChange={setOn} />
        <Checkbox label="Some of them" mixed checked={false} onChange={() => {}} />
        <h3 id="gallery-files">Which files?</h3>
        <RadioGroup
          labelledBy="gallery-files"
          value={files}
          onChange={setFiles}
          options={[
            { value: 'mine', label: 'My files' },
            { value: 'shared', label: 'Shared files', hint: 'You choose the folder next.' },
          ]}
        />
        <Switch label="Show hidden files" checked={on} onChange={setOn} />
      </div>
    </Section>
  )
}

function Overlays() {
  const [open, setOpen] = useState<'form' | 'confirm' | null>(null)
  const [text, setText] = useState('')
  const menu = useContextMenu('Area')
  const items: MenuItem[] = [
    { label: 'Open', icon: 'folder', shortcut: 'Enter', onSelect: () => toast({ text: 'Opened' }) },
    { label: 'Copy to the other pane', icon: 'copy', onSelect: () => toast({ text: 'Copy started', tone: 'ok' }) },
    { label: 'Rename', icon: 'edit', shortcut: 'F2', disabled: true, onSelect: () => {} },
    'separator',
    { label: 'Delete', icon: 'trash', danger: true, onSelect: () => setOpen('confirm') },
  ]
  return (
    <Section title="Menus, dialogs and messages">
      <MenuButton label="Actions" items={items} />
      <MenuButton iconOnly label="More actions" items={items} />
      <Button onClick={() => setOpen('form')}>Open a dialog</Button>
      <Button onClick={() => setOpen('confirm')}>Ask before deleting</Button>
      <Button
        onClick={() =>
          toast({ text: '3 files could not be copied', tone: 'danger', action: { label: 'Show', onSelect: () => {} } })
        }
      >
        Show a message
      </Button>
      <div
        className={styles['area']}
        onContextMenu={(event) => {
          event.preventDefault()
          menu.open({ x: event.clientX, y: event.clientY }, items)
        }}
      >
        Right click here
      </div>
      {menu.element}
      {open === 'form' && (
        <Dialog
          title="Rename connection"
          onClose={() => setOpen(null)}
          onSubmit={() => setOpen(null)}
          footer={
            <>
              <Button onClick={() => setOpen(null)}>Cancel</Button>
              <Button variant="primary" submit>Rename</Button>
            </>
          }
        >
          <TextField label="Name" value={text} onChange={setText} />
          <MenuButton label="A menu in a dialog" items={items} />
        </Dialog>
      )}
      {open === 'confirm' && (
        <ConfirmDialog
          title="Delete the connection “Backup server”?"
          confirm="Delete"
          danger
          onClose={() => setOpen(null)}
          onConfirm={() => new Promise((_, reject) => setTimeout(() => reject(denied), 800))}
        >
          <p>Its password is deleted too. Files on the server stay as they are.</p>
        </ConfirmDialog>
      )}
    </Section>
  )
}

function States() {
  const reason = useEngineState((state) => state.transfers.data)?.find((t) => t.reason?.code === 'trust_required')?.reason
  return (
    <Section title="States">
      <div className={styles['wide']}>
        <ErrorPanel error={denied} onRetry={() => {}} />
        {reason && <ErrorPanel error={new EngineError(reason)} onRetry={() => toast({ text: 'Trying again', tone: 'ok' })} />}
        <ProgressBar label="Copying" value={0.42} />
        <ProgressBar label="Finished" value={1} tone="ok" />
        <ProgressBar label="Paused" value={0.6} tone="quiet" />
        <ProgressBar label="Reading folders" value={null} />
        <Loading />
        <EmptyState icon="folder" title="This folder is empty" action={<Button>Go up</Button>}>
          Copy something here from the other pane.
        </EmptyState>
      </div>
    </Section>
  )
}

const columns: Column<Entry>[] = [
  {
    id: 'name',
    title: 'Name',
    width: 'minmax(0, 1fr)',
    sortable: true,
    render: (entry) => (
      <>
        <Icon name={entry.kind} />
        <Name>{entry.name}</Name>
      </>
    ),
  },
  { id: 'size', title: 'Size', width: '80px', align: 'end', sortable: true, render: (entry) => formatBytes(entry.size) },
  { id: 'mtime', title: 'Changed', width: '130px', from: 420, render: (entry) => formatTime(entry.mtime) },
]
const keyOf = (entry: Entry) => entry.path
const textOf = (entry: Entry) => entry.name

function Lists() {
  const [tab, setTab] = useState<'one' | 'two'>('one')
  const online = useEngineState((state) => state.link.state === 'online')
  const crumbs = ['This computer', 'home', 'user', 'Documents', 'Projects', 'website'].map((label) => ({
    label,
    onSelect: () => toast({ text: label }),
  }))
  if (!online) return <Loading>Signing in…</Loading>
  return (
    <Section title="Lists">
      <div className={styles['panes']}>
        <SplitPane label="Width of the panes" name="gallery">
          <>
            <Breadcrumb label="Folder" crumbs={crumbs} />
            <Files connection="c_w5t2hn6p3rzd" path="thumbnails" />
          </>
          <Tabs
            label="Files"
            tabs={[
              { id: 'one', label: 'Documents' },
              { id: 'two', label: 'Failed', extra: 5 },
            ]}
            value={tab}
            onChange={setTab}
          >
            {tab === 'one' ? <Files connection="local" path="home/user/Documents" /> : <EmptyState title="Nothing here" />}
          </Tabs>
        </SplitPane>
      </div>
    </Section>
  )
}

function Files({ connection, path }: { connection: string; path: string }) {
  const { folder, loading, error, reload } = useFolder(connection, path)
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set())
  const [sort, setSort] = useState<Sort>({ column: 'name', descending: false })
  const items = useMemo(() => {
    const by = (a: Entry, b: Entry) =>
      sort.column === 'size' ? (a.size ?? -1) - (b.size ?? -1) : a.name.localeCompare(b.name)
    return (folder?.entries ?? []).toSorted((a, b) => (sort.descending ? by(b, a) : by(a, b)))
  }, [folder, sort])
  if (error) return <ErrorPanel error={error} onRetry={reload} />
  if (!folder) return <Loading />
  return (
    <div className={styles['files']}>
      <VirtualList
        label={path}
        items={items}
        columns={columns}
        keyOf={keyOf}
        textOf={textOf}
        selected={selected}
        onSelect={setSelected}
        onOpen={(entry) => toast({ text: `Open ${entry.name}` })}
        sort={sort}
        onSort={setSort}
      />
      <p>
        {plural(items.length, 'entry', 'entries')}, {selected.size} selected{loading && ', reading more…'}
      </p>
    </div>
  )
}
