import type { Speed, SpeedNow, SpeedTime } from '../engine/types'
import { formatTime } from '../lib/format'

/** The lowest limits that the engine takes, in bytes per second. */
export const leastUp = 10_000
export const leastDown = 50_000

/** A limit as somebody types it: "2 MB/s", "500 kB/s". */
export function limitText(limit: number): string {
  const [size, unit] = limit >= 1_000_000 ? [1_000_000, 'MB/s'] : [1000, 'kB/s']
  return `${Math.round((limit / size) * 100) / 100} ${unit}`
}

/** "at most 2 MB/s up, no limit down" */
export function limitsText({ up, down }: SpeedNow): string {
  if (up === 0 && down === 0) return 'no limit'
  if (up === 0) return `no limit up, at most ${limitText(down)} down`
  if (down === 0) return `at most ${limitText(up)} up, no limit down`
  return `at most ${limitText(up)} up and ${limitText(down)} down`
}

/** Whether somebody has set a limit, also one that does not hold now. */
export const hasLimits = ({ up, down, times }: Speed): boolean => up > 0 || down > 0 || times.length > 0

/** What holds at the moment, in one or two sentences. */
export function speedText(speed: Speed, now = new Date()): string {
  const at = (iso: string) => {
    const text = formatTime(iso)
    return text.slice(0, 10) === formatTime(now.toISOString()).slice(0, 10) ? text.slice(-5) : text
  }
  if (speed.off) return speed.until === null ? 'All limits for the speed are off.' : `All limits for the speed are off until ${at(speed.until)}.`
  const limits = limitsText(speed.now)
  const text = limits === 'no limit' ? 'No limit for the speed at the moment.' : `Speed: ${limits}.`
  return speed.changes === null ? text : `${text} That changes at ${at(speed.changes)}.`
}

/** What somebody has chosen for one limit: a number of bytes as a text, or "other" with what they have typed, in MB/s. */
export interface Typed {
  choice: string
  text: string
}

const presets = [50_000, 100_000, 200_000, 500_000, 1_000_000, 2_000_000, 5_000_000, 10_000_000, 20_000_000, 50_000_000]

export const typedOf = (limit: number): Typed => ({ choice: String(limit), text: '' })

/** The choices, with the present one if it is another. */
export function choicesFor(limit: number, least: number): { value: string; label: string }[] {
  const all = [...new Set([...presets.filter((each) => each >= least), ...(limit > 0 ? [limit] : [])])].toSorted((a, b) => a - b)
  return [{ value: '0', label: 'No limit' }, ...all.map((each) => ({ value: String(each), label: limitText(each) })), { value: 'other', label: 'Other…' }]
}

/** The limit in bytes per second, or what is wrong with it. */
export function readLimit({ choice, text }: Typed, least: number): number | string {
  if (choice !== 'other') return Number(choice)
  const value = /^\d+(?:[.,]\d+)?$/.test(text.trim()) ? Number(text.trim().replace(',', '.')) : Number.NaN
  if (Number.isNaN(value)) return 'Write a number, such as 1.5.'
  const limit = Math.round(value * 1_000_000)
  if (limit < least) return `The lowest limit is ${limitText(least)}. For none, choose “No limit”.`
  return limit
}

export const everyDay = ''
const weekdays = 'mon,tue,wed,thu,fri'
const dayNames: Record<string, string> = {
  mon: 'Monday',
  tue: 'Tuesday',
  wed: 'Wednesday',
  thu: 'Thursday',
  fri: 'Friday',
  sat: 'Saturday',
  sun: 'Sunday',
}

/** The choices for the days, with the present one if it is another. */
export function dayChoices(days: string): { value: string; label: string }[] {
  const all = [
    { value: everyDay, label: 'Every day' },
    { value: weekdays, label: 'Monday to Friday' },
    { value: 'sat,sun', label: 'Saturday and Sunday' },
    ...Object.entries(dayNames).map(([value, label]) => ({ value, label })),
  ]
  const label = days
    .split(',')
    .map((day) => dayNames[day])
    .join(', ')
  return all.some(({ value }) => value === days) ? all : [...all, { value: days, label }]
}

export const daysOf = ({ days }: SpeedTime): string => (days.length === 7 ? everyDay : days.join(','))
