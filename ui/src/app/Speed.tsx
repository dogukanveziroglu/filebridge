import { useState } from 'react'
import { Button } from '../components/Button'
import { Dialog } from '../components/Dialog'
import { ErrorPanel } from '../components/ErrorPanel'
import { Select, TextField } from '../components/Field'
import { Loading } from '../components/States'
import { toastError } from '../components/Toast'
import { type EngineError, isAbort, toEngineError } from '../engine/errors'
import { useEngine, useSpeed } from '../engine/hooks'
import type { SpeedLimits, SpeedTime, Transfer } from '../engine/types'
import styles from './Speed.module.css'
import { choicesFor, dayChoices, daysOf, everyDay, hasLimits, leastDown, leastUp, readLimit, speedText, type Typed, typedOf } from './limits'

const hour = 3600

/** The limits of this moment, above the transfers, and the ways to do without them. There is nothing if nobody has set one. */
export function SpeedNote() {
  const store = useEngine()
  const { data: speed } = useSpeed()
  const [busy, setBusy] = useState<string | null>(null)
  const [open, setOpen] = useState(false)
  if (!speed || !hasLimits(speed)) return null
  const run = (name: string, action: () => Promise<unknown>) => () => {
    setBusy(name)
    action()
      .catch((err: unknown) => {
        if (!isAbort(err)) toastError(toEngineError(err))
      })
      .finally(() => setBusy(null))
  }
  const button = (name: string, label: string, action: () => Promise<unknown>) => (
    <Button key={name} busy={busy === name} disabled={busy !== null && busy !== name} onClick={run(name, action)}>
      {label}
    </Button>
  )
  return (
    <section aria-label="Speed" className={styles['note']}>
      <p role="status">{speedText(speed)}</p>
      {speed.off
        ? button('on', 'Limit the speed again', store.speedOn)
        : [button('hour', 'No limit for an hour', () => store.speedOff(hour)), button('off', 'No limit', () => store.speedOff(0))]}
      <Button onClick={() => setOpen(true)}>Change…</Button>
      {open && <SpeedDialog onClose={() => setOpen(false)} />}
    </section>
  )
}

/** Sets the limits for everything together. */
export function SpeedDialog({ onClose }: { onClose: () => void }) {
  const { refresh } = useEngine()
  const { data, error } = useSpeed()
  if (data) return <SpeedForm start={data} onClose={onClose} />
  return (
    <Dialog title="Limit the speed" onClose={onClose}>
      {error ? <ErrorPanel error={error} title="The limits could not be read" onRetry={refresh} /> : <Loading>Asking the engine…</Loading>}
    </Dialog>
  )
}

interface Row {
  key: number
  days: string
  from: string
  to: string
  up: Typed
  down: Typed
  /** The limits that it had, for the choices. */
  was: SpeedTime
}

const newTime: SpeedTime = { days: [], from: '08:00', to: '23:00', up: 2_000_000, down: 0 }

const rowOf = (was: SpeedTime, key: number): Row => ({ key, days: daysOf(was), from: was.from, to: was.to, up: typedOf(was.up), down: typedOf(was.down), was })

/** The two limits, or null if one of them cannot be read. */
function readBoth(typed: { up: Typed; down: Typed }): { up: number; down: number } | null {
  const [up, down] = [readLimit(typed.up, leastUp), readLimit(typed.down, leastDown)]
  return typeof up === 'string' || typeof down === 'string' ? null : { up, down }
}

function SpeedForm({ start, onClose }: { start: SpeedLimits; onClose: () => void }) {
  const store = useEngine()
  const [was] = useState(start) // an event must not change what somebody is typing
  const [up, setUp] = useState(() => typedOf(was.up))
  const [down, setDown] = useState(() => typedOf(was.down))
  const [rows, setRows] = useState(() => was.times.map(rowOf))
  const [isChecked, setIsChecked] = useState(false)
  const [failure, setFailure] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const change = (key: number, part: Partial<Row>) => setRows((all) => all.map((row) => (row.key === key ? { ...row, ...part } : row)))

  const save = async () => {
    if (busy) return
    setIsChecked(true)
    const limits = readBoth({ up, down })
    const times = rows.flatMap((row) => {
      const both = readBoth(row)
      return both && row.from !== '' && row.to !== '' ? { days: row.days === everyDay ? [] : row.days.split(','), from: row.from, to: row.to === '00:00' ? '24:00' : row.to, ...both } : []
    })
    if (!limits || times.length < rows.length) return
    setBusy(true)
    setFailure(null)
    try {
      await store.setSpeed({ ...limits, times })
      onClose()
    } catch (err) {
      setFailure(toEngineError(err))
      setBusy(false)
    }
  }

  return (
    <Dialog
      title="Limit the speed"
      wide
      onClose={onClose}
      onSubmit={() => void save()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy}>
            Save
          </Button>
        </>
      }
    >
      <p>
        These limits hold for everything that filebridge sends to servers and gets from them, all of it together, also for files that programs open and save. They hold at once, and until you
        change them.
      </p>
      <div className={styles['pair']}>
        <Limit label="Up, to servers" was={was.up} least={leastUp} value={up} onChange={setUp} isChecked={isChecked} />
        <Limit label="Down, from servers" was={was.down} least={leastDown} value={down} onChange={setDown} isChecked={isChecked} />
      </div>
      <section className={styles['times']}>
        <h3>Other limits at some hours</h3>
        <p>In these hours they take the place of those above. If two of them are about the same hour, the first one counts. The clock of the computer with the engine decides.</p>
        {rows.map((row, n) => (
          <fieldset key={row.key}>
            <legend>{`Hours ${n + 1}`}</legend>
            <div className={styles['pair']}>
              <Select label="Days" value={row.days} options={dayChoices(daysOf(row.was))} onChange={(days) => change(row.key, { days })} />
              <TextField
                label="From"
                type="time"
                required
                value={row.from}
                error={isChecked && row.from === '' && 'Choose a time.'}
                onChange={(from) => change(row.key, { from })}
              />
              <TextField
                label="To"
                type="time"
                required
                value={row.to === '24:00' ? '00:00' : row.to}
                hint={row.to !== '' && row.to <= row.from && row.to !== '00:00' && 'On the next day.'}
                error={isChecked && row.to === '' && 'Choose a time.'}
                onChange={(to) => change(row.key, { to })}
              />
            </div>
            <div className={styles['pair']}>
              <Limit label="Up, to servers" was={row.was.up} least={leastUp} value={row.up} onChange={(value) => change(row.key, { up: value })} isChecked={isChecked} />
              <Limit label="Down, from servers" was={row.was.down} least={leastDown} value={row.down} onChange={(value) => change(row.key, { down: value })} isChecked={isChecked} />
            </div>
            <div>
              <Button icon="close" onClick={() => setRows((all) => all.filter(({ key }) => key !== row.key))}>
                Remove these hours
              </Button>
            </div>
          </fieldset>
        ))}
        <div>
          <Button icon="plus" onClick={() => setRows((all) => [...all, rowOf(newTime, Math.max(-1, ...all.map(({ key }) => key)) + 1)])}>
            Add hours
          </Button>
        </div>
      </section>
      {failure && <ErrorPanel error={failure} title="The limits were not changed" />}
    </Dialog>
  )
}

/** One limit: some usual ones, or a number. */
function Limit({
  label,
  hint,
  was,
  least,
  value,
  onChange,
  isChecked,
}: {
  label: string
  hint?: string
  was: number
  least: number
  value: Typed
  onChange: (value: Typed) => void
  isChecked: boolean
}) {
  const read = readLimit(value, least)
  return (
    <div className={styles['limit']}>
      <Select label={label} hint={hint} value={value.choice} options={choicesFor(was, least)} onChange={(choice) => onChange({ ...value, choice })} />
      {value.choice === 'other' && (
        <TextField
          label={`${label}, in MB/s`}
          inputMode="decimal"
          required
          value={value.text}
          error={isChecked && typeof read === 'string' && read}
          onChange={(text) => onChange({ ...value, text })}
        />
      )}
    </div>
  )
}

/** Sets the limit of one transfer. */
export function TransferSpeedDialog({ transfer, onClose }: { transfer: Transfer; onClose: () => void }) {
  const store = useEngine()
  const [was] = useState(transfer.speed_limit)
  const [value, setValue] = useState(() => typedOf(was))
  const [isChecked, setIsChecked] = useState(false)
  const [failure, setFailure] = useState<EngineError | null>(null)
  const [busy, setBusy] = useState(false)
  const save = async () => {
    setIsChecked(true)
    const limit = readLimit(value, leastUp)
    if (busy || typeof limit === 'string') return
    setBusy(true)
    setFailure(null)
    try {
      await store.setTransferSpeed(transfer.id, limit)
      onClose()
    } catch (err) {
      setFailure(toEngineError(err))
      setBusy(false)
    }
  }
  return (
    <Dialog
      title="Limit this transfer"
      onClose={onClose}
      onSubmit={() => void save()}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" submit busy={busy}>
            Save
          </Button>
        </>
      }
    >
      <Limit
        label="Speed"
        hint="For all files of this transfer together, for what it reads and for what it sends. It holds at once. The limits for everything hold as well."
        was={was}
        least={leastUp}
        value={value}
        onChange={setValue}
        isChecked={isChecked}
      />
      {failure && <ErrorPanel error={failure} title="The limit was not changed" />}
    </Dialog>
  )
}
