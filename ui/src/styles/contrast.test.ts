import { expect, test } from 'vitest'
import tokens from './tokens.css?raw'

// The contrast that WCAG AA asks for: 4.5 for text, 3 for the edges of controls and for icons.
const colours: Record<string, { light: string; dark: string }> = {}
for (const [, name = '', light = '', dark = ''] of tokens.matchAll(/--([\w-]+): light-dark\((#\w{6}), (#\w{6})\)/g)) {
  colours[name] = { light, dark }
}

function luminance(hex: string): number {
  const [r = 0, g = 0, b = 0] = [1, 3, 5].map((at) => {
    const value = Number.parseInt(hex.slice(at, at + 2), 16) / 255
    return value <= 0.040_45 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrast(a: string, b: string): number {
  const [light = 0, dark = 0] = [luminance(a), luminance(b)].toSorted((x, y) => y - x)
  return (light + 0.05) / (dark + 0.05)
}

const surfaces = ['frame', 'surface', 'sunken', 'raised', 'hover']
const rows = [...surfaces, 'selected', 'selected-idle']
const states = ['ok', 'warn', 'danger']

const pairs: [front: string, back: string, least: number][] = [
  ...rows.flatMap((back): [string, string, number][] => [
    ['text', back, 4.5],
    ['text-muted', back, 4.5],
    // The notes in the trash.
    ...states.map((state): [string, string, number] => [state, back, 4.5]),
  ]),
  ...surfaces.flatMap((back): [string, string, number][] => [
    ['accent', back, 4.5],
    ['line-strong', back, 3],
  ]),
  ...states.flatMap((state): [string, string, number][] => [
    [state, `${state}-soft`, 4.5],
    ['text', `${state}-soft`, 4.5],
    ['text-muted', `${state}-soft`, 4.5],
  ]),
  ['on-accent', 'accent', 4.5],
  ['on-accent', 'accent-hover', 4.5],
  ['on-danger', 'danger', 4.5],
  ['on-danger', 'danger-hover', 4.5],
]

test.each(pairs)('%s on %s has a contrast of at least %d', (front, back, least) => {
  const [a, b] = [colours[front], colours[back]]
  if (!a || !b) throw new Error(`no such colour: ${front} or ${back}`)
  expect(contrast(a.light, b.light), 'light').toBeGreaterThanOrEqual(least)
  expect(contrast(a.dark, b.dark), 'dark').toBeGreaterThanOrEqual(least)
})
