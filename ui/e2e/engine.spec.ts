import { expect, type Page, test } from '@playwright/test'

// The screens as the program serves them, with the real engine and an SSH server. Both belong to
// TestWebScreensInBrowser in internal/acceptance, which runs this file and answers `ask`.

interface Server {
  host: string
  port: string
  user: string
  password: string
  fingerprint: string
  /** How many sign-ins the server has seen. */
  logins: number
}

const control = process.env['FILEBRIDGE_E2E'] ?? ''

async function ask<T>(what: string): Promise<T> {
  const response = await fetch(`${control}/${what}`, { method: 'POST' })
  if (!response.ok) throw new Error(`${what}: ${await response.text()}`)
  const answer: T = await response.json()
  return answer
}

const right = (page: Page) => page.getByRole('region', { name: 'Right pane' })

test('sign in, add a server, approve its key and look at its files', async ({ page }) => {
  const problems: string[] = []
  page.on('pageerror', (error) => problems.push(String(error)))
  page.on('console', (message) => {
    // The browser reports every refused request as well, which says nothing about the page.
    if (message.type() === 'error' && !message.text().startsWith('Failed to load resource')) problems.push(message.text())
  })

  // "filebridge ui" gives this file to the browser.
  await page.goto(`file://${await ask<string>('ui')}`)
  await expect(page).toHaveURL(/^http:\/\/127\.0\.0\.1:\d+\/files\?/)
  expect(page.url()).not.toContain('ticket')
  await expect(page.getByRole('navigation', { name: 'Screens' })).toBeVisible()

  const server = await ask<Server>('server')
  await page.getByRole('link', { name: 'Connections' }).click()
  await page.getByRole('button', { name: 'Add connection' }).click()
  await page.getByRole('button', { name: 'SFTP Any server' }).click()
  await page.getByLabel('Name', { exact: false }).first().fill('Test server')
  await page.getByLabel('Server').fill(server.host)
  await page.getByLabel('User name').fill(server.user)
  await page.getByLabel('Port', { exact: true }).fill(server.port)
  await page.getByLabel('Password', { exact: true }).fill(server.password)
  await page.getByRole('button', { name: 'Save and check' }).click()

  // The key comes before the password.
  const question = page.getByRole('dialog', { name: `Is this ${server.host}:${server.port}?` })
  await expect(question).toContainText(server.fingerprint)
  expect((await ask<Server>('server')).logins).toBe(0)
  await question.getByRole('button', { name: 'Trust this key' }).click()
  const connection = page.getByRole('listitem', { name: 'Test server' })
  await expect(connection.getByText('Works', { exact: true })).toBeVisible()

  await connection.getByRole('button', { name: 'Open Test server in Files' }).click()
  await right(page).getByRole('row', { name: /^Çalışma notları/ }).dblclick()
  await expect(right(page).getByRole('row', { name: /^ığdır gezisi\.txt/ })).toBeVisible()
  await expect(right(page).getByRole('note')).toHaveCount(0)
  await page.keyboard.press('Backspace')

  // A link that leads nowhere.
  await right(page).getByRole('row', { name: /^links/ }).dblclick()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()
  await expect(right(page).getByRole('note')).toContainText('This list is not complete.')

  // The session and the place are still there.
  await page.reload()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()

  const { fingerprint, logins } = await ask<Server>('new-key')
  await right(page).getByRole('button', { name: 'Reload' }).click()
  await expect(right(page).getByRole('alert')).toContainText('The key of this server has changed')
  await right(page).getByRole('button', { name: 'Review the server key' }).click()
  const alarm = page.getByRole('dialog', { name: /^Do not connect/ })
  await expect(alarm).toContainText(server.fingerprint)
  await expect(alarm).toContainText(fingerprint)
  await expect(alarm.getByRole('button', { name: 'Replace the key' })).toBeDisabled()
  expect((await ask<Server>('server')).logins).toBe(logins)
  await alarm.getByRole('textbox').fill('replace')
  await alarm.getByRole('button', { name: 'Replace the key' }).click()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()
  await expect(right(page).getByRole('alert')).toHaveCount(0)

  await page.getByRole('link', { name: 'Connections' }).click()
  await page.getByRole('button', { name: 'Delete Test server' }).click()
  await page.getByRole('button', { name: 'Delete connection' }).click()
  await expect(page.getByText('No servers yet')).toBeVisible()

  expect(problems).toEqual([])
})
