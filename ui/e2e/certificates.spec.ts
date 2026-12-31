import { expect, type Locator, test } from '@playwright/test'
import { ask, open, watch } from './engine'

// Asks about a certificate that this computer does not trust, with the real engine. internal/acceptance runs this file. It answers "server"
// with the name of a connection, its address and the "first" and the "second" SHA-256, shows the second certificate after "swap", and says in
// "received" how many bytes the server has got since the last time.

/** The SHA-256 in groups, without the gaps that are only style. */
const prints = (dialog: Locator) => dialog.locator('figure code').allTextContents()

test('a certificate gets a yes, another one asks again, and a yes can be taken back', async ({ page }) => {
  const problems = watch(page)
  await open(page)
  await expect(page.getByRole('navigation', { name: 'Screens' })).toBeVisible()
  const { label, address, first, second } = await ask<{ label: string; address: string; first: string; second: string }>('server')
  await page.goto(`${new URL(page.url()).origin}/connections`)
  const row = page.getByRole('listitem', { name: label })
  const review = row.getByRole('button', { name: 'Review the certificate' })
  const dialog = page.getByRole('dialog')

  await test.step('the question says what is wrong, and Enter is no yes', async () => {
    await row.getByRole('button', { name: `Check ${label}` }).click()
    await review.click()
    await expect(dialog).toContainText(`Is this your server ${address}?`)
    await expect(dialog).toContainText('Nothing was sent to whoever shows it: no password and no file.')
    await expect(dialog).toContainText('The server has signed it itself')
    expect(await prints(dialog)).toEqual([first])
    await page.keyboard.press('Enter')
    await expect(dialog).toHaveCount(0)
    await expect(row).toContainText('Certificate not approved')
    expect(await ask<number>('received')).toBe(0)
  })

  await test.step('after a yes it works', async () => {
    await review.click()
    await page.waitForTimeout(600) // a click that comes sooner is one for what was there before
    await dialog.getByRole('button', { name: 'Trust this certificate' }).click()
    await expect(row).toContainText('Works')
    expect(await ask<number>('received')).toBeGreaterThan(0)
  })

  await test.step('another certificate needs the word', async () => {
    await ask('swap')
    await row.getByRole('button', { name: `Check ${label}` }).click()
    await expect(row).toContainText('Certificate has changed')
    await review.click()
    await expect(dialog).toContainText('usually once a year')
    expect(await prints(dialog)).toEqual([first, second])
    await expect(dialog.getByRole('button', { name: 'Trust the new certificate' })).toBeDisabled()
    await dialog.getByRole('textbox').fill('replace')
    await page.waitForTimeout(600)
    await dialog.getByRole('button', { name: 'Trust the new certificate' }).click()
    await expect(row).toContainText('Works')
  })

  await test.step('the settings show it, and it can be taken back', async () => {
    await row.getByText('Settings').click()
    await expect(row).toContainText('Certificate that you have accepted')
    await expect(row).toContainText(second)
    await row.getByRole('button', { name: 'Take it back' }).click()
    await expect(row).not.toContainText('Certificate that you have accepted')
    await row.getByRole('button', { name: `Check ${label}` }).click()
    await expect(row).toContainText('Certificate not approved')
  })
  expect(problems).toEqual([])
})
