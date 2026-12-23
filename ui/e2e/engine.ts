import type { Page } from '@playwright/test'

// What the tests with the real engine share. internal/acceptance starts the engine and the
// server for them, and does what a page cannot do.

const control = process.env['FILEBRIDGE_E2E'] ?? ''

/** Asks the Go side of the test for something. The answers are in browser_test.go. */
export async function ask<T = null>(what: string): Promise<T> {
  const response = await fetch(`${control}/${what}`, { method: 'POST' })
  if (!response.ok) throw new Error(`${what}: ${await response.text()}`)
  const answer: T = await response.json()
  return answer
}

/** Opens the screens as "filebridge ui" does: it gives a file to the browser. */
export async function open(page: Page): Promise<void> {
  await page.goto(`file://${await ask<string>('ui')}`)
}

/** Collects what goes wrong in the page itself. */
export function watch(page: Page): string[] {
  const problems: string[] = []
  page.on('pageerror', (error) => problems.push(String(error)))
  page.on('console', (message) => {
    // The browser reports every refused request as well, which says nothing about the page.
    if (message.type() === 'error' && !message.text().startsWith('Failed to load resource')) problems.push(message.text())
  })
  return problems
}

export const left = (page: Page) => page.getByRole('region', { name: 'Left pane' })
export const right = (page: Page) => page.getByRole('region', { name: 'Right pane' })
export const lastCopy = (page: Page) => page.getByRole('group', { name: 'Last copy' })
