const numbers = new Intl.NumberFormat('en')
const units = ['B', 'kB', 'MB', 'GB', 'TB', 'PB', 'EB']

/** What stands in a column when the engine does not know a value. Never a zero. */
export const unknown = '–'

/** 20000 becomes "20,000". */
export function formatCount(n: number): string {
  return numbers.format(n)
}

/** "1 file", "20,000 files". */
export function plural(n: number, one: string, many = `${one}s`): string {
  return `${formatCount(n)} ${n === 1 ? one : many}`
}

/** A size in units of 1000 with up to three digits, such as "1.24 MB". */
export function formatBytes(bytes: number | null): string {
  if (bytes === null) return unknown
  let value = bytes
  let unit = 0
  // 999.5 would round to 1000, which is the next unit.
  while (value >= 999.5 && unit < units.length - 1) {
    value /= 1000
    unit++
  }
  const digits = unit === 0 || value >= 99.95 ? 0 : value >= 9.995 ? 1 : 2
  return `${value.toFixed(digits)} ${units[unit]}`
}

export function formatSpeed(bytesPerSecond: number): string {
  return `${formatBytes(bytesPerSecond)}/s`
}

/** Seconds as "45 s", "12 min", "3 h 5 min" or "2 d 4 h". */
export function formatDuration(seconds: number): string {
  if (seconds < 60) return `${Math.max(0, Math.round(seconds))} s`
  const minutes = Math.round(seconds / 60)
  if (minutes < 60) return `${minutes} min`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return minutes % 60 ? `${hours} h ${minutes % 60} min` : `${hours} h`
  const days = Math.floor(hours / 24)
  return hours % 24 ? `${days} d ${hours % 24} h` : `${days} d`
}

/** A part of a whole as "48%". It says 100% only when nothing is left. */
export function formatPercent(part: number): string {
  if (part >= 1) return '100%'
  return `${Math.min(99, Math.floor(Math.max(0, part) * 100))}%`
}

const day = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'long', year: 'numeric' })

/** The day of a time of the engine, as "25 January 2027". */
export function formatDay(iso: string): string {
  const t = new Date(iso)
  return Number.isNaN(t.getTime()) ? unknown : day.format(t)
}

const two = (n: number) => String(n).padStart(2, '0')

/** The same with the time of day, for a sentence: "4 January 2027, 10:30". The command line writes it like that too. */
export function formatMoment(iso: string): string {
  return `${formatDay(iso)}, ${formatTime(iso).slice(-5)}`
}

/** The same as formatTime with the seconds, for things that can follow each other closely. The command line always writes them. */
export function formatSecond(iso: string | null): string {
  const time = formatTime(iso)
  return iso === null || time === unknown ? unknown : `${time}:${two(new Date(iso).getSeconds())}`
}

/** A time of the engine in local time, as "2026-12-23 14:05". */
export function formatTime(iso: string | null): string {
  if (iso === null) return unknown
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return unknown
  return (
    `${String(t.getFullYear()).padStart(4, '0')}-${two(t.getMonth() + 1)}-${two(t.getDate())} ` +
    `${two(t.getHours())}:${two(t.getMinutes())}`
  )
}
