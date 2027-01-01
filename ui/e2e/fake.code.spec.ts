import { expect, type Page, test } from '@playwright/test'

// Servers that want something from the user at the sign-in, with the fake engine: the keys alone are enough, the focus is in the field, and a
// menu of the server keeps its lines and has room in a narrow window.

type Fake = { connections: { label: string; asks?: unknown }[]; signIns: { answers: string[] } }
declare const fake: Fake

/** Opens the page and lets the backup server ask this. */
async function show(page: Page, text: string, echo: boolean, takes: string[]) {
  await page.goto('/connections')
  await expect(server(page)).toBeVisible()
  await page.evaluate(
    (asks) => {
      const found = fake.connections.find(({ label }) => label === 'Backup server')
      if (found) found.asks = asks
    },
    { text, echo, takes },
  )
}
const answers = (page: Page) => page.evaluate(() => fake.signIns.answers)
const server = (page: Page) => page.getByRole('listitem', { name: 'Backup server' })

test('with the keys alone: a wrong code, and then the right one', async ({ page }) => {
  await show(page, 'Verification code: ', false, ['481516'])
  await page.getByRole('button', { name: 'Check Backup server' }).press('Enter')
  await server(page).getByRole('button', { name: 'Sign in', exact: true }).press('Enter')
  const box = page.getByRole('dialog', { name: 'Sign in to Backup server' })
  const field = box.getByRole('textbox', { name: 'Verification code:', exact: true })
  await expect(field).toBeFocused()
  await expect(field).toHaveAttribute('autocomplete', 'one-time-code')
  await page.keyboard.type('108000')
  await page.keyboard.press('Enter')
  await expect(box.getByRole('alert')).toContainText('has not let you in')
  await expect(box.getByRole('button', { name: 'Try again' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(field).toBeFocused()
  await expect(field).toHaveValue('')
  await page.keyboard.type('481516')
  await page.keyboard.press('Enter')
  await expect(box).toHaveCount(0)
  await expect(server(page)).toContainText('Works')
  expect(await answers(page)).toEqual(['108000', '481516'])
})

test('the menu of Duo has room in a narrow window, and Escape sends nothing', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 640 })
  const menu = [
    'Duo two-factor login for ada', '', 'Enter a passcode or select one of the following options:', '',
    ' 1. Duo Push to XXX-XXX-1234', ' 2. Phone call to XXX-XXX-1234', ' 3. SMS passcodes to XXX-XXX-1234', '', 'Passcode or option (1-3): ',
  ]
  await show(page, menu.join('\n'), true, ['1'])
  await page.getByRole('button', { name: 'Check Backup server' }).click()
  await server(page).getByRole('button', { name: 'Sign in', exact: true }).click()
  const box = page.getByRole('dialog', { name: 'Sign in to Backup server' })
  await expect(box.getByRole('textbox', { name: 'Passcode or option (1-3):' })).toBeFocused()
  await expect(box).toContainText(' 2. Phone call to XXX-XXX-1234')
  const isTooWide = await box.evaluate((dialog) => [...dialog.querySelectorAll('*')].some((each) => each.getBoundingClientRect().right > innerWidth + 1))
  expect(isTooWide).toBe(false)
  await page.keyboard.press('Escape')
  await expect(box).toHaveCount(0)
  expect(await answers(page)).toEqual([])
})
